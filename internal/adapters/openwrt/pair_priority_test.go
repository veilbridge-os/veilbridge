package openwrt

import (
	"context"
	"slices"
	"testing"

	"github.com/veilbridge-os/veilbridge/internal/core"
)

func TestManualPairPriority(t *testing.T) {
	for _, side := range []int{0, 1} {
		m, _ := newTestVPN(t, nil)
		m.pair = &pairPolicy{}
		s := []*vpnManager{m, m.other()}[side]
		s.retryID = "retry"
		s.other().up = "healthy"
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		p := &attempt{id: s.retryID, done: make(chan struct{}), cancel: cancel}
		s.pending = p
		m.mu.Lock()
		if m.yieldRetry() || ctx.Err() != nil {
			t.Fatal("interrupted explicit request")
		}
		p.restore = true
		go func() {
			<-ctx.Done()
			m.mu.Lock()
			defer m.mu.Unlock()
			if s.manualWaiters == 0 {
				t.Error("background retry could win")
			}
			s.pending = nil
			close(p.done)
		}()
		if !m.yieldRetry() || s.manualWaiters != 0 || s.retryID != "retry" || s.other().up != "healthy" {
			t.Fatal("did not preserve recovery and healthy side")
		}
		m.mu.Unlock()
	}
}
func TestYieldVersion(t *testing.T) {
	v := core.Pair{Action: "connecting", ActiveNodeID: "a", SecondNodeID: "b", Draft: []core.RouteRule{{ID: "r"}}, Live: []string{"a", ""}}
	v.Version = pairVersion(v)
	after := v
	after.Action = ""
	if pairVersion(after) == v.Version {
		t.Fatal("connecting should change the version")
	}
	v.Action = ""
	if pairVersion(after) != pairVersion(v) {
		t.Fatal("own cancellation")
	}
	for _, change := range []func(*core.Pair){
		func(p *core.Pair) { p.Live = []string{"", ""} },
		func(p *core.Pair) { p.Draft = slices.Clone(p.Draft); p.Draft[0].Note = "changed" },
		func(p *core.Pair) { p.Rules = p.Draft },
		func(p *core.Pair) { p.Action = "trial" },
		func(p *core.Pair) { p.SecondNodeID = "other" },
		func(p *core.Pair) { p.Fault = "routing fault" },
	} {
		other := after
		change(&other)
		if pairVersion(other) == pairVersion(v) {
			t.Fatal("lost external change")
		}
	}
}
