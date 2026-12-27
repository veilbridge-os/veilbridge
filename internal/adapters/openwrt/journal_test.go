package openwrt

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/core"
)

type faultFile struct {
	*os.File
	fault string
}

func (f faultFile) Write(b []byte) (int, error) {
	if f.fault == "write" {
		return 0, syscall.ENOSPC
	}
	if f.fault == "short" {
		return f.File.Write(b[:len(b)/2])
	}
	return f.File.Write(b)
}
func (f faultFile) Sync() error {
	if f.fault == "sync" {
		return syscall.EIO
	}
	return f.File.Sync()
}
func (f faultFile) Close() error {
	err := f.File.Close()
	if f.fault == "close" {
		return syscall.EIO
	}
	return err
}

func failingDisk(step string) storage {
	return storage{
		create: func(dir, pattern string) (durableFile, error) {
			if step == "create" {
				return nil, syscall.ENOSPC
			}
			f, err := os.CreateTemp(dir, pattern)
			return faultFile{f, step}, err
		},
		rename: func(a, b string) error {
			if step == "rename" {
				return syscall.ENOSPC
			}
			return os.Rename(a, b)
		},
		syncDir: func(path string) error {
			if step == "dir" {
				return syscall.EIO
			}
			return syncPath(path)
		},
	}
}

func journalFixture(t *testing.T) (*uciApplier, *fakeRunner, *core.ApplyCoordinator) {
	t.Helper()
	f := newFakeRunner()
	f.out["tar czf -"] = snapshotArchive(t, map[string]string{"network": "before"})
	u := newTestApplier(t, f)
	u.journal = newApplyJournal(filepath.Join(u.configRoot, "pending"))
	return u, f, core.NewApplyCoordinator(u).WithJournal(u.journal)
}

func TestStorageFailureBeforeMutation(t *testing.T) {
	for _, target := range []string{"snapshot", "journal"} {
		for _, step := range []string{"create", "write", "short", "sync", "close", "rename", "dir"} {
			for _, path := range []string{"apply", "now"} {
				t.Run(target+"/"+step+"/"+path, func(t *testing.T) {
					u, f, c := journalFixture(t)
					if target == "snapshot" {
						u.storage = failingDisk(step)
					} else {
						u.journal.storage = failingDisk(step)
					}
					var err error
					if path == "apply" {
						_, err = c.Apply(time.Minute)
					} else {
						_, err = c.ApplyNow(func() error { return nil }, func() error { t.Fatal("stage ran"); return nil })
					}
					wantFull := path == "now" && (step == "create" || step == "write" || step == "rename")
					if errors.Is(err, core.ErrNoSpaceBeforeEdit) != wantFull {
						t.Fatal("wrong storage classification")
					}
					if err == nil || f.sawPrefix("uci commit") || f.sawPrefix("/sbin/reload_config") {
						t.Fatal("modified without durable intent")
					}
					_, pending, loadErr := u.journal.Load()
					if loadErr != nil || pending != (target == "journal" && step == "dir") {
						t.Fatal("wrong surviving intent")
					}
				})
			}
		}
	}
}

func TestCompletionFailure(t *testing.T) {
	for _, step := range []string{"rename", "dir"} {
		for _, action := range []string{"confirm", "now", "revert"} {
			t.Run(action+"/"+step, func(t *testing.T) {
				u, f, c := journalFixture(t)
				fail := func() error { u.journal.storage = failingDisk(step); return nil }
				var err error
				if action == "now" {
					_, err = c.ApplyNow(func() error { return nil }, fail)
				} else {
					st, e := c.Apply(time.Minute)
					if e != nil {
						t.Fatal(e)
					}
					fail()
					if action == "confirm" {
						_, err = c.Confirm(st.Token)
					} else {
						_, err = c.Revert()
					}
				}
				if err == nil {
					t.Fatal("success reported despite failed completion")
				}
				if action == "confirm" && step == "rename" {
					if c.State().Phase != core.PhaseAwaitingConfirm {
						t.Fatal("watchdog cancelled early")
					}
				} else if c.State().Phase != core.PhaseRevertFailed {
					t.Fatal("writes should be blocked")
				}
				if err := c.Stage(func() error { return nil }); err == nil {
					t.Fatal("writes allowed")
				}
				u.journal.storage = storage{}
				f.calls = nil
				recovered, e := core.NewApplyCoordinator(u).WithJournal(u.journal).RecoverPending(u)
				if e != nil || recovered != (step == "rename") || f.sawPrefix("tar xzf") != recovered {
					t.Fatal("wrong resolution after restart")
				}
				if action == "confirm" && step == "rename" {
					_, _ = c.Revert()
				}
			})
		}
	}
}

func TestRecoveryFailuresProtectEvidence(t *testing.T) {
	for _, problem := range []string{"invalid", "unreadable", "missing", "mismatch", "reload"} {
		t.Run(problem, func(t *testing.T) {
			u, f, c := journalFixture(t)
			j := u.journal
			snap := storedFixture(t, u)
			switch problem {
			case "invalid":
				put(t, u.configRoot, "pending", "{sensitive")
			case "unreadable":
				if err := os.Mkdir(j.path, 0700); err != nil {
					t.Fatal(err)
				}
			default:
				rec := core.ApplyRecord{SnapshotID: snap.ID, Token: "old"}
				if problem == "missing" {
					rec.SnapshotID = "uci-20261212T000000Z"
				}
				if problem == "mismatch" {
					rec.Digest = "wrong"
				}
				if problem == "reload" {
					f.fail["/sbin/reload_config"] = errors.New("sensitive")
				}
				if err := j.Save(rec); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.Stat(j.path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.RecoverPending(u); err == nil || strings.Contains(err.Error(), "sensitive") || c.State().Phase != core.PhaseRevertFailed {
				t.Fatal("unsafe failure report")
			}
			if _, err := c.Apply(time.Minute); err == nil {
				t.Fatal("apply accepted")
			}
			if _, err := c.ApplyNow(func() error { return nil }, func() error { return nil }); err == nil {
				t.Fatal("immediate apply accepted")
			}
			if err := c.Stage(func() error { return nil }); err == nil {
				t.Fatal("draft accepted")
			}
			after, err := os.Stat(j.path)
			if err != nil || !os.SameFile(before, after) || f.sawPrefix("uci commit") {
				t.Fatal("lost evidence")
			}
			if problem == "reload" {
				delete(f.fail, "/sbin/reload_config")
				if done, err := c.RecoverPending(u); !done || err != nil {
					t.Fatal("cannot retry")
				}
				if _, err := c.ApplyNow(func() error { return nil }, func() error { return nil }); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestLegacyAndClockReversal(t *testing.T) {
	u, _, c := journalFixture(t)
	u.keepSnapshots = 2
	old := storedFixture(t, u)
	put(t, u.configRoot, "pending", `{"snapshot_id":"`+old.ID+`","token":"old","deadline":"2026-01-01T00:00:00Z"}`)
	last := old.ID
	for i := range 5 {
		if i == 2 {
			u.now = func() time.Time { return time.Unix(1, 0) }
		}
		snap, err := u.Snapshot()
		if err != nil || snap.ID <= last {
			t.Fatal("snapshot reused or out of order")
		}
		last = snap.ID
		for _, id := range []string{old.ID, last} {
			info, err := os.Stat(filepath.Join(u.snapshotDir, id+".tar.gz"))
			if err != nil || info.Mode().Perm() != 0600 {
				t.Fatal("protected snapshot lost")
			}
		}
	}
	if done, err := c.RecoverPending(u); !done || err != nil || c.State().Reason != "restart" {
		t.Fatal("legacy recovery failed")
	}
	info, err := os.Stat(u.journal.path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("journal permissions")
	}
}

func TestRawDraftBlocksImmediateEdit(t *testing.T) {
	for _, badRead := range []bool{false, true} {
		_, f, c := journalFixture(t)
		f.out["uci changes"] = []byte("unrecognised")
		want := core.ErrDraftNotEmpty
		if badRead {
			f.fail["uci changes"] = syscall.EIO
			want = core.ErrDraftUnreadable
		}
		_, err := c.ApplyNow(func() error { return nil }, func() error { t.Fatal("stage called"); return nil })
		if !errors.Is(err, want) || len(f.calls) != 1 {
			t.Fatal("draft not protected")
		}
	}
}

func TestForcedRescueSupersedesWatchdog(t *testing.T) {
	f := newEmergencyFixture(t, map[string]string{"network": "original"})
	c := core.NewApplyCoordinator(f.e.applier).WithJournal(f.e.journal)
	if _, err := c.Apply(time.Minute); err != nil {
		t.Fatal(err)
	}
	put(t, f.root, "config/network", "changed")
	if err := f.e.restore(RestoreOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	put(t, f.root, "config/network", "later")
	if _, err := c.Revert(); !errors.Is(err, core.ErrNoApplyInFlight) || f.file(t, "network") != "later" {
		t.Fatal("stale watchdog would undo emergency restore")
	}
}

func TestWiFiFullSnapshotPreservesHistory(t *testing.T) {
	e := newEmergencyFixture(t, map[string]string{"wireless": "original"})
	a := e.e.applier
	for range a.keepSnapshots {
		if _, err := a.Snapshot(); err != nil {
			t.Fatal(err)
		}
	}
	before := readConfigDir(t, a.snapshotDir)
	a.storage = failingDisk("write")
	c := core.NewApplyCoordinator(a).WithJournal(a.journal)
	_, err := c.ApplyNow(func() error { return nil }, func() error { t.Fatal("draft changed"); return nil })
	if !errors.Is(err, core.ErrNoSpaceBeforeEdit) || len(before) != a.keepSnapshots || !maps.Equal(before, readConfigDir(t, a.snapshotDir)) || readConfigDir(t, e.e.configDir)["wireless"] != "original" {
		t.Fatal("expected full storage and unchanged settings and history")
	}
}
