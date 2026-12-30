package openwrt

import (
	"errors"
	"github.com/veilbridge-os/veilbridge/internal/core"
	"strings"
	"testing"
)

func TestUnselectedExitIsForwardOnly(t *testing.T) {
	st := pairedState()
	st.ActiveNodeID = "other"
	for i, v := range []string{"0.0.0.0/0", "::/0"} {
		st.Rules[i*4+1].Value = v
	}
	p, e := st.policy()
	if e != nil {
		t.Fatal(e)
	}
	script, e := p.script()
	pre, forward, ok := strings.Cut(script, " chain forward ")
	if e != nil || !ok || strings.Contains(pre, "counter drop") {
		t.Fatal("router input is blocked")
	}
	for _, prefix := range []string{"0.0.0.0/0", "::/0"} {
		if !strings.Contains(forward, prefix+" counter drop") || !strings.Contains(pre, prefix+" return") {
			t.Fatal("missing transit guard")
		}
	}
}
func TestTrialBlocksPolicyChange(t *testing.T) {
	r := policyFixture(t)
	r.statePath = ""
	st := appliedState{Rules: []core.RouteRule{}, Ingress: []string{"lan"}}
	r.trial.Lock()
	defer r.trial.Unlock()
	if err := r.publish(st); !errors.Is(err, core.ErrApplyInFlight) {
		t.Fatal("not refused", err)
	}
}

func TestTrialNetworkReaders(t *testing.T) {
	j := newApplyJournal(t.TempDir() + "/pending")
	a := &Adapter{applier: &uciApplier{journal: j}, routing: &routingManager{}}
	c := core.NewApplyCoordinator(a.applier).WithJournal(j)
	release, err := a.reserveTrial()
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if !newApplyJournal(j.path).TrialActive() {
		t.Fatal("missing reservation")
	}
	if err := c.ReadDraft(func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := c.Stage(func() error { t.Fatal("write ran"); return nil }); !errors.Is(err, core.ErrApplyInFlight) {
		t.Fatal(err)
	}
	if _, err := c.Apply(0); !errors.Is(err, core.ErrApplyInFlight) {
		t.Fatal(err)
	}
	if _, err := a.reserveTrial(); !errors.Is(err, core.ErrApplyInFlight) {
		t.Fatal(err)
	}
}
