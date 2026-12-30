package openwrt

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/veilbridge-os/veilbridge/internal/adapters/openwrt/ubus"
	"github.com/veilbridge-os/veilbridge/internal/config"
	"github.com/veilbridge-os/veilbridge/internal/core"
	"github.com/veilbridge-os/veilbridge/internal/routing"
	"github.com/veilbridge-os/veilbridge/internal/vpn"
)

// Adapter is the OpenWrt implementation of core.Adapter. It wires an AmneziaWG
// engine, nftables routing, and /proc system info together, all backed by one
// config store.
//
// The wiring is deliberately engine-agnostic: the tunnel engine is injected,
// not hardcoded. Devices differ in what they can run (a kernel TUN needs
// kmod-tun; the userspace netstack engine does not), so engine choice is a
// per-device decision, not a per-OS one — see NewWithEngine.
type Adapter struct {
	token  string
	finish func(bool) error

	vpn      *vpnManager
	routing  *routingManager
	system   *systemManager
	network  networkManager
	device   *deviceManager
	wifi     *wifiManager
	applier  *uciApplier
	platform string
	// caps is detected once, when the adapter is built: the probes walk /sys,
	// and the dashboard polls too often for that to happen per request.
	caps core.Capabilities
}

// NewWithEngine builds the adapter with an explicit engine and platform label.
// New() is the product path (kernel engine); this constructor exists for the
// userspace-netstack fallback on devices without kmod-tun and for tests, which
// inject a fake engine to exercise manager logic offline.
func NewWithEngine(configPath string, engine vpn.Engine, platform string) *Adapter {
	store := config.NewStore(configPath)
	v := newVPNManager(store, engine)
	v.router = newTunnelRouter(runCommand)
	// One ubus client is shared by every manager that needs the device's own
	// account of itself: the client is stateless and each call forks once, so
	// sharing costs nothing and keeps "who talks to ubus" a short list.
	bus := ubus.New()
	s := newSystemManager(v, bus)
	s.platform = platform
	n := newNetworkManager(bus)
	applier := newUCIApplier()
	n.run = applier.run
	r := newRoutingManager(store)
	r.vpn = v
	r.lan = n.lanDevices
	r.offload = n.routingOffload
	r.ensure = v.ensureRules
	r.verify = v.verifyRules
	r.marking = func(st appliedState, emergency bool) error {
		out, e := nftTableInPlace(runCommand)
		if e != nil {
			return e
		}
		return (routing.Generator{Ingress: st.Ingress, Emergency: emergency}).Verify(st.Rules, out)
	}
	r.refusal = v.routingRefusal
	r.conn = v.rulesConnection
	pr := newRouteProber()
	pr.tunnel = v.probeConnection
	pr.egressTunnel = func() string {
		if dev := v.activeTunName(); dev != "" {
			return s.egressViaInterface(dev)
		}
		return ""
	}
	pr.egressDirect = s.directEgressNow
	r.probe = pr
	r.statePath = appliedStatePath
	v.checkSnapshot = r.checkSnapshot
	v.snapshot = r.readSnapshot
	r.loadApplied()
	applier.rebind = r.rebind
	return &Adapter{
		vpn:      v,
		routing:  r,
		system:   s,
		network:  n,
		device:   newDeviceManager(n, bus),
		wifi:     newWiFiManager(n, bus),
		applier:  applier,
		platform: platform,
		caps:     newSysProbe().Capabilities(),
	}
}

// Restore puts back what does not survive a restart of the service or the
// router: the tunnel's rules, the routing rules' nftables table and the node
// that was active (#47, D-107). The daemon calls it once at start; errors are
// reported, not fatal: a panel that refuses to start fixes nothing.
func (a *Adapter) Restore() error {
	st, err := a.routing.readSnapshot()
	if err != nil {
		guard := a.routing.recoverGuard(err)
		retry := routingManager{retry: a.routing.retry, attempt: a.retrySnapshot}
		go retry.applyUntilDone()
		return guard
	}
	if st.paired() || st.ActiveNodeID != "" {
		return a.resumeMode(st)
	}
	// The tunnel's rules first, then marking: routing.Apply marks nothing
	// unless those rules are in place, so a marked packet never finds the
	// way out by the uplink, not even during start.
	var errs []error
	if err := a.vpn.Restore(); err != nil {
		errs = append(errs, err)
	}
	if err := a.routing.restore(); err != nil {
		errs = append(errs, fmt.Errorf("openwrt: routing rules (retrying in the background): %w", err))
		go a.routing.applyUntilDone()
	}
	return errors.Join(errs...)
}

func (a *Adapter) Platform() string             { return a.platform }
func (a *Adapter) VPN() core.VPNManager         { return a.vpn }
func (a *Adapter) Routing() core.RoutingManager { return a.routing }
func (a *Adapter) System() core.SystemManager   { return a.system }
func (a *Adapter) Network() core.NetworkManager { return a.network }
func (a *Adapter) Device() core.DeviceManager   { return a.device }

// WiFi offers the Wi-Fi manager (#57); asked for by type assertion.
func (a *Adapter) WiFi() core.WiFiManager { return a.wifi }

// Capabilities reports what this particular device can do (D-17). The answer
// is fixed at start up; a radio does not appear in a router while it runs, and
// the one case that can change - a kernel module loaded by hand - is worth a
// restart of the daemon rather than a filesystem walk on every poll.
func (a *Adapter) Capabilities() core.Capabilities { return a.caps }

// Applier exposes the uci-backed transaction. See uci.go for why a snapshot is
// a tarball of /etc/config and not a `uci export`.
func (a *Adapter) Applier() core.ConfigApplier { return a.applier }

// Compile-time guarantees.
var (
	_ core.Adapter         = (*Adapter)(nil)
	_ core.CapabilityProbe = (*Adapter)(nil)
	_ core.NetworkManager  = networkManager{}
	_ core.DeviceManager   = (*deviceManager)(nil)
	_ core.DeviceObserver  = (*deviceManager)(nil)
	_ core.WiFiProvider    = (*Adapter)(nil)
)

func (a *Adapter) resumeMode(st appliedState) error {
	r := a.routing
	if err := CleanupModules(); err != nil {
		return err
	}
	a.vpn.mu.Lock()
	check := a.vpn.inspectLinks(newTunnelRouter(runCommand), "")
	a.vpn.mu.Unlock()
	if check != nil {
		return check
	}
	if err := r.loadState(st, false); err != nil {
		return err
	}
	if d, err := r.store.LoadSelection(); err != nil {
		return err
	} else if (d.Settings.SecondNodeID != "") != st.paired() {
		if err = r.store.Update(func(d *config.Document) error {
			d.Settings.ActiveNodeID, d.Settings.SecondNodeID = st.ActiveNodeID, st.SecondNodeID
			d.Routes = st.Rules
			return nil
		}); err != nil {
			return err
		}
	}
	if err := r.disk.sync(filepath.Dir(r.path())); err != nil {
		return err
	}
	if st.paired() {
		return a.restoreApplied(st)
	}
	if err := (&pairPolicy{tunnelRouter: newTunnelRouter(runCommand)}).removeRules(false); err != nil {
		return err
	}
	st.ActiveNodeID = ""
	if err := r.disk.replace(r.path(), encodeState(st), 0600); err != nil {
		return err
	}
	return a.vpn.Restore()
}

// Retry only a verified generation under the Apply locks. Never promote a draft.
func (a *Adapter) retrySnapshot() error {
	r, m := a.routing, a.vpn
	r.mu.Lock()
	defer r.mu.Unlock()
	unlock, err := r.writer()
	if err != nil {
		return err
	}
	defer unlock()
	m.mu.Lock()
	done := m.closed || m.pair != nil
	m.mu.Unlock()
	if done {
		return nil
	}
	st, err := r.readSnapshot()
	if err != nil {
		return r.recoverGuard(err)
	}
	if st.Rules == nil {
		return errGuardActive
	}
	if st.paired() || st.ActiveNodeID != "" {
		return a.resumeMode(st)
	}
	if err := m.Restore(); err != nil {
		return err
	}
	if err := r.repairMarker(st); err != nil {
		return err
	}
	return r.loadState(st, false)
}
