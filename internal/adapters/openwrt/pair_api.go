package openwrt

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"

	"github.com/veilbridge-os/veilbridge/internal/config"
	"github.com/veilbridge-os/veilbridge/internal/core"
	"github.com/veilbridge-os/veilbridge/internal/vpn/amneziawg"
)

// Pair runs under the API's routing lock. Only the initiating tab gets the trial token.
func (a *Adapter) Pair(ctx context.Context, in core.Pair) (core.Pair, error) {
	r, m := a.routing, a.vpn
	var out core.Pair
	st, err := r.readSnapshot()
	if err != nil {
		return out, core.PairReason("state_unavailable")
	}
	d, err := m.store.LoadSelection()
	if err != nil {
		return out, core.PairReason("state_unavailable")
	}
	out = core.Pair{ActiveNodeID: st.ActiveNodeID, SecondNodeID: st.SecondNodeID, Rules: st.Rules, Draft: d.Routes}
	m.mu.Lock()
	out.Live = []string{m.up, m.other().up}
	out.Reachability = []string{"unknown", "unknown"}
	trial := m.trialFailed != nil || m.other().trialFailed != nil
	if trial {
		out.Action = "trial"
	} else if m.pending != nil || m.other().pending != nil {
		out.Action = "connecting"
	}
	if st.paired() && (m.pair == nil || m.pair.fault != nil) {
		out.Fault = "routing fault"
	}
	if m.pair != nil {
		for i, e := range m.pair.exits {
			dev, err := net.InterfaceByIndex(e.index)
			if e.conflict || err != nil || dev.Flags&net.FlagUp == 0 || !e.present() {
				out.Live[i] = ""
				out.Reachability[i] = "unavailable"
				out.Fault = "exit unavailable"
			}
		}
	}
	m.mu.Unlock()
	out.Version = pairVersion(out)
	if len(in.RemovedRuleIDs) > 0 && (in.Action != "apply" || !st.paired() || in.SecondNodeID != "") {
		return out, core.PairReason("invalid_rule")
	}
	if in.Action == "read" {
		return out, nil
	}
	if in.Version != out.Version {
		return out, errors.Join(errPairConflict, core.PairReason("stale_version"))
	}
	if trial && in.Action != "probe" && in.Action != "keep" && in.Action != "undo" {
		return out, core.ErrApplyInFlight
	}
	switch in.Action {
	case "probe":
		return a.pairPath(out, in.Target, st.Ingress)
	case "keep", "undo":
		if !trial || in.Token == "" || in.Token != a.token {
			return out, core.PairReason("wrong_token")
		}
		err = a.finish(in.Action == "keep")
		if err != nil && !errors.Is(err, core.ErrUncertain) {
			return out, core.PairReason("selection_unchanged")
		}
	case "main", "second":
		if in.Action == "main" && in.Target == st.ActiveNodeID || in.Action == "second" && in.Target == st.SecondNodeID {
			return out, core.PairReason("already_selected")
		}
		start, e := a.prepareExits(ctx, d, in.Target)
		if e != nil {
			return out, e
		}
		peer := st.SecondNodeID
		if in.Action == "second" {
			peer = st.ActiveNodeID
		}
		if i := findNode(d, peer); i >= 0 && amneziawg.SameClient(d.Nodes[i].Secret.PrivateKey, d.Nodes[findNode(d, in.Target)].Secret.PrivateKey) {
			return out, core.PairReason("same_client_key")
		}
		a.finish, err = start.tryExit(ctx, in.Action == "second", in.Target, core.DefaultApplyWindow)
		if err != nil {
			if errors.Is(err, core.ErrApplyInFlight) {
				return out, err
			}
			return out, core.PairReason("candidate_unavailable")
		}
		a.token = rand.Text()
		out.Token = a.token
	case "apply", "draft":
		if st.paired() != (in.SecondNodeID != "") && in.Action == "apply" {
			a, err = a.prepareExits(ctx, d, in.ActiveNodeID, in.SecondNodeID)
			if err != nil {
				return out, err
			}
		}
		err = a.writePair(ctx, in, st)
		if err == nil && st.paired() != (in.SecondNodeID != "") {
			return core.Pair{Action: "switching"}, nil
		}
	default:
		return out, errPairConflict
	}
	if err != nil {
		return out, err
	}
	state, err := a.Pair(ctx, core.Pair{Action: "read"})
	if err != nil {
		err = core.ErrUncertain
	}
	state.Token = out.Token
	return state, err
}

func (a *Adapter) prepareExits(ctx context.Context, d *config.Document, ids ...string) (*Adapter, error) {
	initial := make(map[string]string)
	for slot, id := range ids {
		if slot == 1 && id == "" {
			continue
		}
		i := findNode(d, id)
		if i < 0 || id == "" {
			return nil, core.PairReason("unknown_node")
		}
		n := d.Nodes[i]
		c := amneziawg.ToNodeConfig(n.Endpoint, n.Secret)
		if profileStamp(d, id) != id || amneziawg.Validate(c) != nil || len(n.Warnings) > 0 {
			return nil, core.PairReason("candidate_unavailable")
		}
		c, err := resolveServer(ctx, c, serverLookup)
		if err != nil {
			return nil, core.PairReason("cannot resolve Endpoint")
		}
		data, why, err := amneziawg.PrepareAWG(c)
		clear(data)
		if err != nil || why != "" {
			return nil, core.PairReason("candidate_unavailable")
		}
		initial[id] = c.Endpoint
	}
	m := &vpnManager{initial, a.vpn.vpnShared, a.vpn.tunnelSlot}
	return &Adapter{vpn: m, routing: a.routing, applier: a.applier}, nil
}

func pairVersion(out core.Pair) string {
	out.Version = ""
	b, _ := json.Marshal(out)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

// The routing writer and journal exclude explicit switches. Only yield a
// background retry, before taking the store lock. Its normal backoff survives.
func (m *vpnManager) yieldRetry() bool {
	if m.pair == nil || m.closed {
		return false
	}
	slots := []*vpnManager{m, m.other()}
	for _, s := range slots {
		if p := s.pending; p != nil && (!p.restore || s.retryID == "" || p.id != s.retryID || s.up != "") {
			return false
		}
	}
	var waiting []*attempt
	for _, s := range slots {
		s.manualWaiters++
		if p := s.pending; p != nil {
			waiting = append(waiting, p)
			p.cancel()
		}
	}
	m.mu.Unlock()
	for _, p := range waiting {
		<-p.done
	}
	m.mu.Lock()
	for _, s := range slots {
		s.manualWaiters--
	}
	return len(waiting) > 0
}

func (a *Adapter) writePair(ctx context.Context, in core.Pair, old appliedState) (result error) {
	writing := false
	defer func() {
		_, known := errors.AsType[core.PairReason](result)
		if !writing && result != nil && !known && !errors.Is(result, core.ErrApplyInFlight) {
			result = core.PairReason("selection_unchanged")
		}
	}()
	r, m := a.routing, a.vpn
	j := a.applier.journal
	unlock, err := j.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	if _, pending, e := j.Load(); pending || e != nil || j.TrialActive() {
		return core.ErrApplyInFlight
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	release, err := r.writer()
	if err != nil {
		return err
	}
	defer release()
	leaving := old.paired() && in.Action == "apply" && in.SecondNodeID == ""
	if in.Rules == nil || old.paired() && !leaving && (old.ActiveNodeID != in.ActiveNodeID || old.SecondNodeID != in.SecondNodeID) {
		return core.PairReason("invalid_selection")
	}
	st := old
	st.Rules = in.Rules
	if leaving && (in.ActiveNodeID == old.ActiveNodeID || in.ActiveNodeID == old.SecondNodeID) {
		st.ActiveNodeID, st.SecondNodeID = in.ActiveNodeID, ""
	} else if leaving {
		return core.PairReason("invalid_selection")
	} else if !old.paired() {
		if !m.auto || moduleCapability(context.Background(), false) != "" {
			return core.PairReason("module_unavailable")
		}
		if in.Action != "apply" || in.SecondNodeID == "" {
			return core.PairReason("invalid_selection")
		}
		st.ActiveNodeID, st.SecondNodeID = in.ActiveNodeID, in.SecondNodeID
		st.Ingress, err = r.lan()
		if err != nil {
			return err
		}
	}
	ids := map[string]bool{}
	for _, rule := range st.Rules {
		if rule.Kind == core.RuleDomain {
			return core.PairReason("unsupported_rule")
		}
		if rule.ID == "" || ids[rule.ID] {
			return core.PairReason("invalid_rule")
		}
		ids[rule.ID] = true
	}
	if err := st.validate(); err != nil {
		return core.PairReason("invalid_rule")
	}
	if enabled, e := r.offload(); enabled || e != nil {
		return core.PairReason("offloading")
	}
	current, err := a.Pair(context.Background(), core.Pair{Action: "read"})
	if err != nil || current.Version != in.Version {
		return core.PairReason("stale_version")
	}
	switched := false
	m.mu.Lock()
	if old.paired() && current.Action == "connecting" && m.yieldRetry() {
		m.mu.Unlock()
		current.Action = ""
		after, e := a.Pair(ctx, core.Pair{Action: "read"})
		if e != nil || after.Version != pairVersion(current) {
			return core.PairReason("stale_version")
		}
		m.mu.Lock()
	}
	if ctx.Err() != nil {
		m.mu.Unlock()
		return ctx.Err()
	}
	err = m.store.Update(func(d *config.Document) error {
		if m.closed || m.pending != nil || m.other().pending != nil {
			return core.PairReason("busy_connecting")
		}
		if !slices.Equal(current.Draft, d.Routes) ||
			!old.paired() && m.up != "" && m.up != st.ActiveNodeID {
			return core.PairReason("invalid_selection")
		}
		if findNode(d, st.ActiveNodeID) < 0 || !leaving && findNode(d, st.SecondNodeID) < 0 {
			return core.PairReason("unknown_node")
		}
		if profileStamp(d, st.ActiveNodeID) != st.ActiveNodeID || !leaving && profileStamp(d, st.SecondNodeID) != st.SecondNodeID {
			return core.PairReason("candidate_unavailable")
		}
		first := d.Nodes[findNode(d, st.ActiveNodeID)]
		if !leaving && amneziawg.SameClient(first.Secret.PrivateKey, d.Nodes[findNode(d, st.SecondNodeID)].Secret.PrivateKey) {
			return core.PairReason("same_client_key")
		}
		for _, rule := range st.Rules {
			if rule.ExitNodeID != "" && findNode(d, rule.ExitNodeID) < 0 {
				return core.PairReason("unknown_node")
			}
		}
		if leaving && !slices.Equal(old.Rules, d.Routes) {
			return core.PairReason("pending_draft")
		}
		if err := validateRemoval(in, old, ids); err != nil {
			return err
		}
		if leaving || !old.paired() {
			for _, rule := range slices.Concat(old.Rules, d.Routes) {
				if slices.Contains(in.RemovedRuleIDs, rule.ID) {
					continue
				}
				if rule.Kind == core.RuleDomain {
					return core.PairReason("unsupported_rule")
				}
				if !slices.ContainsFunc(st.Rules, func(n core.RouteRule) bool {
					return n == rule || leaving && n.ID == rule.ID && n.Value == rule.Value && n.Note == rule.Note
				}) {
					return core.PairReason("missing_rule")
				}
			}
			if err := m.inspectLinks(newTunnelRouter(runCommand), ""); err != nil {
				return core.PairReason("resource_conflict")
			}
			r.stop = func() error {
				writing, switched = true, true
				m.pair = nil
				return errors.Join(m.shutdownLocked(), m.other().shutdownLocked())
			}
			defer func() { r.stop = nil }()
			if err := r.publish(st); err != nil {
				if !switched && errors.Is(err, core.ErrUncertain) {
					return errors.Join(err, r.stop())
				}
				return err
			}
		}
		writing = true
		d.Routes = st.Rules
		d.Settings.ActiveNodeID, d.Settings.SecondNodeID = st.ActiveNodeID, st.SecondNodeID
		return nil
	})
	m.mu.Unlock()
	if switched {
		saved, e := r.readSnapshot()
		if e != nil {
			return errors.Join(err, e)
		}
		return errors.Join(err, a.resumeMode(saved))
	}
	if err != nil || in.Action == "draft" {
		return err
	}
	if err = r.publish(st); err != nil {
		return err
	}
	return nil
}

func (a *Adapter) pairPath(out core.Pair, target string, ingress []string) (core.Pair, error) {
	addr, err := netip.ParseAddr(target)
	if err != nil || core.Reserved(addr) || ownAddress(addr) {
		return out, core.PairReason("invalid_address")
	}
	v := a.routing.probe.view(ingress)
	m := a.vpn
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pair == nil || !v.hasLAN || m.pair.fault != nil {
		return out, core.PairReason("probe_unavailable")
	}
	result := core.RouteProbe{Target: target, Address: target, Via: core.ProbeViaBlocked}
	mark := 0
	result.Rule = core.MatchRule(addr, out.Rules)
	if rule := result.Rule; rule != nil && rule.Target == core.TargetTunnel {
		for i, e := range m.pair.exits {
			if (rule.ExitNodeID == e.profile || rule.ExitNodeID == "" && i == 0) && out.Live[i] == e.profile && e.index != 0 && !e.conflict && e.present() {
				v.tunIdx, v.conn = e.index, e.profile
				mark = []int{tunnelMarkValue, 0x10000000}[i]
			}
		}
		if mark == 0 {
			out.Probe = &result
			return out, nil
		}
	}
	result, _, _, err = v.path(result, addr, mark)
	if mark != 0 && result.Via != core.ProbeViaConnection {
		result.Via = core.ProbeViaBlocked
	}
	if err != nil {
		return out, core.PairReason("probe_unavailable")
	}
	out.Probe = &result
	return out, nil
}

func validateRemoval(in core.Pair, old appliedState, used map[string]bool) error {
	for _, id := range in.RemovedRuleIDs {
		if id == "" || used[id] || !slices.ContainsFunc(old.Rules, func(r core.RouteRule) bool {
			return r.ID == id && r.ExitNodeID != "" && r.ExitNodeID != in.ActiveNodeID &&
				(r.ExitNodeID == old.ActiveNodeID || r.ExitNodeID == old.SecondNodeID)
		}) {
			return core.PairReason("invalid_rule")
		}
		used[id] = true
	}
	return nil
}
