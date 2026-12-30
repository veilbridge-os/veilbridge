package openwrt

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/vpn"
	"github.com/veilbridge-os/veilbridge/internal/vpn/amneziawg"
)

type lookupFunc func(context.Context, string, string) ([]netip.Addr, error)

func resolveServer(ctx context.Context, c vpn.NodeConfig, lookup lookupFunc) (vpn.NodeConfig, error) {
	if err := amneziawg.Validate(c); err != nil {
		return c, err
	}
	host, port, _ := net.SplitHostPort(c.Endpoint)
	if net.ParseIP(host) != nil {
		return c, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ips, err := lookup(ctx, "ip", host)
	if ctx.Err() != nil {
		return c, ctx.Err()
	}
	if err != nil || len(ips) == 0 {
		return c, errors.New("cannot resolve Endpoint")
	}
	var best netip.Addr
	for _, ip := range ips {
		ip = ip.Unmap()
		if !ip.IsValid() || ip.IsUnspecified() || ip.IsMulticast() || ip.Zone() != "" {
			continue
		}
		if !best.IsValid() || ip.Is4() {
			best = ip
		}
		if ip.Is4() {
			break
		}
	}
	if !best.IsValid() {
		return c, errors.New("cannot resolve Endpoint")
	}
	c.Endpoint = net.JoinHostPort(best.String(), port)
	return c, amneziawg.Validate(c)
}

const setupRefusal = "module setup failed: disconnect the active tunnel first"

// Only the module-specific configuration step is bypassed by Go.
// Shared link setup can fail again after disconnecting the working tunnel.
func replacementError(reason string, tun bool) error {
	if !tun {
		return errors.New("cannot replace routed tunnel without TUN")
	}
	if reason == "configuration" {
		return errors.New(setupRefusal)
	}
	return errors.New("cannot start tunnel: check profile and network")
}

type enginePlan struct {
	name                  string
	replacing, moduleOnly bool
}

// A single exit can borrow the idle interface to test a replacement.
// A persistent pair must use the module on both sides, even on restore.
func (m *vpnManager) planEngine(pair bool) (enginePlan, error) {
	peer := m.other()
	if m.pair != nil {
		if !m.auto || m.up != "" || peer.up != "" && peer.fallback != "" {
			return enginePlan{}, errPairConflict
		}
		name := [2]string{"awg0", "vbawg1"}[m.slotNumber()]
		return enginePlan{name: name, moduleOnly: true}, nil
	}
	if peer.pending != nil || m.up != "" && peer.up != "" {
		return enginePlan{}, errors.New("no spare tunnel interface")
	}
	plan := enginePlan{
		name:       "awg0",
		moduleOnly: pair || m.secondary() || peer.up != "" || peer.retryID != "",
	}
	if plan.moduleOnly && (!m.auto || peer.up != "" && peer.fallback != "") {
		return enginePlan{}, errors.New("two tunnels require the module")
	}
	active := m
	if peer.up != "" {
		active = peer
	}
	if active.up == "" {
		return plan, nil
	}
	ie, ok := active.engine.(vpn.InterfaceEngine)
	if !ok {
		if plan.moduleOnly {
			return enginePlan{}, errors.New("missing module interface")
		}
		return plan, nil
	}
	plan.replacing = active == m
	switch ie.TunName() {
	case "awg0":
		plan.name = "vbawg1"
	case "vbawg1":
		// The primary can be on either interface after a successful switch.
	default:
		if m.auto {
			return enginePlan{}, errors.New("unknown tunnel interface")
		}
	}
	return plan, nil
}

var serverDialer = net.Dialer{Control: markSocket(vpn.BypassMark)}
var serverLookup = (&net.Resolver{PreferGo: true, Dial: serverDialer.DialContext}).LookupNetIP

func automaticStart(ctx context.Context, c vpn.NodeConfig, plan enginePlan) (vpn.Engine, string, error) {
	c, err := resolveServer(ctx, c, serverLookup)
	if err != nil {
		return nil, "", err
	}
	return startResolved(ctx, c, plan, tryModule)
}

type moduleStart func(context.Context, vpn.NodeConfig, string) (vpn.Engine, string, error)

func startResolved(ctx context.Context, c vpn.NodeConfig, plan enginePlan, module moduleStart) (vpn.Engine, string, error) {
	name := plan.name
	e, reason, err := module(ctx, c, name)
	if e != nil || err != nil {
		return e, reason, err
	}
	if ctx.Err() != nil {
		return nil, "", ctx.Err()
	}
	if plan.moduleOnly {
		return nil, "", errors.New("two tunnels require the module")
	}
	// Do not commit a replacement after a partially configured candidate.
	if reason == "setup" || reason == "configuration" {
		if plan.replacing {
			return nil, "", replacementError(reason, newSysProbe().kernelTUN().Available)
		}
		reason = "setup"
	}
	e, _ = chooseEngine(newSysProbe())
	if plan.replacing {
		if _, ok := e.(vpn.InterfaceEngine); !ok {
			return nil, "", errors.New("cannot replace routed tunnel without TUN")
		}
		if name == "vbawg1" {
			e = e.(candidateFactory).Candidate()
		}
	} else if _, ok := e.(vpn.InterfaceEngine); !ok {
		reason = "tun"
	}
	return e, reason, startEngine(ctx, e, c)
}

// Shutdown preserves the selected node and the refusal rules.
func (a *Adapter) Shutdown() {
	m := a.vpn
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	peer := m.other()
	if peer.pending != nil {
		peer.pending.cancel()
	}
	m.shutdownLocked()
	peer.shutdownLocked()
}

func (m *vpnManager) shutdownLocked() error {
	m.cancelRestore()
	if pending := m.pending; pending != nil {
		pending.cancel()
		m.mu.Unlock()
		<-pending.done
		m.mu.Lock()
	}
	if m.up != "" {
		err := errors.Join(m.closePairExit(), m.engine.Down())
		m.setUp("")
		return err
	}
	return nil
}

const silentServer = "server not responding"

type activity struct {
	last  vpn.Stats
	since time.Time
	sent  time.Time
}

// An idle peer owes us no traffic. Allow several keepalive/handshake
// intervals while outbound data continues without any receive progress.
func (a *activity) silent(now time.Time, s vpn.Stats) bool {
	if a.since.IsZero() || s.RxBytes != a.last.RxBytes || now.Sub(a.sent) > 5*time.Second {
		a.since = now
	}
	sending := s.TxBytes > a.last.TxBytes
	if sending {
		a.sent = now
	}
	a.last = s
	return sending && s.HandshakeAgeSec >= 35 && now.Sub(a.since) >= 35*time.Second
}

func (e pairExit) addressed(dev *net.Interface) bool {
	addrs, err := dev.Addrs()
	if err != nil {
		return false
	}
	return e.hasAddresses(addrs)
}

func (e pairExit) hasAddresses(addrs []net.Addr) bool {
	for _, want := range e.addresses {
		prefix, _ := netip.ParsePrefix(want)
		if host, err := netip.ParseAddr(want); err == nil {
			prefix = netip.PrefixFrom(host, host.BitLen())
		}
		found := want == ""
		for _, addr := range addrs {
			actual, err := netip.ParsePrefix(addr.String())
			found = found || err == nil && actual == prefix
		}
		if !found {
			return false
		}
	}
	return true
}

func (m *vpnManager) watchLink(e vpn.Engine, generation int, lookup func(int) (*net.Interface, error)) {
	var traffic activity
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for range ticker.C {
		m.mu.Lock()
		if m.closed || m.upSeq != generation || m.engine != e || m.up == "" {
			m.mu.Unlock()
			return
		}
		present := e.(interface{ Present() bool }).Present()
		if present && m.pair != nil {
			exit := m.pair.exits[m.slotNumber()]
			dev, err := lookup(exit.index)
			present = err == nil && dev.Flags&net.FlagUp != 0 && m.stillSelected() && exit.addressed(dev)
			stats, err := e.Stats()
			if present && err == nil {
				stats.TxBytes, err = forwarded(m.slotNumber())
			}
			if present && err == nil && traffic.silent(time.Now(), stats) {
				m.failures[m.up] = silentServer
				present = false
			}
		}
		if m.pending == nil && !present {
			if m.trialFailed != nil {
				go m.trialFailed()
			}
			_ = m.closePairExit()
			id := m.up
			_ = e.Down()
			m.setUp("")
			m.upNets = nil
			m.retryID = id
			m.cancelRetry = make(chan struct{})
			go m.bringBack(id, m.cancelRetry)
			m.mu.Unlock()
			return
		}
		m.mu.Unlock()
	}
}
