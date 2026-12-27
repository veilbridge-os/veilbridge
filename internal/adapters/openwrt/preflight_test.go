package openwrt

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/veilbridge-os/veilbridge/internal/core"
)

func TestAccessPreflight(t *testing.T) {
	for _, mode := range []string{"invalid", "same", "missing", "read", "foreign"} {
		t.Run(mode, func(t *testing.T) {
			e := newEmergencyFixture(t, map[string]string{"network": "current"})
			for i := range 5 {
				e.point(t, fmt.Sprintf("uci-20260926T1%d0000Z", i), map[string]string{"network": fmt.Sprint(i)})
			}
			a := e.e.applier
			j := a.journal
			c := core.NewApplyCoordinator(a).WithJournal(j)
			w := newWiFiFixture(t)
			cfg := core.AccessConfig{SSID: "example-net"}
			id := "default_radio0"
			switch mode {
			case "invalid":
				cfg.Password = "x"
			case "missing":
				id = "missing"
			case "read":
				w.r.fail["uci -q show wireless"] = errors.New("read failed")
			case "foreign":
				cfg.SSID = "new"
				a.run = foreignDraftRunner(a.run)
			}
			// Exercise preservation of an existing outcome, including its identity.
			if err := j.Save(core.ApplyRecord{SnapshotID: "uci-20260926T140000Z", Outcome: core.PhaseConfirmed}); err != nil {
				t.Fatal(err)
			}
			if recovered, err := c.RecoverPending(a); recovered || err != nil {
				t.Fatal("could not load previous outcome")
			}
			old, err := os.ReadFile(j.path)
			if err != nil {
				t.Fatal(err)
			}
			before := readConfigDir(t, a.snapshotDir)
			state := c.State()
			for range 6 {
				var plan *core.AccessPlan
				_, err := c.ApplyNow(func() error {
					var err error
					plan, err = w.m.PrepareAccess(id, cfg)
					if err != nil {
						return err
					}
					if plan == nil {
						return core.ErrNoEdit
					}
					return nil
				}, func() error { return plan.Stage() })
				if mode == "same" && !errors.Is(err, core.ErrNoEdit) || mode != "same" && err == nil || mode == "foreign" && !errors.Is(err, core.ErrDraftNotEmpty) {
					t.Fatal("unexpected response")
				}
			}
			points, err := e.e.points()
			if err != nil || len(points) != 5 {
				t.Fatal("restore points unavailable")
			}
			kept := 0
			for _, p := range points {
				if _, ok := before[p.id+".tar.gz"]; ok && len(p.differs) > 0 {
					kept++
				}
			}
			current, err := os.ReadFile(j.path)
			if err != nil || !bytes.Equal(old, current) || state != c.State() {
				t.Fatal("previous outcome changed")
			}
			if err := e.e.restore(RestoreOptions{List: true}); err != nil {
				t.Fatal(err)
			}
			for name := range before {
				if !strings.Contains(e.out.String(), strings.TrimSuffix(name, ".tar.gz")) {
					t.Error("original point absent from rescue list")
					break
				}
			}
			if kept != 5 || !reflect.DeepEqual(before, readConfigDir(t, a.snapshotDir)) {
				t.Fatal("restore history changed")
			}
			if e.ran("tar") || e.ran("/sbin/reload_config") || len(w.sets()) != 0 || e.ran("uci commit") || e.ran("uci revert") {
				t.Fatal("preflight modified the device")
			}
		})
	}
}

func foreignDraftRunner(run commandRunner) commandRunner {
	return func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name == "uci" && args[0] == "changes" {
			return []byte("other.edit=1"), nil
		}
		return run(ctx, name, args...)
	}
}

// Two radios in one group. Only the write callback may touch the draft.
func plannedAccess(c *core.ApplyCoordinator, set func() error) error {
	m := &wifiManager{net: networkManager{run: func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name == "uci" && args[0] == "set" {
			return nil, set()
		}
		if name == "uci" && args[0] == "-q" {
			return []byte("wireless.radio0=wifi-device\nwireless.radio1=wifi-device\nwireless.a=wifi-iface\nwireless.a.mode='ap'\nwireless.a.ssid='before'\nwireless.b=wifi-iface\nwireless.b.mode='ap'\nwireless.b.ssid='before'\n"), nil
		}
		return nil, errors.New("unexpected command")
	}}}
	var plan *core.AccessPlan
	_, err := c.ApplyNow(func() error {
		var err error
		plan, err = m.PrepareAccess("a", core.AccessConfig{SSID: "after"})
		if err == nil && plan == nil {
			return core.ErrNoEdit
		}
		return err
	}, func() error { return plan.Stage() })
	return err
}

func TestPlannedAccessWrites(t *testing.T) {
	for _, fail := range []int{-1, 0, 1, 2} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			u, f, c := journalFixture(t)
			if fail < 0 {
				u.journal.storage = failingDisk("write")
			}
			writes := 0
			err := plannedAccess(c, func() error {
				writes++
				rec, pending, err := u.journal.Load()
				if err != nil || !pending {
					t.Fatal("write before journal")
				}
				if _, err := u.LoadSnapshot(rec.SnapshotID); err != nil {
					t.Fatal("write before snapshot")
				}
				if writes == fail {
					return errors.New("write failed")
				}
				return nil
			})
			if (err == nil) != (fail == 0) || f.sawPrefix("uci commit") != (fail == 0) || f.sawPrefix("tar xzf") != (fail > 0) || f.sawPrefix("/sbin/reload_config") != (fail >= 0) {
				t.Fatal("incorrect outcome")
			}
			if fail < 0 && writes != 0 || fail > 0 && writes != fail || fail == 0 && writes != 2 {
				t.Fatal("unexpected write count")
			}
		})
	}
}
