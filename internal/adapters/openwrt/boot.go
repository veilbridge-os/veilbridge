package openwrt

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/config"
	"github.com/veilbridge-os/veilbridge/internal/core"
	"github.com/veilbridge-os/veilbridge/internal/routing"
)

type snapshotEnvelope struct {
	State    appliedState `json:"state"`
	Checksum [32]byte     `json:"sha256"`
}

func encodeState(st appliedState) []byte {
	data, _ := json.Marshal(st)
	out, _ := json.Marshal(snapshotEnvelope{st, sha256.Sum256(data)})
	return out
}

var errInvalidMarker = errors.New("invalid routing protection marker")

func (m *routingManager) marker() ([]string, error) {
	var names []string
	b, e := os.ReadFile(m.path() + ".clients")
	if e != nil {
		return nil, e
	}
	if json.Unmarshal(b, &names) != nil || names == nil {
		return nil, errInvalidMarker
	}
	for _, n := range names {
		if !routing.ValidInterface(n) {
			return nil, errInvalidMarker
		}
	}
	return names, nil
}

func decodeSnapshot(b []byte) (appliedState, error) {
	var env snapshotEnvelope
	if json.Unmarshal(b, &env) != nil || env.State.Rules == nil || !bytes.Equal(encodeState(env.State), b) {
		return appliedState{}, errors.New("damaged applied routing snapshot")
	}
	if err := env.State.validate(); err != nil {
		return appliedState{}, err
	}
	return env.State, nil
}

// Only a verified applied snapshot can replace an unreadable format.
// Keep a valid marker through the live switch, including a wider handover.
func (m *routingManager) repairMarker(st appliedState) error {
	_, err := m.marker()
	if errors.Is(err, os.ErrNotExist) {
		// A legacy tmpfs import must not acquire a marker before its snapshot.
		if _, e := os.Stat(m.path()); e != nil {
			if errors.Is(e, os.ErrNotExist) {
				return nil
			}
			return e
		}
	} else if !errors.Is(err, errInvalidMarker) {
		return err
	}
	return m.putClients(st.clients())
}

// A present marker, even an empty array, rules out another legacy import.
func (m *routingManager) readSnapshot() (appliedState, error) {
	var empty appliedState
	b, e := os.ReadFile(m.path())
	if e == nil {
		return decodeSnapshot(b)
	}
	if !errors.Is(e, os.ErrNotExist) {
		return empty, e
	}
	names, e := m.marker()
	if e == nil {
		if len(names) == 0 {
			return appliedState{Rules: []core.RouteRule{}, Ingress: []string{"lo"}}, nil
		}
		return empty, errors.New("missing applied routing snapshot")
	}
	if !errors.Is(e, os.ErrNotExist) {
		return empty, e
	}
	b, e = os.ReadFile(m.statePath)
	if errors.Is(e, os.ErrNotExist) {
		return empty, nil
	}
	if e != nil {
		return empty, e
	}
	var st appliedState
	if json.Unmarshal(b, &st) != nil || st.Rules == nil {
		return empty, errors.New("invalid legacy routing snapshot")
	}
	return st, core.SingleExitRules(st.Rules)
}

func (st appliedState) clients() []string {
	for _, r := range st.Rules {
		if r.Kind == core.RuleSubnet && r.Target == core.TargetTunnel {
			return st.Ingress
		}
	}
	return []string{}
}

func (m *routingManager) putClients(names []string) error {
	data, _ := json.Marshal(append([]string{}, names...))
	p := m.path() + ".clients"
	old, e := os.ReadFile(p)
	if e != nil && !errors.Is(e, os.ErrNotExist) {
		return e
	}
	if bytes.Equal(old, data) {
		return nil
	}
	return m.disk.replace(p, data, 0600)
}

func (m *routingManager) loadState(st appliedState, emergency bool) error {
	return m.loadPolicy(st, routing.Generator{Emergency: emergency})
}

func (m *routingManager) loadPolicy(st appliedState, g routing.Generator) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if st.paired() {
		return m.loadPair(st)
	}
	g.Ingress = st.Ingress
	if err := core.SingleExitRules(st.Rules); err != nil {
		return err
	}
	if m.load != nil {
		return m.load(ctx, g, st.Rules)
	}
	return g.Apply(ctx, st.Rules)
}

type reloadFailure struct {
	error
	snapshot [32]byte
}

func (e reloadFailure) Unwrap() error { return e.error }

// Publish the snapshot before replacing the live table. A power cut sees
// either complete generation. The marker covers both until the switch.
func (m *routingManager) publish(st appliedState) error {
	if !m.trial.TryLock() {
		return core.ErrApplyInFlight
	}
	defer m.trial.Unlock()
	if m.statePath == "" {
		return m.loadState(st, false)
	}
	if e := st.validate(); e != nil {
		return e
	}
	old, e := os.ReadFile(m.path())
	if e != nil && !errors.Is(e, os.ErrNotExist) {
		return e
	}
	names, e := m.marker()
	if errors.Is(e, errInvalidMarker) || errors.Is(e, os.ErrNotExist) {
		// Explicit apply and release can start over if neither file is usable.
		// Never infer the previous scope from the proposed rules.
		if prev, err := decodeSnapshot(old); err == nil {
			names = prev.clients()
			if err = m.putClients(names); err != nil {
				return err
			}
		}
	} else if e != nil {
		return e
	}
	next := st.clients()
	both := append([]string{}, names...)
	for _, n := range next {
		if !slices.Contains(both, n) {
			both = append(both, n)
		}
	}
	data := encodeState(st)
	if !bytes.Equal(old, data) {
		if e = m.disk.replaceAfter(m.path(), data, 0600, func() error { return m.putClients(both) }); e != nil {
			if len(old) > 0 && !errors.Is(e, core.ErrUncertain) {
				return errors.Join(e, m.putClients(names))
			}
			return e
		}
	}
	if m.stop != nil {
		if e = m.stop(); e != nil {
			return e
		}
	}
	if e = m.loadState(st, false); e != nil {
		if bytes.Equal(old, data) {
			return reloadFailure{e, sha256.Sum256(data)}
		}
		if len(old) > 0 {
			if err := m.disk.replace(m.path(), old, 0600); err != nil {
				return errors.Join(e, err)
			}
			// Verification may have failed after nft accepted the batch.
			// Reinstall the prior generation in that case as well.
			if err := m.putClients(names); err != nil {
				return errors.Join(e, err)
			}
			prior, err := m.readSnapshot()
			if err == nil {
				err = m.loadState(prior, false)
			} else {
				err = m.recoverGuard(err)
			}
			return errors.Join(e, err)
		}
		return e
	}
	return m.putClients(next)
}

var errGuardActive = errors.New("routing-protection-active")

// A damaged snapshot is a routing fault. A network transaction only
// needs to know whether the required fallback could actually be loaded.
func (m *routingManager) fallback() (bool, error) {
	// Preserve a running pair on a transient snapshot read failure.
	if m.vpn != nil {
		m.vpn.mu.Lock()
		paired := m.vpn.pair != nil
		m.vpn.mu.Unlock()
		if paired {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, live, err := routing.Policy(ctx, "vb_pair", "")
			if err == nil && strings.Contains(live, "chain veilbridge_owner {") && regexp.MustCompile(`comment "vb-[0-9a-f]{24}"`).MatchString(live) {
				return true, nil
			}
		}
	}
	names, e := m.marker()
	if errors.Is(e, errInvalidMarker) || errors.Is(e, os.ErrNotExist) || e == nil && len(names) == 0 {
		return false, nil
	}
	if e != nil {
		return false, e
	}
	_, statErr := os.Lstat(m.path())
	if e = m.loadPolicy(appliedState{Ingress: names}, routing.Generator{Emergency: true, ReplaceUnmarked: !errors.Is(statErr, os.ErrNotExist)}); e != nil {
		return false, e
	}
	m.applied = nil
	return true, nil
}

func (m *routingManager) recoverGuard(cause error) error {
	active, e := m.fallback()
	if e != nil {
		return errors.Join(cause, e)
	}
	if active {
		return errGuardActive
	}
	return cause
}

// Do not race a standalone release with a retry that read the older set.
// The network journal has a different lock and may already be held here.
func (m *routingManager) writer() (func(), error) {
	if m.statePath == "" {
		return func() {}, nil
	}
	f, e := os.OpenFile(m.statePath+".lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if e != nil {
		return nil, e
	}
	if e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); e != nil {
		f.Close()
		return nil, e
	}
	return func() { f.Close() }, nil
}

// BootRouting runs without netifd or the daemon. A legacy installation
// without a snapshot needs a running network for the first migration.
func BootRouting(path string, release bool) error {
	m := newRoutingManager(config.NewStore(path))
	m.statePath = appliedStatePath
	unlock, e := m.writer()
	if e != nil {
		return e
	}
	defer unlock()
	if release {
		return m.release()
	}
	st, e := m.readSnapshot()
	if e != nil {
		return m.recoverGuard(e)
	}
	if st.Rules == nil {
		return nil
	}
	repair := m.repairMarker(st)
	if e = m.loadState(st, false); e != nil {
		return errors.Join(repair, m.recoverGuard(fmt.Errorf("boot routing: %w", e)))
	}
	return repair
}

// MigrateRouting runs from postinstall while the previous tmpfs snapshot
// still exists. Do not select saved edits on subsequent installations.
func MigrateRouting(path string) error {
	m := newRoutingManager(config.NewStore(path))
	m.statePath = appliedStatePath
	if _, e := os.Stat(m.path()); !errors.Is(e, os.ErrNotExist) {
		return e
	}
	st, e := m.readSnapshot()
	if e != nil {
		return m.recoverGuard(e)
	}
	if st.Rules != nil && len(st.Ingress) > 0 {
		return m.publish(st)
	}
	a := New(path).(*Adapter)
	return a.routing.restore()
}

// A network rollback changes the devices belonging to the committed LAN
// zone. It must not publish the routes currently being edited in the panel.
func (m *routingManager) rebind() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	unlock, e := m.writer()
	if e != nil {
		return e
	}
	defer unlock()
	st, e := m.readSnapshot()
	if e != nil {
		_, err := m.fallback()
		return err
	}
	if st.Rules != nil {
		if err := m.repairMarker(st); err != nil {
			return err
		}
	}
	if len(st.clients()) == 0 {
		return nil
	}
	names, e := m.lan()
	if e != nil {
		return e
	}
	if slices.Equal(names, st.Ingress) {
		return nil
	}
	st.Ingress = names
	if e = m.publish(st); e != nil {
		return e
	}
	m.ingress = names
	return nil
}
