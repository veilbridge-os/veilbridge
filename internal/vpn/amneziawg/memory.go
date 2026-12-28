package amneziawg

import (
	"math"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
)

func routerLimit(read func(string) ([]byte, error)) int64 {
	if _, err := read("/etc/openwrt_release"); err != nil {
		return 0
	}
	data, err := read("/proc/meminfo")
	if err != nil {
		return 0
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if !strings.HasPrefix(line, "MemTotal:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[0] != "MemTotal:" || fields[2] != "kB" {
			return 0
		}
		kib, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil || kib < 192*1024 || kib > 256*1024 {
			return 0
		}
		if kib < 224*1024 {
			return 64 << 20
		}
		return 96 << 20
	}
	return 0
}

// Both TUN implementations share one Go runtime. Detect the host lazily,
// outside the lock and only when an engine actually starts.
var engineMemory = sync.OnceValue(func() *memoryBudget {
	limit := routerLimit(os.ReadFile)
	if limit == 0 {
		return nil
	}
	return &memoryBudget{limit: limit}
})

type memoryBudget struct {
	limit int64
	mu    sync.Mutex
	live  int
	owned bool
}

// Reserve before allocating the TUN, including during candidate handshakes.
// Each engine serializes its own Up and Down and releases after device.Close.
func (b *memoryBudget) change(delta int) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.live += delta
	current := debug.SetMemoryLimit(-1)
	if _, explicit := os.LookupEnv("GOMEMLIMIT"); explicit {
		return
	}
	if b.live <= 1 {
		// Keep the budget between starts while the last device's heap drains.
		if current == math.MaxInt64 {
			debug.SetMemoryLimit(b.limit)
			b.owned = true
		}
		return
	}
	if b.owned && current == b.limit {
		debug.SetMemoryLimit(math.MaxInt64)
	}
	b.owned = false
}
