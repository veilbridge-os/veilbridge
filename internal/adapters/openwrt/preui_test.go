package openwrt

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/core"
	"github.com/veilbridge-os/veilbridge/internal/vpn"
)

func TestPreUIReject(t *testing.T) {
	m, n := recoveryFixture(t)
	r := policyFixture(t)
	st := pairedState()
	st.ActiveNodeID = n.ID
	st.SecondNodeID = m.pair.exits[1].profile
	if err := r.disk.replace(r.path(), encodeState(st), 0600); err != nil {
		t.Fatal(err)
	}
	a := &Adapter{vpn: m, routing: r}
	for _, tc := range []struct{ act, target, why string }{{"probe", "invalid", "invalid_address"}, {"main", n.ID, "already_selected"}, {"second", st.SecondNodeID, "already_selected"}} {
		v, err := a.Pair(t.Context(), core.Pair{Action: "read"})
		if err != nil {
			t.Fatal(err)
		}
		_, err = a.Pair(t.Context(), core.Pair{Action: tc.act, Target: tc.target, Version: v.Version})
		if !errors.Is(err, core.PairReason(tc.why)) {
			t.Errorf("%s %v", tc.act, err)
		}
	}
}
func TestPreUIForward(t *testing.T) {
	m, _ := recoveryFixture(t)
	p := m.pair
	for i := range p.exits {
		p.exits[i].dev = "awg0"
		p.exits[i].index = i + 1
	}
	p.exits[1].prefixes = []netip.Prefix{netip.MustParsePrefix("2001:db8::/32")}
	s, err := p.script()
	if err != nil || !strings.Contains(s, "counter name sent0 return") || !strings.Contains(s, "counter name sent1 return") {
		t.Fatal("missing counters", err)
	}
}

type presentPreUI struct{ fakeEngine }

func (*presentPreUI) Present() bool { return true }

func TestWatchLinkMissingAddress(t *testing.T) {
	m, sn := recoveryFixture(t)
	m.up = sn.ID
	m.engine = &presentPreUI{}
	dev, err := net.InterfaceByName("lo")
	if err != nil {
		t.Fatal(err)
	}
	e := &m.pair.exits[0]
	e.index = dev.Index
	e.addresses = []string{"192.0.2.77/32"}
	m.manualWaiters = 1
	calls := 0
	m.watchLink(m.engine, m.upSeq, func(i int) (*net.Interface, error) {
		calls++
		if calls > 1 {
			return nil, errInterfaceLost
		}
		return dev, nil
	})
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cancelRestore()
	if calls != 1 || m.up != "" || e.index != 0 {
		t.Fatal("did not notice missing address on first tick")
	}
}
func TestMonitorForwardsConflict(t *testing.T) {
	m, _ := recoveryFixture(t)
	p := m.pair
	m.paused, m.other().paused = true, true
	run := p.run
	p.run = func(ctx context.Context, n string, a ...string) ([]byte, error) {
		if a[len(a)-1] == "all" {
			return []byte("unreachable default dev lo table 148\ndefault dev other table 149"), nil
		}
		return run(ctx, n, a...)
	}
	done := make(chan struct{})
	go func() { m.monitorPolicy(p); close(done) }()
	time.Sleep(5500 * time.Millisecond)
	m.mu.Lock()
	m.closed = true
	conflict, err := p.exits[1].conflict, p.fault
	m.mu.Unlock()
	<-done
	if !conflict || !errors.Is(err, errPairConflict) {
		t.Fatal(conflict, err)
	}
}
func TestClientTrafficOnly(t *testing.T) {
	for _, period := range []int{1, 2, 4} {
		var a activity
		start := time.Now()
		for i := range 90 {
			s := vpn.Stats{TxBytes: int64(i/period) * 128, HandshakeAgeSec: 200}
			if a.silent(start.Add(time.Duration(i)*time.Second), s) {
				if i < 35 {
					t.Fatal("early")
				}
				break
			}
			if i == 89 {
				t.Fatal("missed silence", period)
			}
		}
	}
}
func TestReadCounter(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	if err := os.WriteFile(dir+"/nft", []byte("#!/bin/sh\n[ \"$5\" = sent1 ] || exit 1\necho 'table inet vb_pair { counter sent1 { packets 9 bytes 101 } }'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if n, err := forwarded(1); err != nil || n != 101 {
		t.Fatal(n, err)
	}
	if _, err := forwarded(0); err == nil {
		t.Fatal("read wrong slot")
	}
}

func TestPreUIUncertain(t *testing.T) {
	m, sn := recoveryFixture(t)
	r := policyFixture(t)
	st := pairedState()
	st.ActiveNodeID = sn.ID
	st.SecondNodeID = m.pair.exits[1].profile
	if err := r.disk.replace(r.path(), encodeState(st), 0600); err != nil {
		t.Fatal(err)
	}
	m.trialFailed = func() {}
	a := &Adapter{routing: r, vpn: m, token: "tab"}
	for _, cause := range []error{core.ErrUncertain, errPairConflict, nil} {
		a.finish = func(bool) error {
			if cause == nil {
				if err := os.WriteFile(r.path(), []byte("bad"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			return cause
		}
		v, err := a.Pair(t.Context(), core.Pair{Action: "read"})
		if err != nil {
			t.Fatal(err)
		}
		_, err = a.Pair(t.Context(), core.Pair{Action: "keep", Version: v.Version, Token: "tab"})
		if cause == errPairConflict {
			if !errors.Is(err, core.PairReason("selection_unchanged")) {
				t.Fatal(err)
			}
		} else if !errors.Is(err, core.ErrUncertain) {
			t.Fatal(err)
		}
	}
}
