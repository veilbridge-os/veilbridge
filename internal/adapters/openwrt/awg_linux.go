package openwrt

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/vpn"
	"github.com/veilbridge-os/veilbridge/internal/vpn/amneziawg"
	"golang.org/x/sys/unix"
)

const ownerDir = "/var/run/veilbridge-awg"

var errModuleConfig = errors.New("module configuration failed")
var errModule = errors.New("module operation failed")

// The inherited pipe holds one bounded record. Neither the command line
// nor returned errors contain configuration or tool output.
func invoke(parent context.Context, data []byte, program string, args ...string) (string, error) {
	return invokeWithin(parent, 2*time.Second, data, program, args...)
}

func invokeWithin(parent context.Context, timeout time.Duration, data []byte, program string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Stderr = io.Discard
	cmd.WaitDelay = 100 * time.Millisecond
	if data != nil {
		r, w, err := os.Pipe()
		if err != nil {
			return "", errModule
		}
		defer r.Close()
		_, err = w.Write(data)
		w.Close()
		if err != nil {
			return "", errModule
		}
		cmd.ExtraFiles = []*os.File{r}
	}
	out, err := cmd.Output()
	if err != nil {
		return "", errModule
	}
	return strings.TrimSpace(string(out)), nil
}

func readTrim(path string) string {
	b, _ := os.ReadFile(path)
	return strings.TrimSpace(string(b))
}

func attribute(name, k string) string { return readTrim("/sys/class/net/" + name + "/" + k) }

type ownership struct {
	name, temp, boot, index string
}

func (o ownership) path() string { return filepath.Join(ownerDir, o.name) }
func (o ownership) save() error {
	path := o.path()
	if err := os.WriteFile(path+".new", []byte(o.boot+" "+o.temp+" "+o.index), 0600); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

func (o ownership) marked(name string) bool {
	return o.index != "" && attribute(name, "ifindex") == o.index && attribute(name, "ifalias") == "veilbridge:"+o.temp
}

// Before the alias write the only recoverable object is the exact random,
// down, addressless, empty AWG device recorded for this boot.
func (o ownership) pristine() bool {
	dev, err := net.InterfaceByName(o.temp)
	if err != nil || attribute(o.temp, "type") != "65534" || dev.Flags&net.FlagUp != 0 || attribute(o.temp, "ifalias") != "" || o.index != "" && strconv.Itoa(dev.Index) != o.index {
		return false
	}
	addrs, err := dev.Addrs()
	if err != nil || len(addrs) != 0 {
		return false
	}
	ctx := context.Background()
	list, err := invoke(ctx, nil, "awg", "show", "interfaces")
	if err != nil || !slices.Contains(strings.Fields(list), o.temp) {
		return false
	}
	for k, want := range map[string]string{"public-key": "(none)", "peers": "", "listen-port": "0", "fwmark": "off"} {
		v, err := invoke(ctx, nil, "awg", "show", o.temp, k)
		if err != nil || v != want {
			return false
		}
	}
	return true
}

func (o ownership) remove() error {
	for _, name := range []string{o.name, o.temp} {
		if o.marked(name) || name == o.temp && o.pristine() {
			if _, err := invoke(context.Background(), nil, "ip", "link", "del", "dev", name); err != nil {
				return err
			}
		}
	}
	return os.Remove(o.path())
}

func privateDir() bool {
	var st unix.Stat_t
	return unix.Lstat(ownerDir, &st) == nil && st.Uid == 0 && st.Mode&(unix.S_IFMT|0777) == unix.S_IFDIR|0700
}

// CleanupModules is also called by the uninstall hook with the daemon stopped.
func CleanupModules() error {
	if err := removeModules(); err != nil {
		return err
	}
	return errors.Join(amneziawg.ClearLocal("awg0"), amneziawg.ClearLocal("vbawg1"))
}

func removeModules() error {
	if !privateDir() {
		return nil
	}
	for _, name := range []string{"awg0", "vbawg1"} {
		o := ownership{name: name}
		fields := strings.Fields(readTrim(o.path()))
		if len(fields) < 2 || len(fields) > 3 || fields[0] != readTrim("/proc/sys/kernel/random/boot_id") {
			continue
		}
		o.boot, o.temp = fields[0], fields[1]
		if len(o.temp) != 15 || !strings.HasPrefix(o.temp, "vb") || strings.ContainsAny(o.temp, "/.") {
			continue
		}
		if len(fields) == 3 {
			o.index = fields[2]
		}
		if err := o.remove(); err != nil {
			return err
		}
	}
	return nil
}

func (o *ownership) create(ctx context.Context) error {
	if os.MkdirAll(ownerDir, 0700) != nil || !privateDir() {
		return errModule
	}
	if _, err := os.Stat(o.path()); !os.IsNotExist(err) {
		return errModule
	}
	o.boot = readTrim("/proc/sys/kernel/random/boot_id")
	o.temp = "vb" + rand.Text()[:13]
	if o.boot == "" || o.save() != nil {
		o.temp = ""
		return errModule
	}
	// An interrupted caller must learn whether exclusive creation succeeded.
	if _, err := invoke(context.Background(), nil, "ip", "link", "add", "dev", o.temp, "type", "amneziawg"); err != nil {
		os.Remove(o.path())
		o.temp = ""
		return errModule
	}
	o.index = attribute(o.temp, "ifindex")
	if o.index == "" || o.save() != nil || !o.pristine() {
		return errModule
	}
	if os.WriteFile("/sys/class/net/"+o.temp+"/ifalias", []byte("veilbridge:"+o.temp), 0600) != nil || !o.marked(o.temp) {
		return errModule
	}
	if _, err := invoke(ctx, nil, "ip", "link", "set", "dev", o.temp, "name", o.name); err != nil || !o.marked(o.name) {
		return errModule
	}
	return nil
}

type moduleEngine struct {
	ownership
	monitorMu     sync.Mutex
	stopped       bool
	monitor       int
	data, warning bool
}

func (e *moduleEngine) Present() bool             { return e.marked(e.name) }
func (e *moduleEngine) TunName() string           { return e.name }
func (*moduleEngine) Dialer() (vpn.Dialer, error) { return nil, nil }
func (e *moduleEngine) Down() error {
	e.monitorMu.Lock()
	if e.stopped {
		e.monitorMu.Unlock()
		return nil
	}
	e.stopped = true
	if e.monitor >= 0 {
		unix.Close(e.monitor)
		e.monitor = -1
	}
	e.monitorMu.Unlock()
	if e.temp == "" {
		return nil
	}
	if err := e.remove(); err != nil {
		return err
	}
	return amneziawg.ClearLocal(e.name)
}
func (e *moduleEngine) Up(c vpn.NodeConfig) error { return e.UpContext(context.Background(), c) }

func (e *moduleEngine) show(ctx context.Context, key string, n int) ([]string, error) {
	out, err := invoke(ctx, nil, "awg", "show", e.name, key)
	f := strings.Fields(out)
	if err != nil || len(f) != n {
		return nil, errModule
	}
	return f, nil
}

func (e *moduleEngine) handshake(ctx context.Context) (int64, error) {
	if !e.marked(e.name) {
		return 0, errModule
	}
	fields, err := e.show(ctx, "latest-handshakes", 2)
	if err != nil {
		return 0, err
	}
	stamp, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || stamp < 0 {
		return 0, errModule
	}
	return stamp, nil
}

// Transfer counters include handshakes and empty keepalives. Observe only
// inbound decrypted network packets on this interface, without retaining data.
func (e *moduleEngine) DataConfirmed() bool {
	e.monitorMu.Lock()
	defer e.monitorMu.Unlock()
	for i := 0; i < 64 && !e.data && e.monitor >= 0; i++ {
		var first [1]byte
		n, addr, err := unix.Recvfrom(e.monitor, first[:], unix.MSG_DONTWAIT)
		if err != nil {
			break
		}
		if ll, ok := addr.(*unix.SockaddrLinklayer); ok && ll.Pkttype == unix.PACKET_HOST && n > 0 && (first[0]>>4 == 4 || first[0]>>4 == 6) {
			e.data = true
			unix.Close(e.monitor)
			e.monitor = -1
		}
	}
	return e.data
}

func (e *moduleEngine) Stats() (vpn.Stats, error) {
	return e.statsContext(context.Background())
}

func (e *moduleEngine) statsContext(ctx context.Context) (vpn.Stats, error) {
	st := vpn.Stats{HandshakeAgeSec: -1, DNSWarning: e.warning}
	stamp, err := e.handshake(ctx)
	if err != nil {
		return st, err
	}
	if stamp > 0 {
		st.HandshakeAgeSec = max(0, int(time.Now().Unix()-stamp))
		st.DataConfirmed = e.DataConfirmed()
	}
	// Each managed device has one peer. Read its interface totals without
	// asking awg to enumerate peers again. Recheck ownership after both reads.
	rx, a := strconv.ParseInt(attribute(e.name, "statistics/rx_bytes"), 10, 64)
	tx, b := strconv.ParseInt(attribute(e.name, "statistics/tx_bytes"), 10, 64)
	if a != nil || b != nil || rx < 0 || tx < 0 || !e.Present() {
		return st, errModule
	}
	st.RxBytes, st.TxBytes = rx, tx
	return st, nil
}

// addconf replaces AllowedIPs for every [Peer], even when the option
// is absent. Reuse the complete validated peer, never the interface key.
func keepaliveUpdate(record []byte, interval byte) ([]byte, error) {
	start := bytes.Index(record, []byte("[Peer]\n"))
	if start < 0 || !bytes.Contains(record[start:], []byte("\nAllowedIPs = ")) || interval > 1 {
		return nil, errModule
	}
	const setting = "PersistentKeepalive = "
	peer := make([]byte, 0, len(record)-start+len(setting)+2)
	peer = append(peer, record[start:]...)
	peer = append(peer, setting...)
	return append(peer, '0'+interval, '\n'), nil
}

func (e *moduleEngine) UpContext(ctx context.Context, c vpn.NodeConfig) error {
	record, _, err := amneziawg.PrepareAWG(c)
	if err != nil || record == nil {
		return errModule
	}
	defer clear(record)
	if !e.marked(e.name) {
		return errModule
	}
	if _, err = invoke(ctx, record, "awg", "setconf", e.name, "/proc/self/fd/3"); err != nil {
		return errModuleConfig
	}
	addr := []string{"addr", "add", c.Address, "dev", e.name}
	if p, err := netip.ParsePrefix(c.Address); err == nil && p.Bits() != p.Addr().BitLen() {
		addr = append(addr, "noprefixroute")
	}
	mtu := c.MTU
	if mtu == 0 {
		mtu = 1420
	}
	if _, err = invoke(ctx, nil, "ip", addr...); err != nil {
		return err
	}
	fd, err := unix.Socket(unix.AF_PACKET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return errModule
	}
	e.monitor = fd
	if !e.marked(e.name) {
		return errModule
	}
	idx, _ := strconv.Atoi(e.index)
	if err = amneziawg.ProtectLocal(ctx, e.name, idx); err != nil {
		return err
	}
	if unix.Bind(fd, &unix.SockaddrLinklayer{Protocol: binary.NativeEndian.Uint16([]byte{0, unix.ETH_P_ALL}), Ifindex: idx}) != nil {
		return errModule
	}
	if _, err = invoke(ctx, nil, "ip", "link", "set", "dev", e.name, "mtu", strconv.Itoa(mtu), "up"); err != nil {
		return err
	}
	// A peer without keepalive otherwise has no reason to initiate before
	// route commit. Trigger a keepalive, then restore the configured zero.
	if c.PersistentKeepalive == 0 {
		for _, interval := range []byte{1, 0} {
			peer, err := keepaliveUpdate(record, interval)
			if err != nil {
				return err
			}
			_, err = invoke(ctx, peer, "awg", "addconf", e.name, "/proc/self/fd/3")
			clear(peer)
			if err != nil {
				return errModuleConfig
			}
		}
	}
	deadline, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		stamp, err := e.handshake(deadline)
		if err != nil {
			return amneziawg.ErrProbe
		}
		if stamp > 0 {
			break
		}
		select {
		case <-deadline.Done():
			return amneziawg.ErrProbe
		case <-time.After(200 * time.Millisecond):
		}
	}
	d := &net.Dialer{Control: bindToDevice(e.name)}
	e.data, e.warning = amneziawg.ProbeDNS(ctx, d, c)
	return ctx.Err()
}

func installedModule(pkg, release string) bool {
	fields := strings.Fields(pkg)
	if release == "" || strings.ContainsAny(pkg, "\r\n") || len(fields) < 5 {
		return false
	}
	return fields[0] == "kmod-amneziawg-"+release+".3.1.20261113.2-r1" &&
		fields[len(fields)-1] == "[installed]"
}

func moduleCapability(ctx context.Context, restore bool) string {
	if readTrim("/sys/module/amneziawg/initstate") != "live" {
		return "module"
	}
	// OpenWrt does not publish MODULE_VERSION in sysfs. Require the exact
	// installed module release for the running kernel as well as a live driver.
	release := readTrim("/proc/sys/kernel/osrelease")
	timeout := 2 * time.Second
	if restore {
		timeout = 6 * time.Second
	}
	pkg, err := invokeWithin(ctx, timeout, nil, "apk", "--no-network", "list", "--installed", "kmod-amneziawg")
	if err != nil || !installedModule(pkg, release) {
		return "module"
	}
	version, err := invoke(ctx, nil, "awg", "--version")
	if err != nil || !strings.HasPrefix(version, "amneziawg-tools v3.1.20260812 ") {
		return "utility"
	}
	return ""
}

func tryModule(ctx context.Context, c vpn.NodeConfig, name string) (vpn.Engine, string, error) {
	data, why, err := amneziawg.PrepareAWG(c)
	clear(data)
	if err != nil {
		return nil, "", err
	}
	if why != "" {
		return nil, "profile", nil
	}
	if reason := moduleCapability(ctx, c.Restore); reason != "" {
		return nil, reason, nil
	}
	e := &moduleEngine{ownership: ownership{name: name}, monitor: -1}
	if err = e.create(ctx); err != nil {
		if e.temp != "" {
			_ = e.Down()
		}
		return nil, "interface", nil
	}
	if err = e.UpContext(ctx, c); err != nil {
		_ = e.Down()
		if errors.Is(err, amneziawg.ErrProbe) || ctx.Err() != nil {
			return nil, "", err
		}
		if errors.Is(err, errModuleConfig) {
			return nil, "configuration", nil
		}
		return nil, "setup", nil
	}
	return e, "", nil
}
