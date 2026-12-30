package openwrt

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/veilbridge-os/veilbridge/internal/config"
	"github.com/veilbridge-os/veilbridge/internal/core"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExactRemoval(t *testing.T) {
	for _, fail := range []bool{false, true} {
		live := true
		r := newTunnelRouter(func(ctx context.Context, name string, args ...string) ([]byte, error) {
			cmd := strings.Join(args, " ")
			switch cmd {
			case "-4 rule show":
				rules := "30098: from all fwmark 0x80/0x80 lookup 155\n"
				if live {
					rules += "30098: from all fwmark 0x10000000/0x50000000 lookup 149\n"
				}
				return []byte(rules), nil
			case "-4 rule del priority 30098 fwmark 0x10000000/0x50000000 lookup 149":
				if fail {
					return nil, errors.New("fault")
				}
				live = false
			default:
				if !strings.Contains(cmd, "route show") {
					t.Fatal("unexpected mutation", cmd)
				}
			}
			return nil, nil
		})
		r.hasIPv6 = func() bool { return false }
		p := pairPolicy{tunnelRouter: r}
		if err := p.removeRules(true); (err != nil) != fail || live != fail {
			t.Fatal(err)
		}
		if !fail && p.removeRules(true) != nil {
			t.Fatal("not idempotent")
		}
	}
}

func TestBackupAndRepeat(t *testing.T) {
	r := policyFixture(t)
	d := config.Default()
	pin := core.RouteRule{Kind: core.RuleSubnet, Value: "192.0.2.0/24", Target: core.TargetTunnel, ExitNodeID: "other", Note: "remember"}
	d.Routes = []core.RouteRule{subnet("198.51.100.0/24", false), pin}
	d.Settings.SecondNodeID = "other"
	if err := r.store.Save(d); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := r.clearSelection(); err != nil {
			t.Fatal(err)
		}
	}
	files, _ := filepath.Glob(filepath.Join(filepath.Dir(r.path()), "pinned-*.json"))
	if len(files) != 1 {
		t.Fatal(len(files))
	}
	info, err := os.Stat(files[0])
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("permissions")
	}
	data, _ := os.ReadFile(files[0])
	want, _ := json.Marshal([]core.RouteRule{pin})
	if strings.TrimSpace(string(data)) != string(want) {
		t.Fatal("backup contents")
	}
	got, err := r.store.Load()
	if err != nil || got.Settings.SecondNodeID != "" || len(got.Routes) != 1 || got.Routes[0] != d.Routes[0] {
		t.Fatal("selection")
	}
}
