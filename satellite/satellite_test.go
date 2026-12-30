// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package satellite

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elpan-panel/elpan-observability-satellite/identity"
	"github.com/elpan-panel/elpan-observability-satellite/otlp"
	"github.com/elpan-panel/elpan-observability-satellite/platform"
	"github.com/elpan-panel/elpan-observability-satellite/protocol"
	"github.com/elpan-panel/elpan-observability-satellite/state"
)

// ---- a fake platform: dials loopback servers in place of addresses ----

type fakePlatform struct {
	mu     sync.Mutex
	routes map[string]string // "addr:port" -> loopback listener
	names  map[string][]netip.Addr
	reason string
	fp     string
	clock  func() (synced, known bool)
	load   float64
}

func (f *fakePlatform) DeviceID() (string, error) { return "", nil }
func (f *fakePlatform) Hardware() string          { return "test box" }
func (f *fakePlatform) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	f.mu.Lock()
	to, ok := f.routes[address]
	f.mu.Unlock()
	if strings.HasPrefix(address, "127.0.0.1:") {
		to, ok = address, true // the fake central server
	}
	if !ok {
		return nil, &net.OpError{Op: "dial", Net: network, Err: &net.AddrError{Err: "unrouted in test", Addr: address}}
	}
	var d net.Dialer
	return d.DialContext(ctx, network, to)
}
func (f *fakePlatform) Resolver() platform.Resolver { return f }
func (f *fakePlatform) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if a, ok := f.names[host]; ok {
		return a, nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
}
func (f *fakePlatform) HasRoute(a netip.Addr) bool { return a.Is4() }
func (f *fakePlatform) Network() platform.NetworkState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return platform.NetworkState{Fingerprint: f.fp, OfflineReason: f.reason,
		Attributes: map[string]string{protocol.AttrConnType: "wired"}}
}
func (f *fakePlatform) ListenUDP(ctx context.Context, network string) (net.PacketConn, error) {
	return net.ListenPacket("udp4", "127.0.0.1:0")
}
func (f *fakePlatform) ListenICMP(string) (net.PacketConn, error) {
	return nil, platform.ErrICMPNotPermitted
}
func (f *fakePlatform) ClockSynced() (bool, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.clock == nil {
		return true, true
	}
	return f.clock()
}
func (f *fakePlatform) Load() (float64, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.load > 0 {
		return f.load, true
	}
	return 0.5, true
}
func (f *fakePlatform) Undervoltage() (bool, bool) { return false, false }

func (f *fakePlatform) route(addr, to string) {
	f.mu.Lock()
	f.routes[addr] = to
	f.mu.Unlock()
}

// pingServer answers the ping; up can switch it off (a dropped connection).
type pingServer struct {
	srv *httptest.Server
	mu  sync.Mutex
	up  bool
	you string
}

func newPingServer(t *testing.T, you string) *pingServer {
	p := &pingServer{up: true, you: you}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		up := p.up
		p.mu.Unlock()
		if !up {
			c, _, _ := w.(http.Hijacker).Hijack()
			c.Close()
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"elpan": "ping", "n": r.URL.Query().Get("n"), "addr": "", "you": p.you})
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *pingServer) set(up bool)  { p.mu.Lock(); p.up = up; p.mu.Unlock() }
func (p *pingServer) addr() string { return p.srv.Listener.Addr().String() }

// ---- a fake central server, scripted ----

type fakeCentral struct {
	t        *testing.T
	mu       sync.Mutex
	srv      *httptest.Server
	register []func(w http.ResponseWriter, req protocol.RegisterRequest)
	regReqs  []protocol.RegisterRequest
	config   []int // statuses to answer config with, in turn; then 200
	cfg      protocol.Config
	metrics  func(n int, body *otlp.ExportMetricsServiceRequest) int
	bodies   []*otlp.ExportMetricsServiceRequest
	flushed  int
	lookups  int
	authUser string
	events   []string
	dateSkew time.Duration // added to the Date of every answer
	netType  string        // the lookup's type; "" is fixed
	netFail  int           // fail this many network lookups by closing the connection
	remotes  []string      // "path remote-address" of every request
}

func newCentral(t *testing.T) *fakeCentral {
	c := &fakeCentral{t: t}
	c.metrics = func(int, *otlp.ExportMetricsServiceRequest) int { return 200 }
	c.srv = httptest.NewServer(http.HandlerFunc(c.serve))
	t.Cleanup(c.srv.Close)
	return c
}

func (c *fakeCentral) event(s string) { c.events = append(c.events, s) }

func (c *fakeCentral) serve(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	w.Header().Set("Date", time.Now().Add(c.dateSkew).UTC().Format(http.TimeFormat))
	c.remotes = append(c.remotes, strings.TrimPrefix(r.URL.Path, "/satellite/v1/")+" "+r.RemoteAddr)
	path := strings.TrimPrefix(r.URL.Path, "/satellite/v1/")
	if path != "register" {
		u, p, ok := r.BasicAuth()
		if !ok || u == "" || !identity.ValidSecret(p) {
			c.event(path + " 401")
			w.WriteHeader(401)
			return
		}
		c.authUser = u
	}
	switch path {
	case "register":
		var req protocol.RegisterRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		c.regReqs = append(c.regReqs, req)
		if len(c.register) == 0 {
			c.t.Errorf("unexpected registration")
			w.WriteHeader(500)
			return
		}
		f := c.register[0]
		c.register = c.register[1:]
		f(w, req)
	case "config":
		if len(c.config) > 0 {
			code := c.config[0]
			c.config = c.config[1:]
			c.event("config " + http.StatusText(code))
			w.WriteHeader(code)
			return
		}
		c.event("config")
		_ = json.NewEncoder(w).Encode(c.cfg)
	case "network":
		c.lookups++
		if c.netFail > 0 {
			c.netFail--
			c.event("network dropped")
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				conn.Close() // a connection the failover killed
			}
			return
		}
		var req protocol.NetworkRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		var out protocol.NetworkResponse
		for _, a := range req.Addresses {
			typ := c.netType
			if typ == "" {
				typ = "fixed"
			}
			out.Networks = append(out.Networks, protocol.Network{Address: a, Prefix: "198.51.100.0/24",
				ASN: 64496, ISP: "Example Fiber", Type: typ})
		}
		_ = json.NewEncoder(w).Encode(out)
	case "metrics":
		if r.Header.Get("Content-Encoding") != "gzip" || r.Header.Get("Content-Type") != "application/json" {
			c.t.Errorf("metrics headers %v", r.Header)
		}
		b, _ := io.ReadAll(r.Body)
		req, err := otlp.Decode(b)
		if err != nil {
			c.t.Errorf("metrics body: %v", err)
			w.WriteHeader(400)
			return
		}
		code := c.metrics(len(c.bodies), req)
		c.event("metrics " + http.StatusText(code))
		if code == 200 {
			c.bodies = append(c.bodies, req)
		}
		w.WriteHeader(code)
	case "flushed":
		c.flushed++
		c.event("flushed")
		w.WriteHeader(204)
	default:
		w.WriteHeader(404)
	}
}

func answer(code int, body string, hdr ...string) func(http.ResponseWriter, protocol.RegisterRequest) {
	return func(w http.ResponseWriter, _ protocol.RegisterRequest) {
		for i := 0; i+1 < len(hdr); i += 2 {
			w.Header().Set(hdr[i], hdr[i+1])
		}
		w.WriteHeader(code)
		io.WriteString(w, body)
	}
}

// ---- the harness ----

type harness struct {
	t       *testing.T
	c       *fakeCentral
	p       *fakePlatform
	ctl     *pingServer
	tgt     *pingServer
	store   state.Store
	a       *Agent
	mu      sync.Mutex
	sleeps  []time.Duration
	onSleep func(n int, d time.Duration) bool // false: stop the agent
	cancel  context.CancelFunc
	logs    bytes.Buffer
}

func newHarness(t *testing.T) *harness {
	h := &harness{t: t, c: newCentral(t), store: state.NewMemStore()}
	h.ctl = newPingServer(t, "198.51.100.2")
	h.tgt = newPingServer(t, "198.51.100.3")
	h.p = &fakePlatform{routes: map[string]string{}, names: map[string][]netip.Addr{
		"ctl.test": {netip.MustParseAddr("192.0.2.1")},
		"srv.test": {netip.MustParseAddr("203.0.113.10")},
	}, reason: "no_route", fp: "net-a"}
	h.p.route("192.0.2.1:80", h.ctl.addr())
	h.p.route("203.0.113.10:80", h.tgt.addr())
	h.c.cfg = protocol.Config{
		Satellite: protocol.SatelliteInfo{ID: "lab-sat-01", Kind: "oci", Interval: 60, IntervalMetered: 900},
		Network:   &protocol.Network{ASN: 64496, ISP: "Example Fiber", Type: "fixed"},
		Control:   protocol.Control{URL: "http://ctl.test/.well-known/elpan/ping"},
		Targets: []protocol.Target{{Server: "srv1", Name: "srv.test",
			Addresses: []string{"203.0.113.10"}, Checks: []string{"http"}}},
	}
	return h
}

func (h *harness) start() {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	h.cancel = cancel
	a, err := New(Options{
		Endpoint: h.c.srv.URL, Kind: "oci", Version: "0.1.0-test",
		Store: h.store, Platform: h.p, Concurrency: 1, CheckTimeout: 2 * time.Second,
		Logger: newTestLogger(&h.logs),
		Sleep: func(ctx context.Context, d time.Duration) error {
			h.mu.Lock()
			h.sleeps = append(h.sleeps, d)
			n := len(h.sleeps)
			h.mu.Unlock()
			if h.onSleep != nil && !h.onSleep(n, d) {
				cancel()
				return ctx.Err()
			}
			return ctx.Err()
		},
		Jitter: func() float64 { return 0.5 },
	})
	if err != nil {
		h.t.Fatal(err)
	}
	h.a = a
	if err := a.Run(ctx); err != nil {
		h.t.Fatal(err)
	}
	if ctx.Err() == context.DeadlineExceeded {
		h.t.Fatalf("the agent did not finish; sleeps %v; events %v\nlogs:\n%s", h.sleeps, h.c.events, h.logs.String())
	}
}

func TestRegistrationStateMachine(t *testing.T) {
	h := newHarness(t)
	h.c.register = []func(http.ResponseWriter, protocol.RegisterRequest){
		answer(403, `{"state":"closed"}`),
		answer(200, `{"state":"rejected","poll":3600}`),
		answer(200, `{"state":"pending","poll":120}`),
		answer(200, `{"state":"pending"}`),
		answer(200, `{"state":"approved","id":"lab-sat-01"}`),
		// after the 401: rate-limited, then approved again
		answer(429, ``, "Retry-After", "7"),
		answer(500, `oops`),
		answer(200, `{"state":"approved","id":"lab-sat-01"}`),
	}
	h.c.config = []int{401}
	h.onSleep = func(n int, d time.Duration) bool {
		h.c.mu.Lock()
		defer h.c.mu.Unlock()
		return len(h.c.bodies) == 0
	}
	h.start()

	want := []time.Duration{time.Hour, time.Hour, 120 * time.Second, time.Minute, 7 * time.Second, 30 * time.Second}
	if len(h.sleeps) < len(want)+1 {
		t.Fatalf("sleeps %v", h.sleeps)
	}
	for i, w := range want {
		if h.sleeps[i] != w {
			t.Fatalf("sleep %d is %v, want %v (all: %v)", i, h.sleeps[i], w, h.sleeps)
		}
	}
	// Then the interval: 60 s with no jitter at 0.5, less the round's time.
	if d := h.sleeps[len(want)]; d < 50*time.Second || d > 60*time.Second {
		t.Fatalf("interval sleep %v", d)
	}
	// Every registration with the same device, hash and pairing.
	first := h.c.regReqs[0]
	if !identity.ValidDeviceID(first.Device) || !strings.HasPrefix(first.Device, "oci-") ||
		!strings.HasPrefix(first.CredentialHash, "$2a$10$") || first.Kind != "oci" ||
		first.Hardware != "test box" || first.Version != "0.1.0-test" {
		t.Fatalf("registration %+v", first)
	}
	for _, r := range h.c.regReqs {
		if r != first {
			t.Fatalf("registration changed: %+v vs %+v", r, first)
		}
	}
	if !identity.HashMatches(first.CredentialHash, h.a.Identity().Secret) || first.Pairing != h.a.Identity().Pairing() {
		t.Fatal("hash or pairing not the secret's")
	}
	if h.c.authUser != "lab-sat-01" {
		t.Fatalf("basic auth user %q", h.c.authUser)
	}
	reg, _ := state.LoadRegistration(h.store, h.c.srv.URL)
	if !reg.Approved() || reg.ID != "lab-sat-01" {
		t.Fatalf("registration not saved: %+v", reg)
	}
	if st := h.a.Status(); st.State != "approved" || st.ID != "lab-sat-01" {
		t.Fatalf("status %+v", st)
	}

	// The report: one resource (Example Fiber), the satellite's id on it.
	b := h.c.bodies[0]
	if len(b.ResourceMetrics) != 1 {
		t.Fatalf("%d resources", len(b.ResourceMetrics))
	}
	attrs := map[string]string{}
	for _, kv := range b.ResourceMetrics[0].Resource.Attributes {
		attrs[kv.Key] = *kv.Value.StringValue
	}
	if attrs["elpan.satellite.id"] != "lab-sat-01" || attrs["elpan.net.isp"] != "Example Fiber" ||
		attrs["elpan.net.asn"] != "64496" || attrs["network.connection.type"] != "wired" {
		t.Fatalf("resource %v", attrs)
	}
	if h.c.lookups != 1 {
		t.Fatalf("%d network lookups for one /11", h.c.lookups)
	}
}

func approved(h *harness) {
	_ = state.SaveRegistration(h.store, state.Registration{Endpoint: h.c.srv.URL, State: "approved", ID: "lab-sat-01"})
}

func TestQueueAndFlush(t *testing.T) {
	h := newHarness(t)
	approved(h)
	down := true
	h.c.metrics = func(n int, _ *otlp.ExportMetricsServiceRequest) int {
		if down {
			return 503
		}
		return 200
	}
	rounds := 0
	h.onSleep = func(n int, d time.Duration) bool {
		if d >= 30*time.Second { // an interval: a round finished
			rounds++
			h.c.mu.Lock()
			defer h.c.mu.Unlock()
			if rounds == 3 {
				down = false
			}
			return rounds < 4
		}
		return true
	}
	h.start()
	if q := state.NewQueue(h.store).Len(); q != 0 {
		t.Fatalf("%d left in the queue", q)
	}
	// Round 4 accepted, then rounds 1-3 oldest first, then flushed.
	if len(h.c.bodies) != 4 || h.c.flushed != 1 {
		t.Fatalf("%d bodies, %d flushed; events %v", len(h.c.bodies), h.c.flushed, h.c.events)
	}
	ts := func(b *otlp.ExportMetricsServiceRequest) string {
		return b.ResourceMetrics[0].ScopeMetrics[0].Metrics[0].Gauge.DataPoints[0].TimeUnixNano
	}
	if !(ts(h.c.bodies[1]) < ts(h.c.bodies[2]) && ts(h.c.bodies[2]) < ts(h.c.bodies[3]) && ts(h.c.bodies[3]) < ts(h.c.bodies[0])) {
		t.Fatal("the queue was not flushed oldest first after the current round")
	}
	if last := h.c.events[len(h.c.events)-1]; last != "flushed" {
		t.Fatalf("events %v", h.c.events)
	}
	// Each failed round was retried (3 posts) before being queued.
	n503 := 0
	for _, e := range h.c.events {
		if e == "metrics Service Unavailable" {
			n503++
		}
	}
	if n503 != 9 {
		t.Fatalf("%d 503s for 3 rounds of 3 attempts", n503)
	}
}

func TestOfflineSpan(t *testing.T) {
	h := newHarness(t)
	approved(h)
	h.ctl.set(false)
	h.tgt.set(false)
	var offlineSleeps []time.Duration
	h.onSleep = func(n int, d time.Duration) bool {
		h.c.mu.Lock()
		got := len(h.c.bodies)
		h.c.mu.Unlock()
		if got > 0 {
			return false
		}
		if d < 30*time.Second || d > 2*time.Minute {
			return true
		}
		offlineSleeps = append(offlineSleeps, d)
		if len(offlineSleeps) == 3 {
			// The line comes back.
			h.ctl.set(true)
			h.tgt.set(true)
		}
		return true
	}
	h.start()
	wantS := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute}
	for i, w := range wantS {
		if offlineSleeps[i] != w {
			t.Fatalf("offline backoff %v", offlineSleeps)
		}
	}
	if q := state.NewQueue(h.store).Len(); q != 0 {
		t.Fatal("an offline round was queued")
	}
	if len(h.c.bodies) != 1 {
		t.Fatalf("%d reports; events %v", len(h.c.bodies), h.c.events)
	}
	var off *otlp.Metric
	for _, m := range h.c.bodies[0].ResourceMetrics[0].ScopeMetrics[0].Metrics {
		if m.Name == "elpan.satellite.offline" {
			off = &m
		}
		if m.Name == "elpan.reach.success" && *m.Gauge.DataPoints[0].AsInt != "1" {
			t.Fatal("the first round after coming back failed")
		}
	}
	if off == nil || len(off.Gauge.DataPoints) != 1 || off.Unit != "s" {
		t.Fatalf("no offline span reported: %+v", h.c.bodies[0])
	}
	p := off.Gauge.DataPoints[0]
	if *p.Attributes[0].Value.StringValue != "no_route" || *p.AsDouble < 0 {
		t.Fatalf("span %+v", p)
	}
	if spans, _ := state.LoadOffline(h.store); len(spans) != 0 {
		t.Fatal("a reported span is still stored")
	}
}

func TestNetworkChangeRefetchesConfigAndStoredConfigIsUsed(t *testing.T) {
	h := newHarness(t)
	approved(h)
	_ = state.SaveConfig(h.store, &h.c.cfg)
	h.c.config = []int{503} // central server down at start: the stored config is used
	h.onSleep = func(n int, d time.Duration) bool {
		if n == 1 {
			h.p.mu.Lock()
			h.p.fp = "net-b"
			h.p.mu.Unlock()
		}
		return n < 2
	}
	h.start()
	got := strings.Join(h.c.events, ",")
	if !strings.HasPrefix(got, "config Service Unavailable,metrics OK,config,metrics OK") {
		t.Fatalf("events %s", got)
	}
}

func TestDropAndSplit(t *testing.T) {
	h := newHarness(t)
	approved(h)
	h.c.cfg.Targets[0].Checks = []string{"http", "tcp:80"}
	h.c.metrics = func(n int, b *otlp.ExportMetricsServiceRequest) int {
		if b.Points() > 3 {
			return 413
		}
		return 200
	}
	h.onSleep = func(n int, d time.Duration) bool { return false }
	h.start()
	total := 0
	for _, b := range h.c.bodies {
		total += b.Points()
	}
	// control 1, http (success, result, connect, ttfb, total) 5,
	// tcp (success, result, connect, total) 4, round, data, load: 13.
	if total != 13 || len(h.c.bodies) < 5 {
		t.Fatalf("%d points in %d bodies", total, len(h.c.bodies))
	}

	// A 400 drops the round, nothing queued.
	h2 := newHarness(t)
	approved(h2)
	h2.c.metrics = func(int, *otlp.ExportMetricsServiceRequest) int { return 400 }
	h2.onSleep = func(n int, d time.Duration) bool { return false }
	h2.start()
	if q := state.NewQueue(h2.store).Len(); q != 0 {
		t.Fatal("a 400 was queued")
	}
}

func TestHealth(t *testing.T) {
	h := newHarness(t)
	approved(h)
	h.onSleep = func(n int, d time.Duration) bool { return false }
	h.start()
	rec := httptest.NewRecorder()
	h.a.HealthHandler().ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"state":"approved"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	h.a.mu.Lock()
	h.a.healthDue = time.Now().Add(-time.Second)
	h.a.mu.Unlock()
	rec = httptest.NewRecorder()
	h.a.HealthHandler().ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
	if rec.Code != 503 {
		t.Fatalf("overdue: %d", rec.Code)
	}
}
