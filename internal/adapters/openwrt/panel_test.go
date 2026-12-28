package openwrt

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/core"
	"github.com/veilbridge-os/veilbridge/internal/vpn"
)

type panelEngine struct {
	fakeKernelEngine
	reads            atomic.Int32
	fail, lost, data bool
	gate             chan struct{}
}

func (e *panelEngine) DataConfirmed() bool { return e.data }
func (e *panelEngine) Present() bool       { return !e.lost }
func (e *panelEngine) Stats() (vpn.Stats, error) {
	n := e.reads.Add(1)
	if e.gate != nil {
		<-e.gate
	}
	if e.fail {
		return vpn.Stats{}, errors.New("failed")
	}
	return vpn.Stats{RxBytes: int64(n), HandshakeAgeSec: 2}, nil
}

func TestPanelSharedStats(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := new(panelEngine)
		m, _ := newTestVPN(t, e)
		id := activateSample(t, m)
		m.setUp(id)
		var wg sync.WaitGroup
		for range 12 {
			wg.Go(func() { m.NodesWithStatus(); m.Status(id); m.rulesConnection() })
		}
		wg.Wait()
		time.Sleep(time.Second - time.Nanosecond)
		s, _ := m.Status(id)
		if s.RxBytes != 1 || e.reads.Load() != 1 {
			t.Fatal("reads", e.reads.Load())
		}
		time.Sleep(time.Nanosecond)
		e.fail = true
		s, _ = m.Status(id)
		if s.Active || s.LastError == "" || s.RxBytes != 0 || m.rulesConnection().State == core.ConnectionUp || e.reads.Load() != 2 {
			t.Fatal("failed read")
		}
		e.fail = false
		time.Sleep(time.Second)
		s, _ = m.Status(id)
		if !s.Active || s.RxBytes != 3 {
			t.Fatal("recovery")
		}
		e.lost = true
		s, _ = m.Status(id)
		if s.Active || s.RxBytes != 0 {
			t.Fatal("lost interface")
		}
	})
}

func TestPanelLateStats(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := &panelEngine{gate: make(chan struct{})}
		m, _ := newTestVPN(t, e)
		id := activateSample(t, m)
		m.setUp(id)
		done := make(chan core.NodeStatus, 1)
		go func() { s, _ := m.Status(id); done <- s }()
		synctest.Wait()
		if !m.mu.TryLock() {
			close(e.gate)
			t.Fatal("manager blocked")
		}
		m.setUp("")
		m.setUp(id)
		m.mu.Unlock()
		close(e.gate)
		if s := <-done; !s.Active || s.RxBytes != 2 {
			t.Fatal("stale generation")
		}
	})
}

func TestSetupRefusalLifetime(t *testing.T) {
	e := new(panelEngine)
	m, _ := newTestVPN(t, e)
	a, b := activateSample(t, m), importOther(t, m)
	m.setUp(a)
	m.failures[b] = setupRefusal
	if s, _ := m.Status(b); s.LastError != setupRefusal {
		t.Fatal("missing refusal")
	}
	e.lost = true
	if s, _ := m.Status(b); s.LastError != "" {
		t.Fatal("lost tunnel still advertised")
	}
	m.setUp("")
	e.lost = false
	m.setUp(a)
	if s, _ := m.Status(b); s.LastError != "" {
		t.Fatal("refusal survived reconnection")
	}
}

func TestPanelFreshReplyAndStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := new(panelEngine)
		m, _ := newTestVPN(t, e)
		id := activateSample(t, m)
		m.setUp(id)
		s, _ := m.Status(id)
		if s.DataConfirmed || s.RxBytes != 1 || s.HandshakeAgeSec < 0 {
			t.Fatal("handshake and counters alone confirmed data")
		}
		e.data = true
		s, _ = m.Status(id)
		if !s.DataConfirmed || e.reads.Load() != 1 {
			t.Fatal("reply delayed or duplicate statistics read")
		}
		time.Sleep(time.Second)
		e.gate = make(chan struct{})
		done := make(chan core.NodeStatus, 8)
		for range cap(done) {
			go func() { s, _ := m.Status(id); done <- s }()
		}
		synctest.Wait()
		if !m.mu.TryLock() {
			close(e.gate)
			t.Fatal("panel held manager lock")
		}
		m.setUp("")
		m.mu.Unlock()
		close(e.gate)
		for range cap(done) {
			if s := <-done; s.Active || s.DataConfirmed || s.RxBytes != 0 {
				t.Fatal("stale after stop")
			}
		}
		if e.reads.Load() != 2 {
			t.Fatal("concurrent panel requests did not share read")
		}
	})
}
