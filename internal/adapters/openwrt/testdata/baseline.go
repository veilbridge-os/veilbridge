package openwrt

import (
	"context"
	"io"
	"os"
	"testing"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/config"
	"github.com/veilbridge-os/veilbridge/internal/vpn/amneziawg"
	"golang.org/x/net/dns/dnsmessage"
)

// Compiled only against the historical checkout by scripts/awg-upgrade.py.
func TestSaveWorkingProfile(t *testing.T) {
	raw, err := io.ReadAll(os.Stdin)
	if err != nil {
		t.Fatal("profile pipe")
	}
	m := newVPNManager(config.NewStore(os.Getenv("VB_AWG_STORE")), amneziawg.NewNetstackEngine())
	nodes, err := m.ImportConfig(raw)
	if err != nil || m.Activate(nodes[0].ID) != nil {
		t.Fatal("baseline activation")
	}
	defer m.engine.Down()
	c, err := m.activeDialer().DialContext(context.Background(), "udp", "192.0.2.1:53")
	if err != nil {
		t.Fatal("baseline dial")
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(4 * time.Second))
	msg := dnsmessage.Message{Header: dnsmessage.Header{ID: 91}}
	b, _ := msg.Pack()
	if _, err = c.Write(b); err != nil {
		t.Fatal("baseline write")
	}
	var buf [1024]byte
	n, err := c.Read(buf[:])
	if err != nil || msg.Unpack(buf[:n]) != nil || !msg.Response || msg.ID != 91 {
		t.Fatal("baseline reply")
	}
}
