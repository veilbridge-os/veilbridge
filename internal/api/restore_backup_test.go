package api_test

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/veilbridge-os/veilbridge/internal/api"
	"github.com/veilbridge-os/veilbridge/internal/config"
	"github.com/veilbridge-os/veilbridge/internal/core"
	"github.com/veilbridge-os/veilbridge/internal/core/mock"
)

func TestRecoverBackupInOpenSession(t *testing.T) {
	store := config.NewStore(filepath.Join(t.TempDir(), "config.json"))
	backup := config.Default()
	if backup.SetPassword(testPassword) != nil || store.Save(backup) != nil {
		t.Fatal("setup")
	}
	srv, err := api.New(mock.NewAdapter(), store, api.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	base := ts.URL + "/api/v1"
	token := login(t, base)
	check := func(auth string, d any, want int) {
		t.Helper()
		res := do(t, "POST", base+"/config/import", auth, d)
		res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("import status %d want %d", res.StatusCode, want)
		}
	}
	for _, old := range []string{`{"settings":{"secondNodeID":"b"}}`, `{"routes":[{"exitNodeID":"b"}]}`, `{"version":"future"}`, `{"settings":false}`} {
		if os.WriteFile(store.Path(), []byte(old), 0600) != nil {
			t.Fatal("write")
		}
		check(token, backup, 500)
		if b, _ := os.ReadFile(store.Path()); string(b) != old {
			t.Fatal("lost bindings or incompatible format")
		}
	}
	if os.WriteFile(store.Path(), []byte("{"), 0600) != nil {
		t.Fatal("break")
	}
	check("", backup, 401)
	check(token, map[string]any{}, 400)
	for _, change := range []func(*config.Document){
		func(d *config.Document) { d.Settings.SecondNodeID = "other" },
		func(d *config.Document) { d.Settings.ActiveNodeID = "missing" },
		func(d *config.Document) { d.Routes = []core.RouteRule{{ExitNodeID: "other"}} },
		func(d *config.Document) { d.Settings.PasswordHash = "broken" },
		func(d *config.Document) { d.Version = "future" },
	} {
		bad := *backup
		change(&bad)
		check(token, bad, 400)
	}
	if b, _ := os.ReadFile(store.Path()); string(b) != "{" {
		t.Fatal("invalid import changed file")
	}
	check(token, backup, 200)
	login(t, base)
}
