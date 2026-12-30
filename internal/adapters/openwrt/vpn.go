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
	"net"
	"net/netip"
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
	LoadSelection() (*config.Document, error)
	Load() (*config.Document, error)
	Update(func(*config.Document) error) error
}

// A manager is a stable view of one slot. Both views serialize changes
// under the same lock, but release it during handshake and stats reads.
type vpnManager struct {
	initial map[string]string // Only the first start in this transition, consumed under mu.
	*vpnShared
	*tunnelSlot
}

type vpnShared struct {
	pair          *pairPolicy
	mu            sync.Mutex
	store         profileStore
	checkSnapshot func() error
	snapshot      func() (appliedState, error)
	auto, closed  bool
	slots         [2]tunnelSlot
}

type tunnelSlot struct {
	trialFailed func()

	pairProfile string
	paused      bool

	fallback string
	pending  *attempt
	engine   vpn.Engine
	kind     atomic.Value // stable interface mode for non-blocking system snapshots
	failures map[string]string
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
	shared := &vpnShared{store: store}
	for i := range shared.slots {
		shared.slots[i].failures = make(map[string]string)
		shared.slots[i].retry = 30 * time.Second
	}
	m := &vpnManager{nil, shared, &shared.slots[0]}
	m.engine = engine
	m.kind.Store(tunnelEngineKind(engine))
	return m
}

func (m *vpnManager) secondary() bool {
	return m.tunnelSlot == &m.slots[1]
}

func (m *vpnManager) other() *vpnManager {
	if m.secondary() {
		return &vpnManager{m.initial, m.vpnShared, &m.slots[0]}
	}
	return &vpnManager{m.initial, m.vpnShared, &m.slots[1]}
}

func (m *vpnManager) selection(d *config.Document) *string {
	if m.pair != nil && m.pair.applied {
		return &m.pair.exits[m.slotNumber()].profile
	}
	if m.secondary() {
		return &d.Settings.SecondNodeID
	}
	return &d.Settings.ActiveNodeID
}

// Check both saved and in-flight selections while holding mu. Recheck
// before committing, since start releases the lock.
func (m *vpnManager) available(d *config.Document, sn config.StoredNode) error {
	peer := m.other()
	ids := []string{*peer.selection(d), peer.up, peer.retryID}
	if peer.pending != nil {
		ids = append(ids, peer.pending.id)
	}
	for _, id := range ids {
		if id == "" {
			continue
		}
		i := findNode(d, id)
		if i < 0 && m.pair != nil && peer.up != id && peer.pending == nil && id != sn.ID {
			continue
		}
		if i < 0 || id == sn.ID || amneziawg.SameClient(d.Nodes[i].Secret.PrivateKey, sn.Secret.PrivateKey) {
			return errors.New("profile or client already reserved")
		}
	}
	return nil
}

func (m *vpnManager) ImportConfig(name string, raw []byte) ([]core.Node, error) {
	node, sec, err := amneziawg.Parse(name, raw)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	err = m.store.Update(func(doc *config.Document) error {
		if m.pair == nil {
			clearMissing(doc)
		}
		for idx, n := range doc.Nodes {
			if amneziawg.ProfileID(n.Endpoint, n.Secret) == node.ID {
				if name != "" {
					return core.ErrNodeNameConflict
				}
				if m.pair != nil {
					return core.ErrMultipleExits
				}
				node.ID = n.ID
				if n.Name != "" {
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
	if errors.Is(err, core.ErrNodeNameConflict) {
		return nil, err
	}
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

func (m *vpnManager) RenameNode(id, expected, name string) error {
	return m.store.Update(func(d *config.Document) error {
		i := findNode(d, id)
		if i < 0 {
			return core.ErrNodeNotFound
		}
		if d.Nodes[i].Name != expected {
			return core.ErrNodeNameConflict
		}
		d.Nodes[i].Name = name
		return nil
	})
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
	if m.pair != nil && (!remove || m.snapshot == nil) {
		return core.ErrMultipleExits
	}
	if err := m.store.Update(func(d *config.Document) error {
		if remove && m.pair != nil {
			st, err := m.snapshot()
			if err != nil || !st.paired() || id == st.ActiveNodeID || id == st.SecondNodeID ||
				id == d.Settings.ActiveNodeID || id == d.Settings.SecondNodeID || id == *m.selection(d) || id == *m.other().selection(d) {
				return core.ErrMultipleExits
			}
			for _, r := range slices.Concat(d.Routes, st.Rules) {
				if r.ExitNodeID == id {
					return core.ErrMultipleExits
				}
			}
		} else if remove {
			if err := m.singleExit(d); err != nil {
				return err
			}
		}
		idx := findNode(d, id)
		if idx < 0 && remove {
			return core.ErrNodeNotFound
		}
		if remove {
			d.Nodes = slices.Delete(d.Nodes, idx, idx+1)
		}
		if selected := m.selection(d); *selected == id {
			*selected = ""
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
	if m.pair != nil {
		return core.ErrMultipleExits
	}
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

func (m *vpnManager) CheckBackup(d *config.Document) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.singleExit(d)
}

func (m *vpnManager) singleExit(doc *config.Document) error {
	// Keep legacy operations separate from internal pair restoration.
	peer := m.other()
	if m.pair != nil || m.secondary() || peer.up != "" || peer.pending != nil || peer.retryID != "" {
		return core.ErrMultipleExits
	}
	if err := doc.SingleExit(); err != nil {
		return err
	}
	if m.checkSnapshot != nil {
		return m.checkSnapshot()
	}
	return nil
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
	if err := m.pairSelection(doc, id, restore); err != nil {
		return err
	}
	idx := findNode(doc, id)
	if idx < 0 {
		return core.ErrNodeNotFound
	}
	sn := doc.Nodes[idx]
	if err := m.available(doc, sn); err != nil {
		return err
	}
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
		if m.pair != nil && errors.Is(err, amneziawg.ErrProbe) {
			m.failures[id] = silentServer
		} else {
			m.failures[id] = err.Error()
		}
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
	if endpoint := m.initial[sn.ID]; endpoint != "" {
		cfg.Endpoint = endpoint
		delete(m.initial, sn.ID)
	}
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
	var reason string
	plan, err := m.planEngine(doc.Settings.SecondNodeID != "")
	if err != nil {
		return err
	}
	// Restores publish the route immediately while the handshake retries.
	// Single owner until cleanup. Readers continue using the selected
	// engine. Reacquiring mu and checking ctx is the commit boundary.
	m.mu.Unlock()
	if m.auto {
		next, reason, err = automaticStart(ctx, cfg, plan)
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
	if m.pair != nil {
		if err := m.commitPair(ctx, sn, next, allowed); err != nil {
			return err
		}
	} else if err := m.commitSingle(ctx, doc, sn, next, allowed); err != nil {
		return err
	}
	previous := m.engine
	m.engine = next
	m.kind.Store(tunnelEngineKind(next))
	m.fallback = reason
	m.cancelRestore()
	m.previous = m.up
	m.setUp(sn.ID)
	if _, ok := next.(interface{ Present() bool }); ok {
		go m.watchLink(next, m.upSeq, net.InterfaceByIndex)
	}
	m.upNets = connectionNetworks(next, allowed)
	committed = true
	if switching {
		_ = previous.Down()
	}
	return nil
}

func (m *vpnManager) commitSingle(ctx context.Context, doc *config.Document, sn config.StoredNode, next vpn.Engine, allowed []string) error {
	rollback, err := m.routeCandidate(next, allowed)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(err, rollback())
	}
	if err := m.store.Update(func(d *config.Document) error {
		if err := m.singleExit(d); err != nil {
			return err
		}
		i := findNode(d, sn.ID)
		if i < 0 || *m.selection(d) != *m.selection(doc) ||
			amneziawg.ProfileID(d.Nodes[i].Endpoint, d.Nodes[i].Secret) != amneziawg.ProfileID(sn.Endpoint, sn.Secret) {
			return errors.New("selection changed")
		}
		if err := m.available(d, sn); err != nil {
			return err
		}
		*m.selection(d) = sn.ID
		return nil
	}); err != nil {
		return routeFailure(rollback, "cannot save tunnel selection")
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
	if r, ok := m.router.(*tunnelRouter); ok {
		if err := m.inspectLinks(r, dev); err != nil {
			return nil, err
		}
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
	if m.pair != nil && m.pair.exits[1].profile == id {
		m = m.other()
	}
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
	for peer := m.other(); m.pair != nil; {
		seq := m.upSeq
		peer.panelLocked()
		if seq == m.upSeq {
			break
		}
		m.panelLocked()
	}
	d, err := m.store.Load()
	if err != nil {
		return nil, err
	}
	out := make([]core.NodeWithStatus, 0, len(d.Nodes))
	for _, n := range d.Nodes {
		slot := m
		if m.pair != nil && m.pair.exits[1].profile == n.ID {
			slot = m.other()
		}
		st := slot.statusLocked(d, n.ID)
		out = append(out, core.NodeWithStatus{Node: n.Public(), Status: &st})
	}
	return out, nil
}

func (m *vpnManager) statusLocked(doc *config.Document, id string) core.NodeStatus {
	st := core.NodeStatus{
		NodeID: id, Active: m.up == id, HandshakeAgeSec: -1,
		Restoring: *m.selection(doc) == id && m.up != id,
		LastError: m.failures[id],
	}
	if m.pair != nil && m.up == id && m.pair.exits[m.slotNumber()].conflict {
		st.Active, st.Restoring, st.LastError = false, true, errPairConflict.Error()
		return st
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
			st.Restoring = *m.selection(doc) == id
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
		if _, routed := m.engine.(vpn.InterfaceEngine); routed && s.HandshakeAgeSec >= 0 && st.LastError == "" && profileStamp(doc, id) == id {
			st.IPv6Unavailable = missingIPv6(doc.Nodes[findNode(doc, id)].Secret)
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
	id := *m.selection(doc)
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
	peer := m.other()
	idle := m.up == "" && m.pending == nil && peer.up == "" && peer.pending == nil
	if m.pair != nil {
		return core.ErrMultipleExits
	}
	if m.auto && !m.secondary() && idle {
		err = CleanupModules()
	}
	if e := m.ensureRules(); e != nil {
		err = fmt.Errorf("openwrt: tunnel rules: %w", e)
	}
	doc, lerr := m.store.Load()
	if lerr != nil {
		return errors.Join(err, lerr)
	}
	if e := m.singleExit(doc); e != nil {
		return errors.Join(err, e)
	}
	if id := *m.selection(doc); id != "" {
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
		done, _ := m.retryOnce(id, cancel)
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

func (m *vpnManager) bringBackOnce(id string) (bool, error) {
	return m.retryOnce(id, nil)
}

func (m *vpnManager) retryOnce(id string, generation <-chan struct{}) (done bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || generation != nil && m.cancelRetry != generation {
		return true, nil
	}
	doc, err := m.store.LoadSelection()
	if err != nil {
		return false, err
	}
	if m.up != "" || *m.selection(doc) != id {
		if generation != nil {
			m.cancelRestore()
		}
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

// Validate the previous generation before replacing its routes. During a
// mode change the second name must also be free or owned by the other slot.
func (m *vpnManager) inspectLinks(r *tunnelRouter, candidate string) error {
	p := pairPolicy{tunnelRouter: r}
	for i, s := range []*vpnManager{m, m.other()} {
		if s.up == "" {
			continue
		}
		e, ok := s.engine.(vpn.InterfaceEngine)
		if !ok {
			return errInterfaceLost
		}
		if owner, ok := e.(interface{ Present() bool }); ok && !owner.Present() {
			return errInterfaceLost
		}
		x := &p.exits[i]
		dev, err := net.InterfaceByName(e.TunName())
		if err != nil || dev.Flags&net.FlagUp == 0 {
			return errInterfaceLost
		}
		x.index, x.dev = dev.Index, dev.Name
		x.routes, _ = tunnelPrefixes(s.upNets)
		x.seen = map[netip.Prefix]bool{}
	}
	if candidate == "" {
		for _, name := range []string{"awg0", "vbawg1"} {
			if _, err := net.InterfaceByName(name); err == nil && p.exits[0].dev != name && p.exits[1].dev != name {
				return errPairConflict
			}
		}
	}
	for _, family := range p.families() {
		if _, err := p.inspect(family); err != nil {
			return err
		}
	}
	return nil
}

// Omitted AllowedIPs means both defaults. An explicit list limits families.
func missingIPv6(s config.NodeSecret) bool {
	if !strings.Contains(s.Address, ":") && !strings.Contains(s.OtherAddress, ":") {
		return true
	}
	return len(s.AllowedIPs) > 0 && !slices.ContainsFunc(s.AllowedIPs, func(network string) bool {
		return strings.Contains(network, ":")
	})
}
