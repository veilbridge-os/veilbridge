package main

import (
	"bytes"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/api"
	"github.com/veilbridge-os/veilbridge/internal/config"
	"github.com/veilbridge-os/veilbridge/internal/core/mock"
)

func checkHost(t *testing.T, h http.Handler, method, path, host string, want int) {
	t.Helper()
	r := httptest.NewRequest(method, path, nil)
	r.Host = host
	r.Header.Set("X-Forwarded-Host", "localhost")
	r.Header.Set("Forwarded", "host=localhost")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if want == 421 && (w.Header().Get("Content-Type") != "text/plain; charset=utf-8" || w.Body.String() != "Откройте панель по IP-адресу роутера\nOpen the panel by the router’s IP address\n") {
		t.Error("wrong refusal")
	}
	if w.Code != want {
		t.Errorf("%s %s: got %d, want %d", method, path, w.Code, want)
	}
}

func TestPanelHosts(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	short, _, _ := strings.Cut(hostname, ".")
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	for _, extra := range []string{"", "*.example", "one.example,two.example", "panel.example:80"} {
		h := panelHosts(next, extra, func() string { return "" })
		for _, host := range []string{"localhost", "LOCALHOST.:65535", short, hostname, "192.0.2.1:8080", "192.0.2.1", "[2001:db8::1]", "[::1]:443"} {
			checkHost(t, h, "GET", "/", host, 204)
		}
		for _, host := range []string{"", "other.example", "panel.example", "one.example", "two.example", "localhost.example", "localhost..", "localhost:", "localhost:65536", "localhost:-1", "[localhost]", "[192.0.2.1]", "2001:db8::1", "[::1]:abc", "192.0.2.999", short + ".example"} {
			checkHost(t, h, "GET", "/", host, 421)
		}
	}
	h := panelHosts(next, "Panel.Example.", func() string { return "Lab.Example" })
	for _, host := range []string{"panel.example", "PANEL.example.:4321", short + ".lab.example", short + ".LAB.example.:80"} {
		checkHost(t, h, "GET", "/", host, 204)
	}
	for _, host := range []string{"a.panel.example", "panel.example.other", short + ".lab.example.other", "other.lab.example"} {
		checkHost(t, h, "GET", "/", host, 421)
	}
}

func TestPanelHostBeforeRoutes(t *testing.T) {
	s, err := api.New(mock.NewDemoAdapter(), config.NewStore(filepath.Join(t.TempDir(), "demo")), api.Options{})
	if err != nil {
		t.Fatal(err)
	}
	next := s.Handler()
	h := panelHosts(next, "", nil)
	for _, tc := range []struct{ method, path string }{
		{"GET", "/"}, {"HEAD", "/assets/app.js"}, {"POST", "/api/v1/auth/login"}, {"GET", "/api/v1/events"}, {"GET", "/api/v1/nodes"}, {"DELETE", "/api/v1/nodes/sample"}, {"OPTIONS", "/unknown"}, {"PATCH", "/login"},
	} {
		checkHost(t, h, tc.method, tc.path, "other.example", 421)
		w := httptest.NewRecorder()
		r := httptest.NewRequest(tc.method, tc.path, nil)
		r.Host = "localhost"
		next.ServeHTTP(w, r)
		checkHost(t, h, tc.method, tc.path, "localhost", w.Code)
	}
	checkHost(t, h, "GET", "/api/v1/nodes", "localhost", 401)
	checkHost(t, h, "GET", "/api/v1/events", "localhost", 401)
}

func TestRefreshPanelHosts(t *testing.T) {
	var calls atomic.Int32
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	h := panelHosts(next, "", func() string {
		if calls.Add(1) == 1 {
			return "old.example"
		}
		return "new.example"
	})
	hostname, _ := os.Hostname()
	short, _, _ := strings.Cut(hostname, ".")
	for i := 1; i <= 2; i++ {
		var wg sync.WaitGroup
		for j := 0; j < 64; j++ {
			wg.Go(func() { checkHost(t, h, "GET", "/", fmt.Sprintf("other%d.example", j), 421) })
		}
		wg.Wait()
		if calls.Load() != int32(i) {
			t.Fatal("unexpected zone read count")
		}
		if i == 1 {
			checkHost(t, h, "GET", "/", short+".old.example", 204)
			time.Sleep(5100 * time.Millisecond)
		}
	}
	checkHost(t, h, "GET", "/", short+".old.example", 421)
	checkHost(t, h, "GET", "/", short+".new.example", 204)
}

func TestInvalidPanelHostLog(t *testing.T) {
	var buf bytes.Buffer
	defer log.SetOutput(log.Writer())
	log.SetOutput(&buf)
	h := panelHosts(http.NotFoundHandler(), "*.invalid.example", nil)
	for range 2 {
		checkHost(t, h, "GET", "/", "other.invalid.example", 421)
	}
	if strings.Count(buf.String(), "-panel-host") != 1 || strings.Contains(buf.String(), "invalid.example") {
		t.Fatal("expected one generic warning")
	}
}
