package amneziawg

import (
	"math"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
)

const routerLimit = 64 * 1024 * 1024

func smallRouter(read func(string) ([]byte, error)) bool {
	if _, err := read("/etc/openwrt_release"); err != nil {
		return false
	}
	data, err := read("/proc/meminfo")
	if err != nil {
		return false
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if !strings.HasPrefix(line, "MemTotal:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[0] != "MemTotal:" || fields[2] != "kB" {
			return false
		}
		kib, err := strconv.ParseUint(fields[1], 10, 64)
		return err == nil && kib >= 192*1024 && kib <= 256*1024
	}
	return false
}

// Both TUN implementations share one Go runtime. Detect the host lazily,
// outside the lock and only when an engine actually starts.
var engineMemory = sync.OnceValue(func() *memoryBudget {
	if !smallRouter(os.ReadFile) {
		return nil
	}
	return &memoryBudget{}
})

type memoryBudget struct {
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
			debug.SetMemoryLimit(routerLimit)
			b.owned = true
		}
		return
	}
	if b.owned && current == routerLimit {
		debug.SetMemoryLimit(math.MaxInt64)
	}
	b.owned = false
}
