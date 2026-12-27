// Package awgtest supplies ephemeral loopback peers for integration tests.
package awgtest

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/netip"
	"strings"
	"testing"

	"github.com/amnezia-vpn/amneziawg-go/v3/conn"
	"github.com/amnezia-vpn/amneziawg-go/v3/device"
	"golang.org/x/net/dns/dnsmessage"

	"github.com/veilbridge-os/veilbridge/internal/awgnetstack"
)

func Profile(t *testing.T, options, serverOptions string) []byte {
	t.Helper()
	return profile(t, options, serverOptions, "")
}

func WithKeepalives(t *testing.T) []byte {
	return profile(t, "", "", "persistent_keepalive_interval=1\n")
}

func profile(t *testing.T, options, serverOptions, peerOptions string) []byte {
	t.Helper()
	client, _ := ecdh.X25519().GenerateKey(rand.Reader)
	server, _ := ecdh.X25519().GenerateKey(rand.Reader)
	addr := netip.MustParseAddr("192.0.2.1")
	tun, stack, err := awgnetstack.CreateNetTUN([]netip.Addr{addr}, nil, 1420)
	if err != nil {
		t.Fatal("server stack")
	}
	srv := device.NewDevice(tun, conn.NewDefaultBind(), device.NewLogger(device.LogLevelSilent, ""))
	t.Cleanup(srv.Close)
	if srv.IpcSet(fmt.Sprintf("private_key=%x\n%spublic_key=%x\nallowed_ip=192.0.2.2/32\n%s", server.Bytes(), serverOptions, client.PublicKey().Bytes(), peerOptions)) != nil || srv.Up() != nil {
		t.Fatal("server setup")
	}
	state, _ := srv.IpcGet()
	_, rest, ok := strings.Cut(state, "listen_port=")
	port, _, _ := strings.Cut(rest, "\n")
	if !ok || port == "0" {
		t.Fatal("missing server port")
	}
	dns, err := stack.ListenUDPAddrPort(netip.AddrPortFrom(addr, 53))
	if err != nil {
		t.Fatal("server listen")
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		var b [2048]byte
		for {
			n, peer, err := dns.ReadFrom(b[:])
			if err != nil {
				return
			}
			var msg dnsmessage.Message
			if msg.Unpack(b[:n]) != nil {
				continue
			}
			msg.Response = true
			data, _ := msg.Pack()
			if _, err := dns.WriteTo(data, peer); err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() { dns.Close(); <-done })
	b64 := base64.StdEncoding.EncodeToString
	raw := fmt.Sprintf("[Interface]\nPrivateKey=%s\nAddress=192.0.2.2/32\nDNS=192.0.2.1\n%s[Peer]\nPublicKey=%s\nEndpoint=127.0.0.1:%s\nAllowedIPs=192.0.2.1/32\nPersistentKeepalive=25-35\n", b64(client.Bytes()), options, b64(server.PublicKey().Bytes()), port)
	return []byte(raw)
}
