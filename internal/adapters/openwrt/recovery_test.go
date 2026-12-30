package openwrt

import (
	"context"
	"net"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/config"
	"github.com/veilbridge-os/veilbridge/internal/core"
	"github.com/veilbridge-os/veilbridge/internal/vpn"
)

type vanishedEngine struct{ fakeEngine }

func (*vanishedEngine) Present() bool { return false }

func recoveryFixture(t *testing.T) (*vpnManager, config.StoredNode) {
	m, s := newTestVPN(t, &vanishedEngine{})
	a, b := activateSample(t, m), importOther(t, m)
	d, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	d.Settings.ActiveNodeID = a
	d.Settings.SecondNodeID = b
	if err = s.Save(d); err != nil {
		t.Fatal(err)
	}
	m.pairProfile = profileStamp(d, a)
	r, _ := newTestRouter(true)
	if err = r.Ensure(); err != nil {
		t.Fatal(err)
	}
	run := r.run
	r.run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if args[len(args)-1] == "all" {
			return []byte("unreachable default dev lo table 148"), nil
		}
		return run(ctx, name, args...)
	}
	p := &pairPolicy{ingress: "lan", tunnelRouter: r}
	p.exits[0] = pairExit{profile: a, prefixes: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}}
	p.exits[1].profile = b
	m.pair = p
	testGeneration(t, "vb_pair", p.publish)
	return m, d.Nodes[findNode(d, a)]
}
func TestRecoveryReply(t *testing.T) {
	p := pairPolicy{ingress: "lan"}
	p.exits[0].profile = "a"
	p.exits[1].profile = "b"
	script, err := p.script()
	if err != nil || strings.Count(script, "ct direction reply return\n") != 2 {
		t.Fatal("reply must bypass both chains")
	}
}
func TestRecoveryPeriodic(t *testing.T) {
	m, _ := recoveryFixture(t)
	m.paused, m.other().paused = true, true
	p := m.pair
	if err := p.ensure(); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ip("-6", "rule", "del", "priority", "30098"); err != nil {
		t.Fatal(err)
	}
	if p.inPlace("-6", p.rules()) {
		t.Fatal("rule still present")
	}
	done := make(chan struct{})
	go func() { m.monitorPolicy(m.pair); close(done) }()
	time.Sleep(5500 * time.Millisecond)
	m.mu.Lock()
	m.closed = true
	repaired := p.inPlace("-6", p.rules())
	m.mu.Unlock()
	<-done
	if !repaired {
		t.Fatal("missing periodic repair")
	}
}
func TestRecoveryPause(t *testing.T) {
	m, sn := recoveryFixture(t)
	m.up = sn.ID
	m.pair.exits[0].index = 4
	if err := m.pausePair(); err != nil || m.pair.exits[0].index != 0 || !m.paused {
		t.Fatal("pause did not close exit", err)
	}
}
func TestRecoveryLoss(t *testing.T) {
	m, sn := recoveryFixture(t)
	m.up = sn.ID
	m.pair.exits[0].index = 4
	m.manualWaiters = 1
	m.watchLink(m.engine, m.upSeq, net.InterfaceByIndex)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cancelRestore()
	if m.pair.exits[0].index != 0 {
		t.Fatal("lost interface still allowed")
	}
}
func TestRecoveryDown(t *testing.T) {
	m, sn := recoveryFixture(t)
	dev := &net.Interface{Name: "awg0", Index: 4}
	if err := m.attachPair(t.Context(), sn, dev, func() bool { return true }, nil); err != errInterfaceLost {
		t.Fatal("accepted down interface", err)
	}
}
func TestRecoveryRecheck(t *testing.T) {
	m, sn := recoveryFixture(t)
	r := m.pair.tunnelRouter
	run := r.run
	changed := false
	r.run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		out, err := run(ctx, name, args...)
		if strings.Contains(strings.Join(args, " "), "dev awg0 table 147") {
			changed = true
			if e := m.store.Update(func(d *config.Document) error { d.Settings.ActiveNodeID = ""; return nil }); e != nil {
				t.Fatal(e)
			}
		}
		return out, err
	}
	dev := &net.Interface{Name: "awg0", Index: 4, Flags: net.FlagUp}
	if err := m.attachPair(t.Context(), sn, dev, func() bool { return true }, nil); !changed || err == nil || m.pair.exits[0].index != 0 {
		t.Fatal("late selection change ignored", err)
	}
}
func TestRecoveryLegacy(t *testing.T) {
	m, sn := recoveryFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	close(done)
	m.pending = &attempt{restore: true, cancel: cancel, done: done}
	if m.Activate(sn.ID) != core.ErrMultipleExits || ctx.Err() != nil {
		t.Fatal("legacy activation interfered with restore")
	}
}
func TestRecoveryActivity(t *testing.T) {
	var a activity
	start := time.Now()
	s := vpn.Stats{HandshakeAgeSec: 300}
	for i := range 90 {
		if a.silent(start.Add(time.Duration(i)*time.Second), s) {
			t.Fatal("idle")
		}
	}
	for i := range 36 {
		s.TxBytes++
		if a.silent(start.Add(time.Duration(90+i)*time.Second), s) != (i == 35) {
			t.Fatal("silence threshold", i)
		}
	}
	s.RxBytes++
	if a.silent(start.Add(126*time.Second), s) {
		t.Fatal("receive ignored")
	}
}
func TestRecoveryRetry(t *testing.T) {
	m, sn := recoveryFixture(t)
	s := m.other()
	s.retryID = m.pair.exits[1].profile
	s.cancelRetry = make(chan struct{})
	if err := m.store.Update(func(d *config.Document) error { d.Settings.SecondNodeID = ""; return nil }); err != nil {
		t.Fatal(err)
	}
	if done, err := s.retryOnce(s.retryID, s.cancelRetry); !done || err != nil || s.retryID != "" || s.cancelRetry != nil {
		t.Fatal("stale retry")
	}
	d, _ := m.store.Load()
	d.Settings.SecondNodeID = m.pair.exits[1].profile
	s.mu.Lock()
	defer s.mu.Unlock()
	s.schedulePair(d)
	defer s.cancelRestore()
	if s.retryID == "" || s.retryID == sn.ID {
		t.Fatal("second not rescheduled")
	}
}

func TestRecoveryKeepsLastSelection(t *testing.T) {
	m, s := newTestVPN(t, nil)
	id := activateSample(t, m)
	d, _ := s.Load()
	d.Settings.ActiveNodeID = id
	m.up = id
	m.pairProfile = profileStamp(d, id)
	if s.Save(d) != nil || !m.stillSelected() {
		t.Fatal("setup")
	}
	if os.Rename(s.Path(), s.Path()+".previous") != nil || !m.stillSelected() {
		t.Fatal("missing")
	}
	for _, bad := range []string{"", "{", "null", `{"version":"other"}`} {
		if os.WriteFile(s.Path(), []byte(bad), 0600) != nil || !m.stillSelected() {
			t.Fatal("read failure lost selection")
		}
	}
	m.up = ""
	if m.stillSelected() {
		t.Fatal("invented active node")
	}
	m.up = id
	d.Settings.ActiveNodeID = ""
	if s.Save(d) != nil || m.stillSelected() {
		t.Fatal("explicit deselection ignored")
	}
	d.Settings.ActiveNodeID = id
	d.Nodes[0].Endpoint = "192.0.2.1:1111"
	if s.Save(d) != nil || m.stillSelected() {
		t.Fatal("profile replacement ignored")
	}
	m.checkSnapshot = func() error { return core.ErrMultipleExits }
	if m.CheckBackup(d) != core.ErrMultipleExits {
		t.Fatal("ignored pinned snapshot")
	}
	m.checkSnapshot = nil
	m.pair = &pairPolicy{}
	if m.CheckBackup(d) != core.ErrMultipleExits {
		t.Fatal("overwrite pair")
	}
}
