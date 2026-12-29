// vpnManager owns the node inventory and the active tunnel: it parses imported
// .conf files, persists nodes and secrets through the config store, and drives
// the injected engine. See the package doc in adapter.go.
package openwrt

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"

	"sync"
	"sync/atomic"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/config"
	"github.com/veilbridge-os/veilbridge/internal/core"
	"github.com/veilbridge-os/veilbridge/internal/vpn"
	"github.com/veilbridge-os/veilbridge/internal/vpn/amneziawg"
)

type profileStore interface {
	Load() (*config.Document, error)
	Update(func(*config.Document) error) error
}

// vpnManager persists nodes in the config store and drives the active tunnel
// through one selected engine. Candidates are temporary until commit.
type vpnManager struct {
	auto, closed bool
	fallback     string
	pending      *attempt
	mu           sync.Mutex
	store        profileStore
	engine       vpn.Engine
	kind         atomic.Value // stable interface mode for non-blocking system snapshots
	failures     map[string]string
	// router holds the tunnel's routing rules for any engine and routes a
	// kernel engine's interface (#47). Nil only in tests that do not route:
	// without it, traffic a rule marks for the tunnel leaves by the uplink.
	router connectionRouter
	// up tracks the ID of the node the engine is currently running, "" if down.
	up       string
	previous string
	// upSeq counts tunnels brought up: the same node is another tunnel the next
	// time.
	upSeq int
	panel *panelSample
	key   atomic.Value // string, see upKey
	// upNets are the networks routed into the running connection's table,
	// shown on the rules screen (#47).
	upNets []string
	// retry is how long bringBack waits between attempts; tests shorten it.
	retry         time.Duration
	retryID       string
	cancelRetry   chan struct{}
	manualWaiters int
}

// connectionRouter is what vpnManager needs from tunnelRouter; tests fake it.
type connectionRouter interface {
	Ensure() error
	Verify() error
	Up(dev string, allowed []string) error
	Down() error
}

func newVPNManager(store *config.Store, engine vpn.Engine) *vpnManager {
	m := &vpnManager{store: store, engine: engine, failures: map[string]string{}, retry: 30 * time.Second}
	m.kind.Store(tunnelEngineKind(engine))
	return m
}

func (m *vpnManager) ImportConfig(raw []byte) ([]core.Node, error) {
	node, sec, err := amneziawg.Parse("", raw)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	err = m.store.Update(func(doc *config.Document) error {
		clearMissing(doc)
		for idx, n := range doc.Nodes {
			if amneziawg.ProfileID(n.Endpoint, n.Secret) == node.ID {
				node.ID = n.ID
				if node.Name == node.Endpoint && n.Name != "" {
					node.Name = n.Name
				}
				doc.Nodes[idx].Node = node
				return nil
			}
			if n.ID == node.ID {
				return errors.New("profile identifier conflict")
			}
		}
		doc.Nodes = append(doc.Nodes, config.StoredNode{Node: node, Secret: sec})
		return nil
	})
	if err != nil {
		return nil, errors.New("cannot save profile")
	}
	return []core.Node{node}, nil
}

func (m *vpnManager) ImportSubscription(url string) ([]core.Node, error) {
	// Subscription fetch/parse lands with exit nodes (M5, needs the multi-node
	// format). Stub now.
	return nil, fmt.Errorf("openwrt: subscription import not implemented in v0.1: %w", core.ErrNotImplemented)
}

func (m *vpnManager) ListNodes() ([]core.Node, error) {
	doc, err := m.store.Load()
	if err != nil {
		return nil, err
	}
	return doc.PublicNodes(), nil
}

func (m *vpnManager) RemoveNode(id string) error { return m.stop(id, true) }
func (m *vpnManager) Deactivate(id string) error { return m.stop(id, false) }

func findNode(d *config.Document, id string) int {
	return slices.IndexFunc(d.Nodes, func(n config.StoredNode) bool { return n.ID == id })
}

func clearMissing(d *config.Document) {
	if findNode(d, d.Settings.ActiveNodeID) < 0 {
		d.Settings.ActiveNodeID = ""
	}
}

func (m *vpnManager) stop(id string, remove bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.store.Update(func(d *config.Document) error {
		idx := findNode(d, id)
		if idx < 0 && remove {
			return core.ErrNodeNotFound
		}
		if remove {
			d.Nodes = slices.Delete(d.Nodes, idx, idx+1)
		}
		if d.Settings.ActiveNodeID == id {
			d.Settings.ActiveNodeID = ""
		}
		clearMissing(d)
		return nil
	}); err != nil {
		return err
	}
	if a := m.pending; a != nil && (id == a.id || id == m.up) {
		a.cancel()
	}
	delete(m.failures, id)
	if m.previous == id || m.up == id {
		m.previous = ""
	}
	if m.retryID == id {
		m.cancelRestore()
	}
	if m.up == id && id != "" {
		m.setUp("")
		m.upNets = nil
		m.unroute()
		return m.engine.Down()
	}
	return nil
}

type attempt struct {
	id, token string
	restore   bool
	cancel    context.CancelFunc
	done      chan struct{}
}

func (m *vpnManager) CancelActivation(id, token string) error {
	m.mu.Lock()
	a := m.pending
	if a == nil || a.id != id || a.token != token {
		m.mu.Unlock()
		return core.ErrAttemptGone
	}
	a.cancel()
	m.mu.Unlock()
	<-a.done
	return nil
}

func (m *vpnManager) Activate(id string) error { return m.ActivateContext(context.Background(), id) }

func (m *vpnManager) ActivateContext(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if a := m.pending; a != nil && a.restore {
		// A retry can wake before we reacquire mu after cancellation.
		m.manualWaiters++
		a.cancel()
		m.mu.Unlock()
		<-a.done
		m.mu.Lock()
		m.manualWaiters--
	}
	return m.activateLocked(ctx, id, false)
}

func (m *vpnManager) activateLocked(parent context.Context, id string, restore bool) error {
	if m.closed {
		return context.Canceled
	}
	if err := parent.Err(); err != nil {
		return err
	}
	if m.pending != nil {
		return core.ErrConnecting
	}
	doc, err := m.store.Load()
	if err != nil {
		return errors.New("cannot read profiles")
	}
	idx := findNode(doc, id)
	if idx < 0 {
		return core.ErrNodeNotFound
	}
	sn := doc.Nodes[idx]
	if err := amneziawg.Validate(amneziawg.ToNodeConfig(sn.Endpoint, sn.Secret)); err != nil {
		m.failures[id] = err.Error()
		return err
	}
	if m.up == id {
		delete(m.failures, id)
		return nil
	}
	ctx, cancel := context.WithCancel(parent)
	a := &attempt{restore: restore, id: id, token: rand.Text(), cancel: cancel, done: make(chan struct{})}
	m.pending = a
	defer func() { cancel(); m.pending = nil; close(a.done) }()
	err = m.start(ctx, doc, sn, restore)
	if errors.Is(err, context.Canceled) {
		delete(m.failures, id)
		return err
	}
	if err != nil {
		m.failures[id] = err.Error()
	} else {
		delete(m.failures, id)
	}
	return err
}

type candidateFactory interface{ Candidate() vpn.Engine }
type liveRouter interface {
	Replace(dev string, allowed []string) error
}

// Keep the final probe independent of panel samples and cancellable
// while an external statistics command is running.
func checkCandidate(ctx context.Context, next vpn.Engine) error {
	var st vpn.Stats
	var err error
	if e, ok := next.(interface {
		statsContext(context.Context) (vpn.Stats, error)
	}); ok {
		st, err = e.statsContext(ctx)
	} else {
		st, err = next.Stats()
	}
	if err != nil || st.HandshakeAgeSec < 0 {
		return amneziawg.ErrProbe
	}
	return nil
}

func (m *vpnManager) start(ctx context.Context, doc *config.Document, sn config.StoredNode, restore bool) error {
	cfg := amneziawg.ToNodeConfig(sn.Endpoint, sn.Secret)
	cfg.Restore = restore
	cfg.IgnoredOptions = len(sn.Warnings) > 0
	next := m.engine
	switching := m.up != ""
	if switching {
		i := findNode(doc, m.up)
		factory, ok := m.engine.(candidateFactory)
		if i < 0 || !ok && !m.auto {
			return errors.New("cannot isolate the candidate")
		}
		old := doc.Nodes[i]
		if amneziawg.SameClient(old.Secret.PrivateKey, cfg.PrivateKey) {
			return errors.New("same client identity: disconnect first")
		}
		if !m.auto {
			next = factory.Candidate()
			if next == nil || next == m.engine || tunnelEngineKind(next) != m.kind.Load() {
				return errors.New("cannot isolate the candidate")
			}
		}
	}
	var oldName, reason string
	if ie, ok := m.engine.(vpn.InterfaceEngine); switching && ok {
		oldName = ie.TunName()
	}
	// Restores publish the route immediately while the handshake retries.
	// Single owner until cleanup. Readers continue using the selected
	// engine. Reacquiring mu and checking ctx is the commit boundary.
	m.mu.Unlock()
	var err error
	if m.auto {
		next, reason, err = automaticStart(ctx, cfg, oldName)
	} else {
		err = startEngine(ctx, next, cfg)
	}
	if err == nil && next != nil && ctx.Err() == nil && (!restore || m.auto && reason == "") {
		err = checkCandidate(ctx, next)
	}
	m.mu.Lock()
	if next == nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	if ctx.Err() != nil {
		_ = next.Down()
		return ctx.Err()
	}
	if err != nil {
		_ = next.Down()
		if errors.Is(err, amneziawg.ErrProbe) {
			return err
		}
		return errors.New("cannot start tunnel: check profile and network")
	}
	committed := false
	defer func() {
		if !committed {
			_ = next.Down()
		}
	}()
	// Leave unsupported families to the unreachable table. A non-nil
	// empty slice means no routes, unlike an omitted AllowedIPs.
	allowed := cfg.AllowedIPs
	if cfg.OtherAddress == "" {
		allowed = []string{}
		if len(cfg.AllowedIPs) == 0 {
			cfg.AllowedIPs = []string{"0.0.0.0/0", "::/0"}
		}
		for _, prefix := range cfg.AllowedIPs {
			if strings.Contains(prefix, ":") == strings.Contains(cfg.Address, ":") {
				allowed = append(allowed, prefix)
			}
		}
	}
	rollback, err := m.routeCandidate(next, allowed)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(err, rollback())
	}
	if err := m.store.Update(func(d *config.Document) error {
		i := findNode(d, sn.ID)
		if i < 0 || d.Settings.ActiveNodeID != doc.Settings.ActiveNodeID ||
			amneziawg.ProfileID(d.Nodes[i].Endpoint, d.Nodes[i].Secret) != amneziawg.ProfileID(sn.Endpoint, sn.Secret) {
			return errors.New("selection changed")
		}
		d.Settings.ActiveNodeID = sn.ID
		return nil
	}); err != nil {
		return routeFailure(rollback, "cannot save tunnel selection")
	}
	previous := m.engine
	m.engine = next
	m.kind.Store(tunnelEngineKind(next))
	m.fallback = reason
	m.cancelRestore()
	m.previous = m.up
	m.setUp(sn.ID)
	if _, ok := next.(interface{ Present() bool }); ok {
		go m.watchLink(next)
	}
	m.upNets = connectionNetworks(next, allowed)
	committed = true
	if switching {
		_ = previous.Down()
	}
	return nil
}

// A failed switch must restore old routes before closing the candidate.
// Its private routes disappear with the candidate interface.
func (m *vpnManager) routeCandidate(next vpn.Engine, allowed []string) (func() error, error) {
	ie, ok := next.(vpn.InterfaceEngine)
	if !ok || m.router == nil {
		return func() error { return nil }, nil
	}
	dev := ie.TunName()
	if dev == "" {
		return nil, errors.New("missing tunnel interface")
	}
	oldEngine, routed := m.engine.(vpn.InterfaceEngine)
	if m.up == "" || !routed {
		if err := m.router.Up(dev, allowed); err != nil {
			return nil, routeFailure(m.router.Down, "cannot install tunnel routes")
		}
		return m.router.Down, nil
	}
	old := oldEngine.TunName()
	router, ok := m.router.(liveRouter)
	if !ok || old == dev || old == "" || m.router.Verify() != nil {
		return nil, errors.New("cannot switch routes safely")
	}
	rollback := func() error { return router.Replace(old, m.upNets) }
	if err := router.Replace(dev, allowed); err != nil {
		return nil, routeFailure(rollback, "cannot switch tunnel routes")
	}
	return rollback, nil
}

func startEngine(ctx context.Context, e vpn.Engine, cfg vpn.NodeConfig) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if engine, ok := e.(interface {
		UpContext(context.Context, vpn.NodeConfig) error
	}); ok {
		return engine.UpContext(ctx, cfg)
	}
	return e.Up(cfg)
}

func routeFailure(rollback func() error, reason string) error {
	// One retry handles a transient command failure during compensation.
	for range 2 {
		if rollback() == nil {
			return errors.New(reason)
		}
	}
	return errors.New("cannot restore tunnel routes")
}

const statsUnavailable = "cannot read tunnel statistics"

var errInterfaceLost = errors.New("tunnel interface lost")

type panelSample struct {
	ready   chan struct{}
	started time.Time
	stats   vpn.Stats
	err     error
}

// Called with mu held, before loading the document. setUp detaches the
// sample (including any in-flight read) even when the name is reused.
func (m *vpnManager) panelLocked() {
	for m.up != "" {
		p := m.panel
		if p != nil && p.ready != nil {
			ready := p.ready
			m.mu.Unlock()
			<-ready
			m.mu.Lock()
			// Share even a timeout with its waiters. A new generation
			// must always read its own sample.
			if m.panel != p {
				continue
			}
		} else if p == nil || time.Since(p.started) >= time.Second {
			p = &panelSample{ready: make(chan struct{}), started: time.Now()}
			m.panel = p
			e := m.engine
			m.mu.Unlock()
			stats, err := e.Stats()
			m.mu.Lock()
			p.stats, p.err = stats, err
			close(p.ready)
			p.ready = nil
			if m.panel != p {
				continue
			}
		}
		if e, ok := m.engine.(interface{ Present() bool }); ok && !e.Present() {
			p.err = errInterfaceLost
		}
		if p.err == nil && p.stats.HandshakeAgeSec >= 0 && !p.stats.DataConfirmed {
			if e, ok := m.engine.(interface{ DataConfirmed() bool }); ok {
				p.stats.DataConfirmed = e.DataConfirmed()
			}
		}
		return
	}
}

func (m *vpnManager) Status(id string) (core.NodeStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.panelLocked()
	doc, err := m.store.Load()
	if err != nil {
		return core.NodeStatus{}, err
	}
	if findNode(doc, id) < 0 {
		return core.NodeStatus{}, core.ErrNodeNotFound
	}
	return m.statusLocked(doc, id), nil
}

// Take one snapshot so a concurrent switch cannot produce two active rows.
func (m *vpnManager) NodesWithStatus() ([]core.NodeWithStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.panelLocked()
	d, err := m.store.Load()
	if err != nil {
		return nil, err
	}
	out := make([]core.NodeWithStatus, 0, len(d.Nodes))
	for _, n := range d.Nodes {
		st := m.statusLocked(d, n.ID)
		out = append(out, core.NodeWithStatus{Node: n.Public(), Status: &st})
	}
	return out, nil
}

func (m *vpnManager) statusLocked(doc *config.Document, id string) core.NodeStatus {
	st := core.NodeStatus{
		NodeID: id, Active: m.up == id, HandshakeAgeSec: -1,
		Restoring: doc.Settings.ActiveNodeID == id && m.up != id,
		LastError: m.failures[id],
	}
	if st.LastError == setupRefusal && (m.up == "" || m.panel.err != nil || m.panel.stats.HandshakeAgeSec < 0) {
		st.LastError = ""
	}
	if a := m.pending; a != nil && !a.restore && a.id == id {
		st.AttemptID = a.token
		st.LastError = ""
	}
	if m.up == id {
		s := m.panel.stats
		if m.panel.err == errInterfaceLost {
			st.Active = false
			st.Restoring = doc.Settings.ActiveNodeID == id
			st.LastError = errInterfaceLost.Error()
			return st
		}
		if m.auto {
			st.Driver = "module"
			if m.fallback != "" {
				st.Driver = "go"
				st.Fallback = m.fallback
			}
		}
		st.DNSWarning = s.DNSWarning
		if m.panel.err != nil {
			st.LastError = statsUnavailable
			return st
		}
		st.DataConfirmed = s.DataConfirmed
		if !s.DataConfirmed && findNode(doc, m.previous) >= 0 {
			st.PreviousID = m.previous
		}
		st.HandshakeAgeSec = s.HandshakeAgeSec
		st.RxBytes = s.RxBytes
		st.TxBytes = s.TxBytes
	}
	return st
}

// setUp records which node is up; m.mu is held.
func (m *vpnManager) setUp(id string) {
	m.panel = nil
	for node, msg := range m.failures {
		if msg == setupRefusal {
			delete(m.failures, node)
		}
	}
	m.up = id
	key := ""
	if id != "" {
		m.upSeq++
		key = fmt.Sprintf("%s#%d", id, m.upSeq)
	}
	m.key.Store(key)
}

// upKey names the tunnel that is up now, differently each time one comes up;
// empty when none is. It does not take m.mu: bringing a node up holds that for
// as long as the name of its server takes to resolve, and the live stream
// must not wait for it.
func (m *vpnManager) upKey() string {
	key, _ := m.key.Load().(string)
	return key
}

// activeDialer returns the active tunnel's dialer (nil if down or kernel engine).
func (m *vpnManager) activeDialer() vpn.Dialer {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.up == "" {
		return nil
	}
	d, err := m.engine.Dialer()
	if err != nil {
		return nil
	}
	return d
}

// activeTunName returns the OS interface name of the active kernel tunnel, or ""
// when down, when the userspace engine is in use (it has a Dialer instead), or
// when no node is active. Lets the system manager verify egress on OpenWrt where
// there is no Dialer to probe through.
func (m *vpnManager) activeTunName() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.up == "" {
		return ""
	}
	ie, ok := m.engine.(vpn.InterfaceEngine)
	if !ok {
		return ""
	}
	return ie.TunName()
}

// ensureRules puts the tunnel's routing rules in place, whatever the engine.
// A userspace engine has no interface to send marked traffic into, so its
// table stays empty and the refusal answers: without the rules, traffic of a
// rule "through the connection" was marked and left directly by the uplink.
func (m *vpnManager) ensureRules() error {
	if m.router == nil {
		return nil
	}
	return m.router.Ensure()
}

// verifyRules checks on the device that the tunnel's routing is in place,
// whatever the engine: ensureRules puts it in place for any.
func (m *vpnManager) verifyRules() error {
	if m.router == nil {
		return nil
	}
	return m.router.Verify()
}

// errNoInterface: a userspace engine has no interface the kernel could route
// the devices' traffic into, so rules through the connection cannot work.
var errNoInterface = errors.New("openwrt: the connection runs as a program without a kernel interface, so the devices' traffic cannot be sent into it")

// routingRefusal is why rules through the connection cannot work with this
// engine at all, or nil.
func (m *vpnManager) routingRefusal() error {
	if m.kind.Load() != core.TunnelEngineKernel {
		return errNoInterface
	}
	return nil
}

// rulesConnection describes the connection rules "through the connection"
// use: the one running, or the one chosen and being brought back.
func (m *vpnManager) rulesConnection() core.RulesConnection {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.panelLocked()
	c := core.RulesConnection{State: core.ConnectionNone, HandshakeAgeSec: -1}
	doc, err := m.store.Load()
	if err != nil {
		c.Detail = err.Error()
		return c
	}
	id := doc.Settings.ActiveNodeID
	if m.up != "" {
		id = m.up
	}
	if id == "" {
		return c
	}
	c.NodeID, c.State = id, core.ConnectionDown
	for _, n := range doc.Nodes {
		if n.ID == id {
			c.Name = n.Name
		}
	}
	if m.up != id {
		return c
	}
	// Running. Whether it carries traffic is the kernel's answer per rule
	// and the handshake's age here, not a verdict of the panel's.
	if m.panel.err == errInterfaceLost {
		return c
	}
	c.State, c.Networks = core.ConnectionUp, m.upNets
	if m.panel.err != nil {
		c.Detail = statsUnavailable
		return c
	}
	c.HandshakeAgeSec = int64(m.panel.stats.HandshakeAgeSec)
	return c
}

// Read device and profile together so the probe cannot mix two sessions.
func (m *vpnManager) probeConnection() (string, string, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ie, ok := m.engine.(vpn.InterfaceEngine)
	if !ok || m.up == "" {
		return "", "", ""
	}
	var name string
	if d, err := m.store.Load(); err == nil {
		if i := findNode(d, m.up); i >= 0 {
			name = d.Nodes[i].Name
		}
	}
	return ie.TunName(), m.up, name
}

// connectionNetworks are the networks a kernel connection's table holds, as
// tunnelRouter.Up writes them (two halves become a default route). A
// userspace engine routes nothing.
func connectionNetworks(engine vpn.Engine, allowed []string) []string {
	if _, ok := engine.(vpn.InterfaceEngine); !ok {
		return nil
	}
	if allowed == nil {
		allowed = []string{"0.0.0.0/0", "::/0"}
	}
	prefixes, _ := tunnelPrefixes(allowed)
	out := make([]string, 0, len(prefixes))
	for _, p := range prefixes {
		out = append(out, p.String())
	}
	return out
}

func (m *vpnManager) unroute() {
	if m.router != nil {
		_ = m.router.Down()
	}
}

// Restore brings back what a restart loses: the rules (so traffic marked for
// the tunnel is refused rather than leaking while nothing is up) and the node
// that was active. Without it the tunnel silently stayed down after any
// restart of the service, including the one procd makes after a network
// reload (D-107).
//
// The rules go in now; the node comes up in the background, retrying until it
// does: at boot the server's name may not resolve yet, and the panel should
// not wait for it to start serving.
func (m *vpnManager) Restore() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var err error
	if m.auto && m.up == "" && m.pending == nil {
		err = CleanupModules()
	}
	if e := m.ensureRules(); e != nil {
		err = fmt.Errorf("openwrt: tunnel rules: %w", e)
	}
	doc, lerr := m.store.Load()
	if lerr != nil {
		return errors.Join(err, lerr)
	}
	if id := doc.Settings.ActiveNodeID; id != "" {
		if findNode(doc, id) < 0 {
			return errors.Join(err, m.store.Update(func(d *config.Document) error { clearMissing(d); return nil }))
		}
		if m.up == "" && m.retryID != id {
			m.cancelRestore()
			m.retryID = id
			m.cancelRetry = make(chan struct{})
			go m.bringBack(id, m.cancelRetry)
		}
	}
	return err
}

func (m *vpnManager) cancelRestore() {
	if m.cancelRetry != nil {
		close(m.cancelRetry)
		m.cancelRetry = nil
		m.retryID = ""
	}
}

// bringBack activates id until it is up, or until somebody chose otherwise:
// another node activated, or this one removed or deactivated. The choice is
// checked under the same lock activation takes, so a node the person
// activates meanwhile is never torn down to bring back the old one.
func (m *vpnManager) bringBack(id string, cancel <-chan struct{}) {
	for n := 0; ; n++ {
		done, _ := m.bringBackOnce(id)
		if done {
			return
		}
		delay := m.retryDelay(n)
		log.Printf("tunnel: retrying in %s", delay)
		select {
		case <-cancel:
			return
		case <-time.After(delay):
		}
	}
}

func (m *vpnManager) retryDelay(n int) time.Duration {
	return min(m.retry, time.Second<<min(n, 5))
}

func (m *vpnManager) bringBackOnce(id string) (done bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	doc, err := m.store.Load()
	if err != nil {
		return false, err
	}
	if m.up != "" || doc.Settings.ActiveNodeID != id {
		return true, nil
	}
	if m.manualWaiters > 0 {
		return false, nil
	}
	if err := m.activateLocked(context.Background(), id, true); err != nil {
		return false, err
	}
	return true, nil
}
