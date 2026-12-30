package openwrt

import (
	"context"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/vpn"
)

type livePairEngine struct{ fakeEngine }

func (*livePairEngine) Present() bool { return true }

func TestRecoveryWatchDown(t *testing.T) {
	m, sn := recoveryFixture(t)
	dev, err := net.InterfaceByName("lo")
	if err != nil {
		t.Fatal(err)
	}
	dev.Flags &^= net.FlagUp
	if !(pairExit{}).addressed(dev) {
		t.Fatal("unreadable addresses")
	}
	m.engine = &livePairEngine{}
	m.up = sn.ID
	m.manualWaiters = 1
	m.pair.exits[0].index = dev.Index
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
	if calls != 1 || m.up != "" || m.pair.exits[0].index != 0 {
		t.Fatal("watcher ignored down link", calls)
	}
}

func TestRecoveryAddresses(t *testing.T) {
	for _, tc := range []struct {
		profile, actual string
		ok              bool
	}{
		{"192.0.2.11", "192.0.2.11/32", true},
		{"192.0.2.11/24", "192.0.2.11/24", true},
		{"192.0.2.11/24", "192.0.2.12/24", false},
		{"192.0.2.11", "192.0.2.11/24", false},
		{"2001:0DB8:0000:0000:0000:0000:0000:0011", "2001:db8::11/128", true},
		{"2001:DB8::11/128", "2001:db8::11/128", true},
		{"2001:DB8::11/64", "2001:db8::11/64", true},
		{"2001:DB8::11/64", "2001:db8::12/64", false},
		{"2001:DB8::11/64", "2001:db8::11/128", false},
	} {
		ip, n, err := net.ParseCIDR(tc.actual)
		if err != nil {
			t.Fatal(err)
		}
		n.IP = ip
		e := pairExit{addresses: []string{"", tc.profile}}
		if e.hasAddresses([]net.Addr{n}) != tc.ok || e.hasAddresses(nil) {
			t.Fatal(tc)
		}
	}
}

func TestRecoveryRouteConflict(t *testing.T) {
	for i, table := range pairTables {
		m, _ := recoveryFixture(t)
		if i == 1 {
			m = m.other()
		}
		p := m.pair
		e := &p.exits[i]
		m.up = e.profile
		m.panel = &panelSample{}
		e.index, e.dev = 4, []string{"awg0", "vbawg1"}[i]
		e.routes = []netip.Prefix{netip.MustParsePrefix("::/0")}
		e.present = func() bool { return true }
		e.prefixes = []netip.Prefix{netip.MustParsePrefix("2001:db8::/32")}
		run := p.run
		conflict := true
		adds := 0
		p.run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if conflict && args[0] == "-4" && args[len(args)-1] == "all" {
				return []byte("blackhole 192.0.2.1 table " + table), nil
			}
			if strings.Join(args, " ") == "-6 route add ::/0 dev "+e.dev+" table "+table {
				adds++
			}
			return run(ctx, name, args...)
		}
		d, _ := m.store.Load()
		for _, blocked := range []bool{true, false} {
			conflict = blocked
			if err := p.ensure(); err != nil {
				t.Fatal(err)
			}
			st := m.statusLocked(d, m.up)
			script, _ := p.script()
			if st.Active == blocked || st.Restoring != blocked || (st.LastError == errPairConflict.Error()) != blocked || strings.Contains(script, "oif 4 ") == blocked || p.exits[1-i].conflict {
				t.Fatal("bad conflict state", i, blocked)
			}
			if blocked && adds != 0 {
				t.Fatal("wrote conflicting table")
			}
		}
		if adds != 1 {
			t.Fatal("missing route not repaired")
		}
	}
}
func TestRecoverySparse(t *testing.T) {
	for _, live := range []bool{false, true} {
		var a activity
		start := time.Now()
		s := vpn.Stats{HandshakeAgeSec: 200}
		for i := range 101 {
			if i%2 == 0 {
				s.TxBytes++
			}
			if live && i%10 == 0 {
				s.RxBytes++
			}
			if a.silent(start.Add(time.Duration(i)*time.Second), s) != (!live && i >= 36 && i%2 == 0) {
				t.Fatal(live, i)
			}
		}
	}
}
