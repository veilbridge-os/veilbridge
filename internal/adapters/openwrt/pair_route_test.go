package openwrt

import (
	"context"
	"net/netip"
	"strings"
	"testing"
)

func TestPairRoutes(t *testing.T) {
	r, _ := newTestRouter(true)
	if err := r.Ensure(); err != nil {
		t.Fatal(err)
	}
	// Upgrade an existing single exit without removing its rules.
	p := pairPolicy{tunnelRouter: r}
	old := r.run
	var writes []string
	r.run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if args[len(args)-1] == "all" {
			return []byte("unreachable default dev lo table 148 metric 1024"), nil
		}
		if args[2] != "show" {
			writes = append(writes, strings.Join(args, " "))
		}
		return old(ctx, name, args...)
	}
	if err := p.ensure(); err != nil {
		t.Fatal(err)
	}
	if err := p.ensure(); err != nil {
		t.Fatal(err)
	}
	if len(writes) != 6 {
		t.Fatal(writes)
	}
	for _, f := range []string{"-4", "-6"} {
		for _, part := range []string{"0x10000000/0x50000000 lookup 149 priority 30098", "0x10000000/0x50000000 lookup 148 priority 30099", "0x50000000/0x50000000 lookup 148 priority 30097"} {
			if !strings.Contains(strings.Join(writes, "\n"), f+" rule add fwmark "+part) {
				t.Fatal(writes)
			}
		}
	}
}
func TestPairCollision(t *testing.T) {
	for _, line := range []string{"30098: from all lookup main", "88: from all fwmark 0/0x10000000 lookup main", "81: from all lookup 149", "default dev guest table 149", "default dev guest table 147", "default dev guest table 148"} {
		r, _ := newTestRouter(true)
		r.run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if args[2] != "show" {
				t.Fatal("write before checking both families")
			}
			if args[0] == "-6" && (args[1] == "route") == strings.HasPrefix(line, "default") {
				return []byte(line), nil
			}
			return nil, nil
		}
		if (&pairPolicy{tunnelRouter: r}).ensure() != errPairConflict {
			t.Fatal(line)
		}
	}
}
func TestPairGuard(t *testing.T) {
	p := pairPolicy{ingress: "lan", direct: []netip.Prefix{netip.MustParsePrefix("192.0.2.2/32")}}
	p.exits[0] = pairExit{profile: "a", dev: "awg0", index: 42, prefixes: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}}
	p.exits[1] = pairExit{profile: "b", prefixes: []netip.Prefix{netip.MustParsePrefix("2001:db8::/32")}}
	script, err := p.script()
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"meta mark & 0xafffffff | 0x10000000", "0x40000000 oif 42 oifname \"awg0\" counter name sent0 return", "ip6 daddr 2001:db8::/32 counter drop"} {
		if !strings.Contains(script, part) {
			t.Fatal(part)
		}
	}
	if strings.Count(script, "192.0.2.2/32 return") != 2 || strings.Index(script, "192.0.2.2/32") > strings.Index(script, "192.0.2.0/24") {
		t.Fatal("direct lost priority")
	}
	p.installed = true
	if p.connect(1, "a", "vbawg1", 43, nil) == nil || p.connect(1, "b", "awg0", 42, nil) == nil {
		t.Fatal("owner mismatch")
	}
}

func TestPairGeneration(t *testing.T) {
	r, _ := newTestRouter(true)
	p := pairPolicy{tunnelRouter: r, ingress: "lan"}
	p.exits[0].profile, p.exits[1].profile = "a", "b"
	testGeneration(t, "vb_pair", p.publish)
	r.run = func(context.Context, string, ...string) ([]byte, error) {
		return []byte("30098: from all lookup main"), nil
	}
	if err := p.ensure(); err != errPairConflict {
		t.Fatal("missing route conflict", err)
	}
}
