package openwrt

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/core"
	"github.com/veilbridge-os/veilbridge/internal/routing"
)

func TestBootLeavesDraftPending(t *testing.T) {
	dir := t.TempDir()
	prev := appliedStatePath
	appliedStatePath = dir + "/old"
	defer func() { appliedStatePath = prev }()
	loaded := 0
	makeAdapter := func() *Adapter {
		a := NewWithEngine(dir+"/config.json", &fakeEngine{}, "test")
		a.vpn.router = &fakeRouter{}
		a.routing.offload = nil
		a.routing.load = func(_ context.Context, _ routing.Generator, r []core.RouteRule) error { loaded = len(r); return nil }
		a.routing.lan = func() ([]string, error) { return []string{"br-lan"}, nil }
		return a
	}
	r := makeAdapter().routing
	if err := r.SetRules(probeRules[:1]); err != nil {
		t.Fatal(err)
	}
	if err := r.Apply(); err != nil {
		t.Fatal(err)
	}
	if err := r.SetRules(probeRules[:2]); err != nil {
		t.Fatal(err)
	}
	loaded = 0
	a := makeAdapter()
	if err := a.Restore(); err != nil {
		t.Fatal(err)
	}
	draft, err := a.routing.ListRules()
	if err != nil || len(draft) != 2 || loaded != 1 {
		t.Fatalf("saved=%d loaded=%d want 2 and 1", len(draft), loaded)
	}
}

func TestBootMigrationAndLoss(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		m := newStatusRouting(t, probeRules[:2])
		m.statePath = t.TempDir() + "/legacy"
		m.lan = func() ([]string, error) { return []string{"br-lan"}, nil }
		loaded := -1
		emergency := false
		m.load = func(_ context.Context, g routing.Generator, r []core.RouteRule) error {
			loaded = len(r)
			emergency = g.Emergency
			return nil
		}
		write := func(p string, b []byte) {
			t.Helper()
			if e := os.WriteFile(p, b, 0600); e != nil {
				t.Fatal(e)
			}
		}
		if legacy {
			write(m.statePath, []byte(`{"rules":[],"ingress":["br-lan"]}`))
		}
		if e := m.restore(); e != nil {
			t.Fatal(e)
		}
		if legacy && loaded != 0 || !legacy && loaded != 2 {
			t.Fatalf("legacy=%v loaded=%d", legacy, loaded)
		}
		write(m.statePath, []byte("damaged legacy file"))
		if e := m.restore(); e != nil {
			t.Fatal(e)
		}
		tunnel := []core.RouteRule{{ID: "test", Kind: core.RuleSubnet, Target: core.TargetTunnel, Value: "192.0.2.0/24"}}
		if e := m.SetRules(tunnel); e != nil {
			t.Fatal(e)
		}
		if e := m.Apply(); e != nil {
			t.Fatal(e)
		}
		if e := m.SetRules(nil); e != nil {
			t.Fatal(e)
		}
		write(m.path(), []byte("bad"))
		if e := m.restore(); e == nil || !emergency {
			t.Fatal("corrupt snapshot did not block")
		}
		if e := os.Remove(m.path()); e != nil {
			t.Fatal(e)
		}
		if e := m.restore(); e == nil || !emergency {
			t.Fatal("lost snapshot did not block")
		}
		if e := m.Apply(); e != nil || emergency || loaded != 0 {
			t.Fatal("could not explicitly clear protection")
		}
		if e := m.SetRules(tunnel); e != nil {
			t.Fatal(e)
		}
		if e := os.Remove(m.path()); e != nil {
			t.Fatal(e)
		}
		if e := m.restore(); e != nil || emergency || loaded != 0 {
			t.Fatal("migrated a second time")
		}
	}
}

func TestRoutingPublicationBoundaries(t *testing.T) {
	for _, fail := range []string{"marker", "snapshot", "live", "sync", "none"} {
		t.Run(fail, func(t *testing.T) {
			m := newStatusRouting(t, nil)
			m.statePath = t.TempDir() + "/legacy"
			old := appliedState{Rules: []core.RouteRule{{Kind: core.RuleSubnet, Target: core.TargetTunnel, Value: "192.0.2.0/24"}}, Ingress: []string{"lanA"}}
			next := appliedState{Rules: old.Rules, Ingress: []string{"lanB"}}
			m.load = func(context.Context, routing.Generator, []core.RouteRule) error { return nil }
			if e := m.publish(old); e != nil {
				t.Fatal(e)
			}
			stop := errors.New("stop")
			m.disk.rename = func(src, dst string) error {
				if fail == "marker" && dst == m.path()+".clients" || fail == "snapshot" && dst == m.path() {
					return stop
				}
				if dst == m.path() {
					names, e := m.marker()
					if e != nil || !slices.Contains(names, "lanA") || !slices.Contains(names, "lanB") {
						t.Fatal("handover did not cover both interfaces")
					}
				}
				return os.Rename(src, dst)
			}
			if fail == "live" {
				m.load = func(context.Context, routing.Generator, []core.RouteRule) error { return stop }
			}
			if fail == "sync" {
				m.disk.syncDir = func(string) error { return stop }
			}
			if e := m.publish(next); (e == nil) != (fail == "none") {
				t.Fatalf("publication: %v", e)
			}
			st, e := m.readSnapshot()
			if e != nil {
				t.Fatal(e)
			}
			want := "lanA"
			if fail == "none" {
				want = "lanB"
			}
			if st.Ingress[0] != want {
				t.Fatalf("snapshot: %v", st.Ingress)
			}
		})
	}
}

func TestOffloadProtectsExistingPolicy(t *testing.T) {
	for _, key := range []string{"flow_offloading", "flow_offloading_hw"} {
		if !offloadEnabled("fw.@defaults[0]=defaults\nfw.@defaults[0]." + key + "='1'\n") {
			t.Fatal(key)
		}
	}
	if offloadEnabled("fw.@defaults[0]=defaults\nfw.@defaults[0].flow_offloading='0'\n") {
		t.Fatal("disabled")
	}
	r := newStatusRouting(t, nil)
	r.statePath = t.TempDir() + "/legacy"
	accelerated := false
	r.offload = func() (bool, error) { return accelerated, nil }
	installed := 0
	r.load = func(_ context.Context, _ routing.Generator, _ []core.RouteRule) error { installed++; return nil }
	original := core.RouteRule{Kind: core.RuleSubnet, Value: "192.0.2.0/24", Target: core.TargetTunnel}
	all := core.RouteRule{Kind: core.RuleSubnet, Value: "0.0.0.0/0", Target: core.TargetTunnel}
	save := func(rules ...core.RouteRule) {
		t.Helper()
		if e := r.SetRules(rules); e != nil {
			t.Fatal(e)
		}
	}
	save(original)
	if e := r.Apply(); e != nil {
		t.Fatal(e)
	}
	accelerated = true
	save(original, all)
	if e := r.Apply(); !errors.Is(e, core.ErrFlowOffloading) || installed != 1 {
		t.Fatalf("new route: %v", e)
	}
	if e := r.restore(); e != nil || len(r.applied) != 1 {
		t.Fatalf("restart: %v", e)
	}
	if s, e := r.Status(); e != nil || !s.Unapplied || !s.Offloading {
		t.Fatal("missing warning or pending edit")
	}
	all.Target = core.TargetDirect
	save(original, all)
	if e := r.Apply(); e != nil {
		t.Fatal(e)
	}
	save()
	if e := r.Apply(); e != nil {
		t.Fatal(e)
	}
	accelerated = false
	if s, e := r.Status(); e != nil || s.Offloading {
		t.Fatal("stale warning")
	}
}

func TestRevertRebindsOnlyAppliedRoutes(t *testing.T) {
	m := newStatusRouting(t, []core.RouteRule{{Kind: core.RuleSubnet, Target: core.TargetTunnel, Value: "192.0.2.0/24"}})
	m.statePath = t.TempDir() + "/legacy"
	device := "lanA"
	m.lan = func() ([]string, error) { return []string{device}, nil }
	m.load = func(context.Context, routing.Generator, []core.RouteRule) error { return nil }
	if e := m.Apply(); e != nil {
		t.Fatal(e)
	}
	if e := m.SetRules(nil); e != nil {
		t.Fatal(e)
	}
	device = "lanB"
	if e := m.rebind(); e != nil {
		t.Fatal(e)
	}
	again := newRoutingManager(m.store)
	again.statePath = m.statePath
	again.lan = m.lan
	again.load = m.load
	device = "lanA"
	u := newTestApplier(t, newFakeRunner())
	u.rebind = again.rebind
	if e := u.Revert(storedFixture(t, u)); e != nil {
		t.Fatal(e)
	}
	st, e := again.readSnapshot()
	if e != nil || len(st.Rules) != 1 || !slices.Equal(st.Ingress, []string{device}) {
		t.Fatalf("restored policy: %v", e)
	}
}

func TestRepairAfterBrokenBoot(t *testing.T) {
	dir := t.TempDir()
	a := NewWithEngine(dir+"/config.json", &fakeEngine{}, "test")
	a.vpn.router = &fakeRouter{}
	r := a.routing
	r.statePath = dir + "/legacy"
	r.retry = 5 * time.Millisecond
	r.lan = func() ([]string, error) { return []string{"lan"}, nil }
	r.offload = nil
	done := make(chan int, 2)
	r.load = func(_ context.Context, g routing.Generator, rules []core.RouteRule) error {
		if !g.Emergency {
			done <- len(rules)
		}
		return nil
	}
	if err := r.SetRules(probeRules[:2]); err != nil {
		t.Fatal(err)
	}
	if err := r.putClients([]string{"lan"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.path(), []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.Restore(); err == nil {
		t.Fatal("missing error")
	}
	st := appliedState{Rules: probeRules[:1], Ingress: []string{"lan"}}
	if err := r.disk.replace(r.path(), encodeState(st), 0600); err != nil {
		t.Fatal(err)
	}
	select {
	case n := <-done:
		if n != 1 {
			t.Fatal("draft loaded")
		}
	case <-time.After(time.Second):
		t.Fatal("no retry after repair")
	}
	a.Shutdown()
}
