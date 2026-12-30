package openwrt

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"

	"github.com/veilbridge-os/veilbridge/internal/core"
)

// applyJournal is the on-disk record of a transaction that is live but not yet
// confirmed. It exists because the watchdog in core runs in this process, and
// the changes most worth guarding are exactly the ones that can take the
// process down with them — a reboot, an OOM, a service restart triggered by the
// new configuration.
//
// It is a single small file, rewritten atomically: a half-written journal would
// be worse than none, because startup would either skip a needed revert or
// revert with a corrupted snapshot id.
type applyJournal struct {
	path     string
	storage  storage
	mu       sync.Mutex
	lockFile *os.File
}

func newApplyJournal(path string) *applyJournal { return &applyJournal{path: path} }

// A directory lock coordinates the daemon with the standalone rescue command.
func (j *applyJournal) Lock() (func(), error) {
	dir := filepath.Dir(j.path)
	if err := ensureDir(dir); err != nil {
		return nil, err
	}
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	// Settle a previous process that died between rename and directory sync.
	if err := f.Sync(); err != nil {
		f.Close()
		return nil, err
	}
	j.mu.Lock()
	j.lockFile = f
	j.mu.Unlock()
	return func() {
		j.mu.Lock()
		j.lockFile = nil
		f.Close()
		j.mu.Unlock()
	}, nil
}

// Keep pending records readable by the previous daemon. A completed record
// deliberately has no top-level snapshot_id: old versions must never undo it.
type entry struct {
	core.ApplyRecord
	Completed string `json:"completed,omitempty"`
	CRC       string `json:"crc,omitempty"`
}

func (e entry) checksum() string {
	e.CRC = ""
	b, _ := json.Marshal(e)
	return fmt.Sprintf("%08x", crc32.ChecksumIEEE(b))
}

func (j *applyJournal) Save(rec core.ApplyRecord) error {
	return j.saveAfter(rec, nil)
}

func (j *applyJournal) saveAfter(rec core.ApplyRecord, before func() error) error {
	if err := ensureDir(filepath.Dir(j.path)); err != nil {
		return err
	}
	e := entry{ApplyRecord: rec}
	if rec.Outcome != "" {
		e.Completed, e.SnapshotID = e.SnapshotID, ""
	}
	e.CRC = e.checksum()
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	return j.storage.replaceAfter(j.path, data, 0600, before)
}

var snapshotName = regexp.MustCompile(`^uci-[0-9]{8}T[0-9]{6}Z(_[0-9]{10})?$`)
var badJournal = errors.New("invalid apply journal")

func (j *applyJournal) Load() (core.ApplyRecord, bool, error) {
	var zero core.ApplyRecord
	data, err := j.read()
	if err != nil || data == nil {
		return zero, false, err
	}
	return decodeJournal(data)
}

func (j *applyJournal) read() ([]byte, error) {
	info, err := os.Lstat(j.path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err == nil && info.Mode().IsRegular() {
		if data, err := os.ReadFile(j.path); err == nil {
			return data, nil
		}
	}
	return nil, errors.New("cannot read the apply journal; check storage and permissions, then retry")
}

// A stale marker cannot authorize a different transaction, even after clock rollback.
func failureKey(rec core.ApplyRecord) string {
	data, _ := json.Marshal(rec)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (j *applyJournal) MarkRecoveryFailure(rec core.ApplyRecord) error {
	// A failed directory sync may already have published a completed record.
	if _, pending, err := j.Load(); err != nil || !pending {
		return err
	}
	return j.storage.replace(j.path+".failed", []byte(failureKey(rec)), 0600)
}

func (j *applyJournal) recoveryFailed(rec core.ApplyRecord) bool {
	data, err := os.ReadFile(j.path + ".failed")
	return err == nil && string(data) == failureKey(rec)
}

func decodeJournal(data []byte) (core.ApplyRecord, bool, error) {
	var zero core.ApplyRecord
	var e entry
	if json.Unmarshal(data, &e) != nil {
		return zero, false, badJournal
	}
	if e.CRC == "" {
		// Original records had a token and a deadline, and no completion state.
		if e.Token == "" || e.Deadline.IsZero() || e.Digest != "" || e.Outcome != "" || e.Completed != "" || e.Reason != "" {
			return zero, false, badJournal
		}
	} else if e.CRC != e.checksum() {
		return zero, false, badJournal
	}
	if e.Outcome != "" {
		if !snapshotName.MatchString(e.Completed) || e.SnapshotID != "" || (e.Outcome != core.PhaseIdle && e.Outcome != core.PhaseConfirmed && e.Outcome != core.PhaseReverted) {
			return zero, false, badJournal
		}
		e.SnapshotID = e.Completed
		return e.ApplyRecord, false, nil
	}
	if !snapshotName.MatchString(e.SnapshotID) || e.Token == "" || e.Completed != "" {
		return zero, false, badJournal
	}
	return e.ApplyRecord, true, nil
}

func (j *applyJournal) Clear() error {
	if err := os.Remove(j.path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return j.storage.sync(filepath.Dir(j.path))
}

func (u *uciApplier) LoadSnapshot(id string) (core.Snapshot, error) {
	// The id comes from a file written earlier, so treat it as untrusted
	// input before it becomes a path.
	if id == "" || strings.ContainsAny(id, "/\\") || strings.Contains(id, "..") {
		return core.Snapshot{}, fmt.Errorf("refusing to load snapshot with unsafe id %q", id)
	}
	path := filepath.Join(u.snapshotDir, id+".tar.gz")
	payload, err := os.ReadFile(path)
	if err != nil {
		return core.Snapshot{}, fmt.Errorf("load snapshot %s: %w", id, err)
	}
	if len(payload) == 0 {
		return core.Snapshot{}, fmt.Errorf("load snapshot %s: file is empty", id)
	}
	return core.Snapshot{ID: id, Payload: payload}, nil
}

// Checked under Lock by both the daemon and the rescue command. The
// kernel releases this reservation even if the trial process dies.
func (j *applyJournal) trialLock(create bool) (*os.File, error) {
	flags := syscall.O_NOFOLLOW
	if create {
		flags |= os.O_CREATE
	}
	f, err := os.OpenFile(j.path+".trial", flags, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, core.ErrApplyInFlight
	}
	return f, nil
}

func (j *applyJournal) TrialActive() bool {
	f, err := j.trialLock(false)
	if err != nil {
		return !os.IsNotExist(err)
	}
	f.Close()
	return false
}
