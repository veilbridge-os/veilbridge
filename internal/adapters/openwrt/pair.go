package openwrt

import (
	"context"
	"errors"
	"net"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/config"
	"github.com/veilbridge-os/veilbridge/internal/core"
	"github.com/veilbridge-os/veilbridge/internal/vpn"
	"github.com/veilbridge-os/veilbridge/internal/vpn/amneziawg"
)

func (m *vpnManager) slotNumber() int {
	if m.secondary() {
		return 1
	}
	return 0
}

// Internal only. The caller provides a fixed, already classified policy.
// No legacy restore, public activation or snapshot writer enters this path.
func (m *vpnManager) restorePair(p *pairPolicy) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.secondary() || !m.auto || m.pair != nil {
		return errPairConflict
	}
	d, err := m.store.Load()
	if err != nil {
		return err
	}
	slots := []*vpnManager{m, m.other()}
	for i, s := range slots {
		if s.up != "" || s.pending != nil || s.retryID != "" || !p.applied && *s.selection(d) != p.exits[i].profile {
			return errPairConflict
		}
	}
	for i, slot := range slots {
		slot.pairProfile = profileStamp(d, *slot.selection(d))
		if p.applied {
			slot.pairProfile = p.exits[i].profile
		}
	}
	if err := p.publish(); err != nil {
		return err
	}
	if err := CleanupModules(); err != nil {
		return err
	}
	if err := p.ensure(); err != nil {
		return err
	}
	m.pair = p
	for _, s := range slots {
		s.schedulePair(d)
	}
	go m.monitorPolicy(p)
	return nil
}

func (m *vpnManager) schedulePair(d *config.Document) {
	m.paused = false
	id := *m.selection(d)
	if id != m.pair.exits[m.slotNumber()].profile || findNode(d, id) < 0 || m.up != "" || m.pending != nil || m.retryID != "" {
		return
	}
	m.retryID = id
	m.cancelRetry = make(chan struct{})
	go m.bringBack(id, m.cancelRetry)
}

// A network restart can discard one family's policy rules.
func (m *vpnManager) monitorPolicy(p *pairPolicy) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		m.mu.Lock()
		if m.closed || m.pair != p {
			m.mu.Unlock()
			return
		}
		m.pair.fault = m.pair.ensure()
		if m.pair.fault == nil && (m.pair.exits[0].conflict || m.pair.exits[1].conflict) {
			m.pair.fault = errPairConflict
		}
		if d, err := m.store.Load(); err == nil {
			for _, s := range []*vpnManager{m, m.other()} {
				if !s.paused {
					s.schedulePair(d)
				}
			}
		}
		m.mu.Unlock()
	}
}

func profileStamp(d *config.Document, id string) string {
	i := findNode(d, id)
	if i < 0 {
		return ""
	}
	return amneziawg.ProfileID(d.Nodes[i].Endpoint, d.Nodes[i].Secret)
}

func (m *vpnManager) stillSelected() bool {
	d, err := m.store.LoadSelection()
	if err != nil {
		return m.up != "" && m.pairProfile != ""
	}
	return *m.selection(d) == m.up && profileStamp(d, m.up) == m.pairProfile
}

func (m *vpnManager) pairSelection(d *config.Document, id string, restore bool) error {
	if m.pair == nil {
		return m.singleExit(d)
	}
	if !restore || m.up != "" || id != *m.selection(d) || id != m.pair.exits[m.slotNumber()].profile ||
		m.pairProfile == "" || profileStamp(d, id) != m.pairProfile {
		return core.ErrMultipleExits
	}
	return nil
}

func (m *vpnManager) pairReady(sn config.StoredNode) error {
	d, err := m.store.LoadSelection()
	if err != nil {
		return err
	}
	if err := m.pairSelection(d, sn.ID, true); err != nil {
		return err
	}
	i := findNode(d, sn.ID)
	if i < 0 || amneziawg.ProfileID(d.Nodes[i].Endpoint, d.Nodes[i].Secret) != amneziawg.ProfileID(sn.Endpoint, sn.Secret) {
		return errPairConflict
	}
	return m.available(d, sn)
}

func (m *vpnManager) commitPair(ctx context.Context, sn config.StoredNode, next vpn.Engine, allowed []string) error {
	owner, ok := next.(interface {
		Present() bool
		TunName() string
	})
	if !ok || !owner.Present() {
		return errInterfaceLost
	}
	dev, err := net.InterfaceByName(owner.TunName())
	if err != nil {
		return errInterfaceLost
	}
	return m.attachPair(ctx, sn, dev, owner.Present, allowed)
}

func (m *vpnManager) attachPair(ctx context.Context, sn config.StoredNode, dev *net.Interface, present func() bool, allowed []string) error {
	if dev.Flags&net.FlagUp == 0 || !present() {
		return errInterfaceLost
	}
	if err := m.pairReady(sn); err != nil {
		return err
	}
	i := m.slotNumber()
	m.pair.exits[i].present = present
	if err := m.pair.connect(i, sn.ID, dev.Name, dev.Index, allowed); err != nil {
		return err
	}
	cfg := amneziawg.ToNodeConfig(sn.Endpoint, sn.Secret)
	m.pair.exits[i].addresses = []string{cfg.Address, cfg.OtherAddress}
	if err := errors.Join(ctx.Err(), m.pairReady(sn)); err != nil || !present() {
		return errors.Join(err, errInterfaceLost, m.pair.closeExit(i))
	}
	return nil
}

func (m *vpnManager) closePairExit() error {
	if m.pair == nil {
		return nil
	}
	return m.pair.closeExit(m.slotNumber())
}

// Pause one selected exit without changing its saved identity.
func (m *vpnManager) pausePair() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pair == nil {
		return errPairConflict
	}
	m.paused = true
	m.cancelRestore()
	if a := m.pending; a != nil {
		a.cancel()
		m.mu.Unlock()
		<-a.done
		m.mu.Lock()
	}
	if m.up == "" {
		return nil
	}
	err := m.closePairExit()
	m.setUp("")
	m.upNets = nil
	return errors.Join(err, m.engine.Down())
}
