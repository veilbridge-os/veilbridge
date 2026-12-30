package openwrt

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/config"
	"github.com/veilbridge-os/veilbridge/internal/core"
)

func TestSlotReservations(t *testing.T) {
	e := &switchEngine{name: "awg0"}
	m, s := newTestVPN(t, e)
	a := activateSample(t, m)
	b := importOther(t, m)
	peer := m.other()
	d, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	sn := d.Nodes[findNode(d, a)]
	other := d.Nodes[findNode(d, b)]
	*m.selection(d) = a
	*peer.selection(d) = b
	if d.Settings.ActiveNodeID != a || d.Settings.SecondNodeID != b || peer.available(d, sn) == nil || m.available(d, other) == nil {
		t.Fatal("duplicate selection")
	}
	if m.available(d, sn) != nil || peer.available(d, other) != nil {
		t.Fatal("distinct clients")
	}
	sn.Secret.PrivateKey = other.Secret.PrivateKey
	if m.available(d, sn) == nil {
		t.Fatal("shared client")
	}
	*peer.selection(d) = ""
	peer.pending = &attempt{id: b}
	if m.available(d, other) == nil {
		t.Fatal("pending selection")
	}
	if _, err := m.planEngine(false); err == nil {
		t.Fatal("candidate in flight")
	}
	peer.pending = nil
	if err := peer.Activate(b); !errors.Is(err, core.ErrMultipleExits) {
		t.Fatal("second exchange enabled")
	}
	m.auto = true
	e.up = true
	m.setUp(a)
	for _, name := range []string{"awg0", "vbawg1"} {
		e.name = name
		for _, slot := range []*vpnManager{m, peer} {
			p, err := slot.planEngine(false)
			if err != nil || p.name == name || p.name != "awg0" && p.name != "vbawg1" || p.moduleOnly != (slot == peer) || p.replacing != (slot == m) {
				t.Fatal("incorrect allocation", p, err)
			}
		}
	}
	m.fallback = "profile"
	if _, err := peer.planEngine(true); err == nil {
		t.Fatal("Go pair allowed")
	}
	m.fallback = ""
	peer.setUp(b)
	if _, err := m.planEngine(true); err == nil {
		t.Fatal("third interface")
	}
}

func TestSlotLateSample(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := &panelEngine{gate: make(chan struct{})}
		m, _ := newTestVPN(t, e)
		a := activateSample(t, m)
		b := importOther(t, m)
		peer := m.other()
		peer.engine = &fakeEngine{up: true}
		m.setUp(a)
		peer.setUp(b)
		peer.failures[a] = "other failure"
		peer.previous = a
		key := peer.upKey()
		result := make(chan core.NodeStatus, 1)
		go func() { st, _ := m.Status(a); result <- st }()
		synctest.Wait()
		st, err := peer.Status(b)
		if err != nil || !st.Active || st.RxBytes != 10 {
			t.Fatal("peer blocked")
		}
		m.mu.Lock()
		m.setUp("")
		m.setUp(a)
		m.mu.Unlock()
		close(e.gate)
		if got := <-result; got.RxBytes != 2 {
			t.Fatal("stale statistics")
		}
		if peer.upKey() != key || peer.panel.stats.RxBytes != 10 || peer.previous != a || peer.failures[a] != "other failure" || peer.upSeq != 1 || m.upSeq != 2 {
			t.Fatal("peer modified")
		}
		e.lost = true
		go m.watchLink(e, 1, net.InterfaceByIndex)
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if m.up != a || peer.up != b {
			t.Fatal("old watcher stopped a new generation")
		}
	})
}

func TestSlotCancellation(t *testing.T) {
	m, s := newTestVPN(t, &fakeEngine{})
	peer := m.other()
	a := activateSample(t, m)
	b := importOther(t, m)
	if err := s.Update(func(d *config.Document) error { *m.selection(d) = a; *peer.selection(d) = b; return nil }); err != nil {
		t.Fatal(err)
	}
	prepare := func(slot *vpnManager, id string) context.Context {
		ctx, cancel := context.WithCancel(context.Background())
		pending := &attempt{id: id, token: "same", cancel: cancel, done: make(chan struct{})}
		slot.pending = pending
		slot.retryID = id
		slot.cancelRetry = make(chan struct{})
		go func() {
			<-ctx.Done()
			slot.mu.Lock()
			slot.pending = nil
			close(pending.done)
			slot.mu.Unlock()
		}()
		return ctx
	}
	first, second := prepare(m, a), prepare(peer, b)
	defer (&Adapter{vpn: m}).Shutdown()
	if !errors.Is(m.CancelActivation(b, "same"), core.ErrAttemptGone) {
		t.Fatal("wrong owner")
	}
	if m.CancelActivation(a, "same") != nil || first.Err() == nil || second.Err() != nil {
		t.Fatal("cross cancellation")
	}
	original := m.cancelRetry
	if err := m.Deactivate(a); err != nil {
		t.Fatal(err)
	}
	if done, err := m.retryOnce(a, original); !done || err != nil {
		t.Fatal("retired retry")
	}
	select {
	case <-peer.cancelRetry:
		t.Fatal("peer retry cancelled")
	default:
	}
	d, err := s.Load()
	if err != nil || *m.selection(d) != "" || *peer.selection(d) != b || peer.retryID != b {
		t.Fatal("peer selection changed")
	}
	if peer.CancelActivation(b, "same") != nil || second.Err() == nil {
		t.Fatal("second attempt")
	}
}

func TestSlotConcurrentStop(t *testing.T) {
	m, s := newTestVPN(t, &fakeEngine{up: true})
	peer := m.other()
	peer.engine = &fakeEngine{up: true}
	a := activateSample(t, m)
	b := importOther(t, m)
	m.setUp(a)
	peer.setUp(b)
	if &m.mu != &peer.mu {
		t.Fatal("separate settings locks")
	}
	if err := s.Update(func(d *config.Document) error { *m.selection(d) = a; *peer.selection(d) = b; return nil }); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for slot, id := range map[*vpnManager]string{m: a, peer: b} {
		wg.Go(func() {
			if err := slot.Deactivate(id); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	d, err := s.Load()
	if err != nil || *m.selection(d) != "" || *peer.selection(d) != "" || m.up != "" || peer.up != "" {
		t.Fatal("lost update")
	}
}
