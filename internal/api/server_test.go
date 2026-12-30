package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/veilbridge-os/veilbridge/internal/core"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/api"
	"github.com/veilbridge-os/veilbridge/internal/config"
	"github.com/veilbridge-os/veilbridge/internal/core/mock"
)

const testPassword = "hunter2"

// setup builds a Server backed by the mock adapter with the test password set,
// served over httptest, and returns a client + base URL.
func setup(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	store := config.NewStore(filepath.Join(t.TempDir(), "config.json"))
	doc := config.Default()
	if err := doc.SetPassword(testPassword); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(doc); err != nil {
		t.Fatal(err)
	}
	srv, err := api.New(mock.NewAdapter(), store, api.Options{})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	ts := httptest.NewUnstartedServer(srv.Handler())
	srv.ConfigureHTTP(ts.Config)
	ts.Start()
	t.Cleanup(ts.Close)
	return ts, ts.URL + "/api/v1"
}

func login(t *testing.T, base string) string {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"password": testPassword})
	resp, err := http.Post(base+"/auth/login", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("login request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("login status = %d", resp.StatusCode)
	}
	var out struct {
		Token     string `json:"token"`
		ExpiresAt string `json:"expiresAt"`
	}
	json.NewDecoder(resp.Body).Decode(&out)
	if out.Token == "" {
		t.Fatal("empty token")
	}
	return out.Token
}

func do(t *testing.T, method, url, token string, body any) *http.Response {
	t.Helper()
	var rdr *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	} else {
		rdr = bytes.NewReader(nil)
	}
	req, _ := http.NewRequest(method, url, rdr)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	return resp
}

func TestLoginWrongPassword(t *testing.T) {
	_, base := setup(t)
	body, _ := json.Marshal(map[string]string{"password": "wrong"})
	resp, err := http.Post(base+"/auth/login", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("login request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Errorf("wrong password status = %d, want 401", resp.StatusCode)
	}
}

func TestAuthRequired(t *testing.T) {
	_, base := setup(t)
	// No token → 401 on a protected endpoint.
	resp := do(t, http.MethodGet, base+"/nodes", "", nil)
	defer resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Errorf("no-token status = %d, want 401", resp.StatusCode)
	}
}

func TestNodesFlow(t *testing.T) {
	_, base := setup(t)
	tok := login(t, base)

	// Empty initially.
	resp := do(t, http.MethodGet, base+"/nodes", tok, nil)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("list nodes status = %d", resp.StatusCode)
	}

	// Import a node (mock fabricates one).
	resp = do(t, http.MethodPost, base+"/nodes/import", tok, map[string]string{"kind": "awg-config", "content": "dummy"})
	defer resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Fatalf("import status = %d, want 201", resp.StatusCode)
	}
	var imported []struct {
		ID string `json:"id"`
	}
	json.NewDecoder(resp.Body).Decode(&imported)
	if len(imported) != 1 || imported[0].ID == "" {
		t.Fatalf("import returned %+v", imported)
	}
	id := imported[0].ID

	// Activate it → 200 + SystemInfo.
	resp = do(t, http.MethodPost, base+"/nodes/"+id+"/activate", tok, nil)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("activate status = %d", resp.StatusCode)
	}

	for range 2 {
		resp = do(t, http.MethodPost, base+"/nodes/"+id+"/deactivate", tok, nil)
		resp.Body.Close()
		if resp.StatusCode != 204 {
			t.Fatalf("disconnect status %d", resp.StatusCode)
		}
	}
	resp = do(t, http.MethodGet, base+"/nodes", tok, nil)
	defer resp.Body.Close()
	var rows []struct{ Status struct{ Active bool } }
	if json.NewDecoder(resp.Body).Decode(&rows) != nil || len(rows) != 1 || rows[0].Status.Active {
		t.Fatal("disconnected profile not retained")
	}
}

func TestRoutesFlow(t *testing.T) {
	_, base := setup(t)
	tok := login(t, base)

	// Add a rule.
	resp := do(t, http.MethodPost, base+"/routes", tok, map[string]string{
		"kind": "subnet", "value": "128.116.0.0/17", "target": "tunnel",
	})
	defer resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Fatalf("add route status = %d, want 201", resp.StatusCode)
	}
	var rule struct {
		ID string `json:"id"`
	}
	json.NewDecoder(resp.Body).Decode(&rule)
	if rule.ID == "" {
		t.Fatal("rule got no ID")
	}

	// List shows it.
	resp2 := do(t, http.MethodGet, base+"/routes", tok, nil)
	defer resp2.Body.Close()
	var rules []map[string]any
	json.NewDecoder(resp2.Body).Decode(&rules)
	if len(rules) != 1 {
		t.Errorf("expected 1 rule, got %d", len(rules))
	}

	// Delete it → 204.
	resp3 := do(t, http.MethodDelete, base+"/routes/"+rule.ID, tok, nil)
	resp3.Body.Close()
	if resp3.StatusCode != 204 {
		t.Errorf("delete status = %d, want 204", resp3.StatusCode)
	}
}

func TestSystemAndProbe(t *testing.T) {
	_, base := setup(t)
	tok := login(t, base)

	resp := do(t, http.MethodGet, base+"/system", tok, nil)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("system status = %d", resp.StatusCode)
	}
	var info struct {
		Platform string `json:"platform"`
		TunnelUp bool   `json:"tunnelUp"`
	}
	json.NewDecoder(resp.Body).Decode(&info)
	if info.Platform == "" {
		t.Error("system info missing platform")
	}

	resp2 := do(t, http.MethodPost, base+"/system/probe", tok, map[string]string{
		"target": "youtube.com", "expectedVia": "tunnel",
	})
	defer resp2.Body.Close()
	if resp2.StatusCode != 200 {
		t.Errorf("probe status = %d", resp2.StatusCode)
	}
}

// TestDevSpecDisabledByDefault: /openapi.json must be absent in production mode.
func TestDevSpecDisabledByDefault(t *testing.T) {
	ts, _ := setup(t)
	resp, err := http.Get(ts.URL + "/api/v1/openapi.json")
	if err != nil {
		t.Fatalf("get spec: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == 200 {
		t.Error("OpenAPI spec should be disabled when Dev=false (D-9)")
	}
}

func TestDevSpecEnabled(t *testing.T) {
	store := config.NewStore(filepath.Join(t.TempDir(), "config.json"))
	doc := config.Default()
	doc.SetPassword(testPassword)
	store.Save(doc)
	srv, err := api.New(mock.NewAdapter(), store, api.Options{Dev: true})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, err := http.Get(ts.URL + "/api/v1/openapi.json")
	if err != nil {
		t.Fatalf("get spec: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("OpenAPI spec should be served when Dev=true, got %d", resp.StatusCode)
	}
}

// The capabilities endpoint is what the UI consults before rendering anything
// (D-17), so its shape matters as much as its content: every entry answers
// available, and every false answers why.
func TestCapabilitiesEndpoint(t *testing.T) {
	ts, base := setup(t)
	defer ts.Close()
	token := login(t, base)

	resp := do(t, http.MethodGet, base+"/capabilities", token, nil)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var caps map[string]struct {
		Available bool   `json:"available"`
		Reason    string `json:"reason"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&caps); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(caps) == 0 {
		t.Fatal("no capabilities reported at all")
	}

	usb, ok := caps["usb"]
	if !ok {
		t.Fatal("the mock device reports no usb capability")
	}
	// The mock deliberately keeps one capability off, so the disabled path is
	// exercised by every run of the demo and of this test.
	if usb.Available {
		t.Error("the mock's usb capability is on; the disabled path is now untested")
	}
	if usb.Reason == "" {
		t.Error("usb is off with no reason a human could read")
	}
	if wifi := caps["wifi"]; !wifi.Available || wifi.Reason != "" {
		t.Errorf("wifi = %+v, want available with no excuse", wifi)
	}
}

func TestCapabilitiesRequireAuth(t *testing.T) {
	ts, base := setup(t)
	defer ts.Close()

	resp := do(t, http.MethodGet, base+"/capabilities", "", nil)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401: capabilities describe the hardware to anyone who asks", resp.StatusCode)
	}
}

// --- network (M1.5) ---

// The dashboard reads the uplink from here, so the wire shape is part of the
// contract: a renamed field is a blank panel, not a compile error.
func TestNetworkEndpoints(t *testing.T) {
	ts, base := setup(t)
	defer ts.Close()
	token := login(t, base)

	resp := do(t, http.MethodGet, base+"/network/interfaces", token, nil)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("interfaces status = %d", resp.StatusCode)
	}
	var ifaces []struct {
		Name    string   `json:"name"`
		Device  string   `json:"device"`
		Up      bool     `json:"up"`
		Proto   string   `json:"proto"`
		IPv4    []string `json:"ipv4"`
		Gateway string   `json:"gateway"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&ifaces); err != nil {
		t.Fatalf("decode interfaces: %v", err)
	}
	if len(ifaces) == 0 {
		t.Fatal("no interfaces returned")
	}
	if ifaces[0].Name == "" || ifaces[0].Device == "" {
		t.Errorf("interface fields empty — check the json tags: %+v", ifaces[0])
	}

	wanResp := do(t, http.MethodGet, base+"/network/wan", token, nil)
	defer wanResp.Body.Close()
	if wanResp.StatusCode != 200 {
		t.Fatalf("wan status = %d", wanResp.StatusCode)
	}
	var wan struct {
		Interface struct {
			Name    string `json:"name"`
			Gateway string `json:"gateway"`
		} `json:"interface"`
		SelectedBy string   `json:"selectedBy"`
		Candidates []string `json:"candidates"`
	}
	if err := json.NewDecoder(wanResp.Body).Decode(&wan); err != nil {
		t.Fatalf("decode wan: %v", err)
	}
	if wan.Interface.Name == "" || wan.Interface.Gateway == "" {
		t.Errorf("wan interface incomplete: %+v", wan)
	}
	// How the uplink was chosen travels with it on the wire, or the UI cannot
	// show the operator that a guess was involved.
	if wan.SelectedBy == "" {
		t.Error("selectedBy missing from the wire")
	}
	if len(wan.Candidates) == 0 {
		t.Error("candidates missing from the wire")
	}
}

func TestNetworkEndpointsRequireAuth(t *testing.T) {
	ts, base := setup(t)
	defer ts.Close()

	for _, path := range []string{"/network/interfaces", "/network/wan"} {
		resp := do(t, http.MethodGet, base+path, "", nil)
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s status = %d, want 401: the LAN layout is not public", path, resp.StatusCode)
		}
	}
}

// GET /firewall answers in the panel's words (D-3): no nftables verbs and no
// uci section types in the body — the same rule the capability reasons follow.
func TestFirewallEndpointSpeaksThePanelsLanguage(t *testing.T) {
	ts, base := setup(t)
	defer ts.Close()
	token := login(t, base)

	resp := do(t, http.MethodGet, base+"/firewall", token, nil)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var raw bytes.Buffer
	if _, err := raw.ReadFrom(resp.Body); err != nil {
		t.Fatal(err)
	}
	var fw struct {
		Zones        []map[string]any `json:"zones"`
		PortForwards []map[string]any `json:"portForwards"`
		Rules        []map[string]any `json:"rules"`
	}
	if err := json.Unmarshal(raw.Bytes(), &fw); err != nil {
		t.Fatal(err)
	}
	if len(fw.Zones) == 0 || len(fw.PortForwards) == 0 || len(fw.Rules) == 0 {
		t.Fatalf("demo firewall is missing a part: %s", raw.String())
	}
	// Ids are left out: they address an entry on the device and are never
	// shown (the same trade as D-49). Everything else may reach a screen.
	var shown []byte
	for _, list := range [][]map[string]any{fw.Zones, fw.PortForwards, fw.Rules} {
		for _, item := range list {
			delete(item, "id")
			b, _ := json.Marshal(item)
			shown = append(shown, b...)
		}
	}
	for _, banned := range []string{"ACCEPT", "REJECT", "DROP", "DNAT", "SNAT", "redirect", "src_dport", "dest_ip", "nft"} {
		if bytes.Contains(shown, []byte(banned)) {
			t.Errorf("response contains %q, a word of the operating system rather than the panel", banned)
		}
	}
}

// GET /network/routes answers with the routes and the connections a form can
// offer; a build that cannot change routes says 501, not "done" (#37).
func TestStaticRoutesEndpoint(t *testing.T) {
	ts, base := setup(t)
	defer ts.Close()
	token := login(t, base)

	resp := do(t, http.MethodGet, base+"/network/routes", "", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("unauthenticated status = %d, want 401", resp.StatusCode)
	}

	resp = do(t, http.MethodGet, base+"/network/routes", token, nil)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var st struct {
		Routes []struct {
			Target string `json:"target"`
			Active bool   `json:"active"`
		} `json:"routes"`
		Interfaces []struct {
			Name string `json:"name"`
		} `json:"interfaces"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	if len(st.Routes) == 0 || len(st.Interfaces) == 0 {
		t.Fatalf("demo routes are missing a part: %+v", st)
	}

	put := do(t, http.MethodPut, base+"/network/routes", token,
		map[string]any{"target": "10.8.0.0/24", "interface": "lan", "enabled": true})
	put.Body.Close()
	if put.StatusCode != http.StatusNotImplemented {
		t.Errorf("staging on the demo adapter = %d, want 501", put.StatusCode)
	}
}

// The rules screen reads every rule with its state, and probes an address
// (#47, D-83). The mock reports a working connection, so a rule through it is
// in effect, a direct exception names the rule it carves out of, and a
// domain rule waits for DNS filtering.
func TestRoutesStatusAndProbe(t *testing.T) {
	_, base := setup(t)
	tok := login(t, base)
	for _, r := range []map[string]string{
		{"kind": "subnet", "value": "192.0.2.0/24", "target": "tunnel"},
		{"kind": "subnet", "value": "192.0.2.128/25", "target": "direct"},
		{"kind": "domain", "value": "news.example", "target": "tunnel"},
	} {
		resp := do(t, http.MethodPost, base+"/routes", tok, r)
		resp.Body.Close()
		if resp.StatusCode != 201 {
			t.Fatalf("add %v: %d", r, resp.StatusCode)
		}
	}

	resp := do(t, http.MethodGet, base+"/routes/status", tok, nil)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status: %d", resp.StatusCode)
	}
	var st struct {
		Connection struct {
			State string `json:"state"`
			Name  string `json:"name"`
		} `json:"connection"`
		Rules []struct {
			ID        string   `json:"id"`
			Value     string   `json:"value"`
			State     string   `json:"state"`
			Overrides []string `json:"overrides"`
			Paths     []struct {
				Address string `json:"address"`
				Via     string `json:"via"`
			} `json:"paths"`
		} `json:"rules"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	if st.Connection.State != "up" || st.Connection.Name == "" || len(st.Rules) != 3 {
		t.Fatalf("status %+v", st)
	}
	// The direct exception takes the upper half of the network: the device
	// sends its first address through the connection and its last directly.
	want := map[string]string{"192.0.2.0/24": "partly", "192.0.2.128/25": "active", "news.example": "pending"}
	for _, r := range st.Rules {
		if r.State != want[r.Value] {
			t.Errorf("%s: %s, want %s", r.Value, r.State, want[r.Value])
		}
		if r.Value == "192.0.2.0/24" && (len(r.Paths) != 3 || r.Paths[0].Via != "connection" || r.Paths[2].Via != "direct") {
			t.Errorf("paths %+v", r.Paths)
		}
		if r.Value == "192.0.2.128/25" && (len(r.Overrides) != 1 || r.Overrides[0] != st.Rules[0].ID) {
			t.Errorf("the direct exception overrides %v", r.Overrides)
		}
	}

	resp2 := do(t, http.MethodPost, base+"/routes/probe", tok, map[string]any{"target": "192.0.2.10"})
	defer resp2.Body.Close()
	var p struct {
		Via        string `json:"via"`
		Connection string `json:"connection"`
		Port       int    `json:"port"`
		Rule       *struct {
			Value string `json:"value"`
		} `json:"rule"`
	}
	if err := json.NewDecoder(resp2.Body).Decode(&p); err != nil || resp2.StatusCode != 200 {
		t.Fatalf("probe: %d %v", resp2.StatusCode, err)
	}
	if p.Via != "connection" || p.Connection == "" || p.Port != 443 || p.Rule == nil || p.Rule.Value != "192.0.2.0/24" {
		t.Errorf("probe %+v", p)
	}

	// Not an address nor a name: refused at the field.
	resp5 := do(t, http.MethodPost, base+"/routes/probe", tok, map[string]any{"target": "a b"})
	body5, _ := io.ReadAll(resp5.Body)
	resp5.Body.Close()
	if resp5.StatusCode != 400 || !strings.Contains(string(body5), "body.target") {
		t.Errorf("target %q: %d %s, want 400 at body.target", "a b", resp5.StatusCode, body5)
	}

	// A port out of range is refused by the schema.
	resp3 := do(t, http.MethodPost, base+"/routes/probe", tok, map[string]any{"target": "192.0.2.10", "port": 70000})
	resp3.Body.Close()
	if resp3.StatusCode != 422 {
		t.Errorf("port 70000: %d, want 422", resp3.StatusCode)
	}
	// Both need a login.
	resp4 := do(t, http.MethodGet, base+"/routes/status", "", nil)
	resp4.Body.Close()
	if resp4.StatusCode != 401 {
		t.Errorf("status without a login: %d", resp4.StatusCode)
	}
}

func TestCancelAttemptRequiresSessionAndExactID(t *testing.T) {
	_, base := setup(t)
	url := base + "/nodes/missing/attempts/expired/cancel"
	resp := do(t, http.MethodPost, url, "", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatal("cancellation accepted without a session")
	}
	resp = do(t, http.MethodPost, url, login(t, base), nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatal("stale cancellation accepted")
	}
}

func TestWholeInternet(t *testing.T) {
	_, base := setup(t)
	token := login(t, base)
	url := base + "/routes"
	rule := func(value, target string) map[string]string {
		return map[string]string{"kind": "subnet", "value": value, "target": target, "note": "keep"}
	}
	call := func(method, path string, body any, want int) {
		t.Helper()
		resp := do(t, method, url+path, token, body)
		defer resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s %s got %d, want %d", method, path, resp.StatusCode, want)
		}
	}
	list := func() []core.RouteRule {
		resp := do(t, "GET", url, token, nil)
		defer resp.Body.Close()
		var rules []core.RouteRule
		if err := json.NewDecoder(resp.Body).Decode(&rules); err != nil {
			t.Fatal(err)
		}
		return rules
	}
	pair := rule("all", "tunnel")
	pair["note"] = "new"
	call("POST", "", rule("2001:db8::/32", "direct"), 201)
	call("POST", "", rule("::/0", "direct"), 201)
	before := list()
	call("POST", "?whole=set", pair, 409)
	if !slices.Equal(before, list()) {
		t.Fatal("second family conflict changed the draft")
	}
	call("PUT", "/"+before[1].ID, rule("::/0", "tunnel"), 200)
	before = list()
	call("POST", "?whole=set", pair, 201)
	after := list()
	if len(after) != 3 || !slices.Equal(after[:2], before) || after[2].Value != "0.0.0.0/0" || after[2].Note != "new" {
		t.Fatal("existing notes, rules or IDs changed")
	}
	call("POST", "?whole=set", pair, 201)
	if !slices.Equal(after, list()) {
		t.Fatal("duplicate pair")
	}
	call("DELETE", "/"+after[1].ID, nil, 204)
	before = list()
	call("POST", "?whole=remove", pair, 409)
	if !slices.Equal(before, list()) {
		t.Fatal("stale removal deleted the remaining half")
	}
	call("POST", "?whole=set", pair, 201)
	call("POST", "?whole=remove", pair, 201)
	if !slices.Equal(before[:1], list()) {
		t.Fatal("lost direct exception")
	}
	call("POST", "?whole=set", rule("all", "direct"), 400)
	call("POST", "?whole=invalid", pair, 422)
	for i := range 10 {
		start := make(chan struct{})
		var wg sync.WaitGroup
		for _, action := range []string{"", "?whole=set", "?whole=set"} {
			wg.Go(func() {
				<-start
				body := pair
				if action == "" {
					body = rule(fmt.Sprintf("192.0.2.%d/32", i+1), "direct")
				}
				call("POST", action, body, 201)
			})
		}
		close(start)
		wg.Wait()
		if len(list()) != i+4 {
			t.Fatal("concurrent edit lost or duplicated")
		}
		call("POST", "?whole=remove", pair, 201)
	}
}

// A lost response cannot expose half of a pair, even when the client
// cancels after validation but before the only write returns.
type pairAdapter struct {
	core.Adapter
	manager *pairManager
}

func (a pairAdapter) Routing() core.RoutingManager { return a.manager }

type pairManager struct {
	core.RoutingManager
	entered chan int
	finish  chan error
}

func (m *pairManager) SetRules(rules []core.RouteRule) error {
	m.entered <- len(rules)
	if err := <-m.finish; err != nil {
		return err
	}
	return m.RoutingManager.SetRules(rules)
}
func TestWholeWriteFailureAndDisconnect(t *testing.T) {
	adapter := mock.NewAdapter()
	m := &pairManager{adapter.Routing(), make(chan int, 1), make(chan error, 1)}
	store := config.NewStore(filepath.Join(t.TempDir(), "state"))
	doc := config.Default()
	if doc.SetPassword(testPassword) != nil || store.Save(doc) != nil {
		t.Fatal("setup failed")
	}
	s, err := api.New(pairAdapter{adapter, m}, store, api.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	base := ts.URL + "/api/v1"
	token := login(t, base)
	for _, fail := range []bool{true, false} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		req, _ := http.NewRequestWithContext(ctx, "POST", base+"/routes?whole=set", strings.NewReader(`{"kind":"subnet","value":"all","target":"tunnel"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		done := make(chan int, 1)
		go func() {
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				done <- 0
				return
			}
			resp.Body.Close()
			done <- resp.StatusCode
		}()
		select {
		case n := <-m.entered:
			if n != 2 {
				t.Error("partial write")
			}
		case <-ctx.Done():
			cancel()
			t.Fatal("no write")
		}
		if fail {
			m.finish <- errors.New("write refused")
			if <-done != 400 {
				t.Error("storage failure not reported")
			}
		} else {
			cancel()
			if <-done != 0 {
				t.Error("response was not interrupted")
			}
			m.finish <- nil
			ts.Close()
		}
		cancel()
		rows, _ := m.ListRules()
		if fail && len(rows) != 0 || !fail && len(rows) != 2 {
			t.Fatal("wrong state after interrupted operation")
		}
	}
}

func TestNodeNameHTTP(t *testing.T) {
	_, base := setup(t)
	tok := login(t, base)
	long := strings.Repeat("😀", 64)
	create := func(name string, want int) string {
		t.Helper()
		res := do(t, "POST", base+"/nodes/import", tok, map[string]string{"kind": "awg-config", "content": "dummy", "name": name})
		defer res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("import got %d want %d", res.StatusCode, want)
		}
		if want != 201 {
			return ""
		}
		var nodes []core.Node
		if json.NewDecoder(res.Body).Decode(&nodes) != nil || len(nodes) != 1 || nodes[0].Name != strings.TrimSpace(name) {
			t.Fatal("wrong name")
		}
		return nodes[0].ID
	}
	id := create("  "+long+"  ", 201)
	put := func(token, id string, body map[string]string, want int) {
		t.Helper()
		r := do(t, "PUT", base+"/nodes/"+id+"/name", token, body)
		defer r.Body.Close()
		if r.StatusCode != want {
			t.Fatalf("rename got %d want %d", r.StatusCode, want)
		}
	}
	edit := map[string]string{"expectedName": long, "name": "  <img src=x onerror=alert(1)>  "}
	put("", id, edit, 401)
	put(tok, "missing", edit, 404)
	put(tok, id, map[string]string{"name": "new"}, 422)
	put(tok, id, map[string]string{"name": "   ", "expectedName": long}, 400)
	for name, code := range map[string]int{long + "a": 400, "a\nb": 422, "a\x7f": 422, "\tbad": 422, "a\u0085": 422} {
		create(name, code)
		put(tok, id, map[string]string{"name": name, "expectedName": long}, code)
	}
	create(edit["name"], 201)
	put(tok, id, edit, 204)
	put(tok, id, map[string]string{"name": "other", "expectedName": long}, 409)
	res := do(t, "GET", base+"/nodes", tok, nil)
	defer res.Body.Close()
	var rows []core.NodeWithStatus
	if json.NewDecoder(res.Body).Decode(&rows) != nil || len(rows) != 2 || rows[0].Node.ID != id || rows[0].Node.Name != strings.TrimSpace(edit["name"]) || rows[0].Node.Name != rows[1].Node.Name {
		t.Fatal("duplicate or conflict changed name")
	}
}

func TestNodeNameVisibility(t *testing.T) {
	_, base := setup(t)
	tok := login(t, base)
	create := func(name string, want int) core.Node {
		t.Helper()
		res := do(t, "POST", base+"/nodes/import", tok, map[string]string{"kind": "awg-config", "name": name, "content": "dummy"})
		defer res.Body.Close()
		if res.StatusCode != want {
			t.Errorf("import %q got %d want %d", name, res.StatusCode, want)
		}
		if want != 201 {
			return core.Node{}
		}
		var nodes []core.Node
		if json.NewDecoder(res.Body).Decode(&nodes) != nil || len(nodes) != 1 {
			t.Fatal("missing node")
		}
		return nodes[0]
	}
	n := create("", 201)
	for _, v := range []string{"\u200b", "\u200c\u200d", "\ufeff", "\u2060 \u2061", "\u0301\ufe0f"} {
		create(v, 422)
		r := do(t, "PUT", base+"/nodes/"+n.ID+"/name", tok, map[string]string{"expectedName": n.Name, "name": v})
		r.Body.Close()
		if r.StatusCode != 422 {
			t.Errorf("accepted invisible name %q: %d", v, r.StatusCode)
		}
	}
	for _, v := range []string{"👩🏽‍💻", "ಕನ್ನಡ", "عَرَبِيّ", "कि", "森", "е\u0301", "👨‍👩‍👧‍👦"} {
		if create(v, 201).Name != v {
			t.Errorf("changed %q", v)
		}
	}
}
