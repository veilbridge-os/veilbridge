package openwrt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/veilbridge-os/veilbridge/internal/vpn"
	"github.com/veilbridge-os/veilbridge/internal/vpn/amneziawg"
	"net/http/httptest"
	"net/netip"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/veilbridge-os/veilbridge/internal/api"
	"github.com/veilbridge-os/veilbridge/internal/config"
	"github.com/veilbridge-os/veilbridge/internal/core"
)

func TestPairEndpointHTTP(t *testing.T) {
	for _, host := range []string{"192.0.2.2", "exit.test"} {
		t.Run(host, func(t *testing.T) {
			calls := 0
			saved := serverLookup
			t.Cleanup(func() { serverLookup = saved })
			serverLookup = func(context.Context, string, string) ([]netip.Addr, error) {
				calls++
				return []netip.Addr{netip.MustParseAddr("192.0.2.2")}, nil
			}
			m, store := newTestVPN(t, &fakeEngine{})
			base := strings.Replace(sampleConf, "Jc = 4", "", 1)
			main, err := m.ImportConfig("", []byte(base))
			if err != nil {
				t.Fatal(err)
			}
			first := main[0].ID
			m.setUp(first)
			raw := strings.Replace(base, "203.0.113.20:51820", host+":51821", 1)
			nodes, err := m.ImportConfig("", []byte(strings.Replace(raw, sampleKey(3), sampleKey(6), 1)))
			if err != nil {
				t.Fatal(err)
			}
			second := nodes[0].ID
			r := policyFixture(t)
			r.store = store
			r.offload = func() (bool, error) { return false, nil }
			r.lan = func() ([]string, error) { return []string{"br-lan"}, nil }
			rule := subnet("0.0.0.0/0", false)
			rule.ID = "default"
			st := appliedState{ActiveNodeID: first, SecondNodeID: second, Ingress: []string{"br-lan"}, Rules: []core.RouteRule{rule}}
			action, want := "draft", 200
			if os.Getenv("VB_FAKE_MODULE_CHECK") == "1" {
				st.ActiveNodeID, st.SecondNodeID = "", ""
				m.auto = true
				action, want = "apply", 409
			}
			if err := store.Update(func(d *config.Document) error {
				d.Settings.ActiveNodeID, d.Settings.SecondNodeID = first, st.SecondNodeID
				d.Routes = st.Rules
				return d.SetPassword("synthetic-local-test")
			}); err != nil {
				t.Fatal(err)
			}
			if err := r.disk.replace(r.path(), encodeState(st), 0600); err != nil {
				t.Fatal(err)
			}
			a := &Adapter{vpn: m, routing: r, applier: &uciApplier{journal: newApplyJournal(t.TempDir() + "/pending")}}
			s, err := api.New(a, store, api.Options{})
			if err != nil {
				t.Fatal(err)
			}
			token := ""
			request := func(method, path string, body any, resp any) int {
				data, _ := json.Marshal(body)
				req := httptest.NewRequest(method, "http://localhost/api/v1/"+path, bytes.NewReader(data))
				req.Header.Set("Content-Type", "application/json")
				if token != "" {
					req.Header.Set("Authorization", "Bearer "+token)
				}
				rec := httptest.NewRecorder()
				s.Handler().ServeHTTP(rec, req)
				if err := json.Unmarshal(rec.Body.Bytes(), resp); err != nil {
					t.Fatal(rec.Code, err)
				}
				return rec.Code
			}
			var auth struct{ Token string }
			if request("POST", "auth/login", map[string]string{"password": "synthetic-local-test"}, &auth) != 200 {
				t.Fatal("login")
			}
			token = auth.Token
			var state core.Pair
			if request("GET", "pair", nil, &state) != 200 || state.Version == "" {
				t.Fatal("read")
			}
			var out struct {
				Detail string
				Errors []struct{ Message string }
			}
			send := func(in api.PairRequest, want int, why string) {
				out.Detail = ""
				out.Errors = nil
				before, _ := store.Load()
				old, _ := os.ReadFile(r.path())
				code := request("POST", "pair", in, &out)
				unchanged := len(out.Errors) > 0 && out.Errors[0].Message == "selection_unchanged"
				t.Logf("POST pair action=%s http=%d reason=%s unchanged=%t", in.Action, code, out.Detail, unchanged)
				if code != want || out.Detail != why || code == 409 && !unchanged {
					t.Fail()
				}
				after, _ := store.Load()
				now, _ := os.ReadFile(r.path())
				if !reflect.DeepEqual(before, after) || !bytes.Equal(old, now) || m.up != first {
					t.Fatal("unexpected state change")
				}
			}
			req := api.PairRequest{Action: action, Version: state.Version, ActiveNodeID: first, SecondNodeID: second, Rules: state.Draft}
			if want == 200 {
				send(req, 200, "")
			} else {
				send(req, 409, "resource_conflict")
			}
			if action == "draft" || host == "192.0.2.2" {
				if calls != 0 {
					t.Fatal("unnecessary DNS")
				}
			}
			if host == "192.0.2.2" {
				return
			}
			serverLookup = func(context.Context, string, string) ([]netip.Addr, error) { return nil, errors.New("offline") }
			if action == "draft" {
				req.SecondNodeID = ""
				req.ActiveNodeID = second
				req.Action = "apply"
				send(req, 409, "cannot resolve Endpoint")
			} else {
				send(req, 409, "cannot resolve Endpoint")
			}
			for _, act := range []string{"main", "second"} {
				req.Action = act
				req.Target = "absent"
				send(req, 409, "unknown_node")
				if act == "second" && action == "draft" {
					continue
				}
				req.Target = second
				send(req, 409, "cannot resolve Endpoint")
			}
		})
	}
}

type endpointSpy struct {
	fakeEngine
	got string
}

func (s *endpointSpy) Up(c vpn.NodeConfig) error {
	s.got = c.Endpoint
	return errors.New("stop before link setup")
}

func TestFirstEndpointOnly(t *testing.T) {
	old := serverLookup
	t.Cleanup(func() { serverLookup = old })
	calls := 0
	serverLookup = func(ctx context.Context, network, host string) ([]netip.Addr, error) {
		calls++
		if calls == 2 {
			return nil, errors.New("offline")
		}
		addr := "192.0.2.11"
		if calls >= 3 {
			addr = "192.0.2.22"
		}
		return []netip.Addr{netip.MustParseAddr(addr)}, nil
	}
	spy := &endpointSpy{}
	m, store := newTestVPN(t, spy)
	raw := strings.Replace(strings.Replace(sampleConf, "Jc = 4", "", 1), "203.0.113.20", "exit.test", 1)
	nodes, err := m.ImportConfig("", []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	id := nodes[0].ID
	d, _ := store.Load()
	sn := d.Nodes[0]
	a := &Adapter{vpn: m}
	run := func(start *Adapter) string {
		s := start.vpn
		s.mu.Lock()
		defer s.mu.Unlock()
		spy.got = ""
		if err := s.start(t.Context(), d, sn, true); err == nil {
			t.Fatal("fake link succeeded")
		}
		return spy.got
	}
	plan, err := a.prepareExits(t.Context(), d, id)
	if err != nil || calls != 1 {
		t.Fatal("preflight", err)
	}
	if got := run(plan); got != "192.0.2.11:51820" || calls != 1 {
		t.Fatal("lost first address")
	}
	if got := run(plan); got != "exit.test:51820" {
		t.Fatal("cached endpoint")
	}
	single := amneziawg.ToNodeConfig(sn.Endpoint, sn.Secret)
	if _, err := resolveServer(t.Context(), single, serverLookup); err == nil || err.Error() != "cannot resolve Endpoint" {
		t.Fatal("second lookup", err)
	}
	next, err := a.prepareExits(t.Context(), d, id)
	if err != nil {
		t.Fatal(err)
	}
	changed, err := resolveServer(t.Context(), single, serverLookup)
	if err != nil || run(next) != changed.Endpoint || changed.Endpoint != "192.0.2.22:51820" {
		t.Fatal("selection differs")
	}
	after, _ := store.Load()
	if after.Nodes[0].Endpoint != "exit.test:51820" || profileStamp(after, id) != id {
		t.Fatal("profile changed")
	}
	serverLookup = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("2001:db8::1")}, nil
	}
	if _, err := a.prepareExits(t.Context(), d, id); err != core.PairReason("candidate_unavailable") {
		t.Fatal("unexpected module support", err)
	}
}

func TestNodeNameImportHTTP(t *testing.T) {
	m, store := newTestVPN(t, &fakeEngine{})
	if err := store.Update(func(d *config.Document) error { return d.SetPassword("synthetic-local-test") }); err != nil {
		t.Fatal(err)
	}
	s, err := api.New(&Adapter{vpn: m, applier: &uciApplier{journal: newApplyJournal(t.TempDir() + "/pending")}}, store, api.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var auth struct{ Token string }
	call := func(method, path string, body any, code int, out any) {
		t.Helper()
		data, _ := json.Marshal(body)
		req := httptest.NewRequest(method, "http://localhost/api/v1/"+path, bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		if auth.Token != "" {
			req.Header.Set("Authorization", "Bearer "+auth.Token)
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code != code {
			t.Fatalf("%s %s: got %d want %d", method, path, rec.Code, code)
		}
		if out != nil && json.Unmarshal(rec.Body.Bytes(), out) != nil {
			t.Fatal("invalid reply")
		}
	}
	call("POST", "auth/login", map[string]string{"password": "synthetic-local-test"}, 200, &auth)
	original := "<b>Тест</b>"
	body := map[string]string{"kind": "awg-config", "content": "# Name = " + original + "\n" + sampleConf}
	var nodes []core.Node
	call("POST", "nodes/import", body, 201, &nodes)
	if len(nodes) != 1 || nodes[0].Name != original {
		t.Fatal("missing file name")
	}
	id := nodes[0].ID
	path := "nodes/" + id + "/name"
	edit := map[string]string{"name": "  Выбор  ", "expectedName": original}
	call("PUT", path, edit, 204, nil)
	call("PUT", path, edit, 409, nil)
	body["name"] = "Duplicate"
	call("POST", "nodes/import", body, 409, nil)
	body["name"] = "   "
	call("POST", "nodes/import", body, 201, &nodes)
	if nodes[0].ID != id || nodes[0].Name != "Выбор" {
		t.Fatal("reimport overwrote name")
	}
	body["content"] = strings.Replace(sampleConf, ":51820", ":51828", 1)
	call("POST", "nodes/import", body, 201, &nodes)
	if nodes[0].Name != nodes[0].Endpoint {
		t.Fatal("no endpoint fallback")
	}
}
