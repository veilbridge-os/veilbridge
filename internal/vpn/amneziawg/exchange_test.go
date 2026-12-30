package amneziawg

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/amnezia-vpn/amneziawg-go/v3/conn"
	"github.com/amnezia-vpn/amneziawg-go/v3/device"
	"github.com/amnezia-vpn/amneziawg-go/v3/tun"
	"github.com/veilbridge-os/veilbridge/internal/awgnetstack"
	"github.com/veilbridge-os/veilbridge/internal/config"
	"github.com/veilbridge-os/veilbridge/internal/vpn"
	"github.com/veilbridge-os/veilbridge/internal/vpn/awgtest"
)

const singles = "H1=11\nH2=22\nH3=33\nH4=44\n"
const ranges = "H1=101-199\nH2=201-299\nH3=301-399\nH4=401-499\n"
const packets = "I1=<r 5><b 0xaaff>\nI2=\nI3=\nI4=\nI5=\n"
const timers = "ContentPaddingAddition=10-100\nRekeyAfterTime=100-120\nRekeyTimeout=3-7\nRejectAfterTime=150-180\nKeepaliveTimeout=5-15\nMaxHandshakeAttempts=15-20\n"

func livePair(t *testing.T, options, serverOptions string) (vpn.Engine, vpn.NodeConfig) {
	t.Helper()
	raw := awgtest.Profile(t, options, serverOptions)
	node, secret, err := Parse("", raw)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(secret)
	if err != nil {
		t.Fatal("encode profile")
	}
	var stored config.NodeSecret
	if json.Unmarshal(encoded, &stored) != nil || ProfileID(node.Endpoint, stored) != node.ID {
		t.Fatal("unstable profile on disk")
	}
	cfg := ToNodeConfig(node.Endpoint, stored)
	e := NewNetstackEngine()
	t.Cleanup(func() { e.Down() })
	if err := e.Up(cfg); err != nil {
		t.Fatal("client failed to exchange data")
	}
	return e, cfg
}

func checkDNS(d vpn.Dialer, cfg vpn.NodeConfig) error {
	ok, _ := probeDNS(context.Background(), d, cfg)
	if !ok {
		return ErrProbe
	}
	return nil
}

func exchange(t *testing.T, e vpn.Engine, cfg vpn.NodeConfig) {
	t.Helper()
	d, _ := e.Dialer()
	if err := checkDNS(d, cfg); err != nil {
		t.Fatal(err)
	}
	st, err := e.Stats()
	if err != nil || st.HandshakeAgeSec < 0 || st.TxBytes == 0 || st.RxBytes == 0 {
		t.Fatal("no two-way traffic")
	}
}

func TestVersionExchange(t *testing.T) {
	key := make([]byte, 32)
	rand.Read(key)
	hp := "HeaderProtectionKey=" + base64.StdEncoding.EncodeToString(key) + "\n"
	wire := "header_protection_key=" + hex.EncodeToString(key) + "\n"
	pad := "s1=12\ns2=12\ns3=12\ns4=12\n"
	for _, tc := range []struct{ name, client, server string }{
		{"1.x", singles + packets, singles},
		{"zero", singles + "S3 = 0\nS4 = 0\n", singles},
		{"2.0", ranges + pad + packets, ranges + pad},
		{"3.0", ranges + pad + packets + hp + timers, ranges + pad + wire},
		{"3.1", ranges + pad + packets + hp + timers + "RandomTrailers=on\nDisableCookies=on\n", ranges + pad + wire + "random_trailers=true\ndisable_cookies=true\n"},
		{"trailers-only", singles + "RandomTrailers=on\n", singles + "random_trailers=true\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, cfg := livePair(t, tc.client, strings.ToLower(tc.server))
			exchange(t, e, cfg)
			raw, _ := uapiConfig(cfg)
			if !strings.Contains(raw, "persistent_keepalive_interval=25-35\n") {
				t.Fatal("lost keepalive")
			}
			if tc.name == "zero" && !strings.Contains(raw, "s3=0\ns4=0\n") {
				t.Fatal("lost zero padding")
			}
			if tc.name == "3.1" && !strings.Contains(raw, "random_trailers=true\ndisable_cookies=true\n") {
				t.Fatal("lost switches")
			}
			if strings.Contains(tc.client, timers) {
				for _, s := range []string{"i1=<r 5><b 0xaaff>", wire, "content_padding_addition=10-100", "rekey_after_time=100-120", "rekey_timeout=3-7", "reject_after_time=150-180", "keepalive_timeout=5-15", "max_handshake_attempts=15-20"} {
					if !strings.Contains(raw, s) {
						t.Fatal("lost device option")
					}
				}
			}
		})
	}
}

func TestTwoIndependentDevices(t *testing.T) {
	first := strings.ToLower(singles) + "s1=37\ns2=86\n"
	second := "h1=51\nh2=52\nh3=53\nh4=54\ns1=50\ns2=60\n"
	a, ac := livePair(t, first, first)
	exchange(t, a, ac)
	b, bc := livePair(t, second, second)
	exchange(t, b, bc)
	exchange(t, a, ac)
	exchange(t, b, bc)
}

func TestUnsafeOptions(t *testing.T) {
	for _, line := range []string{"I1=hidden", "I2=<hidden>", "Jc=hidden", "H2=2-1", "HeaderProtectionKey=hidden", "RandomTrailers=hidden", "Bad hidden", "[Peer]\nPersistentKeepalive=hidden"} {
		_, _, err := Parse("", []byte("[Interface]\n"+line))
		if err == nil || strings.Contains(err.Error(), "hidden") {
			t.Fatal("option ignored or leaked")
		}
	}
	if checkDNS(nil, ToNodeConfig("", config.NodeSecret{Address: "192.0.2.2/32"})) == nil {
		t.Fatal("missing DNS accepted")
	}
}

// Model the kernel link with a second software TUN. The same verified
// device must continue to carry traffic after promotion.
func TestStagedPromotion(t *testing.T) {
	raw := awgtest.Profile(t, "S3=0\nS4=0\n", "")
	node, sec, err := Parse("", raw)
	if err != nil {
		t.Fatal(err)
	}
	cfg := ToNodeConfig(node.Endpoint, sec)
	addrs := []netip.Addr{netip.MustParseAddr("192.0.2.2")}
	link, after, err := awgnetstack.CreateNetTUN(addrs, nil, 1420)
	if err != nil {
		t.Fatal("link")
	}
	probe, before, err := awgnetstack.CreateNetTUN(addrs, nil, 1420)
	if err != nil {
		t.Fatal("probe")
	}
	staged := &stagedTun{Device: link, probe: probe}
	dev := device.NewDevice(staged, conn.NewDefaultBind(), device.NewLogger(device.LogLevelSilent, ""))
	defer dev.Close()
	uapi, err := uapiConfig(cfg)
	if err != nil || dev.IpcSet(uapi) != nil || dev.Up() != nil || checkDNS(before, cfg) != nil {
		t.Fatal("probe failed")
	}
	staged.promote()
	if checkDNS(after, cfg) != nil {
		t.Fatal("lost traffic after promotion")
	}
}

type eventTun struct {
	tun.Device
	events chan tun.Event
}

func (e eventTun) Events() <-chan tun.Event { return e.events }
func TestInitialLinkDown(t *testing.T) {
	events := make(chan tun.Event, 3)
	events <- tun.EventDown
	events <- tun.EventUp
	events <- tun.EventDown
	close(events)
	staged := &stagedTun{Device: eventTun{events: events}}
	out := staged.Events()
	for _, want := range []tun.Event{tun.EventUp, tun.EventDown, 0} {
		select {
		case got := <-out:
			if got != want {
				t.Fatal("wrong link transition")
			}
		case <-time.After(time.Second):
			t.Fatal("event leak")
		}
	}
}

func TestHandshakeAndData(t *testing.T) {
	for _, tc := range []struct {
		name      string
		dns       []string
		confirmed bool
	}{
		{"missing", nil, false},
		{"excluded", []string{"198.51.100.1"}, false},
		{"silent", []string{"192.0.2.3"}, false},
		{"fallback", []string{"192.0.2.3", "192.0.2.1"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := awgtest.Profile(t, "S3=\nS4=\n", "")
			n, s, err := Parse("", raw)
			if err != nil {
				t.Fatal(err)
			}
			cfg := ToNodeConfig(n.Endpoint, s)
			cfg.PersistentKeepaliveRange = ""
			cfg.DNS = tc.dns
			cfg.AllowedIPs = []string{"192.0.2.0/24"}
			e := NewNetstackEngine()
			defer e.Down()
			if err = e.Up(cfg); err != nil {
				t.Fatal("handshake refused")
			}
			st, err := e.Stats()
			if err != nil || st.HandshakeAgeSec < 0 || st.DNSWarning != (tc.name == "silent") || st.DataConfirmed != tc.confirmed {
				t.Fatal("wrong confirmation or DNS warning")
			}
			cfg.DNS = []string{"192.0.2.1"}
			exchange(t, e, cfg)
			if st, _ = e.Stats(); !st.DataConfirmed {
				t.Fatal("ordinary traffic ignored")
			}
		})
	}
}

func TestWrongHeaderProtection(t *testing.T) {
	const pad = "s1=12\ns2=12\ns3=12\ns4=12\n"
	a, b := make([]byte, 32), make([]byte, 32)
	rand.Read(a)
	rand.Read(b)
	raw := awgtest.Profile(t, pad+"HeaderProtectionKey="+base64.StdEncoding.EncodeToString(a)+"\n", pad+"header_protection_key="+hex.EncodeToString(b)+"\n")
	n, s, err := Parse("", raw)
	if err != nil {
		t.Fatal(err)
	}
	cfg := ToNodeConfig(n.Endpoint, s)
	e := NewNetstackEngine()
	defer e.Down()
	if err = e.Up(cfg); err != ErrProbe {
		t.Fatal("mismatched profile accepted")
	}
	cfg.Restore = true
	if e.Up(cfg) != nil {
		t.Fatal("recovery failed to start")
	}
	time.Sleep(300 * time.Millisecond)
	if st, err := e.Stats(); err != nil || st.HandshakeAgeSec >= 0 || st.DataConfirmed {
		t.Fatal("false response during recovery")
	}
}

func TestCompatibilityWarnings(t *testing.T) {
	raw := awgtest.Profile(t, "S3=\nS4=\nTable=auto\nListenPort=51820\nMTU=1380\nFutureOption=hidden\n", "")
	text := "# Name = Sample\n" + strings.Replace(string(raw), "192.0.2.2/32", "192.0.2.2/32, 2001:db8::1/128", 1)
	n, s, err := Parse("", []byte(text))
	if err != nil || n.Name != "Sample" || len(n.Warnings) != 3 || s.OtherAddress != "2001:db8::1/128" || strings.Contains(strings.Join(n.Warnings, " "), "hidden") || s.MTU != 1380 {
		t.Fatal("profile name or warnings lost")
	}
	if fallback, _, err := Parse("", raw); err != nil || fallback.Name != fallback.Endpoint {
		t.Fatal("missing fallback")
	}
	orig := ProfileID(n.Endpoint, s)
	s.Obfuscation["s3"] = ""
	s.Obfuscation["s4"] = ""
	if ProfileID(n.Endpoint, s) != orig {
		t.Fatal("empty padding changed identity")
	}
	cfg := ToNodeConfig(n.Endpoint, s)
	cfg.Restore = true
	e := NewNetstackEngine()
	defer e.Down()
	if e.Up(cfg) != nil {
		t.Fatal("legacy blank padding failed")
	}
}

func TestKeepaliveDoesNotConfirmData(t *testing.T) {
	n, sec, err := Parse("", awgtest.WithKeepalives(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg := ToNodeConfig(n.Endpoint, sec)
	cfg.DNS = nil
	cfg.PersistentKeepaliveRange = ""
	e := NewNetstackEngine()
	defer e.Down()
	if e.Up(cfg) != nil {
		t.Fatal("handshake")
	}
	first, _ := e.Stats()
	deadline := time.Now().Add(4 * time.Second)
	for {
		st, _ := e.Stats()
		if st.DataConfirmed {
			t.Fatal("control traffic confirmed data")
		}
		if st.RxBytes > first.RxBytes {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no incoming keepalive")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestOptionConflicts(t *testing.T) {
	for _, opts := range []string{"H1=100-105\nH2=105-110\n", "Jmin=10\nJmax=9\n", "HeaderProtectionKey=" + key32(4) + "\nS1=0\n"} {
		raw := awgtest.Profile(t, opts, "")
		if _, _, err := Parse("", raw); err == nil {
			t.Fatal("conflict accepted")
		}
	}
}

func TestSearchDomainWarning(t *testing.T) {
	for _, restore := range []bool{false, true} {
		for _, tc := range []struct {
			name, dns string
			reply     bool
		}{
			{"last", "192.0.2.1, corp.example", true},
			{"first", "corp.example, 192.0.2.1", true},
			{"missing", "corp.example", false},
			{"silent", "192.0.2.3, corp.example", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				raw := strings.Replace(string(awgtest.Profile(t, "", "")), "DNS=192.0.2.1", "DNS="+tc.dns, 1)
				n, s, err := Parse("", []byte(raw))
				if err != nil || len(n.Warnings) != 1 || n.Warnings[0] != "DNS entry" {
					t.Fatal("missing import warning")
				}
				cfg := ToNodeConfig(n.Endpoint, s)
				cfg.Restore = restore
				cfg.AllowedIPs = []string{"192.0.2.0/24"}
				e := NewNetstackEngine()
				defer e.Down()
				if err := e.Up(cfg); err != nil {
					t.Fatal("start failed")
				}
				st, err := e.Stats()
				if err != nil || st.DataConfirmed != (!restore && tc.reply) || st.DNSWarning != (!restore && tc.name == "silent") {
					t.Fatal("wrong initial DNS or traffic status")
				}
				if restore {
					d, _ := e.Dialer()
					ok, warn := probeDNS(context.Background(), d, cfg)
					if ok != tc.reply || warn != (tc.name == "silent") {
						t.Fatal("wrong resolver result")
					}
					st, err = e.Stats()
					if err != nil || st.DataConfirmed != tc.reply {
						t.Fatal("wrong restored traffic status")
					}
				}
			})
		}
	}
}
