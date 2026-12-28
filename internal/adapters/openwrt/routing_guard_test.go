package openwrt

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"

	"github.com/veilbridge-os/veilbridge/internal/core"
	"github.com/veilbridge-os/veilbridge/internal/routing"
)

func subnet(v string, d bool) core.RouteRule {
	r := core.RouteRule{Kind: core.RuleSubnet, Value: v, Target: core.TargetTunnel}
	if d {
		r.Target = core.TargetDirect
	}
	return r
}

func policyFixture(t *testing.T) *routingManager {
	r := newStatusRouting(t, []core.RouteRule{subnet("0.0.0.0/0", false)})
	r.statePath = t.TempDir() + "/old"
	r.load = func(context.Context, routing.Generator, []core.RouteRule) error { return nil }
	if e := r.Apply(); e != nil {
		t.Fatal(e)
	}
	return r
}

func TestGuardRebindDuringRecovery(t *testing.T) {
	r := policyFixture(t)
	if e := os.WriteFile(r.path(), []byte("bad"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := r.rebind(); e != nil {
		t.Fatalf("successful emergency installation blocked unrelated operation: %v", e)
	}
	if s, e := r.Status(); e != nil || !s.Protection {
		t.Fatal("missing emergency notice")
	}
}

func TestGuardExternalRelease(t *testing.T) {
	r := policyFixture(t)
	other := newRoutingManager(r.store)
	other.statePath = r.statePath
	other.load = r.load
	if e := other.publish(appliedState{Rules: []core.RouteRule{}, Ingress: []string{"lo"}}); e != nil {
		t.Fatal(e)
	}
	if rr, _, _ := r.markedBy(); len(rr) > 0 {
		t.Error("probe kept old set")
	}
	s, e := r.Status()
	if e != nil || !s.Unapplied {
		t.Error("stale applied status")
	}
	r.offload = func() (bool, error) { return true, nil }
	if r.Apply() != core.ErrFlowOffloading {
		t.Error("released rule accepted as old")
	}
}

func TestGuardExceptionRemoval(t *testing.T) {
	a := subnet("::/0", false)
	b := subnet("2001:db8::/32", true)
	if !addsTunnel([]core.RouteRule{a, b}, []core.RouteRule{a}) {
		t.Error("removing direct exception expands protection")
	}
}

func TestGuardCoverage(t *testing.T) {
	for _, family := range [][]string{
		{"0.0.0.0/0", "0.0.0.0/1", "128.0.0.0/1", "0.0.0.0/2", "64.0.0.0/2", "255.255.255.255/32"},
		{"::/0", "::/1", "8000::/1", "::/2", "4000::/2", "ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff/128"},
	} {
		tun := func(i int) core.RouteRule { return subnet(family[i], false) }
		dir := func(i int) core.RouteRule { return subnet(family[i], true) }
		set := func(rs ...core.RouteRule) []core.RouteRule { return rs }
		for _, tc := range []struct {
			name      string
			old, next []core.RouteRule
			want      bool
		}{
			{"remove", set(tun(0), dir(1)), set(tun(0)), true},
			{"narrow", set(tun(0), dir(1)), set(tun(0), dir(3)), true},
			{"widen", set(tun(0), dir(3)), set(tun(0), dir(1)), false},
			{"move", set(tun(0), dir(3)), set(tun(0), dir(4)), true},
			{"outside", set(tun(1), dir(2)), set(tun(1)), false},
			{"split", set(tun(0)), set(tun(1), tun(2)), false},
			{"combine", set(tun(1), tun(2)), set(tun(0)), false},
			{"nested", set(tun(0), tun(3), dir(1), dir(3)), set(tun(2)), false},
			{"adjacent", set(tun(2)), set(tun(0), dir(3), dir(4)), false},
			{"last", set(tun(0), dir(5)), set(tun(0)), true},
			{"none", set(tun(0)), nil, false},
		} {
			if addsTunnel(tc.old, tc.next) != tc.want {
				t.Error(family[0], tc.name)
			}
		}
	}
}

func TestGuardApplyNow(t *testing.T) {
	r := policyFixture(t)
	if err := os.WriteFile(r.path(), []byte("damaged"), 0600); err != nil {
		t.Fatal(err)
	}
	f := newFakeRunner()
	f.out["tar czf -"] = snapshotArchive(t, map[string]string{"network": "original"})
	u := newTestApplier(t, f)
	u.rebind = r.rebind
	coordinator := core.NewApplyCoordinator(u)
	if _, err := coordinator.ApplyNow(nil, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	failed := errors.New("could not load emergency rules")
	r.load = func(context.Context, routing.Generator, []core.RouteRule) error { return failed }
	if err := r.rebind(); !errors.Is(err, failed) {
		t.Fatal("lost installation failure")
	}
	if err := os.Remove(r.path() + ".clients"); err != nil {
		t.Fatal(err)
	}
	if err := r.rebind(); err != nil {
		t.Fatal(err)
	}
}

func TestGuardUnverifiedGeneration(t *testing.T) {
	r := policyFixture(t)
	r.marking = func(st appliedState, emergency bool) error {
		return (routing.Generator{Ingress: st.Ingress, Emergency: emergency}).Verify(st.Rules, []byte("hook prerouting hook forward drop vb-stale"))
	}
	status, e := r.Status()
	if e != nil || status.Error == "" || !status.Unapplied || status.Protection {
		t.Error("accepted a different generation")
	}
	if rr, _, e := r.markedBy(); e == nil || len(rr) > 0 {
		t.Error("probe used unverified marks")
	}
}

func TestGuardExceptionRejectedBeforePublication(t *testing.T) {
	for _, key := range []string{"flow_offloading", "flow_offloading_hw"} {
		r := policyFixture(t)
		initial := []core.RouteRule{subnet("0.0.0.0/0", false), subnet("::/0", false), subnet("192.0.2.0/24", true), subnet("2001:db8::/32", true)}
		if e := r.SetRules(initial); e != nil {
			t.Fatal(e)
		}
		if e := r.Apply(); e != nil {
			t.Fatal(e)
		}
		before, e := os.ReadFile(r.path())
		if e != nil {
			t.Fatal(e)
		}
		r.offload = func() (bool, error) {
			return offloadEnabled("fw.@defaults[0]=defaults\nfw.@defaults[0]." + key + "='1'\n"), nil
		}
		r.ensure = func() error { t.Fatal("changed routing before refusal"); return nil }
		if e := r.SetRules(initial[:2]); e != nil {
			t.Fatal(e)
		}
		if !errors.Is(r.Apply(), core.ErrFlowOffloading) {
			t.Fatal(key)
		}
		after, e := os.ReadFile(r.path())
		if e != nil || !bytes.Equal(before, after) {
			t.Fatal("snapshot changed")
		}
	}
}
