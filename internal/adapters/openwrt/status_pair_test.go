package openwrt

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/veilbridge-os/veilbridge/internal/api"
	"github.com/veilbridge-os/veilbridge/internal/config"
	"github.com/veilbridge-os/veilbridge/internal/core"
)

func TestCommittedPairStatus(t *testing.T) {
	a := subnet("192.0.2.0/24", false)
	a.ExitNodeID = "second"
	b := subnet("2001:db8::/32", true)
	pin, note := a, a
	pin.ExitNodeID = "first"
	note.Note = "changed"
	for _, tc := range []struct {
		name             string
		committed, draft []core.RouteRule
		changed          bool
	}{
		{"same", []core.RouteRule{a}, []core.RouteRule{a}, false},
		{"pin", []core.RouteRule{a}, []core.RouteRule{pin}, true},
		{"deleted", []core.RouteRule{a}, nil, true},
		{"empty", []core.RouteRule{}, nil, false},
		{"added", []core.RouteRule{}, []core.RouteRule{b}, true},
		{"note", []core.RouteRule{a}, []core.RouteRule{note}, false},
		{"order", []core.RouteRule{a, b}, []core.RouteRule{b, a}, false},
		{"multiplicity", []core.RouteRule{a, a}, []core.RouteRule{a}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := policyFixture(t)
			st := appliedState{ActiveNodeID: "first", SecondNodeID: "second", Ingress: []string{"lan"}, Rules: tc.committed}
			data := encodeState(st)
			if err := os.WriteFile(r.path(), data, 0600); err != nil {
				t.Fatal(err)
			}
			if err := r.store.Update(func(d *config.Document) error {
				d.Settings.ActiveNodeID, d.Settings.SecondNodeID = st.ActiveNodeID, st.SecondNodeID
				d.Routes = tc.draft
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			m := newVPNManager(r.store, &fakeEngine{})
			r.vpn = m
			m.up, m.other().up = "first", "second"
			m.pair = &pairPolicy{installed: true, applied: true}
			dev, err := net.InterfaceByName("lo")
			if err != nil {
				t.Skip("requires loopback")
			}
			for i, id := range []string{"first", "second"} {
				m.pair.exits[i] = pairExit{profile: id, index: dev.Index, present: func() bool { return true }}
			}
			r.marking = func(appliedState, bool) error { return errors.New("single table absent") }
			check := func(reason string) {
				t.Helper()
				s, e := r.Status()
				if e != nil || s.Unapplied != tc.changed || !strings.Contains(s.Error, reason) || s.AppliedEmpty || s.Protection || len(s.Rules) != len(tc.draft) {
					t.Errorf("want changed=%v reason=%q, got changed=%v error=%q err=%v", tc.changed, reason, s.Unapplied, s.Error, e)
				}
				for _, rule := range s.Rules {
					if rule.State != core.RuleRefused || len(rule.Paths) != 0 {
						t.Error("unverified path reported")
					}
				}
			}
			check("not verified")
			if tc.name != "same" {
				return
			}
			m.pair.fault = errors.New("test failure")
			check("routing fault")
			m.pair.fault = nil
			m.other().pending = &attempt{}
			check("connecting")
			m.other().pending = nil
			m.trialFailed = func() {}
			check("trial")
			m.trialFailed = nil
			m.pair.exits[1].present = func() bool { return false }
			check("exit unavailable")
			m.pair = nil
			check("routing fault")
			now, err := os.ReadFile(r.path())
			if err != nil || !bytes.Equal(data, now) {
				t.Fatal("snapshot changed")
			}
			if err = os.WriteFile(r.path(), []byte("broken"), 0600); err != nil {
				t.Fatal(err)
			}
			r.marking = func(appliedState, bool) error { return nil }
			if s, e := r.Status(); e != nil || !s.Protection {
				t.Fatal("missing emergency notice")
			}
			if err = os.WriteFile(r.path()+".clients", []byte("broken"), 0600); err != nil {
				t.Fatal(err)
			}
			if s, e := r.Status(); e != nil || s.Error == "" || s.Protection {
				t.Fatal("missing damaged snapshot error")
			}
			if err = os.WriteFile(r.store.Path(), []byte("broken"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, e := r.Status(); e == nil {
				t.Fatal("missing draft error")
			}
		})
	}
}

func TestPairStatusHTTP(t *testing.T) {
	r := policyFixture(t)
	d, err := r.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	st := appliedState{ActiveNodeID: "first", SecondNodeID: "second", Ingress: []string{"lan"}, Rules: d.Routes}
	if err = os.WriteFile(r.path(), encodeState(st), 0600); err != nil {
		t.Fatal(err)
	}
	d.Settings.ActiveNodeID, d.Settings.SecondNodeID = "first", "second"
	if err = d.SetPassword("synthetic-local-test"); err != nil {
		t.Fatal(err)
	}
	if err = r.store.Save(d); err != nil {
		t.Fatal(err)
	}
	r.vpn = newVPNManager(r.store, &fakeEngine{})
	r.marking = func(appliedState, bool) error { return errors.New("no single table") }
	a := &Adapter{vpn: r.vpn, routing: r, applier: &uciApplier{journal: newApplyJournal(t.TempDir() + "/pending")}}
	s, err := api.New(a, r.store, api.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var login struct{ Token string }
	request := func(method, path, body string, want int, out any) {
		t.Helper()
		req := httptest.NewRequest(method, "http://localhost/api/v1/"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if login.Token != "" {
			req.Header.Set("Authorization", "Bearer "+login.Token)
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("status %d want %d", rec.Code, want)
		}
		if out != nil && json.Unmarshal(rec.Body.Bytes(), out) != nil {
			t.Fatal("invalid reply")
		}
	}
	request("GET", "routes/status", "", 401, nil)
	request("POST", "auth/login", `{"password":"synthetic-local-test"}`, 200, &login)
	for _, deleted := range []bool{false, true} {
		if deleted {
			d.Routes = nil
			if err = r.store.Save(d); err != nil {
				t.Fatal(err)
			}
		}
		var out map[string]any
		request("GET", "routes/status", "", 200, &out)
		if out["unapplied"] != deleted || out["error"] != "routing fault" || out["pairRules"] != nil {
			t.Fatal("wrong response", out)
		}
	}
}
