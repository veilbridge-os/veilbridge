package openwrt

import (
	"context"
	"encoding/base64"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/veilbridge-os/veilbridge/internal/config"
	"github.com/veilbridge-os/veilbridge/internal/core"
	"github.com/veilbridge-os/veilbridge/internal/vpn"
	"github.com/veilbridge-os/veilbridge/internal/vpn/amneziawg"
	"github.com/veilbridge-os/veilbridge/internal/vpn/awgtest"
)

type switchEngine struct {
	fakeKernelEngine
	name          string
	next          *switchEngine
	fail          error
	silent        bool
	starts, stops int
}

func (e *switchEngine) Stats() (vpn.Stats, error) {
	if e.silent {
		return vpn.Stats{HandshakeAgeSec: -1, TxBytes: 1}, nil
	}
	return e.fakeKernelEngine.Stats()
}

func (e *switchEngine) Candidate() vpn.Engine { return e.next }
func (e *switchEngine) TunName() string {
	if !e.up {
		return ""
	}
	return e.name
}

func (e *switchEngine) Up(cfg vpn.NodeConfig) error { e.starts++; e.up = true; return e.fail }
func (e *switchEngine) Down() error                 { e.stops++; e.up = false; return nil }

type switchRouter struct {
	fakeRouter
	fail string
}

func (r *switchRouter) Replace(dev string, nets []string) error {
	r.upDev, r.allowed = dev, nets
	if dev == r.fail {
		return errors.New("partial replacement")
	}
	return nil
}

type readOnlyProfiles struct{ *config.Store }

func (r readOnlyProfiles) Update(change func(*config.Document) error) error {
	d, err := r.Load()
	if err != nil {
		return err
	}
	if err = change(d); err != nil {
		return err
	}
	return errors.New("write refused")
}

func importOther(t *testing.T, m *vpnManager) string {
	t.Helper()
	raw := strings.Replace(sampleConf, ":51820", ":51821", 1)
	raw = strings.Replace(raw, sampleKey(3), sampleKey(6), 1)
	nodes, err := m.ImportConfig("", []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return nodes[0].ID
}

func TestSwitchTransaction(t *testing.T) {
	for _, phase := range []string{"start", "probe", "silent", "verify", "replace", "save", "success"} {
		t.Run(phase, func(t *testing.T) {
			first, second := &switchEngine{name: "awg0"}, &switchEngine{name: "vbawg1"}
			first.next, second.next = second, first
			m, store := newTestVPN(t, first)
			r := &switchRouter{}
			m.router = r
			a := activateSample(t, m)
			if err := m.Activate(a); err != nil {
				t.Fatal(err)
			}
			key := m.upKey()
			b := importOther(t, m)
			if a == b || b != importOther(t, m) {
				t.Fatal("unstable profile identity")
			}
			switch phase {
			case "start":
				second.fail = errors.New("private detail")
			case "silent":
				second.silent = true
			case "probe":
				second.fail = amneziawg.ErrProbe
			case "verify":
				r.verifyErr = errors.New("no rules")
			case "replace":
				r.fail = second.name
			case "save":
				m.store = readOnlyProfiles{store}
			}
			err := m.Activate(b)
			rows, listErr := m.NodesWithStatus()
			d, _ := store.Load()
			if listErr != nil || len(rows) != 2 || rows[0].Node.Name == rows[1].Node.Name {
				t.Fatal("lost distinct profiles")
			}
			if phase == "success" {
				if err != nil || first.up || !second.up || r.upDev != second.name || !rows[1].Status.Active || rows[0].Status.Active || d.Settings.ActiveNodeID != b {
					t.Fatal("switch failed")
				}
				if m.Activate(b) != nil || second.starts != 1 || m.Activate(a) != nil || m.Activate(b) != nil || r.downs != 0 || first.up || !second.up {
					t.Fatal("repeated switch broke tunnel")
				}
				return
			}
			if err == nil || strings.Contains(err.Error(), "private detail") || rows[1].Status.LastError == "" || d.Settings.ActiveNodeID != a || !rows[0].Status.Active || rows[1].Status.Active || m.upKey() != key {
				t.Fatal("failed switch changed selection or reported success")
			}
			if !first.up || first.stops != 0 || second.up || second.stops != 1 || r.upDev != first.name || r.downs != 0 || !slices.Equal(r.allowed, m.upNets) {
				t.Fatal("route gap or candidate leak")
			}
		})
	}
}

func TestLegacyProfileAndConflict(t *testing.T) {
	eng := &switchEngine{name: "awg0", next: &switchEngine{name: "vbawg1"}}
	m, store := newTestVPN(t, eng)
	n, sec, err := amneziawg.Parse("Original", []byte(sampleConf))
	if err != nil {
		t.Fatal(err)
	}
	n.ID = "legacy"
	d := config.Default()
	d.Nodes = []config.StoredNode{{Node: n, Secret: sec}}
	d.Settings.ActiveNodeID = n.ID
	if store.Save(d) != nil || m.Restore() != nil {
		t.Fatal("legacy restore")
	}
	waitUp(t, m, n.ID)
	if activateSample(t, m) != n.ID {
		t.Fatal("legacy id replaced")
	}
	altered, err := m.ImportConfig("", []byte(strings.Replace(sampleConf, "Jc = 4", "Jc = 5", 1)))
	if err != nil || altered[0].ID == n.ID || m.Activate(altered[0].ID) == nil || eng.next.starts != 0 {
		t.Fatal("unsafe peer roaming")
	}
	d, _ = store.Load()
	if d.Nodes[0].Name != "Original" || d.Settings.ActiveNodeID != n.ID || d.Nodes[0].Secret.Obfuscation["jc"] != "4" {
		t.Fatal("legacy selection changed")
	}
}

func TestDisconnectAndDeleteDurability(t *testing.T) {
	for _, remove := range []bool{false, true} {
		eng := &fakeKernelEngine{}
		m, store := newTestVPN(t, eng)
		id := activateSample(t, m)
		if m.Activate(id) != nil {
			t.Fatal("activate")
		}
		other := importOther(t, m)
		m.store = readOnlyProfiles{store}
		if m.stop(id, remove) == nil || m.RemoveNode(other) == nil || !eng.up {
			t.Fatal("write error lost connection")
		}
		d, _ := store.Load()
		if len(d.Nodes) != 2 || d.Settings.ActiveNodeID != id {
			t.Fatal("write failure changed disk")
		}
		m.store = store
		if m.RemoveNode(other) != nil || !eng.up || m.stop(id, remove) != nil || eng.up || m.Deactivate(id) != nil {
			t.Fatal("stop or remove")
		}
		d, _ = store.Load()
		if (len(d.Nodes) == 0) != remove || d.Settings.ActiveNodeID != "" {
			t.Fatal("wrong persisted state")
		}
		cold := newVPNManager(config.NewStore(store.Path()), &fakeKernelEngine{})
		if cold.Restore() != nil {
			t.Fatal("cold restore")
		}
		if done, err := cold.bringBackOnce(id); !done || err != nil || cold.up != "" {
			t.Fatal("disabled node restored")
		}
		d.Settings.ActiveNodeID = "missing"
		if store.Save(d) != nil || cold.Restore() != nil {
			t.Fatal("stale recovery")
		}
		d, _ = store.Load()
		if d.Settings.ActiveNodeID != "" {
			t.Fatal("stale choice retained")
		}
	}
}

func TestColdRestoreAndCancel(t *testing.T) {
	m, store := newTestVPN(t, &fakeKernelEngine{})
	id := activateSample(t, m)
	if m.Activate(id) != nil {
		t.Fatal("activate")
	}
	for _, cancel := range []bool{true, false} {
		cold := newVPNManager(config.NewStore(store.Path()), &flakyKernelEngine{fails: 1})
		cold.retry = 100 * time.Millisecond
		if cold.Restore() != nil {
			t.Fatal("restore")
		}
		deadline := time.Now().Add(time.Second)
		for {
			st, err := cold.Status(id)
			if err == nil && st.Restoring && st.LastError != "" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("no retry state")
			}
			time.Sleep(time.Millisecond)
		}
		if cancel {
			if cold.Deactivate(id) != nil {
				t.Fatal("cancel")
			}
			time.Sleep(150 * time.Millisecond)
			if st, _ := cold.Status(id); st.Restoring || st.Active || st.LastError != "" {
				t.Fatal("cancelled retry ran")
			}
			if cold.Activate(id) != nil {
				t.Fatal("enable again")
			}
		} else {
			waitUp(t, cold, id)
		}
	}
}

func TestConcurrentSelection(t *testing.T) {
	a, b := &switchEngine{name: "awg0"}, &switchEngine{name: "vbawg1"}
	a.next, b.next = b, a
	m, store := newTestVPN(t, a)
	m.router = &switchRouter{}
	ids := []string{activateSample(t, m), importOther(t, m)}
	if err := m.Activate(ids[0]); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			if err := m.Activate(ids[i%2]); err != nil && !errors.Is(err, core.ErrConnecting) {
				t.Error(err)
			}
			rows, err := m.NodesWithStatus()
			if err != nil || rows[0].Status.Active == rows[1].Status.Active {
				t.Error("inconsistent status")
			}
		})
	}
	wg.Wait()
	d, _ := store.Load()
	if m.up != d.Settings.ActiveNodeID || a.up == b.up {
		t.Fatal("selection diverged")
	}
}

func TestReplaceNeverFlushes(t *testing.T) {
	r, f := newTestRouter(true)
	if err := r.Replace("vbawg1", nil); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 2 {
		t.Fatal("missing route family")
	}
	for _, call := range f.calls {
		if !strings.Contains(call, "route replace default dev vbawg1 table 147") {
			t.Fatal("destructive route update")
		}
	}
}

// Hold the old dialer just as a live connection would. The candidate's
// encrypted packets go to a silent socket on loopback.
func TestLiveTrafficDuringFailedSwitch(t *testing.T) {
	raw := awgtest.Profile(t, "S3 = 0\nS4 = 0\nH1=11\nH2=22\nH3=33\nH4=44\n", "h1=11\nh2=22\nh3=33\nh4=44\n")
	m, store := newTestVPN(t, amneziawg.NewNetstackEngine())
	nodes, err := m.ImportConfig("", raw)
	if err != nil || m.Activate(nodes[0].ID) != nil {
		t.Fatal("first tunnel")
	}
	id := nodes[0].ID
	defer m.Deactivate(id)
	d := m.activeDialer()
	exchange := func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		c, err := d.DialContext(ctx, "udp", "192.0.2.1:53")
		if err != nil {
			t.Fatal("dial failed")
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(time.Second))
		msg := dnsmessage.Message{Header: dnsmessage.Header{ID: 99}}
		b, _ := msg.Pack()
		if _, err = c.Write(b); err != nil {
			t.Fatal("send failed")
		}
		var data [1024]byte
		n, err := c.Read(data[:])
		if err != nil || msg.Unpack(data[:n]) != nil || !msg.Response || msg.ID != 99 {
			t.Fatal("lost old data path")
		}
	}
	exchange()
	sink, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal("loopback socket")
	}
	defer sink.Close()
	other := awgtest.Profile(t, "RandomTrailers=on\n", "random_trailers=true\n")
	before, tail, _ := strings.Cut(string(other), "Endpoint=")
	_, after, _ := strings.Cut(tail, "\n")
	bad, err := m.ImportConfig("", []byte(before+"Endpoint="+sink.LocalAddr().String()+"\n"+after))
	if err != nil {
		t.Fatal("import failed")
	}
	result := make(chan error, 1)
	started := time.Now()
	go func() { result <- m.Activate(bad[0].ID) }()
	sink.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, _, err = sink.ReadFrom(make([]byte, 2048)); err != nil {
		t.Fatal("candidate never attempted handshake")
	}
	exchange()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	count := 0
waiting:
	for {
		select {
		case <-ticker.C:
			exchange()
			count++
		case err := <-result:
			if !errors.Is(err, amneziawg.ErrProbe) || time.Since(started) < 30*time.Second || count < 100 {
				t.Fatal("handshake timeout or continuity")
			}
			t.Logf("%d replies while waiting", count)
			break waiting
		}
	}
	exchange()
	doc, _ := store.Load()
	if doc.Settings.ActiveNodeID != id || m.up != id || m.activeDialer() != d {
		t.Fatal("wrong tunnel after failure")
	}
	good, err := m.ImportConfig("", other)
	if err != nil || m.Activate(good[0].ID) != nil {
		t.Fatal("verified switch failed")
	}
	d = m.activeDialer()
	exchange()
	if m.Deactivate(good[0].ID) != nil {
		t.Fatal("disconnect")
	}
}

func TestClientIdentityBeforeStart(t *testing.T) {
	first := &switchEngine{name: "awg0", next: &switchEngine{name: "vbawg1"}}
	m, _ := newTestVPN(t, first)
	raw := awgtest.Profile(t, "", "")
	nodes, err := m.ImportConfig("", raw)
	if err != nil || m.Activate(nodes[0].ID) != nil {
		t.Fatal("initial profile")
	}
	_, s, _ := amneziawg.Parse("", raw)
	key, _ := base64.StdEncoding.DecodeString(s.PrivateKey)
	key[0] ^= 7
	key[31] ^= 192
	other := strings.Replace(string(raw), s.PrivateKey, base64.StdEncoding.EncodeToString(key), 1)
	other = strings.Replace(other, "127.0.0.1:", "192.0.2.8:", 1)
	head, tail, _ := strings.Cut(other, "Endpoint=")
	_, after, _ := strings.Cut(tail, "\n")
	for _, candidate := range []string{other, head + "Endpoint=198.51.100.10:1111\n" + after} {
		rows, err := m.ImportConfig("", []byte(candidate))
		if err != nil || m.Activate(rows[0].ID) == nil || first.next.starts != 0 || !first.up {
			t.Fatal("shared identity was started")
		}
	}
}

func TestManualReturn(t *testing.T) {
	a, b := &switchEngine{name: "awg0"}, &switchEngine{name: "vbawg1"}
	a.next, b.next = b, a
	m, _ := newTestVPN(t, a)
	first, second := activateSample(t, m), importOther(t, m)
	if m.Activate(first) != nil || m.Activate(second) != nil {
		t.Fatal("switch")
	}
	st, _ := m.Status(second)
	if st.PreviousID != first || m.Activate(st.PreviousID) != nil || !a.up || b.up {
		t.Fatal("return unavailable")
	}
	if m.RemoveNode(second) != nil {
		t.Fatal("remove former")
	}
	if st, _ = m.Status(first); st.PreviousID != "" {
		t.Fatal("removed profile offered")
	}
}

// scripts/awg-upgrade.py supplies the executable from the exact baseline.
func TestAWGUpgrade(t *testing.T) {
	base := os.Getenv("VB_AWG_BASE")
	if base == "" {
		t.Skip("run python3 scripts/awg-upgrade.py")
	}
	for _, tc := range []struct{ name, dns, pad string }{
		{"normal", "DNS=192.0.2.1", ""},
		{"missing", "", ""},
		{"silent", "DNS=192.0.2.3", ""},
		{"empty", "", "S3 =\nS4 =\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := string(awgtest.Profile(t, tc.pad, ""))
			raw = strings.Replace(raw, "DNS=192.0.2.1", tc.dns, 1)
			raw = strings.Replace(raw, "PersistentKeepalive=25-35", "", 1)
			raw = strings.Replace(raw, "AllowedIPs=192.0.2.1/32", "AllowedIPs=192.0.2.0/24", 1)
			store := config.NewStore(filepath.Join(t.TempDir(), "store"))
			cmd := exec.Command(base, "-test.run=^TestSaveWorkingProfile$")
			cmd.Stdin = strings.NewReader(raw)
			cmd.Env = append(os.Environ(), "VB_AWG_STORE="+store.Path())
			if cmd.Run() != nil {
				t.Fatal("baseline transfer or save failed")
			}
			d, err := store.Load()
			if err != nil || len(d.Nodes) != 1 || d.Settings.ActiveNodeID != d.Nodes[0].ID {
				t.Fatal("no baseline selection")
			}
			m := newVPNManager(store, amneziawg.NewNetstackEngine())
			if m.Restore() != nil {
				t.Fatal("restore")
			}
			id := d.Settings.ActiveNodeID
			waitUp(t, m, id)
			defer m.Deactivate(id)
			// A rapid restart can hit the peer's handshake rate limit.
			deadline := time.Now().Add(14 * time.Second)
			for {
				st, err := m.Status(id)
				if err == nil && st.HandshakeAgeSec >= 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("upgrade handshake timeout")
				}
				time.Sleep(50 * time.Millisecond)
			}
			c, err := m.activeDialer().DialContext(context.Background(), "udp", "192.0.2.1:53")
			if err != nil {
				t.Fatal("upgrade dial")
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(4 * time.Second))
			msg := dnsmessage.Message{Header: dnsmessage.Header{ID: 92}}
			b, _ := msg.Pack()
			if _, err = c.Write(b); err != nil {
				t.Fatal("upgrade write")
			}
			var buf [1024]byte
			n, err := c.Read(buf[:])
			if err != nil || msg.Unpack(buf[:n]) != nil || !msg.Response || msg.ID != 92 {
				t.Fatal("upgrade reply")
			}
			st, err := m.Status(id)
			if err != nil || !st.Active || !st.DataConfirmed {
				t.Fatal("upgrade status")
			}
		})
	}
}

func TestStoredProfileRejectedBeforeEngine(t *testing.T) {
	for _, restore := range []bool{false, true} {
		old := &switchEngine{name: "awg0", next: &switchEngine{name: "vbawg1"}}
		m, store := newTestVPN(t, old)
		prior := ""
		if !restore {
			prior = activateSample(t, m)
			if err := m.Activate(prior); err != nil {
				t.Fatal(err)
			}
		}
		id := importOther(t, m)
		if store.Update(func(d *config.Document) error {
			opts := d.Nodes[findNode(d, id)].Secret.Obfuscation
			opts["jmin"] = "hidden"
			if restore {
				d.Settings.ActiveNodeID = id
			}
			return nil
		}) != nil {
			t.Fatal("seed")
		}
		if restore {
			if m.Restore() != nil {
				t.Fatal("restore")
			}
			defer m.Deactivate(id)
			deadline := time.Now().Add(time.Second)
			for time.Now().Before(deadline) {
				if st, _ := m.Status(id); st.LastError != "" {
					break
				}
				time.Sleep(time.Millisecond)
			}
		} else if m.Activate(id) == nil {
			t.Fatal("started invalid replacement")
		}
		st, err := m.Status(id)
		if err != nil || st.LastError != "invalid jmin" || st.Active {
			t.Fatal("missing safe failure")
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if old.next.starts != 0 || old.next.stops != 0 || old.stops != 0 || restore && old.starts != 0 || !restore && !old.up {
			t.Fatal("unexpected engine call")
		}
		doc, err := store.Load()
		if err != nil || findNode(doc, id) < 0 || restore && doc.Settings.ActiveNodeID != id || !restore && doc.Settings.ActiveNodeID != prior {
			t.Fatal("selection or profile lost")
		}
	}
}

func TestBatchLimitBeforeEngine(t *testing.T) {
	for _, n := range []int{0, 1, 5} {
		engine := &switchEngine{name: "awg0"}
		m, store := newTestVPN(t, engine)
		id := activateSample(t, m)
		if store.Update(func(d *config.Document) error {
			opts := d.Nodes[0].Secret.Obfuscation
			opts["jc"] = []string{"128", "127", "", "", "", "123"}[n]
			for _, k := range []string{"i1", "i2", "i3", "i4", "i5"}[:n] {
				opts[k] = "<t>"
			}
			d.Settings.ActiveNodeID = id
			return nil
		}) != nil {
			t.Fatal("seed")
		}
		if m.Activate(id) == nil {
			t.Fatal("manual accepted")
		}
		for range 2 {
			if _, err := m.bringBackOnce(id); err == nil {
				t.Fatal("restore accepted")
			}
		}
		st, err := m.Status(id)
		if err != nil || !strings.Contains(st.LastError, "Jc") || engine.starts != 0 || engine.stops != 0 {
			t.Fatal("unsafe batch reached engine or lost error")
		}
	}
}

func TestNodeNameOnly(t *testing.T) {
	for _, dual := range []bool{false, true} {
		t.Run(map[bool]string{true: "pair", false: "single"}[dual], func(t *testing.T) {
			eng := &switchEngine{name: "awg0", next: &switchEngine{name: "vbawg1"}}
			m, s := newTestVPN(t, eng)
			raw := []byte("# Name = File\n" + sampleConf)
			nodes, e := m.ImportConfig("Custom", raw)
			if e != nil || nodes[0].Name != "Custom" {
				t.Fatal("custom import")
			}
			first := nodes[0].ID
			if _, e = m.ImportConfig("changed", raw); !errors.Is(e, core.ErrNodeNameConflict) {
				t.Fatal("duplicate accepted")
			}
			if got, e := m.ImportConfig("", raw); e != nil || got[0].Name != "Custom" || got[0].ID != first {
				t.Fatal("lost custom name")
			}
			second := importOther(t, m)
			if e = m.Activate(first); e != nil {
				t.Fatal(e)
			}
			if dual {
				m.pair = &pairPolicy{applied: true, installed: true}
				m.pair.exits[0].profile = first
				m.pair.exits[1].profile = second
				m.other().up = second
				m.other().engine = eng.next
				eng.next.up = true
				if e = s.Update(func(d *config.Document) error {
					d.Settings.SecondNodeID = second
					d.Routes = []core.RouteRule{{ID: "pin", Target: core.TargetTunnel, ExitNodeID: second}}
					return nil
				}); e != nil {
					t.Fatal(e)
				}
			}
			before, e := s.Load()
			if e != nil {
				t.Fatal(e)
			}
			starts := eng.starts
			for i, n := range before.Nodes {
				if e = m.RenameNode(n.ID, n.Name, "Same"); e != nil {
					t.Fatal(e)
				}
				before.Nodes[i].Name = "Same"
			}
			if e = m.RenameNode(first, "Custom", "stale"); !errors.Is(e, core.ErrNodeNameConflict) {
				t.Fatal("stale edit")
			}
			after, e := s.Load()
			if e != nil || !reflect.DeepEqual(before, after) || m.up != first || dual && m.other().up != second || eng.starts != starts || eng.stops != 0 || eng.next.starts != 0 || eng.next.stops != 0 {
				t.Fatal("rename changed state")
			}
			ch := make(chan error, 2)
			for _, name := range []string{"left", "right"} {
				go func() { ch <- m.RenameNode(first, "Same", name) }()
			}
			a, b := <-ch, <-ch
			if (a == nil) == (b == nil) || !errors.Is(errors.Join(a, b), core.ErrNodeNameConflict) {
				t.Fatal("lost update")
			}
		})
	}
}
