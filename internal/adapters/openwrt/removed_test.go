package openwrt

import (
	"errors"
	"github.com/veilbridge-os/veilbridge/internal/core"
	"testing"
)

func TestRemovedIDs(t *testing.T) {
	old := appliedState{ActiveNodeID: "a", SecondNodeID: "b", Rules: []core.RouteRule{{ID: "one", ExitNodeID: "a"}, {ID: "two", ExitNodeID: "b"}, {ID: "free"}, {ID: "third", ExitNodeID: "c"}}}
	for _, tc := range []struct {
		keep   string
		remove []string
		ok     bool
	}{
		{"a", nil, true}, {"a", []string{"two"}, true}, {"b", []string{"one"}, true}, {"a", []string{"one"}, false}, {"a", []string{"third"}, false}, {"a", []string{"missing"}, false}, {"a", []string{"free"}, false}, {"a", []string{"two", "two"}, false}, {"b", []string{"two"}, false},
	} {
		in := core.Pair{ActiveNodeID: tc.keep, RemovedRuleIDs: tc.remove}
		if err := validateRemoval(in, old, map[string]bool{}); (err == nil) != tc.ok {
			t.Fatal(tc, err)
		}
		if len(tc.remove) > 0 && validateRemoval(in, old, map[string]bool{tc.remove[0]: true}) == nil {
			t.Fatal("removed and retained")
		}
	}
}
func TestRemovedWrongOperation(t *testing.T) {
	m, _ := recoveryFixture(t)
	r := policyFixture(t)
	st := pairedState()
	if err := r.disk.replace(r.path(), encodeState(st), 0600); err != nil {
		t.Fatal(err)
	}
	a := Adapter{vpn: m, routing: r}
	for _, act := range []string{"read", "main", "second", "keep", "undo", "probe", "draft", "apply"} {
		_, err := a.Pair(t.Context(), core.Pair{Action: act, SecondNodeID: st.SecondNodeID, RemovedRuleIDs: []string{"one"}})
		if !errors.Is(err, core.PairReason("invalid_rule")) {
			t.Fatal(act, err)
		}
	}
}
