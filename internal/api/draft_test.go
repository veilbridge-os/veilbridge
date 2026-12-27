package api_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/api"
	"github.com/veilbridge-os/veilbridge/internal/core"
	"github.com/veilbridge-os/veilbridge/internal/core/mock"
)

func (n *draftNetwork) ReadDraft(rows func([]byte) bool) ([]core.ConfigChange, error) {
	if n.draftErr != nil {
		return nil, n.draftErr
	}
	var raw []byte
	if n.hidden != 0 || len(n.draft) > 0 {
		raw = []byte{n.hidden}
	}
	if !rows(raw) {
		return nil, nil
	}
	return n.StagedChanges()
}

func TestDraftVersion(t *testing.T) {
	base, token, a := wifiServer(t)
	ap := a.Adapter.Applier().(*mock.Applier)
	a.net.draft = []core.ConfigChange{{Label: "Example", To: "••••"}}
	read := func() api.ReviewedDraft {
		resp := do(t, http.MethodGet, base+"/apply/changes", token, nil)
		defer resp.Body.Close()
		var out api.ReviewedDraft
		if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&out) != nil || len(out.DraftVersion) != 64 || len(out.Changes) != 1 {
			t.Fatal("missing review")
		}
		return out
	}
	apply := func(v any, status int) *http.Response {
		resp := do(t, http.MethodPost, base+"/apply", token, map[string]any{"draft_version": v})
		t.Cleanup(func() { resp.Body.Close() })
		if resp.StatusCode != status {
			t.Fatalf("status %d, want %d", resp.StatusCode, status)
		}
		return resp
	}
	first := read()
	for _, v := range []any{"", nil, "broken", 42} {
		apply(v, 422)
	}
	a.net.hidden++
	resp := apply(first.DraftVersion, 409)
	var conflict api.DraftConflict
	latest := read()
	if json.NewDecoder(resp.Body).Decode(&conflict) != nil || conflict.Draft == nil ||
		conflict.Draft.DraftVersion != latest.DraftVersion || latest.DraftVersion == first.DraftVersion ||
		len(conflict.Draft.Changes) != 1 || conflict.Draft.Changes[0].To != first.Changes[0].To {
		t.Fatal("missing updated masked review")
	}
	a.net.draftErr = errors.New("unavailable")
	apply(latest.DraftVersion, 502)
	failed := do(t, http.MethodGet, base+"/apply/changes", token, nil)
	failed.Body.Close()
	if failed.StatusCode != 502 || ap.Snapshots != 0 || ap.Commits != 0 {
		t.Fatal("refusal must precede snapshot and commit")
	}
	a.net.draftErr = nil
	apply(latest.DraftVersion, 200)
	if ap.Snapshots != 1 || ap.Commits != 1 {
		t.Fatal("matching review was not applied once")
	}
	do(t, http.MethodPost, base+"/apply/revert", token, nil).Body.Close()
}

func TestDiscardPushesDraftChangeInIdlePhase(t *testing.T) {
	base, token, a := wifiServer(t)
	a.net.draft = []core.ConfigChange{{Label: "Example"}}
	r, closeStream := openStream(t, base, token)
	defer closeStream()
	readEvent(t, r, "apply", 2*time.Second)
	resp := do(t, http.MethodDelete, base+"/apply/changes", token, nil)
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatal("discard failed")
	}
	readEvent(t, r, "apply", 2*time.Second)
}

func TestLegacyApplyDoesNotRequireDraftRead(t *testing.T) {
	base, token, a := wifiServer(t)
	a.net.draftErr = errors.New("unavailable")
	resp := do(t, http.MethodPost, base+"/apply", token, map[string]int{"timeout_seconds": 30})
	resp.Body.Close()
	if resp.StatusCode != 200 || a.Adapter.Applier().(*mock.Applier).Commits != 1 {
		t.Fatal("legacy apply rejected")
	}
	do(t, http.MethodPost, base+"/apply/revert", token, nil).Body.Close()
}

func TestReviewDoesNotSurviveNewServerKey(t *testing.T) {
	read := func() string {
		base, token, a := wifiServer(t)
		a.net.draft = []core.ConfigChange{{Label: "Example", To: "••••"}}
		resp := do(t, http.MethodGet, base+"/apply/changes", token, nil)
		defer resp.Body.Close()
		var review api.ReviewedDraft
		if json.NewDecoder(resp.Body).Decode(&review) != nil || review.DraftVersion == "" {
			t.Fatal("missing review")
		}
		return review.DraftVersion
	}
	if read() == read() {
		t.Fatal("same raw draft must not have a predictable cross-server version")
	}
}

func TestDiscardReviewedDraft(t *testing.T) {
	base, token, a := wifiServer(t)
	a.net.draft = []core.ConfigChange{{Label: "A", To: "••••"}}
	read := func() api.ReviewedDraft {
		resp := do(t, "GET", base+"/apply/changes", token, nil)
		defer resp.Body.Close()
		var out api.ReviewedDraft
		if json.NewDecoder(resp.Body).Decode(&out) != nil || out.DraftVersion == "" {
			t.Fatal("missing review")
		}
		return out
	}
	discard := func(version any, status int) {
		resp := do(t, "DELETE", base+"/apply/changes", token, map[string]any{"draft_version": version})
		defer resp.Body.Close()
		if resp.StatusCode != status {
			t.Fatalf("discard returned %d, want %d", resp.StatusCode, status)
		}
		if status == 409 {
			var conflict api.DraftConflict
			if json.NewDecoder(resp.Body).Decode(&conflict) != nil || conflict.Draft == nil || conflict.Draft.DraftVersion != read().DraftVersion || len(conflict.Draft.Changes) != len(a.net.draft) {
				t.Fatal("missing current draft")
			}
		}
	}
	first := read()
	for _, v := range []any{"", nil, "bad", 42} {
		discard(v, 422)
	}
	a.net.hidden++
	discard(first.DraftVersion, 409)
	if len(a.net.draft) != 1 {
		t.Fatal("removed a different masked value")
	}
	second := read()
	a.net.hidden++
	a.net.draft = append(a.net.draft, core.ConfigChange{Label: "B"})
	discard(second.DraftVersion, 409)
	if len(a.net.draft) != 2 {
		t.Fatal("removed unseen changes")
	}
	latest := read()
	a.net.draftErr = errors.New("unavailable")
	discard(latest.DraftVersion, 502)
	if len(a.net.draft) != 2 {
		t.Fatal("discarded unreadable draft")
	}
	a.net.draftErr = nil
	discard(latest.DraftVersion, 204)
	if len(a.net.draft) != 0 {
		t.Fatal("reviewed draft not discarded")
	}
}

func TestWANReceiptAndStaleActions(t *testing.T) {
	base, token, a := wifiServer(t)
	read := func() string {
		resp := do(t, "GET", base+"/apply/changes", token, nil)
		defer resp.Body.Close()
		var out api.ReviewedDraft
		if json.NewDecoder(resp.Body).Decode(&out) != nil || out.DraftVersion == "" {
			t.Fatal("missing review")
		}
		return out.DraftVersion
	}
	for i := range 2 {
		before := read()
		resp := do(t, "PUT", base+"/network/wan", token, map[string]any{"proto": "dhcp"})
		var out api.ChangesOutput
		err := json.NewDecoder(resp.Body).Decode(&out.Body)
		resp.Body.Close()
		if err != nil || out.Body.PreviousEmpty != (i == 0) || before != out.Body.PreviousVersion || read() != out.Body.SavedVersion || before == out.Body.SavedVersion {
			t.Fatal("incorrect save receipt")
		}
	}
	version := read()
	submit := func(method, path string, status int) {
		resp := do(t, method, base+path, token, map[string]any{"draft_version": version})
		resp.Body.Close()
		if resp.StatusCode != status {
			t.Fatalf("%s got %d want %d", method, resp.StatusCode, status)
		}
	}
	submit("DELETE", "/apply/changes", 204)
	submit("DELETE", "/apply/changes", 409)
	submit("POST", "/apply", 409)
	version = read()
	submit("POST", "/apply", 200)
	submit("POST", "/apply", 409)
	submit("DELETE", "/apply/changes", 409)
	if a.Adapter.Applier().(*mock.Applier).Commits != 1 {
		t.Fatal("repeat apply")
	}
	do(t, "POST", base+"/apply/revert", token, nil).Body.Close()
}

func TestStageReceiptsUseCompleteDraft(t *testing.T) {
	base, token, a := wifiServer(t)
	stage := func(method, path string, body any, status int) api.StagedDraft {
		t.Helper()
		resp := do(t, method, base+path, token, body)
		defer resp.Body.Close()
		var out api.StagedDraft
		if resp.StatusCode != status {
			t.Fatalf("%s status %d, want %d", path, resp.StatusCode, status)
		}
		if status == 200 && json.NewDecoder(resp.Body).Decode(&out) != nil {
			t.Fatal("missing receipt")
		}
		return out
	}
	for _, req := range []struct {
		method, path string
		body         any
	}{
		{"PUT", "/wifi/radios/radio1", map[string]any{"enabled": true, "channel": "auto", "width": 80}},
		{"PUT", "/wifi/country", map[string]string{"country": "US"}},
		{"PUT", "/wifi/guest", map[string]bool{"enabled": false}},
		{"DELETE", "/wifi/guest", nil},
	} {
		out := stage(req.method, req.path, req.body, 200)
		if !out.PreviousEmpty || len(out.PreviousVersion) != 64 || len(out.SavedVersion) != 64 {
			t.Fatal("missing empty-draft proof", req.path)
		}
	}
	a.net.hidden = 42
	stage("DELETE", "/wifi/guest", nil, 409)
	wan := map[string]string{"proto": "dhcp"}
	out := stage("PUT", "/network/wan", wan, 200)
	if out.PreviousEmpty || out.PreviousVersion == "" || out.SavedVersion == out.PreviousVersion {
		t.Fatal("invisible edit treated as empty")
	}
	a.net.failAfter = true
	out = stage("PUT", "/network/wan", wan, 200)
	if out.PreviousVersion == "" || out.SavedVersion != "" || out.PreviousEmpty {
		t.Fatal("failed read authorized a save")
	}
	stage("PUT", "/network/wan", wan, 502)
}
