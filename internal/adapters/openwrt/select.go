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

func automaticStart(ctx context.Context, c vpn.NodeConfig, old string) (vpn.Engine, string, error) {
	dialer := &net.Dialer{Control: markSocket(vpn.BypassMark)}
	resolver := &net.Resolver{PreferGo: true, Dial: dialer.DialContext}
	c, err := resolveServer(ctx, c, resolver.LookupNetIP)
	if err != nil {
		return nil, "", err
	}
	name := "awg0"
	if old == name {
		name = "vbawg1"
	}
	e, reason, err := tryModule(ctx, c, name)
	if e != nil || err != nil {
		return e, reason, err
	}
	if ctx.Err() != nil {
		return nil, "", ctx.Err()
	}
	// Do not commit a replacement after a partially configured candidate.
	if reason == "setup" || reason == "configuration" {
		if old != "" {
			return nil, "", replacementError(reason, newSysProbe().kernelTUN().Available)
		}
		reason = "setup"
	}
	e, _ = chooseEngine(newSysProbe())
	if old != "" {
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
	m.cancelRestore()
	if pending := m.pending; pending != nil {
		pending.cancel()
		m.mu.Unlock()
		<-pending.done
		m.mu.Lock()
	}
	if m.up != "" {
		_ = m.engine.Down()
		m.setUp("")
	}
}

// A removed module link drops its own routes. Keep the refusal rules and
// retry only the still-selected node, under the usual manual-selection gate.
func (m *vpnManager) watchLink(e vpn.Engine) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for range ticker.C {
		m.mu.Lock()
		if m.closed || m.engine != e || m.up == "" {
			m.mu.Unlock()
			return
		}
		if m.pending == nil && !e.(interface{ Present() bool }).Present() {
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
