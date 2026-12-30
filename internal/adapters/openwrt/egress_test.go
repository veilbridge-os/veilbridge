package openwrt

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/core"
)

const (
	testDirect  = "198.51.100.1"
	testThrough = "203.0.113.20"
)

func answer(body string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}
}

// metered is a system manager with an active tunnel whose two addresses are
// answered by the given functions instead of the network.
func metered(t *testing.T, direct, through func() string) (*systemManager, *vpnManager) {
	t.Helper()
	v, _ := newTestVPN(t, &fakeEngine{})
	nodes, err := v.ImportConfig("", []byte(sampleConf))
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if err := v.Activate(nodes[0].ID); err != nil {
		t.Fatalf("activate: %v", err)
	}
	sys := newSystemManager(v, nil)
	sys.askDirect, sys.askExit = direct, through
	return sys, v
}

func info(t *testing.T, sys *systemManager) core.SystemInfo {
	t.Helper()
	i, err := sys.Info()
	if err != nil {
		t.Fatalf("info: %v", err)
	}
	return i
}

// The direct address stands in for an exit that did not answer, so the
// address alone cannot tell "past the tunnel" from "nothing came back".
func TestSystemInfoSaysWhatTheExitIsWorth(t *testing.T) {
	for _, tc := range []struct {
		name, direct, through string
		check                 core.EgressCheck
		up                    bool
		egress                string
	}{
		{"through the tunnel", testDirect, testThrough, core.EgressMeasured, true, testThrough},
		{"past the tunnel", testDirect, testDirect, core.EgressMeasured, false, testDirect},
		{"no answer", testDirect, "", core.EgressFailed, false, testDirect},
		{"only the tunnel answers", "", testThrough, core.EgressMeasured, true, testThrough},
		{"nobody answers", "", "", core.EgressOffline, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				sys, _ := metered(t, func() string { return tc.direct }, func() string { return tc.through })
				got := info(t, sys)
				if got.EgressCheck != tc.check || got.TunnelUp != tc.up || got.EgressIP != tc.egress || got.WANIP != tc.direct {
					t.Errorf("check=%q up=%v egress=%q wan=%q", got.EgressCheck, got.TunnelUp, got.EgressIP, got.WANIP)
				}
			})
		})
	}
}

func TestNoTunnelHasNoExitToCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v, _ := newTestVPN(t, &fakeEngine{})
		sys := newSystemManager(v, nil)
		asked := 0
		sys.askDirect = func() string { asked++; return testDirect }
		got := info(t, sys)
		if got.EgressCheck != "" || got.TunnelUp || got.EgressIP != testDirect || asked != 1 {
			t.Errorf("check=%q up=%v egress=%q asked=%d", got.EgressCheck, got.TunnelUp, got.EgressIP, asked)
		}
	})
}

// The live stream reads the snapshot every three seconds, and the panel calls
// the device unreachable after ten seconds of silence: whatever hangs outside,
// for however many open panels, the snapshot comes at once.
func TestSnapshotNeverWaitsForTheOutside(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hang := func() string { time.Sleep(3 * egressPerSite); return "" }
		sys, _ := metered(t, hang, hang)
		var worst atomic.Int64
		const panels = 3
		done := make(chan struct{})
		for range panels {
			go func() {
				defer func() { done <- struct{}{} }()
				for range 20 {
					start := time.Now()
					_, _ = sys.Info()
					worst.Store(max(worst.Load(), int64(time.Since(start))))
					time.Sleep(3 * time.Second)
				}
			}()
		}
		for range panels {
			<-done
		}
		// The first answer is waited for, once per address.
		if w := time.Duration(worst.Load()); w > 2*time.Second {
			t.Errorf("a snapshot took %v", w)
		}
		time.Sleep(time.Minute) // let the last attempts end
	})
}

func TestExitIsPendingUntilTheFirstAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		slow := func(ip string) func() string {
			return func() string { time.Sleep(4 * time.Second); return ip }
		}
		sys, _ := metered(t, slow(testDirect), slow(testThrough))
		if got := info(t, sys); got.EgressCheck != core.EgressPending || got.TunnelUp {
			t.Errorf("before any answer: check=%q up=%v", got.EgressCheck, got.TunnelUp)
		}
		time.Sleep(5 * time.Second)
		if got := info(t, sys); got.EgressCheck != core.EgressMeasured || !got.TunnelUp {
			t.Errorf("after the answer: check=%q up=%v", got.EgressCheck, got.TunnelUp)
		}
	})
}

// An address measured through one tunnel says nothing about the next, not even
// when the answer arrives after the switch.
func TestSwitchingTheTunnelForgetsTheExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		type answer struct {
			ip    string
			delay time.Duration
		}
		var exit atomic.Pointer[answer]
		exit.Store(&answer{ip: testThrough})
		sys, v := metered(t, func() string { return testDirect }, func() string {
			reply := exit.Load()
			time.Sleep(reply.delay)
			return reply.ip
		})
		if got := info(t, sys); got.EgressIP != testThrough {
			t.Fatalf("egress = %q", got.EgressIP)
		}
		id := v.up

		// An attempt starts through the first tunnel and ends after the switch.
		const delay = 6 * time.Second
		exit.Store(&answer{ip: testThrough, delay: delay})
		time.Sleep(20 * time.Second)
		info(t, sys)
		time.Sleep(time.Second)
		exit.Store(&answer{ip: "203.0.113.99", delay: delay})
		if err := v.Deactivate(id); err != nil {
			t.Fatal(err)
		}
		if err := v.Activate(id); err != nil {
			t.Fatalf("activate again: %v", err)
		}
		if got := info(t, sys); got.EgressCheck != core.EgressPending {
			t.Errorf("right after the switch: check=%q egress=%q", got.EgressCheck, got.EgressIP)
		}
		time.Sleep(4500 * time.Millisecond) // the old answer is in, the new one is not
		if got := info(t, sys); got.EgressIP == testThrough {
			t.Error("the first tunnel's address is shown for the second")
		}
		time.Sleep(5 * time.Second)
		if got := info(t, sys); got.EgressIP != "203.0.113.99" {
			t.Errorf("egress = %q, want the new tunnel's", got.EgressIP)
		}
		time.Sleep(time.Minute)
	})
}

// A tunnel that stops answering must be seen to: the last address is not kept.
func TestAnExitThatStopsAnsweringIsNotRemembered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		exit := testThrough
		sys, _ := metered(t, func() string { return testDirect }, func() string { return exit })
		info(t, sys)
		exit = ""
		time.Sleep(16 * time.Second)
		info(t, sys) // starts the attempt
		synctest.Wait()
		info(t, sys) // the direct way is asked, to be sure whose fault it is
		synctest.Wait()
		if got := info(t, sys); got.EgressCheck != core.EgressFailed || got.TunnelUp {
			t.Errorf("check=%q up=%v", got.EgressCheck, got.TunnelUp)
		}
	})
}

// The public address is the one part of the snapshot that leaves the device:
// it is asked for at most once per minute, however often Info is called, and a
// failed attempt keeps the known address and is repeated sooner.
func TestDirectAddressIsAskedOnceAMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v, _ := newTestVPN(t, &fakeEngine{})
		sys := newSystemManager(v, nil)
		ip, asked := "198.51.100.7", 0
		sys.askDirect = func() string { asked++; return ip }
		wan := func() string {
			info(t, sys)
			synctest.Wait()
			return info(t, sys).WANIP
		}
		for range 200 { // ten minutes of a live stream
			if got := wan(); got != "198.51.100.7" {
				t.Fatalf("wanIP = %q", got)
			}
			time.Sleep(3 * time.Second)
		}
		if asked != 10 {
			t.Errorf("asked %d times in ten minutes, want 10", asked)
		}
		asked = 1
		time.Sleep(time.Minute)
		ip = ""
		if got := wan(); got != "198.51.100.7" || asked != 2 {
			t.Errorf("after a failed attempt: %q, asked %d", got, asked)
		}
		time.Sleep(5 * time.Second)
		if wan(); asked != 2 {
			t.Errorf("asked again %d times within ten seconds of a failure", asked-2)
		}
		time.Sleep(5 * time.Second)
		ip = "198.51.100.8"
		if got := wan(); got != "198.51.100.8" || asked != 3 {
			t.Errorf("after the retry: %q, asked %d", got, asked)
		}
	})
}

// One site that swallows packets must leave time for the next.
func TestAHungSiteDoesNotHideTheOthers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var hosts []string
		start := time.Now()
		got := egressIP(func(r *http.Request) (*http.Response, error) {
			hosts = append(hosts, r.URL.Host)
			if len(hosts) == 1 {
				<-r.Context().Done()
				return nil, r.Context().Err()
			}
			return answer(testThrough + "\n"), nil
		})
		if got != testThrough || len(hosts) != 2 || time.Since(start) != egressPerSite {
			t.Errorf("got %q from %v in %v", got, hosts, time.Since(start))
		}
	})
}

func TestNobodyKnowsTheAddress(t *testing.T) {
	asked := 0
	got := egressIP(func(*http.Request) (*http.Response, error) {
		asked++
		if asked == 2 {
			return answer("<html>not an address</html>"), nil
		}
		return nil, errors.New("refused")
	})
	if got != "" || asked != 3 {
		t.Errorf("got %q after %d sites", got, asked)
	}
}

// Only the first snapshot waits: news of an undone change travels in the same
// loop, and an outsider that stays silent must not slow every frame.
func TestOnlyTheFirstSnapshotWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hang := func() string { time.Sleep(time.Minute); return "" }
		sys, _ := metered(t, hang, hang)
		info(t, sys)
		start := time.Now()
		for range 5 {
			info(t, sys)
		}
		if took := time.Since(start); took != 0 {
			t.Errorf("five more snapshots took %v", took)
		}
		time.Sleep(2 * time.Minute)
	})
}

// With no panel open nobody asks, and the last result grows old.
func TestAnOldResultIsNotAState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		exit, slow := testThrough, time.Duration(0)
		sys, _ := metered(t, func() string { return testDirect }, func() string { time.Sleep(slow); return exit })
		if got := info(t, sys); !got.TunnelUp {
			t.Fatal("the tunnel is not up to begin with")
		}
		exit, slow = "", 15*time.Second
		time.Sleep(8 * time.Hour)
		if got := info(t, sys); got.TunnelUp || got.EgressCheck != core.EgressPending {
			t.Errorf("after eight hours: check=%q up=%v", got.EgressCheck, got.TunnelUp)
		}
		time.Sleep(time.Minute)
	})
}

// A dead exit is asked again soon: a tunnel that came back must not stay
// "not answering" for long.
func TestADeadExitIsAskedAgainSoon(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		exit := ""
		sys, _ := metered(t, func() string { return testDirect }, func() string { return exit })
		info(t, sys)
		exit = testThrough
		time.Sleep(11 * time.Second)
		info(t, sys)
		synctest.Wait()
		if got := info(t, sys); !got.TunnelUp {
			t.Errorf("check=%q eleven seconds after a failure", got.EgressCheck)
		}
	})
}

// Bringing a node up resolves the name of its server, which takes as long as
// the DNS does; the snapshot must not wait for that either.
func TestSnapshotDoesNotWaitForANodeComingUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sys, v := metered(t, func() string { return testDirect }, func() string { return testThrough })
		info(t, sys)
		v.mu.Lock() // what Activate holds while the engine comes up
		go func() {
			time.Sleep(time.Minute)
			v.mu.Unlock()
		}()
		start := time.Now()
		info(t, sys)
		if took := time.Since(start); took != 0 {
			t.Errorf("the snapshot took %v", took)
		}
		time.Sleep(2 * time.Minute)
	})
}

// A reader that waited through a switch gets no answer rather than the other
// tunnel's.
func TestAWaitingReaderIsNotGivenAnotherTunnel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := addressMeter{now: time.Now, fresh: time.Minute, retry: time.Second, stale: time.Hour}
		got := make(chan string, 1)
		go func() {
			ip, _ := m.read("a", func() string { time.Sleep(5 * time.Second); return "a" })
			got <- ip
		}()
		time.Sleep(egressFirstWait / 2)
		m.read("b", func() string { return "b" })
		if ip := <-got; ip != "" {
			t.Errorf("the reader of a got %q", ip)
		}
		time.Sleep(time.Minute)
	})
}

// Somebody who waits gets a fresh answer, and the sites are asked once.
func TestWaitingForTheDirectAddress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ip, asked := testDirect, 0
		sys, _ := metered(t, func() string {
			asked++
			time.Sleep(2 * time.Second)
			return ip
		}, func() string { return "" })
		info(t, sys) // the snapshot leaves before the answer
		if got := sys.directEgressNow(); got != testDirect || asked != 1 {
			t.Errorf("got %q after asking %d times", got, asked)
		}
		if got := sys.directEgressNow(); got != testDirect || asked != 1 {
			t.Errorf("a fresh answer was asked for again: %q, %d", got, asked)
		}
		time.Sleep(8 * time.Hour)
		ip = "198.51.100.222"
		if got := sys.directEgressNow(); got != ip || asked != 2 {
			t.Errorf("after eight hours got %q, asked %d", got, asked)
		}
	})
}

// The check a person asks for measures now, whatever the snapshot remembers.
func TestProbePathDoesNotUseTheMemory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		exit := testThrough
		sys, _ := metered(t, func() string { return testDirect }, func() string { return exit })
		if got := info(t, sys); !got.TunnelUp {
			t.Fatal("the tunnel is not up to begin with")
		}
		exit = ""
		p, err := sys.ProbePath("example.com", core.TargetTunnel)
		if err != nil || p.OK || p.ActualVia != core.TargetDirect {
			t.Errorf("probe = %+v, %v", p, err)
		}
	})
}

type countingDialer struct{ dials atomic.Int32 }

func (d *countingDialer) DialContext(context.Context, string, string) (net.Conn, error) {
	d.dials.Add(1)
	return nil, errors.New("no network in a test")
}

// The exit is asked for through the tunnel's own dialer: a direct question
// would report the provider's address as the exit.
func TestTheExitIsAskedThroughTheTunnel(t *testing.T) {
	d := &countingDialer{}
	v, _ := newTestVPN(t, &fakeEngine{dialer: d})
	nodes, _ := v.ImportConfig("", []byte(sampleConf))
	if err := v.Activate(nodes[0].ID); err != nil {
		t.Fatalf("activate: %v", err)
	}
	sys := newSystemManager(v, nil)
	if ip := sys.askExit(); ip != "" || d.dials.Load() != 3 {
		t.Errorf("got %q with %d dials through the tunnel, want one per site", ip, d.dials.Load())
	}
}

func TestTheExitIsAskedFourTimesAMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		asked := 0
		sys, _ := metered(t, func() string { return testDirect }, func() string { asked++; return testThrough })
		for range 200 {
			info(t, sys)
			synctest.Wait()
			time.Sleep(3 * time.Second)
		}
		if asked != 40 {
			t.Errorf("asked %d times in ten minutes, want 40", asked)
		}
	})
}

// The exit has come and the address to compare it with has not: "the tunnel
// works" is not known yet.
func TestTheExitAloneProvesNothingYet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sys, _ := metered(t, func() string { time.Sleep(4 * time.Second); return testThrough }, func() string { return testThrough })
		if got := info(t, sys); got.EgressCheck != core.EgressPending || got.TunnelUp {
			t.Errorf("check=%q up=%v", got.EgressCheck, got.TunnelUp)
		}
		time.Sleep(5 * time.Second)
		if got := info(t, sys); got.EgressCheck != core.EgressMeasured || got.TunnelUp {
			t.Errorf("past the tunnel: check=%q up=%v", got.EgressCheck, got.TunnelUp)
		}
	})
}

// The internet or the DNS goes away: the direct address was answered half a
// minute ago and is good for another, yet the server must not be blamed.
func TestAServerIsNotBlamedForTheInternet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		direct, exit := testDirect, testThrough
		sys, _ := metered(t, func() string { return direct }, func() string { return exit })
		info(t, sys)
		direct, exit = "", ""
		sawOffline := false
		for range 40 {
			got := info(t, sys)
			if got.EgressCheck == core.EgressFailed {
				t.Fatal("the server is blamed")
			}
			sawOffline = sawOffline || got.EgressCheck == core.EgressOffline
			synctest.Wait()
			time.Sleep(3 * time.Second)
		}
		if !sawOffline {
			t.Error("never said that nobody answers at all")
		}
		// The internet is back, the server is not.
		direct = testDirect
		for range 10 {
			info(t, sys)
			synctest.Wait()
			time.Sleep(3 * time.Second)
		}
		if got := info(t, sys); got.EgressCheck != core.EgressFailed {
			t.Errorf("check=%q with the internet back", got.EgressCheck)
		}
	})
}

func TestNoTunnelAfterItIsRemovedOrFailsToComeUp(t *testing.T) {
	eng := &fakeEngine{}
	v, _ := newTestVPN(t, eng)
	nodes, _ := v.ImportConfig("", []byte(sampleConf))
	id := nodes[0].ID
	if err := v.Activate(id); err != nil || v.upKey() == "" {
		t.Fatalf("activate: %v, key %q", err, v.upKey())
	}
	if err := v.Deactivate(id); err != nil {
		t.Fatal(err)
	}
	eng.upErr = errors.New("no such host")
	if err := v.Activate(id); err == nil || v.upKey() != "" {
		t.Errorf("after a failure to come up: %v, key %q", err, v.upKey())
	}
	eng.upErr = nil
	_ = v.Activate(id)
	if err := v.RemoveNode(id); err != nil || v.upKey() != "" {
		t.Errorf("after removal: %v, key %q", err, v.upKey())
	}
}

// After a failed snapshot somebody who waits is not sent away with nothing.
func TestWaitingAsksAgainAfterAFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ip := ""
		sys, _ := metered(t, func() string { return ip }, func() string { return "" })
		info(t, sys)
		ip = testDirect
		time.Sleep(time.Second)
		if got := sys.directEgressNow(); got != testDirect {
			t.Errorf("got %q", got)
		}
	})
}

// The internet comes back before the tunnel is asked again: a server that was
// fine all along must not be blamed for the attempt made without the internet.
func TestAServerIsNotBlamedWhenTheInternetReturns(t *testing.T) {
	for _, hang := range []time.Duration{0, 3 * egressPerSite} {
		for outage := 180 * time.Second; outage < 240*time.Second; outage += time.Second {
			synctest.Test(t, func(t *testing.T) {
				var online atomic.Bool
				online.Store(true)
				ask := func(ip string) func() string {
					return func() string {
						if !online.Load() {
							time.Sleep(hang)
							return ""
						}
						return ip
					}
				}
				sys, _ := metered(t, ask(testDirect), ask(testThrough))
				go func() {
					time.Sleep(10 * time.Second)
					online.Store(false)
					time.Sleep(outage)
					online.Store(true)
				}()
				for start := time.Now(); time.Since(start) < outage+time.Minute; time.Sleep(3 * time.Second) {
					if got := info(t, sys); got.EgressCheck == core.EgressFailed {
						t.Fatalf("blamed %v after the start, outage %v, sites silent for %v", time.Since(start), outage, hang)
					}
				}
				if got := info(t, sys); !got.TunnelUp {
					t.Errorf("check=%q a minute after the outage of %v", got.EgressCheck, outage)
				}
			})
		}
	}
}

// Each failure is judged by an answer given after it began, the second one too.
func TestASecondFailureIsJudgedAnew(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		direct, exit := testDirect, testThrough
		sys, _ := metered(t, func() string { return direct }, func() string { return exit })
		run := func(d time.Duration) (checks []core.EgressCheck) {
			for start := time.Now(); time.Since(start) < d; time.Sleep(3 * time.Second) {
				checks = append(checks, info(t, sys).EgressCheck)
				synctest.Wait()
			}
			return checks
		}
		run(30 * time.Second)
		exit = "" // the server dies
		if c := run(time.Minute); c[len(c)-1] != core.EgressFailed {
			t.Fatalf("a dead server: %v", c)
		}
		exit = testThrough
		run(2 * time.Minute)
		direct, exit = "", "" // now the internet does
		if c := run(time.Minute); slices.Contains(c, core.EgressFailed) {
			t.Errorf("the server is blamed for the internet: %v", c)
		}
	})
}
