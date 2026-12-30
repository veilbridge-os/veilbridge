package openwrt

import (
	"errors"
	"strings"
	"testing"

	"github.com/veilbridge-os/veilbridge/internal/config"
	"github.com/veilbridge-os/veilbridge/internal/core"
)

func TestPairVersionAndLegacyGuard(t *testing.T) {
	m, sn := recoveryFixture(t)
	r := policyFixture(t)
	st := pairedState()
	st.ActiveNodeID = sn.ID
	st.SecondNodeID = m.pair.exits[1].profile
	if err := r.disk.replace(r.path(), encodeState(st), 0600); err != nil {
		t.Fatal(err)
	}
	a := &Adapter{vpn: m, routing: r}
	read := func() core.Pair {
		p, e := a.Pair(t.Context(), core.Pair{Action: "read"})
		if e != nil {
			t.Fatal(e)
		}
		return p
	}
	first := read()
	if first.Version == "" || first.Token != "" || first.Fault == "" {
		t.Fatal("unavailable exits reported live")
	}
	if err := m.store.Update(func(d *config.Document) error { d.Routes = st.Rules; return nil }); err != nil {
		t.Fatal(err)
	}
	if first.Version == read().Version {
		t.Fatal("draft not included")
	}
	first.Action = "apply"
	if _, e := a.Pair(t.Context(), first); !errors.Is(e, errPairConflict) {
		t.Fatal(e)
	}
	if !errors.Is(m.RemoveNode(sn.ID), core.ErrMultipleExits) {
		t.Fatal("legacy removal")
	}
	if !errors.Is(r.SetRules(nil), core.ErrMultipleExits) {
		t.Fatal("legacy overwrite")
	}
}
func TestPairKernelPath(t *testing.T) {
	m, sn := recoveryFixture(t)
	a := &Adapter{vpn: m, routing: &routingManager{probe: (&fakeKernel{lan: &lanSide{index: 4}}).prober()}}
	exit := &m.pair.exits[1]
	exit.index = 7
	exit.present = func() bool { return true }
	broad := subnet("0.0.0.0/0", false)
	narrow := subnet("192.0.2.0/24", false)
	narrow.ExitNodeID = exit.profile
	in := core.Pair{Rules: []core.RouteRule{broad, narrow}, Live: []string{sn.ID, exit.profile}}
	for _, idx := range []int{7, 8} {
		a.routing.probe.route = func(q routeQuery) (int, error) {
			if q.mark != 0x10000000 {
				t.Error("wrong route mark")
			}
			return idx, nil
		}
		out, err := a.pairPath(in, "192.0.2.1", []string{"lan"})
		if err != nil {
			t.Fatal(err)
		}
		if (out.Probe.Via == core.ProbeViaConnection) != (idx == 7) {
			t.Fatal("wrong interface accepted")
		}
	}
	exit.conflict = true
	out, err := a.pairPath(in, "192.0.2.1", []string{"lan"})
	if err != nil || out.Probe.Via != core.ProbeViaBlocked {
		t.Fatal("conflicting route not closed")
	}
}

func TestPairProfileReferences(t *testing.T) {
	m, first := recoveryFixture(t)
	second := m.pair.exits[1].profile
	st := appliedState{ActiveNodeID: first.ID, SecondNodeID: second}
	m.snapshot = func() (appliedState, error) { return st, nil }
	m.pair.applied = true
	raw := strings.Replace(sampleConf, ":51820", ":51822", 1)
	nodes, err := m.ImportConfig("", []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	free := nodes[0].ID
	if _, err = m.ImportConfig("", []byte(sampleConf)); err == nil {
		t.Fatal("overwritten")
	}
	for _, id := range []string{first.ID, second} {
		if !errors.Is(m.RemoveNode(id), core.ErrMultipleExits) {
			t.Fatal("selected profile removed")
		}
	}
	st.Rules = []core.RouteRule{{ID: "pin", ExitNodeID: free, Note: "keep"}}
	if !errors.Is(m.RemoveNode(free), core.ErrMultipleExits) {
		t.Fatal("applied pin ignored")
	}
	if err = m.store.Update(func(d *config.Document) error { d.Routes = st.Rules; return nil }); err != nil {
		t.Fatal(err)
	}
	st.Rules = nil
	if !errors.Is(m.RemoveNode(free), core.ErrMultipleExits) {
		t.Fatal("draft pin ignored")
	}
	if err = m.store.Update(func(d *config.Document) error { d.Routes = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	if err = m.RemoveNode(free); err != nil {
		t.Fatal(err)
	}
}

func TestTrialRejectsSharedKeyBeforeReservation(t *testing.T) {
	m, first := recoveryFixture(t)
	r := policyFixture(t)
	st := pairedState()
	st.ActiveNodeID = first.ID
	st.SecondNodeID = m.pair.exits[1].profile
	if err := r.disk.replace(r.path(), encodeState(st), 0600); err != nil {
		t.Fatal(err)
	}
	nodes, err := m.ImportConfig("", []byte(strings.NewReplacer(":51820", ":51822", "Jc = 4", "").Replace(sampleConf)))
	if err != nil {
		t.Fatal(err)
	}
	a := &Adapter{vpn: m, routing: r}
	v, err := a.Pair(t.Context(), core.Pair{Action: "read"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Pair(t.Context(), core.Pair{Action: "second", Target: nodes[0].ID, Version: v.Version})
	if !errors.Is(err, core.PairReason("same_client_key")) {
		t.Fatal(err)
	}
}
