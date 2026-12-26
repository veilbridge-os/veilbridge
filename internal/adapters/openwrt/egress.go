package openwrt

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/veilbridge-os/veilbridge/internal/core"
	"github.com/veilbridge-os/veilbridge/internal/vpn"
)

// The public addresses: the provider's, and the one behind the tunnel. The
// only way to learn either is to ask somebody outside this device, and an
// outsider may take long to answer or never do.

const (
	// egressPerSite bounds one site, not all of them together: one that
	// swallows packets must leave time to ask the next.
	egressPerSite = 5 * time.Second
	// egressFirstWait is how long the first snapshot waits for each address,
	// so that a page just opened is not drawn with a hole in it. The next ones
	// do not wait, whether it has come or not.
	egressFirstWait = time.Second
)

// addressMeter measures one public address in the background and answers with
// the last result. The snapshot is read by the live stream every three
// seconds, and news of an undone change waits in the same loop: measured with
// a server that stopped answering, a frame took 45 seconds, and the panel
// called the device unreachable.
type addressMeter struct {
	now func() time.Time
	// fresh is how long an answer is good for, retry how soon to ask again
	// after none.
	fresh, retry time.Duration
	// stale is when a result nobody has read since stops being one: with no
	// panel open nobody asks, and hours later it is not a state of things.
	stale time.Duration
	// keepLast answers with the last known address while new attempts fail.
	keepLast bool

	mu       sync.Mutex
	key      string
	ip       string
	answered bool // an attempt has ended for this key, not long ago
	ok       bool // and the last one brought an address
	waited   bool // the first snapshot has had its wait
	at       time.Time
	began    time.Time     // when the last finished attempt was started
	failing  time.Time     // when the attempts began to fail, zero while they do not
	back     time.Time     // when they last stopped failing
	run      chan struct{} // the attempt under way, closed when it ends
}

// forget drops what is known; a.mu is held. An attempt under way is left to
// end by itself, and its answer is not taken.
func (a *addressMeter) forget() {
	a.ip, a.answered, a.ok, a.waited, a.run = "", false, false, false, nil
	a.began, a.failing, a.back = time.Time{}, time.Time{}, time.Time{}
}

// refresh starts an attempt when one is due; a.mu is held. A new key (another
// tunnel) forgets everything: the address behind one tunnel says nothing about
// the next.
func (a *addressMeter) refresh(key string, ask func() string) {
	if key != a.key {
		a.forget()
		a.key = key
	}
	age := a.now().Sub(a.at)
	if a.answered && a.run == nil && age >= a.stale {
		a.forget()
	}
	ttl := a.retry
	if a.ok {
		ttl = a.fresh
	}
	if !a.answered || age >= ttl {
		a.start(ask)
	}
}

// start begins an attempt unless one is under way; a.mu is held.
func (a *addressMeter) start(ask func() string) {
	if a.run == nil {
		a.run = make(chan struct{})
		go a.measure(a.run, ask)
	}
}

// read returns the last address and whether there has been an attempt to know
// it, without waiting for anybody but the first time.
func (a *addressMeter) read(key string, ask func() string) (ip string, known bool) {
	a.mu.Lock()
	a.refresh(key, ask)
	run, wait := a.run, !a.answered && !a.waited
	a.waited = true
	a.mu.Unlock()

	if run != nil && wait {
		select {
		case <-run:
		case <-time.After(egressFirstWait):
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if key != a.key {
		return "", false
	}
	return a.ip, a.answered
}

// answersSince says whether the last attempt brought an address, asking again
// when the last one is older than the given moment; known is false until then.
// back is when the attempts last stopped failing.
func (a *addressMeter) answersSince(moment time.Time, ask func() string) (ok, known bool, back time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.answered && a.at.Before(moment) {
		a.start(ask)
	}
	return a.ok, a.answered && !a.at.Before(moment), a.back
}

// failure is when the attempts began to fail, and when the last one started.
func (a *addressMeter) failure() (since, began time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.failing, a.began
}

// wait is read for somebody who waits for the answer: it joins the attempt
// under way instead of asking the same sites twice, and after a failure does
// not wait for the next one to be due.
func (a *addressMeter) wait(key string, ask func() string) string {
	a.mu.Lock()
	a.refresh(key, ask)
	if !a.ok {
		a.start(ask)
	}
	run := a.run
	a.mu.Unlock()
	if run != nil {
		<-run
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if key != a.key {
		return ""
	}
	return a.ip
}

func (a *addressMeter) measure(run chan struct{}, ask func() string) {
	defer close(run)
	began := a.now()
	ip := ask()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.run != run {
		return // the tunnel changed meanwhile
	}
	a.run, a.answered, a.ok, a.at = nil, true, ip != "", a.now()
	a.began = began
	switch {
	case a.ok:
		if !a.failing.IsZero() {
			a.back = a.at
		}
		a.failing = time.Time{}
	case a.failing.IsZero():
		a.failing = a.at
	}
	if ip != "" || !a.keepLast {
		a.ip = ip
	}
}

// directEgress is our public address without the tunnel, asked for once a
// minute, and every ten seconds while nobody answers.
//
// Measured on the router, without this: the dashboard snapshot was being
// sampled every 3 seconds, and conntrack showed a connection to the same
// public-IP service every 3 seconds, forever. A VPN gateway that continuously
// announces itself to a third party is the opposite of what it is for. One
// question a minute is enough for a field that only changes when the ISP
// reconnects — and the live check a human asks for (ProbePath) deliberately
// does NOT use this.
func (m *systemManager) directEgress() (ip string, known bool) {
	return m.direct.read("", m.askDirect)
}

// directEgressNow is directEgress for somebody who waits for the answer.
func (m *systemManager) directEgressNow() string {
	return m.direct.wait("", m.askDirect)
}

// tunnelEgress is the public address behind the active tunnel and what it is
// worth; the check is empty when no tunnel is up.
func (m *systemManager) tunnelEgress(directKnown bool) (ip string, check core.EgressCheck) {
	key := m.vpn.upKey()
	if key == "" {
		return "", ""
	}
	ip, known := m.exit.read(key, m.askExit)
	switch {
	case !known:
		return "", core.EgressPending
	case ip != "" && !directKnown:
		// Nothing to compare it with yet.
		return "", core.EgressPending
	case ip != "":
		return ip, core.EgressMeasured
	}
	// Nobody answered through the tunnel. The sites are asked by name, and the
	// name is resolved outside the tunnel: without the internet, or without
	// DNS, not a packet goes in, and that is no fault of the server. So the
	// direct way is asked too, after the failures began.
	since, began := m.exit.failure()
	ok, known, back := m.direct.answersSince(since, m.askDirect)
	switch {
	case !known:
		return "", core.EgressPending
	case !ok:
		return "", core.EgressOffline
	case began.Before(back):
		// The last attempt through the tunnel was made while there was no
		// internet: the server gets another one.
		return "", core.EgressPending
	}
	return "", core.EgressFailed
}

// askThroughTunnel asks regardless of the engine: a userspace engine exposes a
// Dialer, a kernel one (OpenWrt) an interface to bind to.
func (m *systemManager) askThroughTunnel() string {
	if d := m.vpn.activeDialer(); d != nil {
		return m.egressVia(d)
	}
	if tun := m.vpn.activeTunName(); tun != "" {
		return m.egressViaInterface(tun)
	}
	return ""
}

// egressIP fetches our public IP as plain text via the given request function
// (swap in a tunnel-dialing client to learn the tunnel egress).
func egressIP(do func(*http.Request) (*http.Response, error)) string {
	for _, url := range []string{"http://ifconfig.me/ip", "http://api.ipify.org", "http://icanhazip.com"} {
		if ip := askSite(url, do, egressPerSite); ip != "" {
			return ip
		}
	}
	return ""
}

// askSite asks one site; the limit covers the answer's body too.
func askSite(url string, do func(*http.Request) (*http.Response, error), limit time.Duration) string {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", "curl/8")
	resp, err := do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64))
	ip := strings.TrimSpace(string(b))
	if net.ParseIP(ip) == nil {
		return ""
	}
	return ip
}

// egressVia resolves the public IP reached through dialer's tunnel, using a
// throwaway client whose idle connections are closed afterwards so repeated
// dashboard polls don't leak transports/goroutines.
func (m *systemManager) egressVia(d vpn.Dialer) string {
	client := tunnelClient(d)
	defer client.CloseIdleConnections()
	return m.egress(client.Do)
}

// tunnelClient builds an HTTP client whose connections dial through the tunnel.
func tunnelClient(d vpn.Dialer) *http.Client {
	return &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				return d.DialContext(ctx, network, addr)
			},
		},
	}
}

// egressViaInterface resolves the public IP reached by binding outbound sockets
// to the named OS interface (the kernel-engine equivalent of egressVia: kernel
// tunnels have no Dialer, so we pin egress to awg0 instead). Returns "" if the
// interface can't be bound or no IP comes back.
func (m *systemManager) egressViaInterface(ifname string) string {
	dialer := &net.Dialer{
		Timeout: 15 * time.Second,
		Control: bindToTunnel(ifname),
	}
	client := &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
			DialContext: dialer.DialContext,
		},
	}
	defer client.CloseIdleConnections()
	return m.egress(client.Do)
}
