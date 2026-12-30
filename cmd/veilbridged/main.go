// Command veilbridged is the VeilBridge agent daemon. It detects the platform,
// builds the matching adapter, and serves the Router Core API (and, later, the
// embedded web UI) over HTTP. See the architecture notes in CONTRIBUTING.md
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/adapters"
	"github.com/veilbridge-os/veilbridge/internal/adapters/openwrt"
	"github.com/veilbridge-os/veilbridge/internal/api"
	"github.com/veilbridge-os/veilbridge/internal/buildinfo"
	"github.com/veilbridge-os/veilbridge/internal/config"
	"github.com/veilbridge-os/veilbridge/internal/core"
	"github.com/veilbridge-os/veilbridge/internal/core/mock"
)

func serviceLock() *os.File {
	f, err := os.OpenFile("/var/run/veilbridge.lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		log.Fatal(err)
	}
	deadline := time.Now().Add(8 * time.Second)
	for syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		if time.Now().After(deadline) {
			log.Fatal("Stop the service first: /etc/init.d/veilbridge stop")
		}
		time.Sleep(100 * time.Millisecond)
	}
	return f
}

func main() {
	var (
		configPath  = flag.String("config", config.DefaultPath, "path to the config file")
		listen      = flag.String("listen", "", "HTTP listen address (overrides config; default :8080)")
		panelHost   = flag.String("panel-host", "", "one additional DNS name for the panel behind a reverse proxy")
		dev         = flag.Bool("dev", false, "enable the OpenAPI spec + Swagger UI endpoints (dev only)")
		setPass     = flag.String("set-password", "", "set the admin password and exit")
		dumpOpenAPI = flag.Bool("dump-openapi", false, "print the generated OpenAPI YAML and exit (CI snapshot)")
		demo        = flag.Bool("demo", false, "serve sample data from an in-memory adapter: no OS access, no tunnels (UI development, screenshots, trying the panel without hardware)")
		showVersion = flag.Bool("version", false, "print the build version and exit")
		// Emergency access (#38, D-77): a way back when a network change
		// stuck and took the panel with it. They work without the panel's
		// own configuration and never start the server.
		restoreNet   = flag.Bool("restore-network", false, "put back the network, firewall and address-handout settings from before the last change that stuck, and exit")
		restorePoint = flag.String("restore-point", "", "like -restore-network, from this restore point (see -list-restore-points)")
		listPoints   = flag.Bool("list-restore-points", false, "list network differences and show recovery commands for any unfinished change")
		keep         = flag.Bool("keep-current", false, "after checking a blocked change, keep possibly partial settings without rollback (requires -force, then restart the service)")
		force        = flag.Bool("force", false, "override the wait for network restore, or explicitly authorize -keep-current")
	)
	migrate := flag.Bool("migrate-routing", false, "import the applied rules on first upgrade")
	boot := flag.Bool("boot-routing", false, "load the last applied routing policy before forwarding")
	release := flag.Bool("release-routing", false, "remove routing protection and allow direct traffic")
	cleanup := flag.Bool("cleanup-awg", false, "remove owned module interfaces after service stop")
	flag.Parse()
	if *cleanup && flag.NArg() == 0 && (flag.NFlag() == 1 || *force && flag.NFlag() == 2) {
		defer serviceLock().Close()
		if *force {
			if err := openwrt.RemoveRouting(); err != nil {
				log.Fatal(err)
			}
			return
		}
		if openwrt.CleanupModules() != nil {
			log.Fatal("module cleanup failed")
		}
		return
	}
	if *boot || *migrate || *release {
		invalid := flag.NArg() != 0
		flag.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "boot-routing":
				invalid = invalid || !*boot || *release || *migrate
			case "migrate-routing":
				invalid = invalid || !*migrate || *release || *boot
			case "release-routing":
				invalid = invalid || !*release
			case "force":
				invalid = invalid || !*release
			case "config":
			default:
				invalid = true
			}
		})
		if invalid {
			log.Fatal("run the routing command separately")
		}
	}
	if *migrate {
		if err := openwrt.MigrateRouting(*configPath); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *boot || *release {
		if *release {
			defer serviceLock().Close()
			fmt.Fprintln(os.Stderr, "Warning: protected traffic will go directly to the internet.")
			if !*force || *boot {
				fmt.Fprintln(os.Stderr, "Use -release-routing -force alone to confirm.")
				os.Exit(1)
			}
		}
		if err := openwrt.BootRouting(*configPath, *release); err != nil {
			log.Fatal(err)
		}
		return
	}

	if *keep {
		if !validKeepRequest(flag.CommandLine, *force) {
			fmt.Fprintln(os.Stderr, "Check current settings first. Use veilbridged -keep-current -force alone to accept a possibly partial change.")
			os.Exit(1)
		}
		os.Exit(emergencyRestore(openwrt.RestoreOptions{KeepCurrent: true, Force: true}))
	}
	build := buildinfo.Read()

	// -version must answer without touching the config or the host, so that it
	// works on a fresh machine and in a release smoke test.
	if *showVersion {
		if _, err := io.WriteString(os.Stdout, build.String()+"\n"); err != nil {
			log.Fatalf("version: %v", err)
		}
		return
	}

	if *restoreNet || *restorePoint != "" || *listPoints {
		os.Exit(emergencyRestore(openwrt.RestoreOptions{List: *listPoints, Point: *restorePoint, Force: *force}))
	}

	store := config.NewStore(*configPath)

	// CI snapshot: print the code-generated OpenAPI spec and exit (D-8).
	if *dumpOpenAPI {
		if err := dumpSpec(store); err != nil {
			log.Fatalf("dump-openapi: %v", err)
		}
		return
	}

	// Bootstrap: set the admin password and exit (first-run setup).
	if *setPass != "" {
		if err := setPassword(store, *setPass); err != nil {
			log.Fatalf("set-password: %v", err)
		}
		log.Println("admin password set")
		log.Println("If the panel is running, old sessions may still work. Finish any pending network change first, then restart the service to close them: /etc/init.d/veilbridge restart")
		return
	}

	if !*demo {
		defer serviceLock().Close()
		store.CleanupTemps()
	}
	doc, err := store.Load()
	if err != nil {
		log.Fatalf("load config: %v", err)
	}
	if doc.Settings.PasswordHash == "" {
		log.Println("WARNING: no admin password set — the API will reject all logins. " +
			"Run with -set-password <pw> first.")
	}

	var adapter core.Adapter
	if *demo {
		// Demo mode touches nothing on the host: no uci, no nftables, no TUN.
		// Sample addresses come from the RFC 5737 documentation ranges.
		log.Println("DEMO MODE: sample data, no OS access and no real tunnels")
		adapter = mock.NewDemoAdapter()
	} else {
		adapter, err = adapters.New(*configPath)
		if err != nil {
			log.Fatalf("init adapter: %v", err)
		}
	}

	srv, err := api.New(adapter, store, api.Options{Dev: *dev})
	if err != nil {
		log.Fatalf("init api: %v", err)
	}

	// Before serving anything: undo a configuration change that was applied but
	// never confirmed by a previous run. The daemon disappearing inside the
	// confirmation window is exactly the case the watchdog exists for — a
	// reboot or a crash caused by the change being tested. Not fatal: a router
	// that cannot undo still has to come up and say so, because a panel that
	// refuses to start is a panel nobody can fix the router from.
	if reverted, err := srv.RecoverPendingApply(); err != nil {
		log.Printf("WARNING: a configuration change was applied but never confirmed, "+
			"and it could not be undone: %v", err)
	} else if reverted {
		log.Println("undid a configuration change that was never confirmed " +
			"(the daemon stopped inside the confirmation window)")
	}

	// Bring back what a restart loses: the tunnel's rules, the routing rules
	// and the active node (#47, D-107). After the pending-apply recovery, so
	// it restores the configuration that is actually in force. Only adapters
	// that hold such state offer it.
	if r, ok := adapter.(interface{ Restore() error }); ok {
		if err := r.Restore(); err != nil {
			log.Printf("WARNING: could not restore the tunnel and routing: %v", err)
		}
	}

	// Start recording the device's vitals before serving. Sampling is not tied
	// to a connected client: a dashboard opened at 09:00 has to show what the
	// router was doing at 08:00, and a graph that only records while somebody
	// watches is flat every time anyone looks (D-13, M2.2).
	stopSampling := srv.StartSampling()
	defer stopSampling()

	addr := *listen
	if addr == "" {
		addr = doc.Settings.ListenAddr
	}
	if addr == "" {
		addr = ":8080"
	}

	// Every request's context derives from this one, and shutting down cancels
	// it: live streams (SSE) end at once instead of holding Shutdown until its
	// deadline. Before, procd's 5 s stop timeout ran out first and the daemon
	// was killed on every restart (D-107).
	baseCtx, cancelRequests := context.WithCancel(context.Background())
	defer cancelRequests()
	if a, ok := adapter.(*openwrt.Adapter); ok {
		go a.WatchRouting(baseCtx)
	}
	domain := openwrt.LocalDomain
	if *demo {
		domain = nil
	}
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           panelHosts(srv.Handler(), *panelHost, domain),
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return baseCtx },
	}
	srv.ConfigureHTTP(httpSrv)
	httpSrv.RegisterOnShutdown(cancelRequests)

	// Graceful shutdown on SIGINT/SIGTERM.
	go func() {
		log.Printf("%s listening on %s (platform=%s, dev=%v)", build, addr, adapter.Platform(), *dev)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("http server: %v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	log.Println("shutting down…")

	// Live streams end when their context is cancelled (above); the timeout
	// still bounds a handler that does not watch its context. procd sends
	// SIGKILL 5 s after SIGTERM, so stay well inside that.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if a, ok := adapter.(interface{ Shutdown() }); ok {
		a.Shutdown()
	}
	if err := httpSrv.Shutdown(ctx); err != nil {
		log.Printf("shutdown (live streams may have been cut): %v", err)
	}
}

// openAPIHeader is prepended to the dumped spec so the committed
// api/openapi.yaml self-documents as generated. It must match the file's header
// byte-for-byte, since CI diffs the two (see .github/workflows/ci.yml).
const openAPIHeader = `# GENERATED — do not edit by hand.
# Produced from the Go handler types (code-first, Huma — DESIGN D-8) via:
#   go run ./cmd/veilbridged -dump-openapi > api/openapi.yaml
# CI regenerates this and fails on drift (git diff --exit-code).
`

// dumpSpec prints the code-generated OpenAPI YAML to stdout. It uses a mock
// adapter so the spec is platform-independent (it describes shapes, not state).
func dumpSpec(store *config.Store) error {
	srv, err := api.New(mock.NewAdapter(), store, api.Options{Dev: true})
	if err != nil {
		return err
	}
	spec, err := srv.OpenAPIYAML()
	if err != nil {
		return err
	}
	if _, err := io.WriteString(os.Stdout, openAPIHeader); err != nil {
		return err
	}
	_, err = os.Stdout.Write(spec)
	return err
}

func setPassword(store *config.Store, pw string) error {
	doc, err := store.Load()
	if err != nil {
		return err
	}
	if err := doc.SetPassword(pw); err != nil {
		return err
	}
	return store.Save(doc)
}

// Both flags must be explicit. Reject even flags set to their defaults.
func validKeepRequest(flags *flag.FlagSet, force bool) bool {
	return force && flags.NFlag() == 2 && flags.NArg() == 0
}

// Exit 2 means an unresolved change, including a failed rollback.
func emergencyRestore(opts openwrt.RestoreOptions) int {
	err := openwrt.EmergencyRestore(opts, os.Stdout)
	switch {
	case err == nil:
		return 0
	case errors.Is(err, openwrt.ErrChangePending):
		return 2
	default:
		fmt.Fprintf(os.Stderr, "restore: %v\n", err)
		return 1
	}
}

const dnsLabel = `[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?`

var panelName = regexp.MustCompile("^" + dnsLabel + "([.]" + dnsLabel + ")*$")

func panelHosts(next http.Handler, extra string, domain func() string) http.Handler {
	normalize := func(name string) string {
		name = strings.TrimSuffix(name, ".")
		if len(name) > 253 || !panelName.MatchString(name) {
			return ""
		}
		return strings.ToLower(name)
	}
	proxy := normalize(extra)
	if extra != "" && proxy == "" {
		log.Print("Ignoring invalid -panel-host: specify one DNS name without a port")
	}
	var mu sync.Mutex
	var expires time.Time
	var hostname, short, qualified string
	matches := func(name string) bool {
		if name == "" {
			return false
		}
		if name == "localhost" || name == proxy {
			return true
		}
		mu.Lock()
		defer mu.Unlock()
		if time.Now().After(expires) {
			raw, _ := os.Hostname()
			hostname = normalize(raw)
			short, _, _ = strings.Cut(hostname, ".")
			if domain != nil {
				qualified = normalize(short + "." + domain())
			}
			expires = time.Now().Add(5 * time.Second)
		}
		return name == hostname || name == short || name == qualified
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authority := r.Host
		if !strings.Contains(authority, ":") || strings.HasSuffix(authority, "]") {
			authority += ":0"
		}
		host, port, splitErr := net.SplitHostPort(authority)
		_, portErr := strconv.ParseUint(port, 10, 16)
		ip, _ := netip.ParseAddr(host)
		allowed := ip.Is4() || matches(normalize(host))
		if strings.HasPrefix(authority, "[") {
			allowed = ip.Is6() && ip.Zone() == ""
		}
		if splitErr != nil || portErr != nil || !allowed {
			http.Error(w, "Откройте панель по IP-адресу роутера\nOpen the panel by the router’s IP address", http.StatusMisdirectedRequest)
			return
		}
		next.ServeHTTP(w, r)
	})
}
