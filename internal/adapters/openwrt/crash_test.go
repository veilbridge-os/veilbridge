package openwrt

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/core"
)

// Each cut exits without unwinding the stack. Only files survive. The runner models two
// independent writes and a reload. External commands use private fixtures.
func TestApplyProcess(t *testing.T) {
	if root := os.Getenv("VB_CRASH_ROOT"); root != "" {
		if cwd, err := os.Getwd(); err != nil || cwd != root || !strings.HasPrefix(filepath.Base(filepath.Dir(root)), "TestApplyProcess") {
			t.Fatal("not a private fixture")
		}
		crashChild(t, root, os.Getenv("VB_CRASH_ACTION"), os.Getenv("VB_CRASH_CUT"))
		return
	}
	run := func(t *testing.T, root, action, cut string) {
		t.Helper()
		cmd := exec.Command(os.Args[0], "-test.run=^TestApplyProcess$")
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "VB_CRASH_ROOT="+root, "VB_CRASH_ACTION="+action, "VB_CRASH_CUT="+cut)
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if cut != "" && errors.As(err, &exit) && exit.ExitCode() == 72 {
			return
		}
		if err != nil || cut != "" {
			t.Fatalf("unexpected exit at %s/%s: %v %s", action, cut, err, out)
		}
	}
	setup := func(t *testing.T, action string) string {
		root := t.TempDir()
		if err := os.Mkdir(filepath.Join(root, "config"), 0700); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"config/network", "config/wireless", "live"} {
			put(t, root, name, "before")
		}
		draft := "draft"
		if action == "now" {
			draft = ""
		}
		put(t, root, "draft", draft)
		return root
	}
	boundaries := func(phase string) []string {
		var cuts []string
		for _, suffix := range []string{"write", "written", "synced", "closed", "published", "durable"} {
			cuts = append(cuts, phase+"-"+suffix)
		}
		return cuts
	}
	restore := []string{"drop", "dropped", "restore", "half-restore", "restored", "reload-old", "reloaded-old"}
	restore = append(restore, boundaries("undo")...)
	for _, action := range []string{"confirm", "now", "manual", "timeout"} {
		cuts := restore
		if action == "confirm" || action == "now" {
			cuts = append(boundaries("snapshot"), boundaries("intent")...)
			if action == "now" {
				cuts = append(cuts, "stage", "half-stage", "staged")
			}
			cuts = append(cuts, "external-writer", "commit", "half-commit", "committed", "reload", "reloaded")
			if action == "confirm" {
				cuts = append(cuts, boundaries("waiting")...)
			}
			cuts = append(cuts, boundaries("done")...)
		}
		for _, cut := range cuts {
			t.Run(action+"/"+cut, func(t *testing.T) {
				root := setup(t, action)
				run(t, root, action, cut)
				if cut == "external-writer" {
					// The daemon is dead, but its command still holds the directory lock.
					dir, err := os.Open(root)
					if err != nil {
						t.Fatal(err)
					}
					err = syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
					dir.Close()
					put(t, root, "release", "ok")
					if !errors.Is(err, syscall.EWOULDBLOCK) {
						t.Fatal("writer lost its lock")
					}
				}
				want := "restart"
				switch {
				case strings.HasPrefix(cut, "snapshot-") || strings.HasPrefix(cut, "intent-") && cut != "intent-published" && cut != "intent-durable":
					want = "clean"
					if action != "now" {
						want = "draft"
					}
				case cut == "done-published" || cut == "done-durable" || cut == "undo-published" || cut == "undo-durable":
					want = action
				}
				run(t, root, "verify-"+want, "")
				run(t, root, "verify-"+want, "")
				if cut == "external-writer" {
					if _, err := os.Stat(filepath.Join(root, "finished")); err != nil {
						t.Fatal("writer did not finish")
					}
				}
			})
		}
		if action == "confirm" || action == "now" {
			for _, cut := range restore {
				t.Run(action+"/repeat/"+cut, func(t *testing.T) {
					root := setup(t, action)
					run(t, root, action, "half-commit")
					run(t, root, "recover", cut)
					run(t, root, "verify-restart", "")
					run(t, root, "verify-restart", "")
				})
			}
		}
	}
}

func put(t *testing.T, root, name, value string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(value), 0600); err != nil {
		t.Fatal(err)
	}
}

type cutFile struct {
	*os.File
	hit func(string)
}

func (f cutFile) Write(b []byte) (int, error) {
	f.hit("write")
	n, err := f.File.Write(b)
	f.hit("written")
	return n, err
}
func (f cutFile) Sync() error  { err := f.File.Sync(); f.hit("synced"); return err }
func (f cutFile) Close() error { err := f.File.Close(); f.hit("closed"); return err }

func crashChild(t *testing.T, root, action, cut string) {
	hit := func(point string) {
		if point == cut {
			os.Exit(72)
		}
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	write := func(name, value string) { put(t, root, name, value) }
	j := newApplyJournal(filepath.Join(root, "journal"))
	u := &uciApplier{configRoot: root, configDir: "config", snapshotDir: filepath.Join(root, "snapshots"), journal: j, keepSnapshots: 3, now: time.Now}
	phase := "snapshot"
	steps := func(step string) { hit(phase + "-" + step) }
	disk := storage{
		create: func(dir, pattern string) (durableFile, error) {
			f, err := os.CreateTemp(dir, pattern)
			return cutFile{f, steps}, err
		},
		rename: func(a, b string) error { err := os.Rename(a, b); steps("published"); return err },
		syncDir: func(dir string) error {
			err := syncPath(dir)
			if dir != filepath.Join(root, "config") {
				steps("durable")
			}
			return err
		},
	}
	u.storage = disk
	j.storage = disk
	count := 0
	j.storage.create = func(dir, pattern string) (durableFile, error) {
		count++
		switch {
		case action == "recover" || strings.HasPrefix(action, "verify-"):
			phase = "undo"
		case count == 1:
			phase = "intent"
		case action != "now" && count == 2:
			phase = "waiting"
		case action == "manual" || action == "timeout":
			phase = "undo"
		default:
			phase = "done"
		}
		return disk.create(dir, pattern)
	}
	restoring := false
	u.run = func(_ context.Context, name string, args ...string) ([]byte, error) {
		switch name {
		case "tar":
			if args[0] == "czf" {
				return snapshotArchive(t, readConfigDir(t, filepath.Join(root, "config"))), nil
			}
			files, err := readSnapshotFiles(args[1])
			if err != nil {
				return nil, err
			}
			hit("restore")
			write("config/network", string(files["network"].data))
			hit("half-restore")
			// The emergency reader intentionally filters wireless. Read the actual
			// full archive with tar for this extraction into the private fixture.
			if err := exec.Command("tar", args...).Run(); err != nil {
				return nil, err
			}
			hit("restored")
		case "uci":
			switch args[0] {
			case "commit":
				if cut == "external-writer" {
					// Only our local executable is on PATH. It survives the abrupt exit
					// between the two writes and finishes before recovery takes the lock.
					const script = `#!/bin/sh
set -eu
printf after > config/network
printf ready > started
n=0
while [ ! -f release ]; do
  n=$((n+1))
  [ "$n" -lt 500 ] || exit 1
  /bin/sleep 0.01
done
printf after > config/wireless
printf finished > finished
`
					if err := os.WriteFile(filepath.Join(root, "uci"), []byte(script), 0700); err != nil {
						t.Fatal(err)
					}
					t.Setenv("PATH", root)
					go func() {
						for i := 0; i < 500; i++ {
							if _, err := os.Stat(filepath.Join(root, "started")); err == nil {
								os.Exit(72)
							}
							time.Sleep(time.Millisecond * 10)
						}
					}()
					return j.run(context.Background(), "uci", "commit")
				}
				hit("commit")
				write("config/network", "after")
				hit("half-commit")
				write("config/wireless", "after")
				write("draft", "")
				hit("committed")
			case "changes":
				// The interactive commit also inspects the draft before writing it.
				if phase == "intent" && action != "now" {
					return []byte("wireless.edit=1"), nil
				}
				if phase == "snapshot" && action == "now" {
					return nil, nil
				}
				restoring = true
				hit("drop")
				if read("draft") != "" {
					return []byte("wireless.edit=1"), nil
				}
				hit("dropped")
			case "revert":
				write("draft", "")
				hit("dropped")
			}
		case "/sbin/reload_config":
			suffix := ""
			if restoring {
				suffix = "-old"
			}
			hit("reload" + suffix)
			write("live", read("config/network"))
			hit("reloaded" + suffix)
		default:
			t.Fatal("unexpected command")
		}
		return nil, nil
	}
	c := core.NewApplyCoordinator(u).WithJournal(j)
	if action == "recover" || strings.HasPrefix(action, "verify-") {
		if _, err := c.RecoverPending(u); err != nil {
			t.Fatal(err)
		}
		want := strings.TrimPrefix(action, "verify-")
		value, draft, reason, expected := "before", "", "", core.PhaseIdle
		switch want {
		case "draft":
			draft = "draft"
		case "restart", "manual", "timeout":
			reason, expected = want, core.PhaseReverted
		case "confirm":
			value, expected = "after", core.PhaseConfirmed
		case "now":
			value = "after"
		}
		st := c.State()
		rec, pending, err := j.Load()
		if err != nil || pending || st.Phase != expected || st.Reason != reason || rec.Reason != reason || read("config/network") != value || read("config/wireless") != value || read("live") != value || read("draft") != draft {
			t.Fatalf("wrong state for %s: phase=%s reason=%s pending=%t", want, st.Phase, st.Reason, pending)
		}
		if err := c.Stage(func() error { return nil }); err != nil {
			t.Fatal(err)
		}
		return
	}
	if action == "now" {
		writes := 0
		err := plannedAccess(c, func() error {
			writes++
			if writes == 1 {
				hit("stage")
				write("draft", "partial")
				hit("half-stage")
				return nil
			}
			write("draft", "draft")
			hit("staged")
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	d := time.Minute
	if action == "timeout" {
		d = time.Millisecond
	}
	st, err := c.Apply(d)
	if err != nil {
		t.Fatal(err)
	}
	switch action {
	case "manual":
		_, err = c.Revert()
	case "timeout":
		time.Sleep(time.Second)
	case "confirm":
		_, err = c.Confirm(st.Token)
	}
	if err != nil {
		t.Fatal(err)
	}
}
