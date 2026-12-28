package openwrt

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/vpn/amneziawg"
)

func TestServerSelection(t *testing.T) {
	n, sec, err := amneziawg.Parse("", []byte(sampleConf))
	if err != nil {
		t.Fatal("fixture")
	}
	cfg := amneziawg.ToNodeConfig(n.Endpoint, sec)
	cfg.Endpoint = "router_a.example:123"
	cfg.Obfuscation["jmin"] = "200"
	cfg.Obfuscation["jmax"] = "950"
	id := amneziawg.ProfileID(cfg.Endpoint, sec)
	count := 0
	lookup := func(ctx context.Context, network, host string) ([]netip.Addr, error) {
		count++
		if count == 1 {
			return nil, errors.New("private detail")
		}
		return []netip.Addr{netip.MustParseAddr("2001:db8::1"), netip.AddrFrom4([4]byte{192, 0, 2, byte(count)}), netip.MustParseAddr("192.0.2.9")}, nil
	}
	if _, err = resolveServer(context.Background(), cfg, lookup); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatal("resolver failure")
	}
	for i := 2; i < 4; i++ {
		cfg.Restore = i == 3
		copy, err := resolveServer(context.Background(), cfg, lookup)
		if err != nil || copy.Endpoint != fmt.Sprintf("192.0.2.%d:123", i) || amneziawg.ProfileID(cfg.Endpoint, sec) != id {
			t.Fatal("stale or persisted endpoint")
		}
		b, why, err := amneziawg.PrepareAWG(copy)
		if err != nil || why != "" || len(b) == 0 {
			t.Fatal("not eligible after resolution")
		}
		clear(b)
	}
	cfg.Obfuscation["jmin"] = "951"
	if _, err := resolveServer(context.Background(), cfg, lookup); err == nil || count != 3 {
		t.Fatal("looked up invalid profile")
	}
	if engine, _, err := tryModule(context.Background(), cfg, "awg0"); err == nil || engine != nil {
		t.Fatal("invalid module candidate")
	}
}

func TestResolveCancellation(t *testing.T) {
	n, s, err := amneziawg.Parse("", []byte(sampleConf))
	if err != nil {
		t.Fatal("fixture")
	}
	c := amneziawg.ToNodeConfig(n.Endpoint, s)
	c.Endpoint = "node.test:123"
	for _, cancelNow := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		_, err := resolveServer(ctx, c, func(child context.Context, _, _ string) ([]netip.Addr, error) {
			if cancelNow {
				cancel()
			}
			<-child.Done()
			return nil, child.Err()
		})
		cancel()
		if cancelNow && !errors.Is(err, context.Canceled) || !cancelNow && !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("wrong cancellation")
		}
	}
}

func TestAWGInvocation(t *testing.T) {
	if os.Getenv("VB_FD_TEST") == "yes" {
		b, err := io.ReadAll(os.NewFile(3, "input"))
		if err != nil || len(b) != 2890 || strings.Contains(strings.Join(os.Args, " "), "sensitive") {
			os.Exit(3)
		}
		if os.Getenv("VB_FD_SLOW") == "yes" {
			time.Sleep(time.Second)
		}
		fmt.Fprint(os.Stderr, "sensitive")
		fmt.Print("sensitive")
		if os.Getenv("VB_FD_FAIL") == "yes" {
			os.Exit(2)
		}
		os.Exit(0)
	}
	t.Setenv("VB_FD_TEST", "yes")
	b := []byte(strings.Repeat("sensitive", 321) + "x")
	call := func(ctx context.Context) (string, error) {
		return invoke(ctx, b, os.Args[0], "-test.run=^TestAWGInvocation$")
	}
	if v, err := call(context.Background()); err != nil || v != "sensitive" {
		t.Fatal("descriptor")
	}
	t.Setenv("VB_FD_FAIL", "yes")
	if v, err := call(context.Background()); v != "" || err != errModule {
		t.Fatal("command error not sanitized")
	}
	t.Setenv("VB_FD_SLOW", "yes")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := call(ctx); err == nil || ctx.Err() == nil {
		t.Fatal("timeout not observed")
	}
}

func TestKeepaliveUpdatesPreservePeer(t *testing.T) {
	n, sec, err := amneziawg.Parse("", []byte(sampleConf))
	if err != nil {
		t.Fatal("fixture")
	}
	cfg := amneziawg.ToNodeConfig(n.Endpoint, sec)
	cfg.PersistentKeepalive = 0
	cfg.Obfuscation = nil
	cfg.PresharedKey = sampleKey(8)
	for _, allowed := range [][]string{nil, {"192.0.2.0/24", "2001:db8::/64"}} {
		cfg.AllowedIPs = allowed
		record, why, err := amneziawg.PrepareAWG(cfg)
		if err != nil || why != "" {
			t.Fatal("unexpected fallback")
		}
		_, peer, ok := strings.Cut(string(record), "[Peer]\n")
		if !ok || !strings.Contains(peer, "AllowedIPs = ") || !strings.Contains(peer, "PresharedKey = ") {
			t.Fatal("incomplete peer")
		}
		for _, interval := range []byte{1, 0} {
			update, err := keepaliveUpdate(record, interval)
			want := "[Peer]\n" + peer + fmt.Sprintf("PersistentKeepalive = %d\n", interval)
			if err != nil || string(update) != want || len(update) > len(record) {
				t.Fatal("peer settings changed")
			}
			clear(update)
		}
		clear(record)
	}
	if b, err := keepaliveUpdate([]byte("[Peer]\n"), 1); b != nil || err == nil {
		t.Fatal("missing networks accepted")
	}
}

func TestInstalledModule(t *testing.T) {
	const pkg = "kmod-amneziawg-6.12.122.3.1.20261113.2-r1 x86_64 {feeds/base/kmod-amneziawg} (GPL-2.0-only) [installed]"
	if !installedModule(pkg, "6.12.122") || installedModule(pkg, "6.12.12") || installedModule(pkg, "") {
		t.Fatal("kernel release")
	}
	for _, bad := range []string{"", strings.Fields(pkg)[0], strings.TrimSuffix(pkg, " [installed]"), strings.Replace(pkg, "-r1", "-r10", 1), pkg + "\n" + pkg, strings.Replace(pkg, "20261113", "20261112", 1)} {
		if installedModule(bad, "6.12.122") {
			t.Fatal("accepted invalid record")
		}
	}
}
