package openwrt

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/core"
)

// Read through the committed alias: a pending LuCI or panel edit cannot
// authorize a new tunnel route. A still-live flowtable also counts.
func (n networkManager) routingOffload() (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, e := n.run(ctx, nftProgram, "list", "flowtable", "inet", "fw4", "ft"); e == nil {
		return true, nil
	}
	var enabled bool
	err := n.withCommitted("firewall", func(dir, alias string) error {
		out, e := n.run(ctx, "uci", "-q", "-c", dir, "show", alias)
		if e != nil {
			return e
		}
		enabled = offloadEnabled(string(out))
		return nil
	})
	return enabled, err
}

func offloadEnabled(out string) bool {
	for _, s := range parseUCISections(out) {
		if s.kind != "defaults" {
			continue
		}
		for _, key := range []string{"flow_offloading", "flow_offloading_hw"} {
			switch strings.ToLower(s.options[key]) {
			case "1", "true", "on", "yes":
				return true
			}
		}
	}
	return false
}

// Membership is constant between consecutive prefix boundaries. Count
// overlapping prefixes separately: a direct match overrides every tunnel.
func addsTunnel(old, next []core.RouteRule) bool {
	type counts struct{ tunnel, direct int }
	type change [2]counts
	events := map[netip.Addr]change{}
	for side, rules := range [][]core.RouteRule{old, next} {
		for _, r := range rules {
			if r.Kind != core.RuleSubnet {
				continue
			}
			p, e := netip.ParsePrefix(strings.TrimSpace(r.Value))
			if e != nil {
				continue
			}
			start := p.Masked().Addr()
			add := func(at netip.Addr, delta int) {
				v := events[at]
				if r.Target == core.TargetTunnel {
					v[side].tunnel += delta
				} else {
					v[side].direct += delta
				}
				events[at] = v
			}
			add(start, 1)
			// Increment the least significant network bit, carrying left.
			raw := start.AsSlice()
			for i := p.Bits() - 1; i >= 0; i-- {
				mask := byte(0x80 >> uint(i%8))
				raw[i/8] ^= mask
				if raw[i/8]&mask != 0 {
					end, _ := netip.AddrFromSlice(raw)
					add(end, -1)
					break
				}
			}
		}
	}
	points := make([]netip.Addr, 0, len(events))
	for at := range events {
		points = append(points, at)
	}
	slices.SortFunc(points, netip.Addr.Compare)
	var active change
	family := 0
	for _, at := range points {
		if at.BitLen() != family {
			family = at.BitLen()
			active = change{}
		}
		for i, d := range events[at] {
			active[i].tunnel += d.tunnel
			active[i].direct += d.direct
		}
		if active[1].tunnel > 0 && active[1].direct == 0 && (active[0].tunnel == 0 || active[0].direct > 0) {
			return true
		}
	}
	return false
}
