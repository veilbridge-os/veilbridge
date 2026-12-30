package openwrt

import (
	"context"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/veilbridge-os/veilbridge/internal/core"
)

func TestModeOwnership(t *testing.T) {
	for _, line := range []string{"default dev foreign table 147", "default dev awg0 table 149", "blackhole default table 148", "30098: from all lookup 99"} {
		m, _ := newTestVPN(t, &fakeEngine{})
		r := newTunnelRouter(func(_ context.Context, _ string, args ...string) ([]byte, error) {
			if args[2] != "show" {
				t.Fatal("preflight modified network")
			}
			if (args[1] == "rule") == strings.Contains(line, ":") {
				return []byte(line), nil
			}
			return nil, nil
		})
		if err := m.inspectLinks(r, "candidate"); err == nil {
			t.Fatal(line)
		}
	}
}
func TestModeTransientField(t *testing.T) {
	st := appliedState{Rules: []core.RouteRule{subnet("192.0.2.0/24", false)}, Ingress: []string{"lan"}, ActiveNodeID: "kept"}
	got, err := decodeSnapshot(encodeState(st))
	if err != nil || got.paired() || got.ActiveNodeID != "kept" {
		t.Fatal("lost survivor")
	}
}
func TestModeCommitBarrier(t *testing.T) {
	for _, fault := range []string{"before", "after", "ok"} {
		r := policyFixture(t)
		st := appliedState{Rules: []core.RouteRule{}, Ingress: []string{"lo"}, ActiveNodeID: "kept"}
		old, _ := os.ReadFile(r.path())
		stopped := 0
		r.stop = func() error {
			stopped++
			if s, err := r.readSnapshot(); err != nil || s.ActiveNodeID != "kept" {
				t.Fatal("stop before publication")
			}
			return nil
		}
		if fault == "before" {
			r.disk.rename = func(string, string) error { return syscall.EIO }
		}
		if fault == "after" {
			r.disk.syncDir = func(string) error { return syscall.EIO }
		}
		err := r.publish(st)
		b, _ := os.ReadFile(r.path())
		if (fault == "ok") != (err == nil) || stopped > 1 || fault == "before" && (stopped != 0 || string(b) != string(old)) || fault == "ok" && stopped != 1 {
			t.Fatal(fault, err, stopped)
		}
	}
}
