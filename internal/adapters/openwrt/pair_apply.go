package openwrt

import (
	"bytes"
	"context"
	"errors"
	"net/netip"
	"sync"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/core"
	"github.com/veilbridge-os/veilbridge/internal/routing"
)

// Only the applied generation chooses the exits. A pin without an owner
// stays protected, including while its former slot is reused.
func (st appliedState) paired() bool { return st.SecondNodeID != "" }

func (st appliedState) policy() (*pairPolicy, error) {
	if len(st.Ingress) != 1 || !routing.ValidInterface(st.Ingress[0]) || st.ActiveNodeID == "" || st.SecondNodeID == "" || st.ActiveNodeID == st.SecondNodeID {
		return nil, errPairConflict
	}
	p := &pairPolicy{tunnelRouter: newTunnelRouter(runCommand), ingress: st.Ingress[0], applied: true}
	p.exits[0].profile, p.exits[1].profile = st.ActiveNodeID, st.SecondNodeID
	// Compare the binding itself: the primary can change after validation.
	seen := make(map[netip.Prefix]core.RouteRule)
	for _, r := range st.Rules {
		prefix, err := netip.ParsePrefix(r.Value)
		if err != nil || r.Kind != core.RuleSubnet {
			return nil, errors.New("pair requires valid networks; domain rules are unsupported")
		}
		prefix = prefix.Masked()
		if prior, ok := seen[prefix]; ok {
			if prior.Target != r.Target || prior.ExitNodeID != r.ExitNodeID {
				return nil, errPairConflict
			}
			continue
		}
		seen[prefix] = r
		dst := &p.blocked
		switch {
		case r.Target == core.TargetDirect && r.ExitNodeID == "":
			dst = &p.direct
		case r.Target != core.TargetTunnel:
			return nil, errPairConflict
		case r.ExitNodeID == "" || r.ExitNodeID == st.ActiveNodeID:
			dst = &p.exits[0].prefixes
		case r.ExitNodeID == st.SecondNodeID:
			dst = &p.exits[1].prefixes
		}
		*dst = append(*dst, prefix)
	}
	return p, nil
}

func (st appliedState) validate() error {
	if st.paired() {
		_, err := st.policy()
		return err
	}
	_, err := (routing.Generator{Ingress: st.Ingress}).Render(st.Rules)
	return err
}

func (r *routingManager) loadPair(st appliedState) error {
	p, err := st.policy()
	if err != nil {
		return err
	}
	if m := r.vpn; m != nil && r.stop == nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.pair != nil {
			next := *m.pair
			next.ingress = p.ingress
			// During a trial the committed snapshot still names the previous exit.
			if next.exits[0].profile == p.exits[0].profile && next.exits[1].profile == p.exits[1].profile {
				next.direct, next.blocked = p.direct, p.blocked
				for i := range next.exits {
					next.exits[i].prefixes = p.exits[i].prefixes
				}
			}
			if err := next.publish(); err != nil {
				return err
			}
			*m.pair = next
			return nil
		}
	}
	return p.publish()
}

func (a *Adapter) restoreApplied(st appliedState) error {
	p, err := st.policy()
	if err != nil {
		return err
	}
	if err = p.publish(); err != nil {
		return a.routing.recoverGuard(err)
	}
	if err = a.routing.repairMarker(st); err != nil {
		return err
	}
	if a.routing.offload != nil {
		if enabled, e := a.routing.offload(); e != nil || enabled {
			return errors.Join(e, core.ErrFlowOffloading)
		}
	}
	return a.vpn.restorePair(p)
}

// Change just one slot. Keep the peer's live interface and routing state.
// If the old connection cannot restart, leave its destinations shut and retry.
func (m *vpnManager) replaceExit(ctx context.Context, p *pairPolicy, rollback bool) error {
	if err := m.pausePair(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.slotNumber()
	m.pair.exits[i] = p.exits[i]
	m.pair.blocked = p.blocked
	m.pairProfile = p.exits[i].profile
	m.paused = !rollback
	if err := m.pair.publish(); err != nil {
		return err
	}
	m.paused = false
	err := m.activateLocked(ctx, m.pairProfile, true)
	if err != nil && !rollback {
		m.paused = true
	}
	return err
}

// Reserve the trial while holding the journal lock. Keep readers free
// for the entire confirmation window, including slow handshakes.
func (a *Adapter) reserveTrial() (func(), error) {
	j := a.applier.journal
	unlock, err := j.Lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	if _, pending, e := j.Load(); pending || e != nil {
		return nil, errors.Join(core.ErrApplyInFlight, e)
	}
	r := a.routing
	if !r.trial.TryLock() {
		return nil, core.ErrApplyInFlight
	}
	lock, err := j.trialLock(true)
	if err != nil {
		r.trial.Unlock()
		return nil, err
	}
	return func() { lock.Close(); r.trial.Unlock() }, nil
}

func (a *Adapter) tryExit(ctx context.Context, second bool, id string, window time.Duration) (func(bool) error, error) {
	r, m := a.routing, a.vpn
	release, err := a.reserveTrial()
	if err != nil {
		return nil, err
	}
	st, err := r.readSnapshot()
	if err != nil || !st.paired() {
		release()
		return nil, errPairConflict
	}
	before := encodeState(st)
	old, _ := st.policy()
	if second {
		m = m.other()
		st.SecondNodeID = id
	} else {
		st.ActiveNodeID = id
	}
	next, err := st.policy()
	m.mu.Lock()
	ready := m.pair != nil && m.pair.applied && !m.closed && m.up != "" && m.pending == nil && m.up != id &&
		m.pair.exits[0].profile == old.exits[0].profile && m.pair.exits[1].profile == old.exits[1].profile
	d, loadErr := m.store.LoadSelection()
	ready = ready && loadErr == nil && id != "" && profileStamp(d, id) == id && m.available(d, d.Nodes[findNode(d, id)]) == nil
	m.mu.Unlock()
	if err != nil || !ready || window <= 0 || ctx.Err() != nil {
		release()
		return nil, errPairConflict
	}
	if err = m.replaceExit(ctx, next, false); err != nil {
		defer release()
		return nil, errors.Join(err, m.replaceExit(context.Background(), old, true))
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	finish := trialWindow(window, func() error {
		unlockWriter, err := r.writer()
		if err != nil {
			return err
		}
		defer unlockWriter()
		current, err := r.readSnapshot()
		if err != nil || !bytes.Equal(encodeState(current), before) {
			return errPairConflict
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		exit := m.pair.exits[m.slotNumber()]
		d, err := m.store.LoadSelection()
		if err != nil || profileStamp(d, id) != id || m.closed || m.up != id || exit.index == 0 || !exit.present() || m.pair.ensure() != nil || m.pair.exits[m.slotNumber()].conflict {
			return errPairConflict
		}
		return r.disk.replace(r.path(), encodeState(st), 0600)
	}, func() error { return m.replaceExit(context.Background(), old, true) }, func() {
		m.mu.Lock()
		m.trialFailed = nil
		m.mu.Unlock()
		release()
	})
	m.trialFailed = func() { finish(false) }
	if m.up != id {
		go m.trialFailed()
	}
	return finish, nil
}

func trialWindow(window time.Duration, commit, undo func() error, release func()) func(bool) error {
	var once sync.Once
	deadline := time.Now().Add(window)
	finish := func(keep bool) error {
		err := core.ErrNoApplyInFlight
		once.Do(func() {
			defer release()
			if keep && time.Now().Before(deadline) {
				err = commit()
				if err == nil || errors.Is(err, core.ErrUncertain) {
					return
				}
			} else if !keep {
				err = nil
			}
			err = errors.Join(err, undo())
		})
		return err
	}
	time.AfterFunc(window, func() { finish(false) })
	return finish
}
