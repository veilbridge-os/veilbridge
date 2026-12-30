package openwrt

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/core"
	"github.com/veilbridge-os/veilbridge/internal/vpn"
	"github.com/veilbridge-os/veilbridge/internal/vpn/amneziawg"
	"github.com/veilbridge-os/veilbridge/internal/vpn/awgtest"
)

type blockedCandidate struct {
	*switchEngine
	entered, release chan struct{}
}

func (e *blockedCandidate) UpContext(ctx context.Context, cfg vpn.NodeConfig) error {
	close(e.entered)
	select {
	case <-ctx.Done():
	case <-e.release:
	}
	// Simulate a successful response racing with cancellation.
	return e.Up(cfg)
}

type testOwner struct {
	*switchEngine
	candidate *blockedCandidate
}

func (e *testOwner) Candidate() vpn.Engine { return e.candidate }

func TestAttemptOwnership(t *testing.T) {
	for _, action := range []string{"cancel", "delete", "off", "context", "commit"} {
		t.Run(action, func(t *testing.T) {
			old := &testOwner{switchEngine: &switchEngine{name: "awg0"}}
			m, store := newTestVPN(t, old)
			r := &switchRouter{}
			m.router = r
			a, b := activateSample(t, m), importOther(t, m)
			if m.Activate(a) != nil {
				t.Fatal("start")
			}
			before := m.upKey()
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if !errors.Is(m.ActivateContext(ctx, b), context.Canceled) {
				t.Fatal("pre-cancel")
			}
			var stale string
			for round := range 2 {
				c := &blockedCandidate{&switchEngine{name: "vbawg1"}, make(chan struct{}), make(chan struct{})}
				old.candidate = c
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				result := make(chan error, 1)
				go func() { result <- m.ActivateContext(ctx, b) }()
				select {
				case <-c.entered:
				case <-time.After(time.Second):
					t.Fatal("no attempt")
				}
				sys := newSystemManager(m, nil)
				sys.askDirect = func() string { return testDirect }
				sys.askExit = func() string { return testThrough }
				start := time.Now()
				rows, err := m.NodesWithStatus()
				if err != nil || len(rows) != 2 || !rows[0].Status.Active || rows[1].Status.AttemptID == "" {
					t.Fatal("snapshot")
				}
				if x := m.rulesConnection(); x.NodeID != a || x.State != core.ConnectionUp {
					t.Fatal("rules")
				}
				if _, err := sys.Info(); err != nil || m.upKey() != before {
					t.Fatal("overview")
				}
				if time.Since(start) > time.Second {
					t.Fatal("slow reads")
				}
				token := rows[1].Status.AttemptID
				if !errors.Is(m.Activate(a), core.ErrConnecting) || !errors.Is(m.CancelActivation(b, stale), core.ErrAttemptGone) {
					t.Fatal("ownership")
				}
				stale = token
				op := action
				if round == 0 {
					op = "cancel"
				}
				switch op {
				case "delete":
					err = m.RemoveNode(b)
				case "off":
					err = m.Deactivate(b)
				case "cancel":
					err = m.CancelActivation(b, token)
				case "context":
					cancel()
					close(c.release)
				case "commit":
					close(c.release)
				}
				if err != nil {
					t.Fatal(err)
				}
				select {
				case err = <-result:
				case <-time.After(time.Second):
					t.Fatal("cancellation stuck")
				}
				d, _ := store.Load()
				if op == "commit" {
					if err != nil || d.Settings.ActiveNodeID != b || m.CancelActivation(b, token) == nil || !c.up {
						t.Fatal("late cancellation")
					}
				} else if !errors.Is(err, context.Canceled) || c.up || !old.up || d.Settings.ActiveNodeID != a || r.upDev != "awg0" || m.upKey() != before || c.stops != 1 {
					t.Fatal("cancelled attempt committed")
				}
			}
		})
	}
}

func TestStartupRetrySchedule(t *testing.T) {
	m, _ := newTestVPN(t, &fakeEngine{})
	for n, want := range []int{1, 2, 4, 8, 16, 30, 30} {
		if m.retryDelay(n) != time.Duration(want)*time.Second {
			t.Fatal("retry schedule")
		}
	}
}

func TestLostInitiations(t *testing.T) {
	for _, loss := range []int{3, 4} {
		t.Run(string(rune('0'+loss)), func(t *testing.T) {
			t.Parallel()
			n, s, err := amneziawg.Parse("", awgtest.Profile(t, "", ""))
			if err != nil {
				t.Fatal(err)
			}
			target, err := net.ResolveUDPAddr("udp4", n.Endpoint)
			if err != nil {
				t.Fatal("target")
			}
			relay, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal("relay")
			}
			defer relay.Close()
			go func() {
				var client *net.UDPAddr
				var buf [4096]byte
				remaining := loss
				for {
					size, from, err := relay.ReadFromUDP(buf[:])
					if err != nil {
						return
					}
					if from.Port == target.Port {
						if client != nil {
							relay.WriteToUDP(buf[:size], client)
						}
						continue
					}
					client = from
					if remaining > 0 {
						remaining--
						continue
					}
					relay.WriteToUDP(buf[:size], target)
				}
			}()
			cfg := amneziawg.ToNodeConfig(relay.LocalAddr().String(), s)
			e := amneziawg.NewNetstackEngine()
			defer e.Down()
			start := time.Now()
			if e.Up(cfg) != nil {
				t.Fatal("delayed activation")
			}
			st, err := e.Stats()
			if err != nil || time.Since(start) <= 13*time.Second || !st.DataConfirmed {
				t.Fatal("no delayed exchange")
			}
			t.Logf("data after %s", time.Since(start).Round(time.Millisecond))
		})
	}
}

func TestImmediateProfileError(t *testing.T) {
	m, _ := newTestVPN(t, amneziawg.NewNetstackEngine())
	raw := strings.Replace(sampleConf, "Jc = 4", "S3 = invalid", 1)
	start := time.Now()
	if _, err := m.ImportConfig("", []byte(raw)); err == nil || time.Since(start) > time.Second {
		t.Fatal("invalid option")
	}
}
