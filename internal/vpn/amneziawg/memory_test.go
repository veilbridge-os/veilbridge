package amneziawg

import (
	"context"
	"errors"
	"math"
	"os"
	"runtime/debug"
	"sync"
	"testing"

	"github.com/veilbridge-os/veilbridge/internal/vpn"
)

func TestSmallRouter(t *testing.T) {
	for _, tc := range []struct {
		data string
		want bool
	}{
		{"131072 kB", false}, {"196607 kB", false}, {"196608 kB", true},
		{"240640 kB", true}, {"262144 kB", true}, {"262145 kB", false},
		{"524288 kB", false}, {"4194304 kB", false},
		{"", false}, {"bad kB", false}, {"240640 MB", false},
	} {
		read := func(string) ([]byte, error) {
			return []byte("MemAvailable: 240640 kB\nMemTotal: " + tc.data + "\n"), nil
		}
		if smallRouter(read) != tc.want {
			t.Errorf("MemTotal %q", tc.data)
		}
	}
	for _, fail := range []string{"", "/proc/meminfo", "/etc/openwrt_release"} {
		if smallRouter(func(path string) ([]byte, error) {
			if path == fail {
				return nil, os.ErrPermission
			}
			if fail == "" {
				return []byte("MemAvailable: 240640 kB"), nil
			}
			return []byte("MemTotal: 240640 kB"), nil
		}) {
			t.Errorf("missing data or read failure %q", fail)
		}
	}
}

// These tests change the actual runtime limit. Keep them serial.
func testBudget(t *testing.T) *memoryBudget {
	t.Helper()
	t.Setenv("GOMEMLIMIT", "off")
	if err := os.Unsetenv("GOMEMLIMIT"); err != nil {
		t.Fatal(err)
	}
	previous := debug.SetMemoryLimit(math.MaxInt64)
	saved := engineMemory
	b := new(memoryBudget)
	engineMemory = func() *memoryBudget { return b }
	t.Cleanup(func() { engineMemory = saved; debug.SetMemoryLimit(previous) })
	return b
}

func checkBudget(t *testing.T, b *memoryBudget, n int, want int64) {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	if got := debug.SetMemoryLimit(-1); got != want || b.live != n {
		t.Fatalf("live=%d limit=%d, want %d and %d", b.live, got, n, want)
	}
}

func TestMemoryBudget(t *testing.T) {
	b := testBudget(t)
	checkBudget(t, b, 0, math.MaxInt64)
	for _, n := range []int{1, 0, 1, 2, 3, 2, 1, 0} {
		if n != b.live {
			b.change(n - b.live)
		}
		want := int64(math.MaxInt64)
		if n <= 1 {
			want = 67108864
		}
		checkBudget(t, b, n, want)
	}
}

func TestMemoryOverrides(t *testing.T) {
	b := testBudget(t)
	for _, v := range []string{"off", "96MiB", ""} {
		t.Run("explicit"+v, func(t *testing.T) {
			t.Setenv("GOMEMLIMIT", v)
			b.change(1)
			checkBudget(t, b, 1, math.MaxInt64)
			b.change(-1)
			checkBudget(t, b, 0, math.MaxInt64)
		})
	}
	for _, limit := range []int64{64 << 20, 96 << 20} {
		debug.SetMemoryLimit(limit)
		b.change(1)
		checkBudget(t, b, 1, limit)
		b.change(-1)
		checkBudget(t, b, 0, limit)
	}
	debug.SetMemoryLimit(math.MaxInt64)
	b.change(1)
	debug.SetMemoryLimit(80 << 20)
	b.change(1)
	b.change(-1)
	b.change(-1)
	checkBudget(t, b, 0, 80<<20)
}

func TestMemoryConcurrent(t *testing.T) {
	b := testBudget(t)
	b.change(1)
	var group sync.WaitGroup
	for range 16 {
		group.Go(func() {
			for range 50 {
				b.change(1)
				b.change(-1)
			}
		})
	}
	group.Wait()
	checkBudget(t, b, 1, 67108864)
	b.change(-1)
	checkBudget(t, b, 0, 67108864)
}

func TestMemoryEngineLifecycle(t *testing.T) {
	b := testBudget(t)
	first, cfg := livePair(t, "", "")
	checkBudget(t, b, 1, 67108864)
	if first.Up(cfg) == nil {
		t.Fatal("duplicate Up")
	}
	candidate := first.(*netstackEngine).Candidate().(*netstackEngine)
	t.Cleanup(func() { candidate.Down() })
	if candidate.Up(vpn.NodeConfig{Address: cfg.Address}) == nil {
		t.Fatal("invalid key accepted")
	}
	checkBudget(t, b, 1, 67108864)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	bad := cfg
	bad.PeerPublicKey = key32(4)
	if err := candidate.UpContext(ctx, bad); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	checkBudget(t, b, 1, 67108864)
	next, _ := livePair(t, "", "")
	checkBudget(t, b, 2, math.MaxInt64)
	first.Down()
	first.Down()
	checkBudget(t, b, 1, 67108864)
	next.Down()
	checkBudget(t, b, 0, 67108864)
	cfg.Restore = true
	if err := candidate.Up(cfg); err != nil {
		t.Fatal(err)
	}
	checkBudget(t, b, 1, 67108864)
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() { candidate.Down() })
	}
	group.Wait()
	checkBudget(t, b, 0, 67108864)
}

// Run only on a disposable OpenWrt guest with an unused awg0.
func TestMemoryOpenWrt(t *testing.T) {
	if os.Getenv("VB_TEST_DISPOSABLE_TUN") != "1" {
		t.Skip("requires disposable guest")
	}
	b := engineMemory()
	if b == nil {
		t.Fatal("router not detected")
	}
	checkBudget(t, b, 0, math.MaxInt64)
	first, cfg := livePair(t, "", "")
	checkBudget(t, b, 1, 67108864)
	k := NewKernelEngine()
	t.Cleanup(func() { k.Down() })
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if k.(*kernelEngine).UpContext(ctx, cfg) == nil {
		t.Fatal("cancelled start succeeded")
	}
	checkBudget(t, b, 1, 67108864)
	cfg.Restore = true
	if err := k.Up(cfg); err != nil {
		t.Fatal(err)
	}
	checkBudget(t, b, 2, math.MaxInt64)
	first.Down()
	checkBudget(t, b, 1, 67108864)
	k.Down()
	k.Down()
	checkBudget(t, b, 0, 67108864)
}
