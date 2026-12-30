package openwrt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/config"
	"github.com/veilbridge-os/veilbridge/internal/core"
)

// Routes in 147 and 149 disappear with their owned devices. Never flush
// those tables, or delete an unknown rule just because its priority matches.
func (p *pairPolicy) removeRules(all bool) (failure error) {
	rules := p.rules()
	if all {
		rules = append(rules, []string{prioHold, "fwmark", "0x40000000/0x40000000", "lookup", refuseTable})
	} else {
		rules = rules[1:4]
	}
	for _, family := range p.families() {
		wanted := map[string][]string{}
		for _, w := range rules {
			wanted[w[0]+": from all "+strings.Join(w[1:], " ")] = append([]string{family, "rule", "del", "priority", w[0]}, w[1:]...)
		}
		if all {
			route := "unreachable default table 148"
			if family == "-6" {
				route = "unreachable default dev lo table 148 metric 1024"
			}
			wanted[route] = append([]string{family, "route", "del"}, strings.Fields(route)...)
		}
		for pass := range 2 {
			lines, e := p.ip(family, "rule", "show")
			routes, err := p.ip(family, "route", "show", "table", "all")
			failure = errors.Join(failure, e, err)
			for _, line := range strings.Split(string(lines)+"\n"+string(routes), "\n") {
				if args := wanted[strings.Join(strings.Fields(line), " ")]; args != nil {
					if pass != 0 {
						failure = errors.Join(failure, errPairConflict)
						continue
					}
					_, err = p.ip(args...)
					failure = errors.Join(failure, err)
				}
			}
		}
	}
	return failure
}

func (m *routingManager) release() error {
	err := m.clearSelection()
	if err != nil {
		err = fmt.Errorf("saved routing not fully cleared, check settings and snapshot before restart: %w", err)
	}
	return errors.Join(err, RemoveRouting())
}

func (m *routingManager) clearSelection() error {
	if err := os.MkdirAll(filepath.Dir(m.path()), 0700); err != nil {
		return err
	}
	if _, err := m.store.LoadSelection(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := m.store.Update(func(d *config.Document) error {
		var pins []core.RouteRule
		for _, rule := range d.Routes {
			if rule.ExitNodeID != "" {
				pins = append(pins, rule)
			}
		}
		if len(pins) > 0 {
			f, err := os.CreateTemp(filepath.Dir(m.path()), "pinned-*.json")
			if err != nil {
				return err
			}
			err = json.NewEncoder(f).Encode(pins)
			if err = errors.Join(err, f.Sync(), f.Close(), syncPath(filepath.Dir(m.path()))); err != nil {
				os.Remove(f.Name())
				return err
			}
			fmt.Fprintln(os.Stderr, "Saved pinned rules:", f.Name())
		}
		d.Settings.SecondNodeID = ""
		d.Routes = slices.DeleteFunc(d.Routes, func(r core.RouteRule) bool { return r.ExitNodeID != "" })
		return nil
	}); err != nil {
		return err
	}
	empty := appliedState{Rules: []core.RouteRule{}, Ingress: []string{"lo"}}
	if err := m.disk.replace(m.path(), encodeState(empty), 0600); err != nil {
		return err
	}
	return m.putClients(nil)
}

func RemoveRouting() error {
	p := pairPolicy{tunnelRouter: newTunnelRouter(runCommand)}
	failure := errors.Join(CleanupModules(), p.removeRules(true))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for pass := range 2 {
		out, err := runCommand(ctx, nftProgram, "list", "tables")
		if err != nil {
			failure = errors.Join(failure, err)
			continue
		}
		for name, owner := range map[string]string{"vb_pair": "chain veilbridge_owner ", "veilbridge": `comment "vb-[0-9a-f]{24}"`, trafficTable: `comment "vb uptime=`} {
			if !strings.Contains("\n"+string(out), "\ntable inet "+name+"\n") {
				continue
			}
			live, err := runCommand(ctx, nftProgram, "-t", "list", "table", "inet", name)
			if pass != 0 || err != nil || !regexp.MustCompile(owner).Match(live) {
				failure = errors.Join(failure, errPairConflict)
				continue
			}
			_, err = runCommand(ctx, nftProgram, "delete", "table", "inet", name)
			failure = errors.Join(failure, err)
		}
	}
	return failure
}
