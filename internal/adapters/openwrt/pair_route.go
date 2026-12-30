package openwrt

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/routing"
)

const secondMark = "0x10000000"
const pairMask = "0x50000000"

type pairExit struct {
	profile   string
	prefixes  []netip.Prefix
	index     int
	dev       string
	routes    []netip.Prefix
	seen      map[netip.Prefix]bool
	conflict  bool
	addresses []string
	present   func() bool
}

// Internal, preclassified destinations only. The caller serializes changes
// and keeps the guard installed across disconnects.
type pairPolicy struct {
	applied bool
	blocked []netip.Prefix

	*tunnelRouter
	ingress   string
	exits     [2]pairExit
	direct    []netip.Prefix
	installed bool
	fault     error
}

var pairTables = [2]string{tunnelTable, "149"}
var pairMarks = [2]string{routing.TunnelMark, secondMark}

func (p *pairPolicy) rules() [][]string {
	base := p.wantRules()
	// Reject both bits before reaching the legacy primary single-bit match.
	return slices.Insert(base, 1,
		[]string{"30097", "fwmark", pairMask + "/" + pairMask, "lookup", refuseTable},
		[]string{"30098", "fwmark", secondMark + "/" + pairMask, "lookup", "149"},
		[]string{"30099", "fwmark", secondMark + "/" + pairMask, "lookup", refuseTable})
}

var errPairConflict = errors.New("conflicting tunnel policy")

func (p *pairPolicy) inspect(f string) ([][]string, error) {
	rules, err := p.ip(f, "rule", "show")
	if err != nil {
		return nil, err
	}
	want := p.rules()
	seen := map[string]bool{}
	for _, line := range strings.Split(string(rules), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		priority := strings.TrimSuffix(fields[0], ":")
		i := slices.IndexFunc(want, func(w []string) bool { return w[0] == priority })
		if i >= 0 {
			if seen[priority] || strings.Join(fields[1:], " ") != "from all "+strings.Join(want[i][1:], " ") {
				return nil, errPairConflict
			}
			seen[priority] = true
			continue
		}
		if priority == prioHold {
			return nil, errPairConflict
		}
		for j, word := range fields[:len(fields)-1] {
			value := fields[j+1]
			if word == "lookup" && (slices.Contains(pairTables[:], value) || value == refuseTable) {
				return nil, errPairConflict
			}
			if word == "fwmark" {
				bits, mask, masked := strings.Cut(value, "/")
				if masked {
					n, err := strconv.ParseUint(mask, 0, 32)
					if err != nil || n&0x50000000 != 0 {
						return nil, errPairConflict
					}
				}
				n, e := strconv.ParseUint(bits, 0, 32)
				if e != nil || n&0x50000000 != 0 {
					return nil, errPairConflict
				}
			}
		}
	}
	routes, err := p.ip(f, "route", "show", "table", "all")
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(string(routes), "\n") {
		fields := strings.Fields(line)
		j := slices.Index(fields, "table")
		if j < 0 || j+1 >= len(fields) {
			continue
		}
		table := fields[j+1]
		if table == refuseTable && !strings.HasPrefix(line, "unreachable default ") {
			return nil, errPairConflict
		}
		if i := slices.Index(pairTables[:], table); i >= 0 {
			dev := slices.Index(fields, "dev")
			e := &p.exits[i]
			target := fields[0]
			if target == "default" {
				target = map[string]string{"-4": "0.0.0.0/0", "-6": "::/0"}[f]
			} else if addr, err := netip.ParseAddr(target); err == nil {
				target = netip.PrefixFrom(addr, addr.BitLen()).String()
			}
			prefix, err := netip.ParsePrefix(target)
			if err != nil || e.index == 0 || dev < 0 || dev+1 >= len(fields) || fields[dev+1] != e.dev || !slices.Contains(e.routes, prefix) || slices.Contains(fields, "via") {
				if !p.installed {
					return nil, errPairConflict
				}
				e.conflict = true
			} else {
				e.seen[prefix] = true
			}
		}
	}
	return slices.DeleteFunc(want, func(w []string) bool { return seen[w[0]] }), nil
}

// Never flush or replace somebody else's resources. Add missing refusals
// before lookups, including after a network reload.
func (p *pairPolicy) ensure() error {
	if p.installed {
		if err := p.publish(); err != nil {
			return err
		}
	}
	scan := *p
	for i := range p.exits {
		scan.exits[i].seen = make(map[netip.Prefix]bool)
		scan.exits[i].conflict = false
	}
	missing := map[string][][]string{}
	for _, f := range p.families() {
		rules, err := scan.inspect(f)
		if err != nil {
			return err
		}
		missing[f] = rules
	}
	for _, f := range p.families() {
		if !p.refuseInPlace(f) {
			if _, err := p.ip(f, "route", "add", "unreachable", "default", "table", refuseTable); err != nil {
				return err
			}
		}
		for _, w := range slices.Backward(missing[f]) {
			args := append([]string{f, "rule", "add"}, w[1:]...)
			if _, err := p.ip(append(args, "priority", w[0])...); err != nil {
				return err
			}
		}
		if !p.inPlace(f, p.rules()) {
			return errPairConflict
		}
	}
	if p.installed {
		p.exits = scan.exits
		for i, e := range p.exits {
			if e.index == 0 || e.conflict {
				continue
			}
			for _, prefix := range e.routes {
				if !e.seen[prefix] && (!e.present() || p.addRoute(i, e.dev, prefix) != nil) {
					p.exits[i].conflict = true
				}
			}
		}
		return p.publish()
	}
	return nil
}

func (p *pairPolicy) addRoute(i int, dev string, prefix netip.Prefix) error {
	family := "-4"
	if prefix.Addr().Is6() {
		family = "-6"
	}
	_, err := p.ip(family, "route", "add", prefix.String(), "dev", dev, "table", pairTables[i])
	return err
}

func (p *pairPolicy) script() (string, error) {
	if !routing.ValidInterface(p.ingress) || p.exits[0].profile == "" || p.exits[1].profile == "" || p.exits[0].profile == p.exits[1].profile {
		return "", errPairConflict
	}
	// Both hooks must choose the same longest prefix, even if its owner
	// is offline or no longer selected. Direct exceptions precede this list.
	type destination struct {
		prefix netip.Prefix
		slot   int
	}
	var ordered []destination
	for i, prefixes := range [][]netip.Prefix{p.exits[0].prefixes, p.exits[1].prefixes, p.blocked} {
		for _, prefix := range prefixes {
			ordered = append(ordered, destination{prefix, i})
		}
	}
	slices.SortStableFunc(ordered, func(a, b destination) int { return b.prefix.Bits() - a.prefix.Bits() })
	var b strings.Builder

	b.WriteString("create table inet vb_pair\ntable inet vb_pair {\n chain veilbridge_owner { }\n")
	b.WriteString(" counter sent0 { }\n counter sent1 { }\n")
	for _, hook := range []string{"prerouting", "forward"} {
		priority := "-5"
		if hook == "prerouting" {
			priority = "mangle"
		}
		fmt.Fprintf(&b, " chain %s { type filter hook %s priority %s; policy accept;\n  iifname != %q return\n  ct direction reply return\n", hook, hook, priority, p.ingress)
		match := func(prefix netip.Prefix) string {
			family := "ip"
			if prefix.Addr().Is6() {
				family = "ip6"
			}
			return family + " daddr " + prefix.Masked().String()
		}
		for _, prefix := range p.direct {
			fmt.Fprintf(&b, "  %s return\n", match(prefix))
		}
		for _, d := range ordered {
			i, prefix := d.slot, d.prefix
			// Do not drop router input or neighbor discovery before routing.
			// Stop the search here and enforce the refusal in forward.
			if i == len(p.exits) && hook == "prerouting" {
				fmt.Fprintf(&b, "  %s return\n", match(prefix))
				continue
			}
			if i < len(p.exits) {
				if hook == "prerouting" {
					fmt.Fprintf(&b, "  %s meta mark set meta mark & 0xafffffff | %s return\n", match(prefix), pairMarks[i])
					continue
				}
				e := p.exits[i]
				if e.index > 0 && !e.conflict {
					fmt.Fprintf(&b, "  %s meta mark & %s == %s oif %d oifname %q counter name sent%d return\n", match(prefix), pairMask, pairMarks[i], e.index, e.dev, i)
				}
			}
			fmt.Fprintf(&b, "  %s counter drop\n", match(prefix))
		}
		b.WriteString(" }\n")
	}
	b.WriteString("}\n")
	return b.String(), nil
}

func (p *pairPolicy) publish() error {
	script, err := p.script()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Retire only a verified emergency generation, in the same nft batch.
	if p.applied && !p.installed {
		_, prior, err := routing.Policy(ctx, routing.TableName, "")
		if err != nil {
			return err
		}
		if prior != "" && regexp.MustCompile(`comment "vb-[0-9a-f]{24}"`).MatchString(prior) {
			script = "delete table inet " + routing.TableName + "\n" + script
		}
	}
	tag, live, err := routing.Policy(ctx, "vb_pair", script)
	if err != nil {
		return err
	}
	if live != "" {
		if p.applied && !strings.Contains(live, "chain veilbridge_owner {") {
			return errPairConflict
		}
		if p.installed && strings.Contains(live, `comment "`+tag+`"`) {
			return nil
		}
		script = "delete table inet vb_pair\n" + script
	}
	script = strings.Replace(script, "ct direction reply return", `ct direction reply return comment "`+tag+`"`, 1)
	cmd := exec.CommandContext(ctx, "nft", "-f", "-")
	cmd.Stdin = strings.NewReader(script)
	if err := cmd.Run(); err != nil {
		return errors.New("cannot protect tunnel pair")
	}
	if p.applied {
		if _, out, err := routing.Policy(ctx, "vb_pair", script); err != nil || !strings.Contains(out, `comment "`+tag+`"`) {
			return errPairConflict
		}
	}
	p.installed = true
	return nil
}

// Removal of the owned module interface removes its routes. Close the
// guard first. Never flush a table shared with an unexpected route.
func (p *pairPolicy) closeExit(i int) error {
	p.exits[i].index = 0
	return p.publish()
}

func (p *pairPolicy) connect(i int, id, dev string, index int, allowed []string) error {
	e := &p.exits[i]
	if !p.installed || id != e.profile || index <= 0 || dev != "awg0" && dev != "vbawg1" || e.index != 0 || p.exits[1-i].index == index || p.exits[1-i].index != 0 && p.exits[1-i].dev == dev {
		return errPairConflict
	}
	if err := p.ensure(); err != nil {
		return err
	}
	if e.conflict {
		return errPairConflict
	}
	if allowed == nil {
		allowed = []string{"0.0.0.0/0", "::/0"}
	}
	prefixes, errs := tunnelPrefixes(allowed)
	if err := errors.Join(errs...); err != nil {
		return err
	}
	for _, prefix := range prefixes {
		if err := p.addRoute(i, dev, prefix); err != nil {
			return err
		}
	}
	e.routes, e.dev, e.index = prefixes, dev, index
	if p.applied {
		scan := *p
		for j := range scan.exits {
			scan.exits[j].seen = make(map[netip.Prefix]bool)
		}
		for _, f := range scan.families() {
			missing, err := scan.inspect(f)
			if err != nil || len(missing) != 0 || !scan.refuseInPlace(f) || scan.exits[i].conflict {
				e.index = 0
				return errPairConflict
			}
		}
		for _, prefix := range prefixes {
			if !scan.exits[i].seen[prefix] || !e.present() {
				e.index = 0
				return errPairConflict
			}
		}
	}
	if err := p.publish(); err != nil {
		e.index = 0
		return err
	}
	return nil
}

// Only forwarded client packets require a response. Interface totals include keepalives.
func forwarded(slot int) (int64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "nft", "list", "counter", "inet", "vb_pair", "sent"+strconv.Itoa(slot)).Output()
	if err != nil {
		return 0, err
	}
	fields := strings.Fields(string(out))
	i := slices.Index(fields, "bytes")
	if i < 0 || i+1 >= len(fields) {
		return 0, errPairConflict
	}
	return strconv.ParseInt(fields[i+1], 10, 64)
}
