package openwrt

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"testing"

	"github.com/veilbridge-os/veilbridge/internal/config"
	"github.com/veilbridge-os/veilbridge/internal/core"
)

func TestOldBytes(t *testing.T) {
	m, s := newTestVPN(t, &fakeEngine{})
	nodes, err := m.ImportConfig("", []byte(sampleConf))
	if err != nil {
		t.Fatal(err)
	}
	rules := []core.RouteRule{{ID: "row", Kind: core.RuleSubnet, Value: "192.0.2.0/24", Target: core.TargetTunnel}}
	if err := newRoutingManager(s).SetRules(rules); err != nil {
		t.Fatal(err)
	}
	read := func() []byte {
		b, e := os.ReadFile(s.Path())
		if e != nil {
			t.Fatal(e)
		}
		return b
	}
	// Full file digests from the same operations on the single-exit tree.
	const off = "b4a44d573cdb6918f399f147d198758285387e32350eb86fb39d39cff7100068"
	const on = "9092919749ff767e8041b4be917ea1fcecd4c75be6b92cdb7fb0c2cba2dcc7ce"
	const snapshot = "19aee261cea8d76014a575b8c9b40dcd885b049257b4629262ac122c2e1446fe"
	report := func(want string, b []byte) {
		t.Helper()
		if fmt.Sprintf("%x", sha256.Sum256(b)) != want {
			t.Fatal("legacy bytes changed")
		}
	}
	report(off, read())
	if err := m.Activate(nodes[0].ID); err != nil {
		t.Fatal(err)
	}
	report(on, read())
	doc, e := s.Load()
	if e != nil || s.Save(doc) != nil {
		t.Fatal("rewrite")
	}
	report(on, read())
	report(snapshot, encodeState(appliedState{Rules: doc.Routes, Ingress: []string{"lan"}}))
	if err := m.Deactivate(nodes[0].ID); err != nil {
		t.Fatal(err)
	}
	report(off, read())
}

func TestExitIdentity(t *testing.T) {
	a := core.RouteRule{ID: "row", Kind: core.RuleSubnet, Value: "192.0.2.0/24", Target: core.TargetTunnel, ExitNodeID: "first"}
	b := a
	b.ExitNodeID = "other"
	state := core.RoutingState{Applied: []core.RouteRule{a}}
	for _, id := range []string{"", "other"} {
		b.ExitNodeID = id
		draft := []core.RouteRule{b}
		st := core.EvaluateRules(draft, core.RulesConnection{}, state, nil)
		if !st.Unapplied || st.Rules[0].State != core.RuleApplying || core.SavedID(a, draft) != "" {
			t.Fatal("lost profile identity")
		}
	}
	b = a
	b.Note, b.ID = "other", "different"
	if core.SavedID(a, []core.RouteRule{b}) != b.ID {
		t.Fatal("row identity")
	}
	b.Target, b.ExitNodeID = core.TargetDirect, ""
	if core.MatchRule(netip.MustParseAddr("192.0.2.1"), []core.RouteRule{a, b}).ID != b.ID {
		t.Fatal("direct must win")
	}
}

func TestExitPersistenceAndRefusal(t *testing.T) {
	for _, mode := range []string{"second", "rule", "both", "snapshot", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			e := &switchEngine{}
			m, s := newTestVPN(t, e)
			nodes, err := m.ImportConfig("", []byte(sampleConf))
			if err != nil {
				t.Fatal(err)
			}
			first := nodes[0].ID
			other := importOther(t, m)
			r := newRoutingManager(s)
			r.statePath = s.Path() + ".legacy"
			m.checkSnapshot = r.checkSnapshot
			doc, err := s.Load()
			if err != nil {
				t.Fatal(err)
			}
			doc.Settings.ActiveNodeID = first
			pin := core.RouteRule{ID: "row", Kind: core.RuleSubnet, Value: "192.0.2.0/24", Target: core.TargetTunnel, ExitNodeID: other}
			if mode == "second" || mode == "both" {
				doc.Settings.SecondNodeID = other
			}
			if mode == "rule" || mode == "both" {
				doc.Routes = []core.RouteRule{pin}
			}
			if err := s.Save(doc); err != nil {
				t.Fatal(err)
			}
			if mode == "snapshot" || mode == "legacy" {
				st := appliedState{Rules: []core.RouteRule{pin}, Ingress: []string{"lan"}}
				path, data := r.path(), encodeState(st)
				if mode == "legacy" {
					path = r.statePath
					data, err = json.Marshal(st)
				}
				if err != nil || os.WriteFile(path, data, 0600) != nil {
					t.Fatal("snapshot setup")
				}
				if _, err := r.readSnapshot(); !errors.Is(err, core.ErrMultipleExits) {
					t.Fatal("accepted snapshot")
				}
				st.Rules[0].ExitNodeID = first
				if mode == "snapshot" && bytes.Equal(data, encodeState(st)) {
					t.Fatal("unchanged snapshot")
				}
			} else if err := r.SetRules(nil); !errors.Is(err, core.ErrMultipleExits) {
				t.Fatal("old edit overwrote bindings")
			}
			raw, err := os.ReadFile(s.Path())
			if err != nil {
				t.Fatal(err)
			}
			before, _ := os.Stat(s.Path())
			loaded, err := s.Load()
			if err != nil {
				t.Fatal(err)
			}
			for _, err := range []error{m.Activate(first), m.Restore(), m.RemoveNode(other), r.SetRules([]core.RouteRule{pin}), r.Apply()} {
				if !errors.Is(err, core.ErrMultipleExits) {
					t.Fatalf("expected refusal, got %v", err)
				}
			}
			after, _ := os.Stat(s.Path())
			if !os.SameFile(before, after) || e.starts != 0 {
				t.Fatal("unexpected write or engine start")
			}
			if err := s.Save(loaded); err != nil {
				t.Fatal(err)
			}
			again, err := os.ReadFile(s.Path())
			if err != nil || !bytes.Equal(raw, again) {
				t.Fatal("round trip changed bytes")
			}
			if mode == "both" {
				if err := s.Update(func(d *config.Document) error { d.Settings.ActiveNodeID = ""; return nil }); err != nil {
					t.Fatal(err)
				}
				d, err := s.Load()
				if err != nil || d.Routes[0].ExitNodeID != other || d.Settings.SecondNodeID != other {
					t.Fatal("pin moved")
				}
			}
		})
	}
}
