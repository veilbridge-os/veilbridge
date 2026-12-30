package openwrt

import (
	"bytes"
	"context"
	"errors"
	"net/netip"
	"os"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/config"
	"github.com/veilbridge-os/veilbridge/internal/core"
)

func pairedState() appliedState {
	st := appliedState{ActiveNodeID: "first", SecondNodeID: "second", Ingress: []string{"br-lan"}}
	for _, prefix := range []string{"192.0.2.0/32", "2001:db8::/128"} {
		a := netip.MustParsePrefix(prefix)
		for _, id := range []string{"", "first", "second", "direct"} {
			r := subnet(a.String(), id == "direct")
			if id != "direct" {
				r.ExitNodeID = id
			}
			st.Rules = append(st.Rules, r)
			a = netip.PrefixFrom(a.Addr().Next(), a.Bits())
		}
	}
	return st
}

func TestAppliedPairIdentity(t *testing.T) {
	st := pairedState()
	b := encodeState(st)
	for _, tamper := range [][2]string{{"activeNodeID", "first"}, {"secondNodeID", "second"}, {"exitNodeID", "first"}} {
		bad := bytes.Replace(b, []byte(`"`+tamper[0]+`":"`+tamper[1]+`"`), []byte(`"`+tamper[0]+`":"other"`), 1)
		if _, err := decodeSnapshot(bad); err == nil {
			t.Fatal("unprotected field", tamper)
		}
	}
	m, s := newTestVPN(t, nil)
	d, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	d.Settings.ActiveNodeID, d.Settings.SecondNodeID = "second", "first"
	st, err = decodeSnapshot(b)
	if err != nil {
		t.Fatal(err)
	}
	m.pair, err = st.policy()
	if err != nil {
		t.Fatal(err)
	}
	if *m.selection(d) != "first" || *m.other().selection(d) != "second" {
		t.Fatal("draft moved applied exits")
	}
	st.ActiveNodeID = "replacement"
	p, err := st.policy()
	if err != nil {
		t.Fatal(err)
	}
	if len(p.blocked) != 2 || len(p.exits[0].prefixes) != 2 || len(p.exits[1].prefixes) != 2 || len(p.direct) != 2 {
		t.Fatal("wrong groups")
	}
	for _, i := range []int{0, 4} {
		if !p.exits[0].prefixes[i/4].Contains(netip.MustParsePrefix(st.Rules[i].Value).Addr()) || p.blocked[i/4].String() != st.Rules[i+1].Value {
			t.Fatal("pin followed slot")
		}
	}
	script, err := p.script()
	if err != nil || strings.Contains(script, "oifname") || strings.Count(script, "counter drop") < 6 {
		t.Fatal("guard opened too soon")
	}
	st.SecondNodeID = st.ActiveNodeID
	if _, err := decodeSnapshot(encodeState(st)); err == nil {
		t.Fatal("duplicate profile")
	}
}

func TestAppliedPairEarlyGuard(t *testing.T) {
	dir := t.TempDir()
	prev := appliedStatePath
	appliedStatePath = dir + "/legacy"
	defer func() { appliedStatePath = prev }()
	t.Setenv("PATH", dir)
	t.Setenv("CAPTURE", dir+"/script")
	if err := os.WriteFile(dir+"/nft", []byte(`#!/bin/sh
case "$1" in
 -t) test "$5" = vb_pair && /bin/cat "$CAPTURE" 2>/dev/null;;
 list) exit 0;;
 -f) /bin/cat > "$CAPTURE";;
 *) exit 2;;
esac
`), 0700); err != nil {
		t.Fatal(err)
	}
	st := pairedState()
	data := encodeState(st)
	if err := os.WriteFile(dir+"/routing.json", data, 0600); err != nil {
		t.Fatal(err)
	}
	path := dir + "/config.json"
	store := config.NewStore(path)
	if err := store.Update(func(d *config.Document) error { d.Settings.ActiveNodeID = "ignored"; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := BootRouting(path, false); err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile(dir + "/script")
	if err != nil || bytes.Contains(script, []byte("oifname")) {
		t.Fatal("early guard")
	}
	for _, r := range st.Rules {
		suffix := " counter drop"
		if r.Target == core.TargetDirect {
			suffix = " return"
		}
		if !bytes.Contains(script, []byte(r.Value+suffix)) {
			t.Fatal("missing protection or exception")
		}
	}
	r := newRoutingManager(store)
	r.statePath = appliedStatePath
	if !errors.Is(r.SetRules(nil), core.ErrMultipleExits) || !errors.Is(r.Apply(), core.ErrMultipleExits) {
		t.Fatal("legacy write")
	}
	if raw, err := os.ReadFile(r.path()); err != nil || !bytes.Equal(data, raw) {
		t.Fatal("boot rewrote snapshot")
	}
	if err := os.WriteFile(r.path(), []byte("damaged"), 0600); err != nil {
		t.Fatal(err)
	}
	if BootRouting(path, false) == nil {
		t.Fatal("accepted damage")
	}
	script, err = os.ReadFile(dir + "/script")
	if err != nil || !bytes.Contains(script, []byte("counter drop")) || bytes.Contains(script, []byte("oifname")) {
		t.Fatal("missing fallback")
	}
}

func TestAppliedPairCommitBoundaries(t *testing.T) {
	for _, phase := range []string{"cancel", "timeout", "rename", "sync", "keep", "rollbackFailure"} {
		t.Run(phase, func(t *testing.T) {
			r := policyFixture(t)
			old := pairedState()
			if err := r.disk.replace(r.path(), encodeState(old), 0600); err != nil {
				t.Fatal(err)
			}
			candidate := old
			candidate.SecondNodeID = "new"
			if phase == "rename" {
				r.disk.rename = func(string, string) error { return syscall.ENOSPC }
			}
			if phase == "sync" {
				r.disk.syncDir = func(string) error { return syscall.EIO }
			}
			synctest.Test(t, func(t *testing.T) {
				releases, undos := 0, 0
				finish := trialWindow(time.Second, func() error { return r.disk.replace(r.path(), encodeState(candidate), 0600) }, func() error {
					undos++
					if phase == "rollbackFailure" {
						return syscall.EIO
					}
					return nil
				}, func() { releases++ })
				if st, e := r.readSnapshot(); e != nil || st.SecondNodeID != "second" {
					t.Fatal("crash before confirmation")
				}
				if phase == "timeout" {
					time.Sleep(2 * time.Second)
					synctest.Wait()
				}
				err := finish(phase != "cancel" && phase != "rollbackFailure")
				want := "second"
				if phase == "keep" || phase == "sync" {
					want = "new"
				}
				if phase == "sync" && !errors.Is(err, core.ErrUncertain) || phase == "rename" && !errors.Is(err, syscall.ENOSPC) || phase == "rollbackFailure" && !errors.Is(err, syscall.EIO) {
					t.Fatal(err)
				}
				if st, e := r.readSnapshot(); e != nil || st.SecondNodeID != want {
					t.Fatal("wrong recovery generation")
				}
				if finish(false) != core.ErrNoApplyInFlight || releases != 1 || (undos == 1) != (want == "second") {
					t.Fatal("repeated transition")
				}
			})
		})
	}
}

func TestAppliedPairExcludesNetworkApply(t *testing.T) {
	j := newApplyJournal(t.TempDir() + "/pending")
	rec := core.ApplyRecord{SnapshotID: "uci-20260101T000000Z", Token: "trial", Deadline: time.Now().Add(time.Minute)}
	if err := j.Save(rec); err != nil {
		t.Fatal(err)
	}
	a := &Adapter{routing: &routingManager{}, applier: &uciApplier{journal: j}}
	if _, err := a.tryExit(context.Background(), true, "other", time.Second); !errors.Is(err, core.ErrApplyInFlight) {
		t.Fatal(err)
	}
	if got, pending, err := j.Load(); err != nil || !pending || got.Token != rec.Token {
		t.Fatal("lost pending network change")
	}
}

func TestAppliedPairFailedStart(t *testing.T) {
	m, sn := recoveryFixture(t)
	m.pair.applied = true
	m.up = sn.ID
	peer := m.other()
	peer.up = m.pair.exits[1].profile
	peer.upSeq = 7
	st := pairedState()
	st.ActiveNodeID = sn.ID
	st.SecondNodeID = peer.up
	st.Rules[1].ExitNodeID = sn.ID
	r := policyFixture(t)
	r.vpn = m
	if err := r.disk.replace(r.path(), encodeState(st), 0600); err != nil {
		t.Fatal(err)
	}
	j := newApplyJournal(t.TempDir() + "/pending")
	a := &Adapter{vpn: m, routing: r, applier: &uciApplier{journal: j}}
	if _, err := a.tryExit(t.Context(), false, "missing", time.Minute); err == nil || m.up != sn.ID {
		t.Fatal("invalid choice interrupted old exit")
	}
	var candidate string
	if err := m.store.Update(func(d *config.Document) error {
		copy := sn
		copy.Secret.MTU = 1311
		d.Nodes = append(d.Nodes, copy)
		d.Nodes[len(d.Nodes)-1].ID = "staged"
		candidate = profileStamp(d, "staged")
		d.Nodes[len(d.Nodes)-1].ID = candidate
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if finish, err := a.tryExit(t.Context(), false, candidate, time.Minute); finish != nil || !errors.Is(err, errPairConflict) {
		t.Fatalf("expected failed candidate: %v", err)
	}
	// This fake manager has no module, so even the rollback cannot start.
	if m.pair.exits[0].profile != sn.ID || m.pair.exits[0].index != 0 || m.up != "" || m.paused || peer.upSeq != 7 || peer.up != st.SecondNodeID {
		t.Fatal("failed rollback did not preserve the old reservation")
	}
	if raw, err := os.ReadFile(r.path()); err != nil || !bytes.Equal(raw, encodeState(st)) {
		t.Fatal("rollback wrote the trial")
	}
	if !r.trial.TryLock() {
		t.Fatal("trial still locked")
	}
	r.trial.Unlock()
}

func TestAppliedPairVerifyBeforeOpening(t *testing.T) {
	for _, mode := range []string{"missing", "wrong", "lost", "ok"} {
		t.Run(mode, func(t *testing.T) {
			m, sn := recoveryFixture(t)
			p := m.pair
			p.applied = true
			p.exits[0].present = func() bool { return mode != "lost" }
			run := p.run
			added := false
			p.run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
				if strings.Contains(strings.Join(args, " "), "dev awg0 table 147") {
					added = true
				}
				if added && args[0] == "-4" && args[len(args)-1] == "all" && mode != "missing" {
					dev := "awg0"
					if mode == "wrong" {
						dev = "vbawg1"
					}
					return []byte("default dev " + dev + " table 147"), nil
				}
				return run(ctx, name, args...)
			}
			err := p.connect(0, sn.ID, "awg0", 5, []string{"0.0.0.0/0"})
			if !added || (err == nil) != (mode == "ok") || (p.exits[0].index > 0) != (mode == "ok") {
				t.Fatal("unverified route", err)
			}
		})
	}
}
