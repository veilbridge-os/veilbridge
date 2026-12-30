package openwrt

import (
	"bytes"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/veilbridge-os/veilbridge/internal/core"
)

func TestPrefixPriority(t *testing.T) {
	for _, family := range [][]string{{"0.0.0.0/0", "192.0.2.0/24", "192.0.2.5/32", "192.0.2.6/32"}, {"::/0", "2001:db8::/64", "2001:db8::5/128", "2001:db8::6/128"}} {
		for _, owners := range [][3]string{{"", "second", ""}, {"second", "", "second"}, {"gone", "second", ""}, {"", "gone", "second"}} {
			st := pairedState()
			st.Rules = nil
			for i, id := range owners {
				r := subnet(family[i], false)
				r.ExitNodeID = id
				st.Rules = append(st.Rules, r)
			}
			st.Rules = append(st.Rules, subnet(family[3], true))
			for range 2 {
				slices.Reverse(st.Rules)
				p, err := st.policy()
				if err != nil {
					t.Fatal(err)
				}
				for _, active := range []int{0, 1} {
					p.exits[active].index = 7
					p.exits[1-active].index = 0
					script, err := p.script()
					if err != nil {
						t.Fatal(err)
					}
					for _, chain := range strings.Split(script, " chain forward ") {
						last := -1
						for i := 3; i >= 0; i-- {
							at := strings.Index(chain, "daddr "+family[i]+" ")
							if at <= last {
								t.Fatalf("wrong priority for %v, owners %v", family, owners)
							}
							last = at
						}
					}
				}
			}
		}
	}
}

func TestPrefixConflict(t *testing.T) {
	for _, family := range [][2]string{{"192.0.2.1/24", "192.0.2.254/24"}, {"2001:db8::1/64", "2001:db8::2/64"}} {
		for _, id := range []string{"second", "first", "missing"} {
			st := pairedState()
			a, b := subnet(family[0], false), subnet(family[1], false)
			b.ExitNodeID = id
			st.Rules = []core.RouteRule{a, b}
			if _, err := decodeSnapshot(encodeState(st)); err == nil {
				t.Error("ambiguous snapshot accepted")
			}
			r := policyFixture(t)
			old, err := os.ReadFile(r.path())
			if err != nil {
				t.Fatal(err)
			}
			r.load = nil
			if err := st.validate(); err == nil {
				t.Fatal("ambiguous choice accepted before publish")
			}
			if err := r.publish(st); err == nil {
				t.Fatal("published conflicting prefixes")
			}
			now, err := os.ReadFile(r.path())
			if err != nil || !bytes.Equal(old, now) {
				t.Fatal("changed prior snapshot")
			}
			st.Rules[1].ExitNodeID = ""
			p, err := st.policy()
			if err != nil || len(p.exits[0].prefixes) != 1 {
				t.Fatal("identical action not coalesced")
			}
		}
	}
}

func TestPrefixLivePublication(t *testing.T) {
	m, _ := recoveryFixture(t)
	r := policyFixture(t)
	r.vpn = m
	p := m.pair
	p.applied = true
	st := appliedState{ActiveNodeID: p.exits[0].profile, SecondNodeID: p.exits[1].profile, Ingress: []string{"lan"}}
	broad, host := subnet("0.0.0.0/0", false), subnet("192.0.2.3/32", false)
	host.ExitNodeID = st.SecondNodeID
	st.Rules = []core.RouteRule{broad, host}
	if err := r.publish(st); err != nil {
		t.Fatal(err)
	}
	if len(p.exits[1].prefixes) != 1 || p.exits[1].prefixes[0].String() != host.Value {
		t.Fatal("old policy still live")
	}
	prior, err := os.ReadFile(os.Getenv("LAB") + "/live")
	if err != nil {
		t.Fatal(err)
	}
	host.Value = "192.0.2.3/0"
	st.Rules[1] = host
	if err := r.publish(st); err == nil {
		t.Fatal("conflict accepted")
	}
	got, err := os.ReadFile(os.Getenv("LAB") + "/live")
	if err != nil || !bytes.Equal(prior, got) {
		t.Fatal("changed live rules")
	}
}
