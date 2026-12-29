package openwrt

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/core"
)

// uciApplier is the OpenWrt implementation of core.ConfigApplier: it turns the
// abstract Snapshot/Commit/Revert of the transaction model (see core/apply.go)
// into uci operations. Everything OS-specific about applying configuration
// lives here and nowhere else — that is NFR-1.
//
// Why a tarball of /etc/config and not `uci export`:
//
//   - `uci export` prints what uci can parse. A file it chokes on is exactly
//     the file most likely to be involved in a broken apply, and it would be
//     silently missing from the snapshot.
//   - Restoring by `uci import` means parsing, merging and re-serialising while
//     the machine may already be half-broken. Unpacking a tarball is a write,
//     not an interpretation.
//   - It is small: measured on an OpenWrt 23.05 stand, /etc/config is 2421
//     bytes packed, so keeping several snapshots costs nothing.
type uciApplier struct {
	rebind func() error
	run    commandRunner

	// configRoot/configDir together address /etc/config: the tar is taken as
	// `-C <configRoot> <configDir>` so restoring cannot escape the directory.
	configRoot string
	configDir  string

	// snapshotDir persists snapshots, because the watchdog is only as good as
	// its ability to revert after the daemon itself restarts.
	snapshotDir string
	storage     storage
	// journal records the transaction that is live but not yet confirmed.
	journal *applyJournal
	// keepSnapshots bounds the directory on a device with ~40 MB of overlay.
	keepSnapshots int

	now func() time.Time
}

// commandRunner is the single seam through which this package touches the OS.
// Tests replace it; production uses runCommand. Keeping it one function makes
// "which OS calls does VeilBridge make" a question with a grep-able answer.
type commandRunner func(ctx context.Context, name string, args ...string) ([]byte, error)

// allowedCommands is the complete list of programs this package may execute.
// The seam takes the program name as a value, which is what makes it testable
// — and what would otherwise make it a place where a future caller could shell
// out to anything. An allow-list keeps both properties: injectable in tests,
// and impossible to widen by accident. Adding an entry here is a deliberate,
// reviewable act.
var allowedCommands = map[string]bool{
	"uci":                 true,
	"tar":                 true,
	"/sbin/reload_config": true,
	// The router's own firewall judges a draft before it is staged (D-66).
	// It was missing from here from the start (#61): the check failed on
	// every router, the failure read as "no warnings", and every draft
	// passed — while the tests, whose fake runner accepts anything, passed
	// too.
	fw4Program: true,
	// Per-device traffic (#56, D-99): the panel's own counting table, read
	// and put in place with nft. Nothing else in fw4's tables is touched.
	nftProgram: true,
	// The connection's own routing table and rules (#47, D-107); main is
	// netifd's and is not written.
	ipProgram: true,
	// Diagnostics (#1): four pings, then a traceroute bounded in hops and time.
	pingProgram:        true,
	tracerouteProgram:  true,
	traceroute6Program: true,
}

func runCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	return runWithLock(ctx, nil, name, args...)
}

// A writer can outlive a killed daemon. Pass its lock through exec so the
// next process cannot restore a file while that writer is still replacing it.
// Do not pass descriptors to service scripts, which may start long-lived jobs.
func (j *applyJournal) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if name == "uci" || name == "tar" {
		j.mu.Lock()
		defer j.mu.Unlock()
		return runWithLock(ctx, j.lockFile, name, args...)
	}
	return runCommand(ctx, name, args...)
}

func runWithLock(ctx context.Context, lock *os.File, name string, args ...string) ([]byte, error) {
	if !allowedCommands[name] {
		return nil, fmt.Errorf("refusing to run %q: not in the adapter's allow-list", name)
	}
	// `name` is checked against allowedCommands above, so by this point it is
	// one of a fixed set of literals; arguments are passed as a slice and never
	// go through a shell. The value form is what makes this seam injectable in
	// tests — see commandRunner.
	// nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command
	cmd := exec.CommandContext(ctx, name, args...)
	if lock != nil {
		cmd.ExtraFiles = []*os.File{lock}
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return out, withoutSecrets(fmt.Errorf("%s %s: %w: %s",
			name, strings.Join(args, " "), err, strings.TrimSpace(string(out))), args)
	}
	return out, nil
}

// secretLine is a secret setting as uci prints it, `network.wan.password='…'`:
// a listing cut short by a time limit ends up in the error with what it had
// printed so far.
var secretLine = regexp.MustCompile(`(?m)(\.(?:password|key)\+?=)'.*$`)

// withoutSecrets takes passwords out of the text of a failed command. The text
// is shown under the form, kept in support threads and written to the log; the
// command holds the password that was being set among its arguments.
func withoutSecrets(err error, args []string) error {
	text := err.Error()
	for _, a := range args {
		key, value, ok := strings.Cut(a, "=")
		if ok && value != "" && secretOption(strings.TrimSuffix(key[strings.LastIndex(key, ".")+1:], "+")) {
			text = strings.ReplaceAll(text, value, "••••")
		}
	}
	text = secretLine.ReplaceAllString(text, "${1}••••")
	if text == err.Error() {
		return err
	}
	return &redactedError{text: text, err: err}
}

// redactedError says what may be said and still answers errors.Is: a time limit
// is told from a refusal by it. It does not hand the original out by name.
type redactedError struct {
	text string
	err  error
}

func (e *redactedError) Error() string        { return e.text }
func (e *redactedError) Is(target error) bool { return errors.Is(e.err, target) }

// Journal exposes the on-disk record of a pending transaction. It is an
// optional capability: the caller asks for it by type assertion, so an adapter
// that cannot persist anything simply does not offer one.
func (u *uciApplier) Journal() core.ApplyJournal {
	if u.journal == nil {
		return nil
	}
	return u.journal
}

func newUCIApplier() *uciApplier {
	j := newApplyJournal("/etc/veilbridge/pending-apply.json")
	return &uciApplier{
		run:           j.run,
		journal:       j,
		configRoot:    "/etc",
		configDir:     "config",
		snapshotDir:   "/etc/veilbridge/snapshots",
		keepSnapshots: 5,
		now:           time.Now,
	}
}

// Snapshot captures /etc/config as it is right now.
func (u *uciApplier) Snapshot() (core.Snapshot, error) {
	return u.snapshot(snapshotOptions{})
}

type snapshotOptions struct {
	rescue  bool   // tolerate a malformed journal only under the emergency lock
	archive []byte // non-nil only when explicitly keeping current settings
}

func (u *uciApplier) snapshot(opts snapshotOptions) (core.Snapshot, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	payload, err := u.run(ctx, "tar", "czf", "-", "-C", u.configRoot, u.configDir)
	if err != nil {
		return core.Snapshot{}, fmt.Errorf("snapshot /etc/config: %w", err)
	}
	if len(payload) == 0 {
		// An empty archive would "restore" nothing while reporting success —
		// the worst possible outcome for a safety net.
		return core.Snapshot{}, fmt.Errorf("snapshot /etc/config: archive is empty")
	}

	if err := validateArchive(payload); err != nil {
		return core.Snapshot{}, err
	}
	snap := core.Snapshot{Taken: u.now().UTC(), Payload: payload}
	if err := u.saveSnapshot(&snap, opts); err != nil {
		return core.Snapshot{}, err
	}
	return snap, nil
}

// Read through the gzip trailer, including the checksum, before any mutation.
func validateArchive(payload []byte) error {
	z, err := gzip.NewReader(bytes.NewReader(payload))
	if err != nil {
		return err
	}
	defer z.Close()
	tr := tar.NewReader(z)
	files := 0
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		name := strings.TrimPrefix(h.Name, "./")
		if !strings.HasPrefix(name, "config/") || !filepath.IsLocal(name) || strings.Contains(name, "/../") {
			return fmt.Errorf("invalid snapshot entry")
		}
		if h.Typeflag == tar.TypeReg {
			files++
		}
	}
	if files == 0 {
		return fmt.Errorf("snapshot contains no files")
	}
	_, err = io.Copy(io.Discard, z)
	return err
}

// Flush the files published by external tools before recording completion.
func (u *uciApplier) syncConfig() error {
	dir := filepath.Join(u.configRoot, u.configDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Type().IsRegular() {
			if err := syncPath(filepath.Join(dir, entry.Name())); err != nil {
				return err
			}
		}
	}
	return u.storage.sync(dir)
}

// The human-readable diff can omit unrecognised or redundant edits. An
// immediate commit must refuse even those, before it takes over the draft.
func (u *uciApplier) CheckDraftEmpty() error {
	ctx, cancel := context.WithTimeout(context.Background(), stageTimeout)
	defer cancel()
	b, err := u.run(ctx, "uci", "changes")
	if err != nil {
		return core.ErrDraftUnreadable
	}
	if len(bytes.TrimSpace(b)) != 0 {
		return core.ErrDraftNotEmpty
	}
	return nil
}

// CommitForConfirmation waits for fw4 when this draft touches the
// firewall. reload_config alone only schedules its procd trigger.
func (u *uciApplier) CommitForConfirmation() error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	changes, err := u.run(ctx, "uci", "changes")
	if err != nil {
		return err
	}
	if err = u.Commit(); err != nil {
		return err
	}
	for _, pkg := range stagedPackages(string(changes)) {
		if pkg == "firewall" {
			_, err = u.run(ctx, fw4Program, "reload")
			return err
		}
	}
	return nil
}

// Commit makes the staged uci changes live and tells the services to reload.
func (u *uciApplier) Commit() error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	if _, err := u.run(ctx, "uci", "commit"); err != nil {
		return fmt.Errorf("uci commit: %w", err)
	}
	if err := u.syncConfig(); err != nil {
		return err
	}
	// reload_config is the OpenWrt way to let every service pick up its own
	// config (it walks ucitrack). Restarting services by hand from here would
	// duplicate that knowledge and get it wrong.
	if _, err := u.run(ctx, "/sbin/reload_config"); err != nil {
		return fmt.Errorf("reload_config after commit: %w", err)
	}
	if u.rebind != nil {
		return u.rebind()
	}
	return nil
}

// Revert restores a snapshot. This runs when the configuration has probably
// already broken something, so it does the least clever thing possible: drop
// anything still staged, unpack the files, reload.
func (u *uciApplier) Revert(snap core.Snapshot) error {
	if len(snap.Payload) == 0 {
		return fmt.Errorf("revert: snapshot %q carries no data", snap.ID)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	if err := validateArchive(snap.Payload); err != nil {
		return err
	}
	stored, err := u.LoadSnapshot(snap.ID)
	if err != nil || !bytes.Equal(stored.Payload, snap.Payload) {
		return fmt.Errorf("restore point missing or changed")
	}
	if err := u.dropStaged(ctx); err != nil {
		return err
	}
	if err := u.CheckDraftEmpty(); err != nil {
		return err
	}
	path := filepath.Join(u.snapshotDir, snap.ID+".tar.gz")
	if _, err := u.run(ctx, "tar", "xzf", path, "-C", u.configRoot); err != nil {
		return fmt.Errorf("cannot unpack snapshot")
	}
	if err := u.syncConfig(); err != nil {
		return err
	}
	if _, err := u.run(ctx, "/sbin/reload_config"); err != nil {
		return fmt.Errorf("revert: reload_config after restoring %s: %w", snap.ID, err)
	}
	if u.rebind != nil {
		return u.rebind()
	}
	return nil
}

// dropStaged discards uncommitted uci changes. `uci revert` needs a package
// name (verified on the stand: the usage line is `revert <config>[.<section>…]`),
// so the staged packages are read from `uci changes` first.
func (u *uciApplier) dropStaged(ctx context.Context) error {
	out, err := u.run(ctx, "uci", "changes")
	if err != nil {
		return fmt.Errorf("revert: list staged changes: %w", err)
	}
	for _, pkg := range stagedPackages(string(out)) {
		if _, err := u.run(ctx, "uci", "revert", pkg); err != nil {
			return fmt.Errorf("revert: drop staged changes in %q: %w", pkg, err)
		}
	}
	return nil
}

// stagedPackages extracts package names from `uci changes` output, whose lines
// look like `-network.wan` or `network.lan.ipaddr='192.168.9.1'`.
func stagedPackages(out string) []string {
	seen := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "-"))
		if line == "" {
			continue
		}
		name, _, found := strings.Cut(line, ".")
		if !found || name == "" {
			continue
		}
		seen[name] = true
	}
	pkgs := make([]string, 0, len(seen))
	for p := range seen {
		pkgs = append(pkgs, p)
	}
	// Sorted so the command sequence is deterministic and testable.
	sort.Strings(pkgs)
	return pkgs
}

// Keep lexical ordering for rescue points, even across a clock adjustment.
// The suffix sorts after the legacy .tar.gz extension.
func (u *uciApplier) persist(snap *core.Snapshot) error {
	return u.saveSnapshot(snap, snapshotOptions{})
}

func (u *uciApplier) saveSnapshot(snap *core.Snapshot, opts snapshotOptions) error {
	if u.snapshotDir == "" {
		return fmt.Errorf("missing snapshot directory")
	}
	if err := ensureDir(u.snapshotDir); err != nil {
		return err
	}
	entries, err := os.ReadDir(u.snapshotDir)
	if err != nil {
		return err
	}
	var ids []string
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".tar.gz")
		if ok && snapshotName.MatchString(id) {
			ids = append(ids, id)
		}
	}
	protected := ""
	if u.journal != nil {
		rec, pending, err := u.journal.Load()
		if err != nil && !(opts.rescue && errors.Is(err, badJournal)) {
			return err
		}
		if pending {
			protected = rec.SnapshotID
		}
	}
	snap.ID = "uci-" + snap.Taken.Format("20060102T150405Z")
	// A cut before completion must not fill a missing rollback point with
	// partial settings, even if the device clock went backwards.
	latest := protected
	if len(ids) > 0 {
		latest = max(latest, ids[len(ids)-1])
	}
	if latest >= snap.ID {
		base, seq, _ := strings.Cut(latest, "_")
		n, _ := strconv.ParseUint(seq, 10, 64)
		snap.ID = fmt.Sprintf("%s_%010d", base, n+1)
		if !snapshotName.MatchString(snap.ID) {
			return fmt.Errorf("snapshot sequence exhausted")
		}
	}
	path := func(id string) string { return filepath.Join(u.snapshotDir, id+".tar.gz") }
	// A retry after publication must not rotate unchanged history again.
	reuse := false
	if opts.archive != nil && len(ids) > 0 {
		last := ids[len(ids)-1]
		if prev, err := u.LoadSnapshot(last); err == nil && bytes.Equal(prev.Payload, snap.Payload) {
			snap.ID, ids, reuse = last, ids[:len(ids)-1], true
		}
	}
	publish := func() error {
		if !reuse {
			if err := u.storage.replace(path(snap.ID), snap.Payload, 0600); err != nil {
				return err
			}
		}
		stored, err := u.LoadSnapshot(snap.ID)
		if err != nil || !bytes.Equal(stored.Payload, snap.Payload) {
			return fmt.Errorf("cannot verify saved snapshot")
		}
		excess := len(ids) + 1 - u.keepSnapshots
		for _, id := range ids {
			if excess <= 0 {
				break
			}
			if id == protected {
				continue
			}
			if err := os.Remove(path(id)); err != nil {
				return err
			}
			excess--
		}
		return u.storage.sync(u.snapshotDir)
	}
	if opts.archive == nil {
		return publish()
	}
	return u.journal.completeKeep(snap.ID, opts.archive, publish)
}
