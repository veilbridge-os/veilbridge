package openwrt

import (
	"context"
	"errors"
	"os"
	"slices"
	"syscall"
	"testing"

	"github.com/veilbridge-os/veilbridge/internal/core"
	"github.com/veilbridge-os/veilbridge/internal/routing"
)

func TestMarkerInvalidFormat(t *testing.T) {
	for _, raw := range []string{"broken", "", "null", `["*"]`, `["bad name"]`, `[""]`} {
		t.Run(raw, func(t *testing.T) {
			m := policyFixture(t)
			m.lan = func() ([]string, error) { return []string{"lan"}, nil }
			path := m.path() + ".clients"
			if e := os.WriteFile(path, []byte(raw), 0600); e != nil {
				t.Fatal(e)
			}
			if e := m.rebind(); e != nil {
				t.Fatal(e)
			}
			if names, e := m.marker(); e != nil || len(names) != 1 || names[0] != "lan" {
				t.Error("did not repair on rebind")
			}
			if e := os.WriteFile(path, []byte(raw), 0600); e != nil {
				t.Fatal(e)
			}
			if e := m.publish(appliedState{Rules: []core.RouteRule{}, Ingress: []string{"lo"}}); e != nil {
				t.Fatal(e)
			}
		})
	}
}
func TestMarkerBothDamaged(t *testing.T) {
	m := policyFixture(t)
	m.lan = func() ([]string, error) { return []string{"lan"}, nil }
	for _, p := range []string{m.path(), m.path() + ".clients"} {
		if e := os.WriteFile(p, []byte("broken"), 0600); e != nil {
			t.Fatal(e)
		}
	}
	if e := m.rebind(); e != nil {
		t.Error(e)
	}
	if e := m.Apply(); e != nil {
		t.Fatal(e)
	}
}

func TestMarkerReadWriteAndLoadErrors(t *testing.T) {
	t.Run("read", func(t *testing.T) {
		m := policyFixture(t)
		path := m.path() + ".clients"
		if e := os.Rename(path, path+".saved"); e != nil {
			t.Fatal(e)
		}
		if e := os.Mkdir(path, 0700); e != nil {
			t.Fatal(e)
		}
		for _, f := range []func() error{m.rebind, m.Apply, m.restore} {
			if e := f(); !errors.Is(e, syscall.EISDIR) {
				t.Fatalf("marker I/O failure: %v", e)
			}
		}
	})
	t.Run("write", func(t *testing.T) {
		m := policyFixture(t)
		if e := os.WriteFile(m.path()+".clients", nil, 0600); e != nil {
			t.Fatal(e)
		}
		m.disk.rename = func(string, string) error { return syscall.ENOSPC }
		m.load = func(context.Context, routing.Generator, []core.RouteRule) error {
			t.Fatal("changed live rules")
			return nil
		}
		for _, f := range []func() error{m.rebind, m.Apply, m.restore} {
			if e := f(); !errors.Is(e, syscall.ENOSPC) {
				t.Fatalf("marker write: %v", e)
			}
		}
	})
	t.Run("load", func(t *testing.T) {
		m := policyFixture(t)
		if e := m.putClients([]string{"lan", "other"}); e != nil {
			t.Fatal(e)
		}
		failed := errors.New("nft failed")
		m.load = func(context.Context, routing.Generator, []core.RouteRule) error { return failed }
		if e := m.publish(appliedState{Rules: []core.RouteRule{}, Ingress: []string{"lo"}}); !errors.Is(e, failed) {
			t.Fatal(e)
		}
		names, e := m.marker()
		if e != nil || !slices.Equal(names, []string{"lan", "other"}) {
			t.Fatal("weakened the existing marker")
		}
	})
}

func TestMarkerRestoreThenSnapshotLoss(t *testing.T) {
	m := policyFixture(t)
	if e := m.SetRules(nil); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(m.path()+".clients", []byte("null"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := m.restore(); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(m.path(), []byte("broken"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := m.restore(); !errors.Is(e, errGuardActive) {
		t.Fatal(e)
	}
	if e := m.Apply(); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(m.path()+".clients", nil, 0600); e != nil {
		t.Fatal(e)
	}
	if e := m.rebind(); e != nil {
		t.Fatal(e)
	}
	if names, e := m.marker(); e != nil || len(names) != 0 {
		t.Fatal("empty snapshot gained protection")
	}
	if s, e := m.Status(); e != nil || !s.AppliedEmpty || s.Protection {
		t.Fatal("empty policy not reported")
	}
}

func TestMarkerNoTrustedScope(t *testing.T) {
	m := policyFixture(t)
	if e := os.Remove(m.path()); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(m.path()+".clients", []byte(`["*"]`), 0600); e != nil {
		t.Fatal(e)
	}
	m.load = func(context.Context, routing.Generator, []core.RouteRule) error {
		t.Fatal("untrusted scope changed live rules")
		return nil
	}
	if e := m.restore(); e == nil {
		t.Fatal("missing snapshot treated as first migration")
	}
	if e := m.rebind(); e != nil {
		t.Fatal(e)
	}
	if s, e := m.Status(); e != nil || s.Error == "" || s.Protection || s.AppliedEmpty {
		t.Fatal("no warning")
	}
	m.offload = func() (bool, error) { return true, nil }
	if e := m.Apply(); !errors.Is(e, core.ErrFlowOffloading) {
		t.Fatal(e)
	}
}
