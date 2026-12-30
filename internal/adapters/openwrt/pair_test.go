package openwrt

import (
	"context"
	"testing"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/config"
	"github.com/veilbridge-os/veilbridge/internal/vpn"
)

func TestPairModuleFailure(t *testing.T) {
	m, _ := newTestVPN(t, nil)
	m.auto = true
	m.pair = &pairPolicy{}
	m.pending = &attempt{id: "a"}
	peer := m.other()
	plan, err := peer.planEngine(true)
	if err != nil || !plan.moduleOnly || plan.name != "vbawg1" {
		t.Fatal("unsafe plan")
	}
	for _, reason := range []string{"module", "configuration", "setup", "interface", "utility", "profile"} {
		attempted := false
		module := func(ctx context.Context, c vpn.NodeConfig, name string) (vpn.Engine, string, error) {
			attempted = true
			return nil, reason, nil
		}
		engine, why, err := startResolved(context.Background(), vpn.NodeConfig{}, plan, module)
		if !attempted || engine != nil || why != "" || err == nil || err.Error() != "two tunnels require the module" {
			t.Fatal("fallback after", reason)
		}
	}
	m.pending = nil
	m.setUp("a")
	m.fallback = "module"
	if _, err := peer.planEngine(true); err == nil {
		t.Fatal("paired with Go")
	}
}

func TestPairShutdownCancelsBoth(t *testing.T) {
	m, _ := newTestVPN(t, nil)
	m.pair = &pairPolicy{}
	done := make(chan struct{})
	cancelled := make(chan struct{}, 2)
	for _, slot := range []*vpnManager{m, m.other()} {
		ctx, cancel := context.WithCancel(context.Background())
		a := &attempt{cancel: cancel, done: make(chan struct{})}
		slot.pending = a
		go func() {
			<-ctx.Done()
			cancelled <- struct{}{}
			<-done
			slot.mu.Lock()
			slot.pending = nil
			close(a.done)
			slot.mu.Unlock()
		}()
		t.Cleanup(cancel)
	}
	finished := make(chan struct{})
	go func() { (&Adapter{vpn: m}).Shutdown(); close(finished) }()
	for range 2 {
		select {
		case <-cancelled:
		case <-time.After(5 * time.Second):
			close(done)
			t.Fatal("did not cancel both before waiting")
		}
	}
	close(done)
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("deadlock")
	}
	if m.pending != nil || m.other().pending != nil {
		t.Fatal("late attempt")
	}
}

func TestPairRecheckAndMissingPeer(t *testing.T) {
	m, s := newTestVPN(t, nil)
	a, b := activateSample(t, m), importOther(t, m)
	m.pair = &pairPolicy{}
	m.pair.exits[0].profile = a
	m.pair.exits[1].profile = b
	d, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	d.Settings.ActiveNodeID = a
	d.Settings.SecondNodeID = b
	sn := d.Nodes[findNode(d, a)]
	m.pairProfile = profileStamp(d, a)
	if s.Save(d) != nil || m.pairReady(sn) != nil {
		t.Fatal("distinct clients")
	}
	d.Settings.SecondNodeID = a
	if s.Save(d) != nil || m.pairReady(sn) == nil {
		t.Fatal("late duplicate")
	}
	d.Settings.SecondNodeID = b
	d.Nodes = []config.StoredNode{sn}
	if s.Save(d) != nil || m.pairReady(sn) != nil {
		t.Fatal("missing peer blocked primary")
	}
	m.other().schedulePair(d)
	if m.other().retryID != "" {
		t.Fatal("absent peer started")
	}
	old := make(chan struct{})
	m.retryID = a
	m.cancelRetry = make(chan struct{})
	if done, err := m.retryOnce(a, old); !done || err != nil {
		t.Fatal("old retry crossed generations")
	}
	if m.pausePair() != nil {
		t.Fatal("pause")
	}
}
