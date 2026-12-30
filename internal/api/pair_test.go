package api_test

import (
	"net/http"
	"testing"
)

func TestPairAuthentication(t *testing.T) {
	_, base := setup(t)
	for token, want := range map[string]int{"": 401, login(t, base): 501} {
		resp := do(t, http.MethodGet, base+"/pair", token, nil)
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("pair %d want %d", resp.StatusCode, want)
		}
	}
}

func TestPairCommandSchema(t *testing.T) {
	_, base := setup(t)
	token := login(t, base)
	for action, want := range map[string]int{"draft": 501, "invalid": 422, "read": 422} {
		resp := do(t, http.MethodPost, base+"/pair", token, map[string]string{"action": action, "version": "test"})
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: %d", action, resp.StatusCode)
		}
	}
}
