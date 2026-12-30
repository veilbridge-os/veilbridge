package openwrt

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/config"
	"github.com/veilbridge-os/veilbridge/internal/core"
	"github.com/veilbridge-os/veilbridge/internal/routing"
)

// routingManager persists rules in the config store and renders/applies them via
// internal/routing (nftables). SetRules replaces the whole set declaratively (D-4).
type routingManager struct {
	stop func() error

	trial sync.Mutex
	vpn   *vpnManager

	mu    sync.Mutex
	store *config.Store
	// lan names the local network's interfaces, the only ones whose traffic
	// is marked (#47). Nil in tests that only validate rules.
	lan func() ([]string, error)
	// retry is how long applyUntilDone waits between attempts, and attempt
	// what it repeats (Apply when nil); tests change both.
	retry   time.Duration
	attempt func() error
	// ensure puts the tunnel's routing rules in place, the refusal included.
	// Marking without them sends marked traffic out by the uplink, so Apply
	// marks nothing unless it succeeds (#47). Nil in tests that do not route.
	ensure func() error

	// What the rules screen needs from the rest of the adapter (#47); nil in
	// tests that do not ask for the status.
	//
	// verify checks on the device that the tunnel's routing is in place
	// now; marking that the marking table is loaded.
	verify  func() error
	marking func(appliedState, bool) error
	// refusal is why rules through the connection cannot work at all with
	// this engine, or nil.
	refusal func() error
	// conn describes the connection rules through the connection use.
	conn func() core.RulesConnection
	// probe answers where traffic to an address goes (route_probe.go).
	probe *routeProber

	// applied is the rule set the last successful Apply put in place (nil
	// before one), lastErr the last Apply's error. The status and the probe
	// go by what is in place, not by what is saved: saving a rule does not
	// apply it.
	applied []core.RouteRule
	lastErr error
	// ingress are the interfaces the applied set marks traffic from: where
	// the path checks ask the kernel about a device's packet arriving.
	ingress []string
	offload func() (bool, error)
	// Legacy tmpfs snapshot. Empty disables persistence in isolated unit tests.
	statePath string
	disk      storage
	// load gives the device a rendered set (nft); tests replace it.
	load func(ctx context.Context, g routing.Generator, rules []core.RouteRule) error
}

func newRoutingManager(store *config.Store) *routingManager {
	return &routingManager{store: store, retry: 30 * time.Second}
}

// Retries always read the latest committed generation, never a draft.
func (m *routingManager) applyUntilDone() {
	attempt := m.attempt
	if attempt == nil {
		attempt = m.restore
	}
	for {
		err := attempt()
		if err == nil {
			return
		}
		log.Printf("routing: could not apply the routing rules, retrying in %s: %v", m.retry, err)
		time.Sleep(m.retry)
	}
}

// gen builds the generator for the live router. Validation does not need the
// interfaces, so a placeholder stands in when only checking rules.
func (m *routingManager) gen(validateOnly bool) (routing.Generator, error) {
	if validateOnly || m.lan == nil {
		return routing.Generator{Ingress: []string{"lan"}}, nil
	}
	ifaces, err := m.lan()
	if err != nil {
		return routing.Generator{}, err
	}
	return routing.Generator{Ingress: ifaces}, nil
}

func (m *routingManager) ListRules() ([]core.RouteRule, error) {
	doc, err := m.store.Load()
	if err != nil {
		return nil, err
	}
	return doc.Routes, nil
}

func (m *routingManager) SetRules(rules []core.RouteRule) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkSnapshot(); err != nil {
		return err
	}
	// Validate by rendering before persisting — a bad CIDR fails here, not on Apply.
	g, _ := m.gen(true)
	if _, err := g.Render(rules); err != nil {
		return err
	}
	return m.store.Update(func(doc *config.Document) error {
		if err := doc.SingleExit(); err != nil {
			return err
		}
		doc.Routes = rules
		return nil
	})
}

// Keep explicit recovery of damaged files, but do not replace a pinned snapshot.
func (m *routingManager) checkSnapshot() error {
	if m.statePath != "" {
		if st, err := m.readSnapshot(); st.paired() || errors.Is(err, core.ErrMultipleExits) {
			return core.ErrMultipleExits
		}
	}
	return nil
}

func (m *routingManager) Apply() error   { return m.install(false) }
func (m *routingManager) restore() error { return m.install(true) }
func (m *routingManager) install(restore bool) (err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	defer func() { m.lastErr = err }()
	unlock, e := m.writer()
	if e != nil {
		return e
	}
	defer unlock()
	if !restore {
		if err := m.checkSnapshot(); err != nil {
			return err
		}
	}
	var rules []core.RouteRule
	if restore && m.statePath != "" {
		st, readErr := m.readSnapshot()
		if readErr != nil {
			return m.recoverGuard(readErr)
		}
		if st.Rules != nil {
			if e := m.repairMarker(st); e != nil {
				return e
			}
		}
		rules = st.Rules
	}
	if rules == nil {
		doc, e := m.store.Load()
		if e != nil {
			return e
		}
		if err := doc.SingleExit(); err != nil {
			return err
		}
		rules = append([]core.RouteRule{}, doc.Routes...)
	}
	if !restore && m.offload != nil {
		before, _, err := m.current()
		if err != nil {
			before = appliedState{}
		}
		if addsTunnel(before.Rules, rules) {
			enabled, err := m.offload()
			if err != nil {
				return fmt.Errorf("check flow offloading: %w", err)
			}
			if enabled {
				return core.ErrFlowOffloading
			}
		}
	}
	if m.ensure != nil {
		if e := m.ensure(); e != nil {
			return fmt.Errorf("openwrt: the tunnel's routing rules are not in place, so nothing is marked: %w", e)
		}
	}
	g, e := m.gen(false)
	if e != nil {
		return e
	}
	st := appliedState{Rules: rules, Ingress: g.Ingress}
	if e = m.publish(st); e != nil {
		return e
	}
	m.applied, m.ingress = rules, g.Ingress
	return nil
}

var appliedStatePath = "/tmp/veilbridge-routing.json"

type appliedState struct {
	ActiveNodeID string `json:"activeNodeID,omitempty"`
	SecondNodeID string `json:"secondNodeID,omitempty"`

	Rules   []core.RouteRule `json:"rules"`
	Ingress []string         `json:"ingress"`
}

func (m *routingManager) path() string {
	return filepath.Join(filepath.Dir(m.store.Path()), "routing.json")
}
func (m *routingManager) loadApplied() {
	if m.statePath == "" {
		return
	}
	st, e := m.readSnapshot()
	if e != nil || st.Rules == nil || m.marking != nil && m.marking(st, false) != nil {
		return
	}
	m.applied, m.ingress = st.Rules, st.Ingress
}

// nftTableInPlace checks that the marking table is loaded: something else
// (a full ruleset flush) may have removed it since the last apply. Terse
// (-t): the sets' elements are not printed, and the screen asks often.
func nftTableInPlace(run commandRunner) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	b, err := run(ctx, nftProgram, "-t", "list", "table", "inet", routing.TableName)
	if err != nil {
		return nil, fmt.Errorf("the marking table is not loaded: %w", err)
	}
	return b, nil
}

// current is called under mu. A console release can replace the policy
// without restarting this instance. Never infer live marks from the draft.
func (m *routingManager) current() (appliedState, bool, error) {
	st := appliedState{Rules: m.applied, Ingress: m.ingress}
	emergency := false
	if m.statePath != "" {
		var err error
		st, err = m.readSnapshot()
		if err != nil {
			names, e := m.marker()
			if e != nil || len(names) == 0 {
				return appliedState{}, false, err
			}
			st = appliedState{Ingress: names}
			emergency = true
		}
	}
	if m.marking != nil && (st.Rules != nil || emergency) {
		if err := m.marking(st, emergency); err != nil {
			return st, false, err
		}
	}
	return st, emergency, nil
}

func (m *routingManager) inPlace() (core.RoutingState, []string, bool) {
	m.mu.Lock()
	st, emergency, check := m.current()
	lastErr := m.lastErr
	if failed, ok := lastErr.(reloadFailure); ok && check == nil && !emergency && failed.snapshot == sha256.Sum256(encodeState(st)) {
		m.lastErr, lastErr = nil, nil
	}
	if !emergency && errors.Is(lastErr, errGuardActive) {
		lastErr = nil
	}
	m.mu.Unlock()
	applied := st.Rules
	if check != nil && m.statePath != "" {
		applied = nil
	}
	rs := core.RoutingState{Applied: applied}
	if check != nil {
		rs.Err = check.Error()
	}
	var refusal error
	if m.refusal != nil {
		refusal = m.refusal()
	}
	// The refusal and the last apply's error are told apart: an engine
	// that cannot route into the connection does not hide why an apply
	// failed.
	if refusal != nil {
		rs.Refusal = refusal.Error()
	}
	switch {
	case errors.Is(lastErr, errNoLANZone) && applied == nil && rs.Refusal == "":
		// Nothing was ever marked: the device cannot route into the
		// connection. After a set was applied, the same error leaves that
		// set in place and marking, like any failed apply below; next to
		// the engine's own refusal it is said as the apply's error.
		rs.Refusal = lastErr.Error()
	case lastErr != nil:
		// nft loads a set atomically: the one applied before is still in
		// place, and the checks below say whether it still is.
		rs.ApplyErr = lastErr.Error()
	}
	if st.paired() {
		rs.PairRules, rs.Applied = st.Rules, nil
		rs.Err = "pair paths not verified; see /pair"
		if m.vpn != nil {
			a := Adapter{routing: m, vpn: m.vpn}
			p, err := a.Pair(context.Background(), core.Pair{Action: "read"})
			if err != nil || p.ActiveNodeID != st.ActiveNodeID || p.SecondNodeID != st.SecondNodeID {
				rs.Err = "pair state unavailable or changing"
			} else if p.Fault != "" || p.Action != "" {
				rs.Err = strings.TrimSpace(p.Fault + " " + p.Action)
			}
		}
		return rs, st.Ingress, emergency
	}
	if applied == nil {
		return rs, st.Ingress, emergency
	}
	// Both are read from the device; either may have gone since the apply.
	var problems []string
	rs.Marked = check == nil
	if check != nil {
		problems = append(problems, check.Error())
	}
	if m.verify != nil {
		if err := m.verify(); err != nil {
			problems = append(problems, err.Error())
		}
	}
	rs.Err = strings.Join(problems, "; ")
	return rs, st.Ingress, emergency
}

func (m *routingManager) markedBy() ([]core.RouteRule, []string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, emergency, err := m.current()
	if emergency {
		return nil, nil, errGuardActive
	}
	if err != nil {
		if m.statePath == "" {
			return nil, st.Ingress, nil
		}
		return nil, nil, err
	}
	return st.Rules, st.Ingress, nil
}

// Status gives every rule its state as the device reports it (#47): the set
// in place now, checked on the device, against the saved rules; where the
// kernel sends a rule's addresses; and the connection rules through it use.
func (m *routingManager) Status() (core.RulesStatus, error) {
	rules, err := m.ListRules()
	if err != nil {
		return core.RulesStatus{}, err
	}
	conn := core.RulesConnection{State: core.ConnectionNone, HandshakeAgeSec: -1}
	if m.conn != nil {
		conn = m.conn()
	}
	rs, ingress, emergency := m.inPlace()
	var lookup core.PathLookup
	if m.probe != nil {

		lookup = m.probe.view(ingress).Lookup
	}
	out := core.EvaluateRules(rules, conn, rs, lookup)
	out.Protection = emergency
	out.AppliedEmpty = rs.Marked && len(rs.Applied) == 0
	if m.offload != nil {
		enabled, e := m.offload()
		out.Offloading = enabled
		if e != nil && out.Error == "" {
			out.Error = "could not check flow offloading"
		}
	}
	return out, nil
}

// Probe answers where traffic of a device on the network to target goes,
// marked the way the devices' traffic is marked now (a saved, unapplied rule
// marks nothing). Where the mark leads - the connection, the refusal, or
// nowhere special - is the kernel's answer, not the panel's guess.
func (m *routingManager) Probe(target string, port int) (core.RouteProbe, error) {
	if m.probe == nil {
		return core.RouteProbe{}, fmt.Errorf("openwrt: probing a path is not available on this build: %w", core.ErrNotImplemented)
	}
	rules, ingress, err := m.markedBy()
	if err != nil {
		return core.RouteProbe{}, err
	}
	out, err := m.probe.Probe(target, port, rules, ingress)
	if err != nil || out.Rule == nil {
		return out, err
	}
	// The rule in place, named by its saved ID: an ID in the set in place
	// may since have been given to another rule. None when it was deleted
	// and not applied yet.
	saved, _ := m.ListRules()
	out.Rule.ID = core.SavedID(*out.Rule, saved)
	return out, nil
}

// Repair only the live guard, even when policy routing is unavailable.
func (m *routingManager) repairTable() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	unlock, err := m.writer()
	if err != nil {
		return err
	}
	defer unlock()
	st, err := m.readSnapshot()
	if err != nil {
		return m.recoverGuard(err)
	}
	if st.Rules == nil {
		return nil
	}
	return m.loadPolicy(st, routing.Generator{Background: true})
}

func (a *Adapter) WatchRouting(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if a.routing.repairTable() != nil {
				log.Print("routing: protection unavailable, retrying")
			}
		}
	}
}
