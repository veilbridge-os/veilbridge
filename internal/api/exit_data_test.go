package api_test

import "testing"

func TestUnsupportedExitInput(t *testing.T) {
	_, base := setup(t)
	tok := login(t, base)
	for path, body := range map[string]any{
		"/routes":        map[string]string{"value": "192.0.2.0/24", "target": "tunnel", "kind": "subnet", "exitNodeID": "other"},
		"/config/import": map[string]any{"settings": map[string]string{"secondNodeID": "other"}},
	} {
		resp := do(t, "POST", base+path, tok, body)
		resp.Body.Close()
		if resp.StatusCode != 400 && resp.StatusCode != 422 {
			t.Fatalf("%s: %d", path, resp.StatusCode)
		}
	}
}
