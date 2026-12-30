// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package probe

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/elpan-panel/elpan-observability-satellite/platform"
	"github.com/elpan-panel/elpan-observability-satellite/protocol"
)

const (
	v4  = "203.0.113.10"
	v6  = "2001:db8::10"
	you = "198.51.100.7"
)

type fixture struct {
	ca   *testCA
	r    *router
	res  *fakeResolver
	p    *Prober
	noV6 bool
	// unrouted addresses (the family is routed, the address is not)
	unrouted map[netip.Addr]bool
}

func newFixture(t *testing.T) *fixture {
	f := &fixture{ca: newCA(t, "test CA"), r: newRouter(), unrouted: map[netip.Addr]bool{}}
	f.res = &fakeResolver{
		answers: map[string][]netip.Addr{"srv.test": addrs(v4, v6), "ctl.test": addrs("192.0.2.1")},
		errs:    map[string]error{},
	}
	f.p = &Prober{
		Dial:     f.r.dial,
		Resolver: f.res,
		HasRoute: func(a netip.Addr) bool {
			if f.noV6 && a.Is6() {
				return false
			}
			return !f.unrouted[a]
		},
		RootCAs:   f.ca.pool,
		Timeout:   2 * time.Second,
		UserAgent: "elpan-satellite/test",
	}
	return f
}

func (f *fixture) serveTLS(t *testing.T, h http.Handler, names ...string) string {
	if len(names) == 0 {
		names = []string{"srv.test"}
	}
	return hostport(tlsServer(t, f.ca.leaf(t, names...), h))
}

func want(t *testing.T, r Result, result string) {
	t.Helper()
	if r.Result != result {
		t.Fatalf("result %q (%s), want %q", r.Result, r.Detail, result)
	}
}

func ctx() context.Context { return context.Background() }

func TestHTTPSOK(t *testing.T) {
	f := newFixture(t)
	f.r.add(v4+":443", f.serveTLS(t, pingHandler(v4, you)))
	r := f.p.Ping(ctx(), "srv1", "srv.test", netip.MustParseAddr(v4), protocol.CheckHTTPS)
	want(t, r, protocol.ResultOK)
	if r.You != netip.MustParseAddr(you) {
		t.Fatalf("you %v", r.You)
	}
	for _, ph := range []string{"connect", "tls", "ttfb", "total"} {
		if _, ok := r.Phases[ph]; !ok {
			t.Fatalf("phase %s missing: %v", ph, r.Phases)
		}
	}
	if _, ok := r.Phases["dns"]; ok {
		t.Fatal("a probe by address has a dns phase")
	}
	if r.Family != "ipv4" || r.Address != v4 || r.Server != "srv1" || r.Target != "srv.test" {
		t.Fatalf("labels %+v", r)
	}
}

func TestHTTPSOKIPv6(t *testing.T) {
	f := newFixture(t)
	f.r.add("["+v6+"]:443", f.serveTLS(t, pingHandler(v6, "2001:db8:ffff::7")))
	r := f.p.Ping(ctx(), "srv1", "srv.test", netip.MustParseAddr(v6), protocol.CheckHTTPS)
	want(t, r, protocol.ResultOK)
	if r.Family != "ipv6" || r.You.String() != "2001:db8:ffff::7" {
		t.Fatalf("%+v", r)
	}
}

func TestHTTPOK(t *testing.T) {
	f := newFixture(t)
	var host string
	srv := plainServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host = r.Host
		pingHandler(v4, you)(w, r)
	}))
	f.r.add(v4+":80", hostport(srv))
	r := f.p.Ping(ctx(), "srv1", "srv.test", netip.MustParseAddr(v4), protocol.CheckHTTP)
	want(t, r, protocol.ResultOK)
	if host != "srv.test" {
		t.Fatalf("Host %q", host)
	}
	if _, ok := r.Phases["tls"]; ok {
		t.Fatal("http has a tls phase")
	}
}

func TestEveryCheckIsANewConnection(t *testing.T) {
	f := newFixture(t)
	var conns atomic.Int32
	s := httptest.NewUnstartedServer(pingHandler(v4, you))
	s.TLS = &tls.Config{Certificates: []tls.Certificate{f.ca.leaf(t, "srv.test")}}
	s.Config.ConnState = func(c net.Conn, st http.ConnState) {
		if st == http.StateNew {
			conns.Add(1)
		}
	}
	s.StartTLS()
	t.Cleanup(s.Close)
	f.r.add(v4+":443", hostport(s))
	for range 3 {
		want(t, f.p.Ping(ctx(), "s", "srv.test", netip.MustParseAddr(v4), "https"), "ok")
	}
	if conns.Load() != 3 {
		t.Fatalf("%d connections for 3 checks", conns.Load())
	}
}

func TestHTTPBodyWrongNonce(t *testing.T) {
	f := newFixture(t)
	f.r.add(v4+":443", f.serveTLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"elpan":"ping","n":"cached","addr":%q,"you":%q,"t":1}`, v4, you)
	})))
	want(t, f.p.Ping(ctx(), "s", "srv.test", netip.MustParseAddr(v4), "https"), protocol.ResultHTTPBody)
}

func TestHTTPBodyNotAPing(t *testing.T) {
	f := newFixture(t)
	srv := plainServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<html>Access restricted</html>")
	}))
	f.r.add(v4+":80", hostport(srv))
	want(t, f.p.Ping(ctx(), "s", "srv.test", netip.MustParseAddr(v4), "http"), protocol.ResultHTTPBody)
}

func TestHTTPBodyAnsweredByAnotherAddress(t *testing.T) {
	f := newFixture(t)
	f.r.add(v4+":443", f.serveTLS(t, pingHandler("203.0.113.99", you)))
	want(t, f.p.Ping(ctx(), "s", "srv.test", netip.MustParseAddr(v4), "https"), protocol.ResultHTTPBody)
}

func TestHTTPBodyNotHTTP(t *testing.T) {
	f := newFixture(t)
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			buf := make([]byte, 1024)
			_, _ = c.Read(buf)
			_, _ = c.Write([]byte("SSH-2.0-OpenSSH_9.9\r\n\r\n"))
			time.Sleep(50 * time.Millisecond)
			c.Close()
		}
	}()
	f.r.add(v4+":80", l.Addr().String())
	want(t, f.p.Ping(ctx(), "s", "srv.test", netip.MustParseAddr(v4), "http"), protocol.ResultHTTPBody)
}

func TestHTTPStatus(t *testing.T) {
	f := newFixture(t)
	f.r.add(v4+":443", f.serveTLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	})))
	r := f.p.Ping(ctx(), "s", "srv.test", netip.MustParseAddr(v4), "https")
	want(t, r, protocol.ResultHTTPStatus)
	if _, ok := r.Phases["ttfb"]; !ok {
		t.Fatal("no ttfb on an answered failure")
	}
}

func TestHTTPRedirectIsNotFollowed(t *testing.T) {
	f := newFixture(t)
	srv := plainServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://srv.test"+r.URL.RequestURI(), http.StatusMovedPermanently)
	}))
	f.r.add(v4+":80", hostport(srv))
	want(t, f.p.Ping(ctx(), "s", "srv.test", netip.MustParseAddr(v4), "http"), protocol.ResultHTTPStatus)
	if len(f.r.dials) != 1 {
		t.Fatalf("dials %v", f.r.dials)
	}
}

func TestHTTPRefused403(t *testing.T) {
	f := newFixture(t)
	f.r.add(v4+":443", f.serveTLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	})))
	want(t, f.p.Ping(ctx(), "s", "srv.test", netip.MustParseAddr(v4), "https"), protocol.ResultHTTPRefused)
}

func TestHTTPRefusedClosedWithoutAnswer(t *testing.T) {
	f := newFixture(t)
	// nginx's 444: the request is read, the connection closed.
	f.r.add(v4+":443", f.serveTLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			c.Close()
		}
	})))
	want(t, f.p.Ping(ctx(), "s", "srv.test", netip.MustParseAddr(v4), "https"), protocol.ResultHTTPRefused)
}

func TestHTTPTimeout(t *testing.T) {
	f := newFixture(t)
	f.p.Timeout = 300 * time.Millisecond
	done := make(chan struct{})
	addr := f.serveTLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	}))
	t.Cleanup(func() { close(done) })
	f.r.add(v4+":443", addr)
	r := f.p.Ping(ctx(), "s", "srv.test", netip.MustParseAddr(v4), "https")
	want(t, r, protocol.ResultHTTPTimeout)
	if r.Phases["total"] < 250*time.Millisecond {
		t.Fatalf("total %v", r.Phases["total"])
	}
}

// rawListener runs serve on every accepted connection.
func rawListener(t *testing.T, serve func(net.Conn)) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go serve(c)
		}
	}()
	return l.Addr().String()
}

func TestTLSTimeout(t *testing.T) {
	f := newFixture(t)
	f.p.Timeout = 300 * time.Millisecond
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	f.r.add(v4+":443", rawListener(t, func(c net.Conn) { <-done; c.Close() }))
	want(t, f.p.Ping(ctx(), "s", "srv.test", netip.MustParseAddr(v4), "https"), protocol.ResultTLSTimeout)
}

func TestTLSReset(t *testing.T) {
	f := newFixture(t)
	// A middlebox resetting the ClientHello.
	f.r.add(v4+":443", rawListener(t, func(c net.Conn) {
		buf := make([]byte, 5)
		_, _ = c.Read(buf)
		_ = c.(*net.TCPConn).SetLinger(0)
		c.Close()
	}))
	want(t, f.p.Ping(ctx(), "s", "srv.test", netip.MustParseAddr(v4), "https"), protocol.ResultTLSReset)
}

func TestTLSUntrusted(t *testing.T) {
	f := newFixture(t)
	other := newCA(t, "interposed CA")
	f.r.add(v4+":443", hostport(tlsServer(t, other.leaf(t, "srv.test"), pingHandler(v4, you))))
	want(t, f.p.Ping(ctx(), "s", "srv.test", netip.MustParseAddr(v4), "https"), protocol.ResultTLSUntrusted)
}

func TestTLSUntrustedOnAServerAlert(t *testing.T) {
	f := newFixture(t)
	// A server that answers the ClientHello with a fatal handshake_failure.
	f.r.add(v4+":443", rawListener(t, func(c net.Conn) {
		buf := make([]byte, 4096)
		_, _ = c.Read(buf)
		_, _ = c.Write([]byte{0x15, 0x03, 0x03, 0x00, 0x02, 0x02, 0x28})
		time.Sleep(100 * time.Millisecond)
		c.Close()
	}))
	want(t, f.p.Ping(ctx(), "s", "srv.test", netip.MustParseAddr(v4), "https"), protocol.ResultTLSUntrusted)
}

func TestTLSNameMismatch(t *testing.T) {
	f := newFixture(t)
	f.r.add(v4+":443", f.serveTLS(t, pingHandler(v4, you), "other.test"))
	want(t, f.p.Ping(ctx(), "s", "srv.test", netip.MustParseAddr(v4), "https"), protocol.ResultTLSNameMismatch)
}

func TestTCPRefused(t *testing.T) {
	f := newFixture(t)
	r := f.p.Ping(ctx(), "s", "srv.test", netip.MustParseAddr(v4), "https")
	want(t, r, protocol.ResultTCPRefused)
	if _, ok := r.Phases["connect"]; ok {
		t.Fatal("a failed connect has a connect phase")
	}
	if _, ok := r.Phases["total"]; !ok {
		t.Fatal("no total")
	}
}

func TestTCPTimeout(t *testing.T) {
	f := newFixture(t)
	f.p.Timeout = 200 * time.Millisecond
	f.r.block[v4+":443"] = true
	want(t, f.p.Ping(ctx(), "s", "srv.test", netip.MustParseAddr(v4), "https"), protocol.ResultTCPTimeout)
}

func TestTCPReset(t *testing.T) {
	f := newFixture(t)
	f.r.errs[v4+":443"] = syscall.ECONNRESET
	want(t, f.p.Ping(ctx(), "s", "srv.test", netip.MustParseAddr(v4), "https"), protocol.ResultTCPReset)
}

func TestNetUnreachable(t *testing.T) {
	f := newFixture(t)
	f.r.errs[v4+":443"] = syscall.EHOSTUNREACH
	want(t, f.p.Ping(ctx(), "s", "srv.test", netip.MustParseAddr(v4), "https"), protocol.ResultNetUnreachable)

	// A family with a route, but none to this address.
	f.unrouted[netip.MustParseAddr(v4)] = true
	r := f.p.Ping(ctx(), "s", "srv.test", netip.MustParseAddr(v4), "http")
	want(t, r, protocol.ResultNetUnreachable)
}

func TestNoFamily(t *testing.T) {
	f := newFixture(t)
	f.noV6 = true
	r := f.p.Ping(ctx(), "s", "srv.test", netip.MustParseAddr(v6), "https")
	want(t, r, protocol.ResultNoFamily)
	if !r.Success() || r.OK() || len(r.Phases) != 0 {
		t.Fatalf("no_family: success %v ok %v phases %v", r.Success(), r.OK(), r.Phases)
	}
	if len(f.r.dials) != 0 {
		t.Fatal("dialled without a route")
	}
}

func TestTCPCheck(t *testing.T) {
	f := newFixture(t)
	f.r.add(v4+":465", rawListener(t, func(c net.Conn) { c.Close() }))
	r := f.p.TCP(ctx(), "s", "srv.test", netip.MustParseAddr(v4), 465)
	want(t, r, protocol.ResultOK)
	if r.Check != "tcp:465" {
		t.Fatalf("check %q", r.Check)
	}
	want(t, f.p.TCP(ctx(), "s", "srv.test", netip.MustParseAddr(v4), 587), protocol.ResultTCPRefused)
}

func TestDNS(t *testing.T) {
	reg := addrs(v4, v6)
	cases := []struct {
		name    string
		answers []netip.Addr
		err     error
		want4   string
		want6   string
	}{
		{"ok", addrs(v4, v6), nil, "ok", "ok"},
		{"subset", addrs(v4), nil, "ok", "dns_mismatch"},
		{"block page", addrs("192.0.2.66", v6), nil, "dns_mismatch", "ok"},
		{"nxdomain", nil, &net.DNSError{Err: "no such host", Name: "srv.test", IsNotFound: true}, "dns_nxdomain", "dns_nxdomain"},
		{"servfail", nil, &net.DNSError{Err: "server misbehaving", Name: "srv.test", IsTemporary: true}, "dns_servfail", "dns_servfail"},
		{"timeout", nil, &net.DNSError{Err: "i/o timeout", Name: "srv.test", IsTimeout: true}, "dns_timeout", "dns_timeout"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			f.res.answers["srv.test"] = c.answers
			if c.err != nil {
				f.res.errs["srv.test"] = c.err
			}
			rs := f.p.DNS(ctx(), "s", "srv.test", reg)
			if len(rs) != 2 {
				t.Fatalf("%d results", len(rs))
			}
			want(t, rs[0], c.want4)
			want(t, rs[1], c.want6)
			if rs[0].Family != "ipv4" || rs[1].Family != "ipv6" || rs[0].Address != "" || rs[0].Check != "dns" {
				t.Fatalf("labels %+v", rs)
			}
			if _, ok := rs[0].Phases["dns"]; !ok {
				t.Fatal("no dns phase")
			}
		})
	}
}

func TestDNSNoFamily(t *testing.T) {
	f := newFixture(t)
	f.noV6 = true
	rs := f.p.DNS(ctx(), "s", "srv.test", addrs(v4, v6))
	want(t, rs[0], "ok")
	want(t, rs[1], "no_family")
}

func TestSite(t *testing.T) {
	f := newFixture(t)
	h := http.NewServeMux()
	h.Handle("/.well-known/elpan/ping", pingHandler("", you))
	h.HandleFunc("/shop/", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	addr := f.serveTLS(t, h, "srv.test", "www.shop.test")
	f.r.add(v4+":443", addr)
	f.r.add("["+v6+"]:443", addr)
	f.res.answers["www.shop.test"] = addrs(v4)

	rs := f.p.Site(ctx(), "s", "https://srv.test/.well-known/elpan/ping", []string{"ipv4", "ipv6"}, true)
	if len(rs) != 2 {
		t.Fatalf("%d results", len(rs))
	}
	for _, r := range rs {
		want(t, r, "ok")
		if r.Address != "" || r.Check != "site" || r.You.String() != you {
			t.Fatalf("%+v", r)
		}
		for _, ph := range []string{"dns", "connect", "tls", "ttfb", "total"} {
			if _, ok := r.Phases[ph]; !ok {
				t.Fatalf("phase %s missing", ph)
			}
		}
	}

	// A hosted site: any HTTP answer is ok; a family it has no answer in
	// is skipped.
	rs = f.p.Site(ctx(), "s", "https://www.shop.test/shop/", []string{"ipv4", "ipv6"}, false)
	if len(rs) != 1 {
		t.Fatalf("%d results: %+v", len(rs), rs)
	}
	want(t, rs[0], "ok")
	if rs[0].Target != "www.shop.test" {
		t.Fatalf("target %q", rs[0].Target)
	}

	// The target's own name with no IPv6 answer.
	f.res.answers["srv.test"] = addrs(v4)
	rs = f.p.Site(ctx(), "s", "https://srv.test/.well-known/elpan/ping", []string{"ipv4", "ipv6"}, true)
	want(t, rs[0], "ok")
	want(t, rs[1], "dns_mismatch")

	// NXDOMAIN.
	rs = f.p.Site(ctx(), "s", "https://gone.test/", []string{"ipv4"}, false)
	want(t, rs[0], "dns_nxdomain")
}

func TestSiteNonceIsChecked(t *testing.T) {
	f := newFixture(t)
	f.r.add(v4+":443", f.serveTLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"elpan":"ping","n":"x","you":%q}`, you)
	})))
	rs := f.p.Site(ctx(), "s", "https://srv.test/.well-known/elpan/ping", []string{"ipv4"}, true)
	want(t, rs[0], "http_body")
}

func TestError(t *testing.T) {
	f := newFixture(t)
	rs := f.p.Site(ctx(), "s", "ftp://srv.test/", []string{"ipv4"}, false)
	want(t, rs[0], protocol.ResultError)
}

func TestControl(t *testing.T) {
	f := newFixture(t)
	f.r.add("192.0.2.1:443", f.serveTLS(t, pingHandler("", you), "ctl.test"))
	rs := f.p.Control(ctx(), "https://ctl.test/.well-known/elpan/ping")
	if len(rs) != 1 {
		t.Fatalf("%d results (the control has no IPv6 address)", len(rs))
	}
	// A control on a ULA the vantage routes, with no global IPv6 route:
	// still checked over IPv6.
	f.res.answers["ctl.test"] = addrs("192.0.2.1", "fd00::1")
	f.r.add("[fd00::1]:443", f.serveTLS(t, pingHandler("", "fd00::99"), "ctl.test"))
	global6 := globalProbe["ipv6"]
	f.unrouted[global6] = true
	if rs2 := f.p.Control(ctx(), "https://ctl.test/.well-known/elpan/ping"); len(rs2) != 2 || !rs2[1].OK() {
		t.Fatalf("ULA control: %+v", rs2)
	}
	// Unresolvable with no IPv6 route at all: reported for IPv4 only.
	f.res.errs["ctl.test"] = &net.DNSError{Err: "no such host", IsNotFound: true}
	if rs2 := f.p.Control(ctx(), "https://ctl.test/.well-known/elpan/ping"); len(rs2) != 1 || rs2[0].Family != "ipv4" {
		t.Fatalf("%+v", rs2)
	}
	delete(f.unrouted, global6)
	delete(f.res.errs, "ctl.test")
	f.res.answers["ctl.test"] = addrs("192.0.2.1")
	want(t, rs[0], "ok")
	if rs[0].Check != CheckControl || rs[0].Family != "ipv4" || rs[0].You.String() != you || rs[0].Address != "192.0.2.1" {
		t.Fatalf("%+v", rs[0])
	}

	// Unresolvable: a failure for every routed family.
	f.res.errs["ctl.test"] = &net.DNSError{Err: "i/o timeout", IsTimeout: true}
	rs = f.p.Control(ctx(), "https://ctl.test/.well-known/elpan/ping")
	if len(rs) != 2 || rs[0].Success() || rs[1].Success() {
		t.Fatalf("%+v", rs)
	}
	f.noV6 = true
	if rs = f.p.Control(ctx(), "https://ctl.test/.well-known/elpan/ping"); len(rs) != 1 {
		t.Fatalf("%+v", rs)
	}
}

func TestBytesAreCounted(t *testing.T) {
	f := newFixture(t)
	f.r.add(v4+":443", f.serveTLS(t, pingHandler(v4, you)))
	var n atomic.Int64
	c := platform.WithCounter(ctx(), &n)
	want(t, f.p.Ping(c, "s", "srv.test", netip.MustParseAddr(v4), "https"), "ok")
	if n.Load() < 500 {
		t.Fatalf("%d bytes for a TLS handshake and a ping", n.Load())
	}
}

func TestNoncesAreFresh(t *testing.T) {
	f := newFixture(t)
	seen := map[string]bool{}
	f.r.add(v4+":80", hostport(plainServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := r.URL.Query().Get("n")
		if seen[n] || !protocol.NoncePattern.MatchString(n) {
			t.Errorf("nonce %q reused or malformed", n)
		}
		seen[n] = true
		pingHandler(v4, you)(w, r)
	}))))
	for range 3 {
		want(t, f.p.Ping(ctx(), "s", "srv.test", netip.MustParseAddr(v4), "http"), "ok")
	}
}
