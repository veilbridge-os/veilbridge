package amneziawg

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/amnezia-vpn/amneziawg-go/v3/device"
	"github.com/amnezia-vpn/amneziawg-go/v3/tun"
	"golang.org/x/net/dns/dnsmessage"

	"github.com/veilbridge-os/veilbridge/internal/vpn"
)

// receive.go only delivers decrypted IP packets to Write. Handshakes,
// retries and empty keepalives never take this path.
type trafficTun struct {
	tun.Device
	data       atomic.Bool
	probing    atomic.Bool
	dnsWarning bool
}

func (t *trafficTun) Write(bufs [][]byte, offset int) (int, error) {
	n, err := t.Device.Write(bufs, offset)
	if n > 0 && err == nil && !t.probing.Load() {
		t.data.Store(true)
	}
	return n, err
}

func (t *trafficTun) stats(raw string) vpn.Stats {
	st := parseStats(raw)
	st.DataConfirmed = t.data.Load() && st.HandshakeAgeSec >= 0
	st.DNSWarning = t.dnsWarning
	return st
}

func (t *trafficTun) start(ctx context.Context, dev *device.Device, d vpn.Dialer, cfg vpn.NodeConfig) error {
	var pk device.NoisePublicKey
	wire, err := b64ToHex(cfg.PeerPublicKey)
	if err != nil || pk.FromHex(wire) != nil {
		return ErrProbe
	}
	peer := dev.LookupPeer(pk)
	if peer == nil {
		return ErrProbe
	}
	peer.SendKeepalive()
	if cfg.Restore {
		t.dnsWarning = len(parseAddrs(cfg.DNS)) == 0
		return nil
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		raw, err := dev.IpcGet()
		if err != nil {
			return ErrProbe
		}
		if parseStats(raw).HandshakeAgeSec >= 0 {
			t.probing.Store(true)
			confirmed, warn := probeDNS(ctx, d, cfg)
			t.probing.Store(false)
			if confirmed {
				t.data.Store(true)
			}
			t.dnsWarning = warn
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(40 * time.Millisecond):
		}
	}
	return ErrProbe
}

// ProbeDNS checks a socket pinned to the selected tunnel.
func ProbeDNS(ctx context.Context, d vpn.Dialer, c vpn.NodeConfig) (bool, bool) {
	return probeDNS(ctx, d, c)
}

// A failed resolver is a warning, even if a later one works. Bound
// total probe time regardless of the number of supplied resolvers.
func probeDNS(parent context.Context, d vpn.Dialer, cfg vpn.NodeConfig) (confirmed, warning bool) {
	local, err := parseAddrOnly(cfg.Address)
	if err != nil {
		return false, true
	}
	ctx, cancel := context.WithTimeout(parent, 800*time.Millisecond)
	defer cancel()
	for _, server := range cfg.DNS {
		if ctx.Err() != nil {
			break
		}
		addr, err := netip.ParseAddr(server)
		if err != nil || !resolver(server) {
			continue
		}
		if addr == local || addr.Is4() != local.Is4() || !addr.IsGlobalUnicast() {
			warning = true
			continue
		}
		allowed := len(cfg.AllowedIPs) == 0
		for _, s := range cfg.AllowedIPs {
			p, err := netip.ParsePrefix(s)
			if err == nil && p.Contains(addr) {
				allowed = true
				break
			}
		}
		if allowed && queryDNS(ctx, d, server) {
			return true, warning
		}
		warning = true
	}
	return false, true
}

func queryDNS(ctx context.Context, d vpn.Dialer, server string) bool {
	conn, err := d.DialContext(ctx, "udp", net.JoinHostPort(server, "53"))
	if err != nil {
		return false
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	var id [2]byte
	rand.Read(id[:])
	q := dnsmessage.Message{
		Header:    dnsmessage.Header{ID: binary.BigEndian.Uint16(id[:]), RecursionDesired: true},
		Questions: []dnsmessage.Question{{Name: dnsmessage.MustNewName("."), Type: dnsmessage.TypeNS, Class: dnsmessage.ClassINET}},
	}
	data, _ := q.Pack()
	deadline, _ := ctx.Deadline()
	if limit := time.Now().Add(400 * time.Millisecond); limit.Before(deadline) {
		deadline = limit
	}
	if conn.SetDeadline(deadline) != nil {
		return false
	}
	if _, err := conn.Write(data); err != nil {
		return false
	}
	var b [4096]byte
	n, err := conn.Read(b[:])
	var answer dnsmessage.Message
	return err == nil && answer.Unpack(b[:n]) == nil && answer.Response &&
		answer.ID == q.ID && len(answer.Questions) == 1 && answer.Questions[0] == q.Questions[0]
}

// Start with an isolated netstack, then hand the verified device to the OS
// without restarting its session. Closing the probe wakes the blocking Read.
type stagedTun struct {
	tun.Device
	mu    sync.RWMutex
	probe tun.Device
}

func (s *stagedTun) Read(bufs [][]byte, sizes []int, offset int) (int, error) {
	s.mu.RLock()
	p := s.probe
	s.mu.RUnlock()
	if p != nil {
		if n, err := p.Read(bufs, sizes, offset); err == nil {
			return n, nil
		}
	}
	return s.Device.Read(bufs, sizes, offset)
}

func (s *stagedTun) Write(bufs [][]byte, offset int) (int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.probe != nil {
		return s.probe.Write(bufs, offset)
	}
	return s.Device.Write(bufs, offset)
}

func (s *stagedTun) promote() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.probe != nil {
		_ = s.probe.Close()
		s.probe = nil
	}
}

func (s *stagedTun) Close() error {
	s.promote()
	return s.Device.Close()
}

var ErrProbe = errors.New("server did not complete the handshake")

// Linux may report the initial down state while the probe is still
// running. Only forward down events after the first real link-up.
func (s *stagedTun) Events() <-chan tun.Event {
	events := make(chan tun.Event)
	go func() {
		defer close(events)
		up := false
		for ev := range s.Device.Events() {
			if ev&tun.EventUp != 0 {
				up = true
			}
			if !up {
				ev &^= tun.EventDown
			}
			if ev != 0 {
				events <- ev
			}
		}
	}()
	return events
}
