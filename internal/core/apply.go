package core

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"
	"syscall"
	"time"
)

// Applying a config change to a router can cut the wire you are sitting on: a
// wrong WAN setting, a firewall rule, a changed LAN address. On a VM that costs
// a hypervisor console; on a router in another room it costs a walk and a reset
// button. So VeilBridge never just writes and hopes — every change goes through
// Snapshot → Apply → Confirm, and silence means revert. See roadmap M1.3 (Q11).
//
// The state machine lives here, in core, and knows nothing about uci, nft or
// procd: it only knows that somebody can take a snapshot, make staged changes
// live, and put a snapshot back. That is the whole reason NFR-1 holds — the OS
// specifics stay behind ConfigApplier, in the adapter.

// Snapshot is an opaque, adapter-owned capture of the configuration as it was
// before a change. Core never looks inside Payload; it only hands it back to
// the adapter on revert.
type Snapshot struct {
	// ID identifies this snapshot for logs and for the revert path.
	ID string `json:"id"`
	// Taken is when the configuration was captured.
	Taken time.Time `json:"taken"`
	// Payload is adapter-private (e.g. a uci export). Opaque to core.
	Payload []byte `json:"-"`
}

// ConfigApplier is implemented by the adapter. Three operations, deliberately
// no more: anything richer would drag OS concepts into core.
type ConfigApplier interface {
	// Snapshot captures the current configuration so it can be restored.
	Snapshot() (Snapshot, error)
	// Commit makes the staged changes live. Staging is the manager's job
	// (e.g. uci set …) — Commit is the single moment things start to apply.
	Commit() error
	// Revert restores a snapshot taken earlier. It must be usable when the
	// machine is in a half-broken state, because that is exactly when it runs.
	Revert(Snapshot) error
}

// ApplyRecord is what must outlive the daemon: enough to undo a change nobody
// confirmed. The payload is not here — it belongs to the adapter, which stores
// snapshots where they survive a restart.
type ApplyRecord struct {
	// Outcome replaces the intent atomically. Load returns pending=false for outcomes.
	Outcome    ApplyPhase `json:"outcome,omitempty"`
	Reason     string     `json:"reason,omitempty"`
	Digest     string     `json:"digest,omitempty"`
	SnapshotID string     `json:"snapshot_id"`
	Token      string     `json:"token"`
	Deadline   time.Time  `json:"deadline"`
}

// ApplyJournal persists the pending transaction. Without it the watchdog only
// holds while this process lives — and a config change that kills the network
// often takes the daemon with it (a restart, an OOM, a reboot caused by the
// very change being tested).
type ApplyJournal interface {
	Save(ApplyRecord) error
	Load() (ApplyRecord, bool, error)
	Lock() (unlock func(), err error)
}

// SnapshotLoader fetches a snapshot the coordinator did not take itself — the
// one from before a restart.
type SnapshotLoader interface {
	LoadSnapshot(id string) (Snapshot, error)
}

// ApplyPhase is the observable state of a transaction. It is what the UI shows
// in the apply-bar and what the API returns.
type ApplyPhase string

const (
	// PhaseIdle: no transaction in flight.
	PhaseIdle ApplyPhase = "idle"
	// PhaseAwaitingConfirm: changes are live and the watchdog is ticking.
	PhaseAwaitingConfirm ApplyPhase = "awaiting_confirm"
	// PhaseConfirmed: a human confirmed the panel is still reachable.
	PhaseConfirmed ApplyPhase = "confirmed"
	// PhaseReverted: nobody confirmed in time, the snapshot was restored.
	PhaseReverted ApplyPhase = "reverted"
	// PhaseRevertFailed: the revert itself failed. This is the state that
	// must never be hidden — it means the device may need physical access.
	PhaseRevertFailed ApplyPhase = "revert_failed"
)

// Errors returned by ApplyCoordinator. They are values, not strings, because
// the API layer maps them to status codes and the UI to different screens.
var (
	// ErrApplyInFlight: a second apply was attempted while one is pending.
	ErrApplyInFlight = errors.New("veilbridge: an apply is already awaiting confirmation")
	// ErrNoApplyInFlight: confirm arrived with nothing to confirm (late
	// confirm after an auto-revert looks exactly like this).
	ErrNoApplyInFlight = errors.New("veilbridge: no apply is awaiting confirmation")
	// ErrWrongToken: confirm carried a token from another transaction.
	ErrWrongToken = errors.New("veilbridge: this token does not match the pending apply")
)

// ApplyState is a snapshot of the coordinator for the API and the UI.
type ApplyState struct {
	Reason string     `json:"reason,omitempty"`
	Phase  ApplyPhase `json:"phase"`
	// Token must be echoed back to Confirm. Empty unless awaiting confirm.
	Token string `json:"token,omitempty"`
	// Deadline is when the automatic revert fires. omitzero, not omitempty:
	// time.Time is a struct, so omitempty would never drop it and the UI would
	// receive a meaningless "0001-01-01T00:00:00Z" while idle.
	Deadline time.Time `json:"deadline,omitzero"`
	// SnapshotID ties the transaction to its snapshot in the logs. It survives
	// the transaction: after a revert the UI still has to be able to say WHICH
	// change was undone, and a caller that lost the reply to POST /apply (the
	// normal outcome when the change cuts its own link) has no other way to
	// tell this transaction from the previous one.
	SnapshotID string `json:"snapshot_id,omitempty"`
	// Err is the last failure, if any (revert failures live here).
	Err string `json:"error,omitempty"`
	// WindowSeconds is how long a change has to be confirmed: the window of
	// the transaction awaiting confirmation, otherwise the one the next apply
	// gets by default. The panel says "you will have N seconds" BEFORE the
	// button is pressed, and that number has to come from here rather than
	// from a constant in the interface that can drift from the daemon (#29).
	WindowSeconds int `json:"window_seconds"`
}

// DefaultApplyWindow is how long a change has to be confirmed before the
// device undoes it by itself: long enough for a human to reload the page and
// see that the connection survived, short enough that a lockout is a pause
// rather than an evening (D-14).
const DefaultApplyWindow = 90 * time.Second

// timer is the slice of time.Timer the coordinator needs. Tests inject a fake
// one instead of sleeping: a watchdog verified by waiting is a watchdog tested
// once and flaky forever.
type timer interface{ Stop() bool }

// ApplyCoordinator runs one transaction at a time and owns the watchdog.
//
// One at a time is not a simplification, it is the safety property: two
// overlapping applies mean two snapshots, and reverting to the older one would
// silently undo a change somebody already confirmed.
type ApplyCoordinator struct {
	applier ConfigApplier

	// afterFunc is time.AfterFunc by default; tests replace it.
	afterFunc func(time.Duration, func()) timer
	// now is time.Now by default; tests replace it.
	now func() time.Time
	// newToken produces the confirm token; tests replace it.
	newToken func() string

	// journal is optional: without one the coordinator still works, it just
	// cannot survive its own process dying.
	journal ApplyJournal

	draftRevision uint64
	mu            sync.Mutex
	phase         ApplyPhase
	token         string
	deadline      time.Time
	// window is the confirmation window of the transaction in flight; zero
	// when none is, and then State reports DefaultApplyWindow.
	window   time.Duration
	snapshot Snapshot
	// lastSnapshotID outlives snapshot, which is dropped as soon as a
	// transaction ends so its payload is not held in RAM on a 256 MB router.
	// The id costs nothing and is the only handle on a finished transaction.
	lastSnapshotID string
	watchdog       timer
	lastErr        error
	reason         string
}

// WithJournal makes a pending transaction survive a restart of the daemon.
func (c *ApplyCoordinator) WithJournal(j ApplyJournal) *ApplyCoordinator {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.journal = j
	return c
}

// ErrNoSpaceBeforeEdit means the safety copy or initial intent did not fit.
var ErrNoSpaceBeforeEdit = errors.New("insufficient space before applying settings")

// ErrUncertain means a replacement was published but its durability is unknown.
// Never undo a possibly completed transaction based on an in-memory guess.
var ErrUncertain = errors.New("apply journal durability unknown")

func (c *ApplyCoordinator) lockJournal() (func(), error) {
	if c.journal == nil {
		return func() {}, nil
	}
	return c.journal.Lock()
}

func (c *ApplyCoordinator) blocked(reason string) error {
	c.stopLocked()
	c.phase, c.reason = PhaseRevertFailed, reason
	c.lastErr = fmt.Errorf("%w: %s", ErrWritesBlocked, reason)
	return c.lastErr
}

// RecoverPending runs before serving requests. Outcomes survive another restart.
func (c *ApplyCoordinator) RecoverPending(loader SnapshotLoader) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.journal == nil {
		return false, nil
	}
	unlock, err := c.lockJournal()
	if err != nil {
		return false, c.blocked("journal")
	}
	defer unlock()
	rec, pending, err := c.journal.Load()
	if err != nil {
		return false, c.blocked("journal")
	}
	c.stopLocked()
	c.lastSnapshotID, c.lastErr = rec.SnapshotID, nil
	if !pending {
		c.phase, c.reason = PhaseIdle, ""
		if rec.Outcome != "" {
			c.phase, c.reason = rec.Outcome, rec.Reason
		}
		return false, nil
	}
	snap, err := loader.LoadSnapshot(rec.SnapshotID)
	if err != nil || snap.ID != rec.SnapshotID || (rec.Digest != "" && digest(snap) != rec.Digest) {
		return false, c.blocked("snapshot")
	}
	c.snapshot = snap
	err = c.undoLocked("restart")
	// A restart ends the browser window even if the clock still says otherwise.
	// Never mark an uncertain completion or replace the original evidence.
	if err != nil {
		if j, ok := c.journal.(interface{ MarkRecoveryFailure(ApplyRecord) error }); ok {
			if markErr := j.MarkRecoveryFailure(rec); markErr != nil {
				return false, c.blocked("journal")
			}
		}
	}
	return err == nil, err
}

func digest(s Snapshot) string { return fmt.Sprintf("%x", sha256.Sum256(s.Payload)) }

// NewApplyCoordinator builds a coordinator around an adapter's applier.
func NewApplyCoordinator(applier ConfigApplier) *ApplyCoordinator {
	return &ApplyCoordinator{
		applier:   applier,
		afterFunc: func(d time.Duration, f func()) timer { return time.AfterFunc(d, f) },
		now:       time.Now,
		newToken:  func() string { return fmt.Sprintf("apply-%d", time.Now().UnixNano()) },
		phase:     PhaseIdle,
	}
}

// readyLocked also checks disk: a failed startup or another process may own it.
func (c *ApplyCoordinator) readyLocked() error {
	if j, ok := c.journal.(interface{ TrialActive() bool }); ok && j.TrialActive() {
		return ErrApplyInFlight
	}
	if c.phase == PhaseAwaitingConfirm {
		return ErrApplyInFlight
	}
	if c.phase == PhaseRevertFailed {
		return c.lastErr
	}
	if c.journal != nil {
		_, pending, err := c.journal.Load()
		if err != nil || pending {
			return c.blocked("journal")
		}
	}
	return nil
}

// Stage serializes draft changes with recovery and the emergency command.
func (c *ApplyCoordinator) Stage(stage func() error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	unlock, err := c.lockJournal()
	if err != nil {
		return c.blocked("journal")
	}
	defer unlock()
	if err := c.readyLocked(); err != nil {
		return err
	}
	// Even a failed write may leave a partial draft. Wake the streams so
	// other tabs read it again without polling UCI.
	c.draftRevision++
	return stage()
}

// ReadDraft serializes a review with writers, even when writes are blocked.
func (c *ApplyCoordinator) ReadDraft(read func() error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	unlock, err := c.lockJournal()
	if err != nil {
		return ErrDraftUnreadable
	}
	defer unlock()
	return read()
}

// ApplyChecked verifies the reviewed draft under the same lock as Snapshot
// and Commit. A refusal must have no side effects on the journal or device.
func (c *ApplyCoordinator) ApplyChecked(timeout time.Duration, check func() error) (ApplyState, error) {
	return c.apply(timeout, check, nil)
}

func (c *ApplyCoordinator) Apply(timeout time.Duration) (ApplyState, error) {
	return c.apply(timeout, nil, nil)
}

// ApplyNow checks the shared draft before taking responsibility for any edits.
func (c *ApplyCoordinator) ApplyNow(check, stage func() error) (ApplyState, error) {
	return c.apply(0, check, stage)
}

var ErrDraftUnreadable = errors.New("cannot read staged changes")

var ErrWritesBlocked = errors.New("configuration writes blocked")

var ErrNoEdit = errors.New("nothing to apply")

func (c *ApplyCoordinator) apply(timeout time.Duration, check, stage func() error) (ApplyState, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	unlock, err := c.lockJournal()
	if err != nil {
		err = c.blocked("journal")
		return c.stateLocked(), err
	}
	defer unlock()
	if err := c.readyLocked(); err != nil {
		return c.stateLocked(), err
	}
	if stage != nil {
		if raw, ok := c.applier.(interface{ CheckDraftEmpty() error }); ok {
			if err := raw.CheckDraftEmpty(); err != nil {
				return c.stateLocked(), err
			}
		}
	}
	if check != nil {
		if err := check(); err != nil {
			return c.stateLocked(), err
		}
	}
	snap, err := c.applier.Snapshot()
	if err != nil {
		if stage != nil && errors.Is(err, syscall.ENOSPC) {
			return c.stateLocked(), ErrNoSpaceBeforeEdit
		}
		return c.stateLocked(), errors.New("cannot save configuration snapshot")
	}
	record := ApplyRecord{SnapshotID: snap.ID, Token: c.newToken(), Digest: digest(snap)}
	if err := c.saveRecordLocked(record, stage != nil); err != nil {
		if errors.Is(err, ErrUncertain) {
			err = c.blocked("uncertain")
		}
		return c.stateLocked(), err
	}
	c.lastSnapshotID = snap.ID
	c.snapshot, c.reason, c.lastErr = snap, "", nil
	if stage != nil {
		if err := stage(); err != nil {
			if undoErr := c.undoLocked("apply_failed"); undoErr != nil {
				err = undoErr
			}
			return c.stateLocked(), err
		}
	}
	commit := c.applier.Commit
	if interactive, ok := c.applier.(interface{ CommitForConfirmation() error }); stage == nil && ok {
		commit = interactive.CommitForConfirmation
	}
	if err := commit(); err != nil {
		return c.failedApplyLocked()
	}
	if stage != nil {
		if err := c.finishLocked(PhaseIdle, ""); err != nil {
			if errors.Is(err, ErrUncertain) {
				err = c.blocked("uncertain")
				return c.stateLocked(), err
			}
			return c.failedApplyLocked()
		}
		return c.stateLocked(), nil
	}
	// The intent already protects Commit. Only now start the full browser window.
	record.Deadline = c.now().Add(timeout)
	if err := c.saveLocked(record); err != nil {
		return c.failedApplyLocked()
	}
	c.phase, c.token = PhaseAwaitingConfirm, record.Token
	c.window, c.deadline = timeout, record.Deadline
	token := c.token
	c.watchdog = c.afterFunc(c.deadline.Sub(c.now()), func() { c.autoRevert(token) })
	return c.stateLocked(), nil
}

func (c *ApplyCoordinator) failedApplyLocked() (ApplyState, error) {
	if c.undoLocked("apply_failed") == nil {
		c.lastErr = errors.New("apply failed, configuration restored")
	}
	return c.stateLocked(), c.lastErr
}

func (c *ApplyCoordinator) saveLocked(rec ApplyRecord) error {
	return c.saveRecordLocked(rec, false)
}

func (c *ApplyCoordinator) saveRecordLocked(rec ApplyRecord, beforeImmediateEdit bool) error {
	if c.journal == nil {
		return nil
	}
	if err := c.journal.Save(rec); err != nil {
		if errors.Is(err, ErrUncertain) {
			return ErrUncertain
		}
		if beforeImmediateEdit && errors.Is(err, syscall.ENOSPC) {
			return ErrNoSpaceBeforeEdit
		}
		return errors.New("cannot save apply journal")
	}
	return nil
}

func (c *ApplyCoordinator) stopLocked() {
	if c.watchdog != nil {
		c.watchdog.Stop()
		c.watchdog = nil
	}
	c.token, c.deadline, c.snapshot = "", time.Time{}, Snapshot{}
}

func (c *ApplyCoordinator) finishLocked(phase ApplyPhase, reason string) error {
	if err := c.saveLocked(ApplyRecord{SnapshotID: c.lastSnapshotID, Outcome: phase, Reason: reason}); err != nil {
		return err
	}
	c.stopLocked()
	c.phase, c.reason, c.lastErr = phase, reason, nil
	return nil
}

func (c *ApplyCoordinator) undoLocked(reason string) error {
	if err := c.applier.Revert(c.snapshot); err != nil {
		return c.blocked("restore")
	}
	if err := c.finishLocked(PhaseReverted, reason); err != nil {
		return c.blocked("journal")
	}
	return nil
}

// A forced emergency restore can supersede the watchdog while it sleeps.
func (c *ApplyCoordinator) resolve(token, reason string, accepted ...time.Time) (ApplyState, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.phase != PhaseAwaitingConfirm {
		return c.stateLocked(), ErrNoApplyInFlight
	}
	if reason != "manual" && token != c.token {
		return c.stateLocked(), ErrWrongToken
	}
	unlock, err := c.lockJournal()
	if err == nil {
		defer unlock()
		if c.journal != nil {
			rec, pending, loadErr := c.journal.Load()
			if loadErr == nil && !pending && rec.SnapshotID == "" {
				c.stopLocked()
				c.phase, c.reason, c.lastErr = PhaseIdle, "", nil
				return c.stateLocked(), ErrNoApplyInFlight
			}
			if loadErr != nil || !pending || rec.Token != c.token || rec.SnapshotID != c.lastSnapshotID {
				err = errors.New("pending operation changed")
			}
		}
	}
	if err != nil {
		err = c.blocked("journal")
	} else if reason == "confirm" {
		if !c.now().Before(c.deadline) {
			return c.stateLocked(), ErrNoApplyInFlight
		}
		// The deadline and window belong to the same transaction, under mu.
		if len(accepted) > 0 && accepted[0].Before(c.deadline.Add(ConfirmGrace-c.window)) {
			return c.stateLocked(), ErrEarlyConnection
		}
		err = c.finishLocked(PhaseConfirmed, "")
		if errors.Is(err, ErrUncertain) {
			err = c.blocked("uncertain")
		}
	} else {
		err = c.undoLocked(reason)
	}
	return c.stateLocked(), err
}

const ConfirmGrace = 3 * time.Second

var ErrEarlyConnection = errors.New("wait 3 seconds, open a new connection and retry confirmation before the deadline")

func (c *ApplyCoordinator) ConfirmFrom(token string, accepted time.Time) (ApplyState, error) {
	return c.resolve(token, "confirm", accepted)
}

func (c *ApplyCoordinator) Confirm(token string) (ApplyState, error) {
	return c.resolve(token, "confirm")
}
func (c *ApplyCoordinator) Revert() (ApplyState, error) { return c.resolve("", "manual") }
func (c *ApplyCoordinator) autoRevert(token string)     { _, _ = c.resolve(token, "timeout") }

// State reports the current phase for the API and the apply-bar.
func (c *ApplyCoordinator) State() ApplyState {
	state, _ := c.StateWithRevision()
	return state
}

// StateWithRevision lets the stream detect draft writes even in the same
// apply phase. This counter is a wakeup, never proof of a reviewed draft.
func (c *ApplyCoordinator) StateWithRevision() (ApplyState, uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stateLocked(), c.draftRevision
}

func (c *ApplyCoordinator) stateLocked() ApplyState {
	window := DefaultApplyWindow
	if c.phase == PhaseAwaitingConfirm && c.window > 0 {
		window = c.window
	}
	st := ApplyState{
		Phase:         c.phase,
		Reason:        c.reason,
		Token:         c.token,
		Deadline:      c.deadline,
		SnapshotID:    c.lastSnapshotID,
		WindowSeconds: int(window / time.Second),
	}
	if c.lastErr != nil {
		st.Err = c.lastErr.Error()
	}
	return st
}
