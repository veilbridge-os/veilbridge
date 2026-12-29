package amneziawg

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"os/exec"
	"sync"

	"github.com/amnezia-vpn/amneziawg-go/v3/conn"
	"github.com/amnezia-vpn/amneziawg-go/v3/device"
	"github.com/amnezia-vpn/amneziawg-go/v3/tun"

	"github.com/veilbridge-os/veilbridge/internal/awgnetstack"
	"github.com/veilbridge-os/veilbridge/internal/vpn"
)

// kernelEngine runs the AmneziaWG tunnel on a real kernel TUN interface (awg0)
// visible to the OS. Traffic is forwarded transparently by the host's nftables
// (the routing manager), so there is no userspace Dialer — Dialer() returns nil.
// This is the engine for OpenWrt, where VeilBridge ships its own nft routing.
//
// It shares the UAPI rendering and stats parsing with netstackEngine; the only
// difference is the TUN (kernel device + OS-level addr/route) vs gVisor netstack.
// Both satisfy vpn.Engine, so the tunnel implementation is a swappable detail:
// this one needs kmod-tun and root, the netstack one needs neither.
type kernelEngine struct {
	mu      sync.Mutex
	traffic *trafficTun
	dev     *device.Device

	name string // interface name, e.g. "awg0"
}

// NewKernelEngine returns an Engine that tunnels via a kernel TUN interface.
func NewKernelEngine() vpn.Engine {
	// The package's firewall include states the MSS for this MTU and matches
	// this name (packaging/openwrt/usr/share/nftables.d): change them together.
	return &kernelEngine{name: "awg0"}
}

func (e *kernelEngine) Up(cfg vpn.NodeConfig) error { return e.UpContext(context.Background(), cfg) }

func (e *kernelEngine) UpContext(ctx context.Context, cfg vpn.NodeConfig) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := Validate(cfg); err != nil {
		return err
	}
	if e.dev != nil {
		return fmt.Errorf("amneziawg: kernel engine already up (call Down first)")
	}

	if _, err := net.InterfaceByName(e.name); err == nil {
		return fmt.Errorf("tunnel interface already in use")
	}
	engineMemory().change(1)
	defer func() {
		if e.dev == nil {
			engineMemory().change(-1)
		}
	}()
	tunDev, err := tun.CreateTUN(e.name, tunnelMTU(cfg))
	if err != nil {
		return fmt.Errorf("amneziawg: create kernel tun %q (need root + /dev/net/tun): %w", e.name, err)
	}
	// A different name would not match the firewall rules.
	if real, err := tunDev.Name(); err != nil || real != e.name {
		tunDev.Close()
		return fmt.Errorf("unexpected tunnel interface")
	}

	probe, network, err := awgnetstack.CreateNetTUN(localAddresses(cfg), nil, tunnelMTU(cfg))
	if err != nil {
		tunDev.Close()
		return err
	}
	staged := &stagedTun{Device: tunDev, probe: probe}
	traffic := &trafficTun{Device: staged}
	dev := device.NewDevice(traffic, conn.NewDefaultBind(), device.NewLogger(device.LogLevelSilent, "veilbridge: "))
	uapi, err := uapiContext(ctx, cfg)
	if err != nil {
		dev.Close()
		return fmt.Errorf("amneziawg: build uapi: %w", err)
	}
	// Mark the encrypted socket so it is routed outside the tunnel (see
	// vpn.BypassMark). An interface-level key, so it goes before the peer.
	uapi = fmt.Sprintf("fwmark=%d\n", vpn.BypassMark) + uapi
	if err := dev.IpcSet(uapi); err != nil {
		dev.Close()
		return fmt.Errorf("amneziawg: device rejected profile parameters")
	}
	if err := dev.Up(); err != nil {
		dev.Close()
		return fmt.Errorf("amneziawg: device up: %w", err)
	}

	// Bring the OS interface up with its tunnel address. `ip` is present on
	// OpenWrt (busybox or ip-full), so this stays portable across targets
	// instead of binding to a netlink library.
	if err := traffic.start(ctx, dev, network, cfg); err != nil {
		dev.Close()
		return err
	}
	link, err := net.InterfaceByName(e.name)
	if err != nil {
		dev.Close()
		return err
	}
	if err := ProtectLocal(ctx, e.name, link.Index); err != nil {
		dev.Close()
		return err
	}
	if err := e.configureLink(cfg); err != nil {
		dev.Close()
		_ = ClearLocal(e.name)
		return fmt.Errorf("amneziawg: configure link: %w", err)
	}

	staged.promote()
	e.traffic = traffic
	e.dev = dev

	return nil
}

// configureLink assigns the tunnel address and brings the interface up. It
// routes nothing: the connection's networks go into its own table, which the
// OS adapter owns (D-73, D-82). Writing them into the main table took the
// table away from netifd and made marked traffic follow the uplink (#47).
func (e *kernelEngine) configureLink(cfg vpn.NodeConfig) error {
	for _, args := range AddressCommands(cfg, e.name) {
		if err := ipCmd(args...); err != nil {
			return err
		}
	}
	return ipCmd("link", "set", "up", "dev", e.name)
}

// AddressCommands configures both engines from a validated profile.
func AddressCommands(cfg vpn.NodeConfig, dev string) [][]string {
	var commands [][]string
	for _, addr := range []string{cfg.Address, cfg.OtherAddress} {
		if addr == "" {
			continue
		}
		args := []string{"addr", "add", addr, "dev", dev}
		// BusyBox ip lacks noprefixroute. Host addresses need no prefix route.
		if p, err := netip.ParsePrefix(addr); err == nil && p.Bits() != p.Addr().BitLen() {
			args = append(args, "noprefixroute")
		}
		commands = append(commands, args)
	}
	return commands
}

func (e *kernelEngine) Down() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.dev == nil {
		return nil
	}
	// Closing the device removes the kernel TUN, which drops its addr and routes.
	e.dev.Close()
	engineMemory().change(-1)
	e.dev = nil
	e.traffic = nil

	return ClearLocal(e.name)
}

func (e *kernelEngine) DataConfirmed() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.traffic != nil && e.traffic.data.Load()
}

func (e *kernelEngine) Stats() (vpn.Stats, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.dev == nil {
		return vpn.Stats{HandshakeAgeSec: -1}, fmt.Errorf("amneziawg: kernel engine down")
	}
	raw, err := e.dev.IpcGet()
	if err != nil {
		return vpn.Stats{HandshakeAgeSec: -1}, fmt.Errorf("amneziawg: ipc get: %w", err)
	}
	return e.traffic.stats(raw), nil
}

// Dialer returns nil: the kernel engine forwards traffic transparently via
// nftables, there is no in-process tunnel socket to dial through (DESIGN §5.2).
func (e *kernelEngine) Dialer() (vpn.Dialer, error) {
	return nil, nil
}

// TunName reports the kernel TUN interface name while the tunnel is up ("" when
// down). The system manager uses it to verify egress for kernel engines, where
// there is no Dialer to probe through — it binds a socket to this interface
// instead. Satisfies vpn.InterfaceEngine.
func (e *kernelEngine) TunName() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.dev == nil {
		return ""
	}
	return e.name
}

// Keep interface addresses and command output out of errors.
func ipCmd(args ...string) error {
	err := exec.Command("ip", args...).Run()
	if err != nil {
		return fmt.Errorf("ip: %w", err)
	}
	return nil
}

// Compile-time check.
var _ vpn.Engine = (*kernelEngine)(nil)

func (e *kernelEngine) Candidate() vpn.Engine {
	name := "vbawg1"
	if e.TunName() == name {
		name = "awg0"
	}
	return &kernelEngine{name: name}
}
