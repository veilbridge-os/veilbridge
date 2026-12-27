package openwrt

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/core"
)

const oldID = "uci-20260926T163000Z"

func TestBlockedNoNetworkDifference(t *testing.T) {
	f := newEmergencyFixture(t, map[string]string{"network": "same", "wireless": "changed"})
	f.point(t, oldID, map[string]string{"network": "same", "wireless": "before"})
	if err := f.e.journal.Save(core.ApplyRecord{SnapshotID: oldID, Token: "test", Digest: "damaged"}); err != nil {
		t.Fatal(err)
	}
	for _, point := range []string{"", oldID} {
		f.out.Reset()
		err := f.e.restore(RestoreOptions{Force: true, Point: point})
		if err == nil || strings.Contains(f.out.String(), "Nothing to restore") || !strings.Contains(f.out.String(), "-keep-current -force") {
			t.Errorf("point=%t success=%t nothing=%t", point != "", err == nil, strings.Contains(f.out.String(), "Nothing to restore"))
		}
		if _, err := os.Stat(f.e.journal.path); err != nil {
			t.Fatal(err)
		}
	}
}

var keep = RestoreOptions{Force: true, KeepCurrent: true}

func TestKeepNoProblemOrInvalidRequest(t *testing.T) {
	f := newEmergencyFixture(t, map[string]string{"network": "stable"})
	j := f.e.journal
	if err := f.e.restore(keep); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(j.path); !os.IsNotExist(err) {
		t.Fatal("created a journal")
	}
	for _, opts := range []RestoreOptions{{KeepCurrent: true}, {KeepCurrent: true, Force: true, List: true}, {KeepCurrent: true, Force: true, Point: oldID}} {
		if f.e.restore(opts) == nil {
			t.Fatal("accepted conflicting request")
		}
	}
	if err := j.Save(core.ApplyRecord{SnapshotID: oldID, Outcome: core.PhaseConfirmed}); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(j.path)
	if err := f.e.restore(keep); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(j.path)
	if !os.SameFile(before, after) || len(f.runs) > 0 {
		t.Fatal("changed completed transaction")
	}
	if _, err := os.Stat(j.path + ".archive"); !os.IsNotExist(err) {
		t.Fatal("unexpected archive")
	}
}

func TestKeepBadJournalAndDraft(t *testing.T) {
	f := newEmergencyFixture(t, map[string]string{"network": "same", "wireless": "changed"})
	j := f.e.journal
	expected := snapshotArchive(t, readConfigDir(t, f.e.configDir))
	f.e.applier.run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name == "uci" && strings.Join(args, " ") == "changes" {
			return []byte("network.lan.test=private"), nil
		}
		if name != "tar" || args[0] != "czf" {
			t.Fatal("unexpected mutation")
		}
		return expected, nil
	}
	for _, raw := range []string{"{private\x00\xff", ""} {
		put(t, f.root, filepath.Base(j.path), raw)
		f.out.Reset()
		if err := f.e.restore(keep); err != nil {
			t.Fatal(err)
		}
		msg := f.out.String()
		if strings.Contains(msg, "private") || !strings.Contains(msg, "draft") || !strings.Contains(msg, "partially") || !strings.Contains(msg, "restart") {
			t.Fatal("unsafe or incomplete advice")
		}
		data, err := os.ReadFile(j.path + ".archive")
		if err != nil || string(data) != raw {
			t.Fatal("archive differs")
		}
		info, err := os.Stat(j.path + ".archive")
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("archive permissions")
		}
		rec, pending, err := j.Load()
		if err != nil || pending || rec.Outcome != core.PhaseIdle {
			t.Fatal("bad completion")
		}
		saved, err := f.e.applier.LoadSnapshot(rec.SnapshotID)
		if err != nil || !bytes.Equal(saved.Payload, expected) || f.file(t, "wireless") != "changed" {
			t.Fatal("wrong snapshot")
		}
	}
}

func TestKeepAfterFailedRestart(t *testing.T) {
	f := newEmergencyFixture(t, map[string]string{"network": "same", "wireless": "after"})
	j, u := f.e.journal, f.e.applier
	f.point(t, oldID, map[string]string{"network": "same", "wireless": "before"})
	rec := core.ApplyRecord{Token: "test", SnapshotID: oldID, Deadline: f.e.now().Add(time.Hour)}
	if err := j.Save(rec); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(f.e.restore(keep), ErrChangePending) || len(f.runs) > 0 {
		t.Fatal("live window bypassed")
	}
	base := u.run
	u.run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name == "tar" && args[0] == "xzf" {
			return nil, syscall.EIO
		}
		return base(ctx, name, args...)
	}
	restart := func() *core.ApplyCoordinator { return core.NewApplyCoordinator(u).WithJournal(j) }
	var c *core.ApplyCoordinator
	for range 2 {
		c = restart()
		if _, err := c.RecoverPending(u); err == nil {
			t.Fatal("expected recovery failure")
		}
	}
	f.out.Reset()
	if f.e.restore(RestoreOptions{Force: true}) == nil || !strings.Contains(f.out.String(), "failed on service restart") || !strings.Contains(f.out.String(), "-keep-current -force") {
		t.Fatal("missing manual exit")
	}
	if err := f.e.restore(keep); err != nil {
		t.Fatal(err)
	}
	if err := c.Stage(func() error { return nil }); err == nil {
		t.Fatal("old service unblocked")
	}
	c = restart()
	if reverted, err := c.RecoverPending(u); err != nil || reverted {
		t.Fatal("replayed failed change")
	}
	if _, err := c.ApplyNow(func() error { return nil }, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	rec.Token = "next"
	if err := j.Save(rec); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(f.e.restore(keep), ErrChangePending) {
		t.Fatal("stale failure marker")
	}
}

func TestKeepDamagedSnapshotSupersedesWatchdog(t *testing.T) {
	f := newEmergencyFixture(t, map[string]string{"wireless": "original"})
	c := core.NewApplyCoordinator(f.e.applier).WithJournal(f.e.journal)
	if _, err := c.Apply(time.Hour); err != nil {
		t.Fatal(err)
	}
	rec, _, _ := f.e.journal.Load()
	put(t, f.root, "config/wireless", "current")
	put(t, f.e.snapshotDir, rec.SnapshotID+".tar.gz", "broken")
	if err := f.e.restore(keep); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Revert(); err == nil || f.ran("tar xzf") || f.file(t, "wireless") != "current" {
		t.Fatal("stale watchdog")
	}
}

func TestKeepCannotReadEvidence(t *testing.T) {
	f := newEmergencyFixture(t, map[string]string{"network": "current"})
	if err := os.Mkdir(f.e.journal.path, 0700); err != nil {
		t.Fatal(err)
	}
	for _, opts := range []RestoreOptions{keep, {Force: true}, {Force: true, Point: oldID}} {
		if f.e.restore(opts) == nil || len(f.runs) != 0 {
			t.Fatal("lost inaccessible journal")
		}
	}
}

func TestKeepStorageAndRetry(t *testing.T) {
	for _, target := range []string{"archive", "snapshot", "completion"} {
		for _, step := range []string{"create", "write", "short", "sync", "close", "rename", "dir"} {
			t.Run(target+"/"+step, func(t *testing.T) {
				f := newEmergencyFixture(t, map[string]string{"network": "same"})
				j, u := f.e.journal, f.e.applier
				for n := range 5 {
					f.point(t, fmt.Sprintf("uci-20260926T16300%dZ", n), map[string]string{"network": "before"})
				}
				put(t, f.root, filepath.Base(j.path), "broken")
				put(t, f.root, filepath.Base(j.path)+".archive", "previous")
				disk := failingDisk(step)
				if target == "snapshot" {
					u.storage = disk
				} else {
					count := 0
					j.storage.create = func(dir, pattern string) (durableFile, error) {
						count++
						if (count == 1) == (target == "completion") {
							return disk.create(dir, pattern)
						}
						return os.CreateTemp(dir, pattern)
					}
					j.storage.rename = func(a, b string) error {
						if (b == j.path) == (target == "completion") {
							return disk.rename(a, b)
						}
						return os.Rename(a, b)
					}
					syncs := 0
					j.storage.syncDir = func(dir string) error {
						syncs++
						if (syncs == 2) == (target == "completion") {
							return disk.syncDir(dir)
						}
						return syncPath(dir)
					}
				}
				err := f.e.restore(keep)
				if err == nil || strings.Contains(f.out.String(), "Saved current") {
					t.Fatal("false success")
				}
				if (step == "create" || step == "write" || step == "rename") && !strings.Contains(err.Error(), "Free space") {
					t.Fatal("missing full disk advice")
				}
				if target != "completion" || step != "dir" {
					if b, _ := os.ReadFile(j.path); string(b) != "broken" {
						t.Fatal("lost active record")
					}
				}
				if step == "create" || step == "write" || step == "short" || step == "sync" || step == "close" {
					if b, _ := os.ReadFile(j.path + ".archive"); string(b) != "previous" {
						t.Fatal("lost previous archive")
					}
					if _, err := os.Stat(filepath.Join(u.snapshotDir, oldID+".tar.gz")); err != nil {
						t.Fatal("pruned before staging")
					}
				}
				u.storage, j.storage = storage{}, storage{}
				for range 2 {
					if err := f.e.restore(keep); err != nil {
						t.Fatal(err)
					}
				}
				if data, _ := os.ReadFile(j.path + ".archive"); string(data) != "broken" {
					t.Fatal("wrong archive")
				}
				pts, err := f.e.points()
				if err != nil || len(pts) != 5 || len(pts[1].differs) == 0 {
					t.Fatal("rotated more than once")
				}
			})
		}
	}
}

// Exit without running defers at each publication. The next process must
// either finish the same rescue or find a completed record with both files.
func TestKeepInterrupted(t *testing.T) {
	if cut := os.Getenv("VB_KEEP_CUT"); cut != "" {
		root, err := os.Getwd()
		if err != nil || !strings.HasPrefix(filepath.Base(filepath.Dir(root)), "TestKeepInterrupted") {
			t.Fatal("not a private fixture")
		}
		j := newApplyJournal(filepath.Join(root, "pending-apply.json"))
		u := &uciApplier{journal: j, snapshotDir: filepath.Join(root, "snapshots"), keepSnapshots: 5, now: time.Now}
		u.run = func(_ context.Context, name string, args ...string) ([]byte, error) {
			if name == "tar" {
				return snapshotArchive(t, map[string]string{"network": "same"}), nil
			}
			return nil, nil
		}
		s := storage{rename: func(a, b string) error {
			if err := os.Rename(a, b); err != nil {
				return err
			}
			if strings.HasSuffix(b, cut) {
				os.Exit(72)
			}
			return nil
		}}
		j.storage, u.storage = s, s
		e := emergency{journal: j, applier: u, out: io.Discard}
		_ = e.restore(keep)
		t.Fatal("cut missed")
	}
	for _, cut := range []string{".tar.gz", ".archive", "pending-apply.json"} {
		t.Run(cut, func(t *testing.T) {
			f := newEmergencyFixture(t, map[string]string{"network": "same"})
			put(t, f.root, "pending-apply.json", "malformed")
			cmd := exec.Command(os.Args[0], "-test.run=^TestKeepInterrupted$")
			cmd.Dir = f.root
			cmd.Env = append(os.Environ(), "VB_KEEP_CUT="+cut)
			var exit *exec.ExitError
			if !errors.As(cmd.Run(), &exit) || exit.ExitCode() != 72 {
				t.Fatal("child did not reach cut")
			}
			if cut != "pending-apply.json" {
				if _, _, err := f.e.journal.Load(); !errors.Is(err, badJournal) {
					t.Fatal("premature completion")
				}
			}
			if err := f.e.restore(keep); err != nil {
				t.Fatal(err)
			}
			pts, err := f.e.points()
			if err != nil || len(pts) != 1 {
				t.Fatal("duplicate snapshot")
			}
			data, err := os.ReadFile(f.e.journal.path + ".archive")
			if err != nil || string(data) != "malformed" {
				t.Fatal("no evidence")
			}
		})
	}
}

func TestKeepWarningRequired(t *testing.T) {
	f := newEmergencyFixture(t, map[string]string{"network": "same"})
	put(t, f.root, "pending-apply.json", "malformed")
	f.e.out = brokenOutput{}
	if f.e.restore(keep) == nil {
		t.Fatal("completed silently")
	}
	if _, _, err := f.e.journal.Load(); !errors.Is(err, badJournal) {
		t.Fatal("lost journal")
	}
}

type brokenOutput struct{}

func (brokenOutput) Write([]byte) (int, error) { return 0, syscall.EIO }
