// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

// Package probe runs the satellite's checks (reachability plan §3.2) and
// classifies what went wrong into the protocol's result values. Every check
// opens new connections (no keep-alive, no TLS session resumption), so every
// round measures full handshakes.
package probe

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/elpan-panel/elpan-observability-satellite/platform"
	"github.com/elpan-panel/elpan-observability-satellite/protocol"
)

// DefaultTimeout bounds one check.
const DefaultTimeout = 10 * time.Second

// maxPingBody bounds what is read of a ping answer.
const maxPingBody = 64 << 10

// CheckControl is the check name of a control result (never reported as a
// reach metric; it is elpan.satellite.control.success).
const CheckControl = "control"

// Prober runs checks. The zero value is not usable: Dial and Resolver are
// required.
type Prober struct {
	// Dial opens a connection on the measured network.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
	// Resolver is the vantage's own resolver.
	Resolver platform.Resolver
	// HasRoute reports whether the vantage has a route to an address; nil
	// means always.
	HasRoute func(netip.Addr) bool
	// RootCAs verifies TLS; nil means the system roots.
	RootCAs *x509.CertPool
	// Timeout bounds one check; 0 means DefaultTimeout.
	Timeout time.Duration
	// UserAgent is sent with every request.
	UserAgent string
	// Nonce makes a fresh nonce; nil means 16 random bytes, base64url.
	Nonce func() string
	// ListenUDP opens a UDP socket for QUIC (h3); nil: h3 is an error.
	ListenUDP func(ctx context.Context, network string) (net.PacketConn, error)
	// ListenICMP opens an unprivileged ICMP socket; nil: icmp is skipped.
	ListenICMP func(network string) (net.PacketConn, error)
	// ICMPDenied is told why icmp is skipped, each time (log it once).
	ICMPDenied func(error)
}

// New makes a Prober on a platform.
func New(p platform.Platform, roots *x509.CertPool, userAgent string) *Prober {
	return &Prober{
		Dial:       p.DialContext,
		Resolver:   p.Resolver(),
		HasRoute:   p.HasRoute,
		ListenUDP:  p.ListenUDP,
		ListenICMP: p.ListenICMP,
		RootCAs:    roots,
		UserAgent:  userAgent,
	}
}

// Result is the outcome of one check on one address (or one family, for
// checks by name).
type Result struct {
	Server  string // elpan.server.id
	Target  string // the name probed
	Address string // the address dialled; "" for dns and site
	Family  string // ipv4 or ipv6
	Check   string // dns, https, http, site, tcp:<port>, or control
	Result  string // a protocol result value
	// Phases holds the measured durations by phase name.
	Phases map[string]time.Duration
	// You is the public address the probe left from, from a successful ping.
	You netip.Addr
	// Detail is a human-readable explanation of a failure.
	Detail string
	// URL is what was fetched, for display.
	URL string
}

// OK reports whether the check succeeded with an answer (not no_family).
func (r Result) OK() bool { return r.Result == protocol.ResultOK }

// Success is the elpan.reach.success value: ok, or no_family.
func (r Result) Success() bool {
	return r.Result == protocol.ResultOK || r.Result == protocol.ResultNoFamily
}

// FamilyOf names an address's family.
func FamilyOf(a netip.Addr) string {
	if a.Unmap().Is4() {
		return protocol.FamilyIPv4
	}
	return protocol.FamilyIPv6
}

// Addresses for the global route test: a family has a route at this
// vantage when these have one. No packet is sent to them.
var globalProbe = map[string]netip.Addr{
	protocol.FamilyIPv4: netip.MustParseAddr("1.1.1.1"),
	protocol.FamilyIPv6: netip.MustParseAddr("2606:4700:4700::1111"),
}

func (p *Prober) timeout() time.Duration {
	if p.Timeout > 0 {
		return p.Timeout
	}
	return DefaultTimeout
}

func (p *Prober) nonce() string {
	if p.Nonce != nil {
		return p.Nonce()
	}
	var b [16]byte
	_, _ = rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// FamilyRouted reports whether the vantage has a route for a family at all.
func (p *Prober) FamilyRouted(family string) bool {
	return p.HasRoute == nil || p.HasRoute(globalProbe[family])
}

// route says whether addr can be probed: "" when it has a route,
// no_family when its family has no route here, net_unreachable when the
// family has one but not to addr.
func (p *Prober) route(addr netip.Addr) string {
	if p.HasRoute == nil || p.HasRoute(addr) {
		return ""
	}
	if p.HasRoute(globalProbe[FamilyOf(addr)]) {
		return protocol.ResultNetUnreachable
	}
	return protocol.ResultNoFamily
}

func splitFamilies(addrs []netip.Addr) map[string][]netip.Addr {
	m := map[string][]netip.Addr{}
	for _, a := range addrs {
		a = a.Unmap()
		f := FamilyOf(a)
		m[f] = append(m[f], a)
	}
	return m
}

// ParseAddresses parses a target's address list, skipping what is not an
// address.
func ParseAddresses(ss []string) []netip.Addr {
	var out []netip.Addr
	for _, s := range ss {
		if a, err := netip.ParseAddr(strings.TrimSpace(s)); err == nil {
			out = append(out, a.Unmap())
		}
	}
	return out
}

// DNS resolves name through the vantage's resolver and compares the answer,
// per family the registry has, with the registry's addresses: every answer
// must be a registry address, and a family the registry has must be
// answered.
func (p *Prober) DNS(ctx context.Context, server, name string, registry []netip.Addr) []Result {
	reg := splitFamilies(registry)
	var out []Result
	var need []string
	for _, f := range protocol.Families {
		if len(reg[f]) == 0 {
			continue
		}
		r := Result{Server: server, Target: name, Family: f, Check: protocol.CheckDNS}
		if p.route(reg[f][0]) == protocol.ResultNoFamily {
			r.Result = protocol.ResultNoFamily
			out = append(out, r)
			continue
		}
		need = append(need, f)
	}
	if len(need) == 0 {
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, p.timeout())
	defer cancel()
	t0 := time.Now()
	answers, err := p.Resolver.LookupNetIP(ctx, "ip", name)
	d := time.Since(t0)
	got := splitFamilies(answers)
	for _, f := range need {
		r := Result{Server: server, Target: name, Family: f, Check: protocol.CheckDNS,
			Phases: map[string]time.Duration{protocol.PhaseDNS: d, protocol.PhaseTotal: d}}
		switch {
		case err != nil && len(answers) == 0:
			r.Result, r.Detail = ClassifyDNS(err), err.Error()
		case len(got[f]) == 0:
			r.Result, r.Detail = protocol.ResultDNSMismatch, "no "+f+" answer"
		default:
			r.Result = protocol.ResultOK
			for _, a := range got[f] {
				if !contains(reg[f], a) {
					r.Result = protocol.ResultDNSMismatch
					r.Detail = "answered " + joinAddrs(got[f])
					break
				}
			}
		}
		out = append(out, r)
	}
	sortByFamily(out)
	return out
}

// Ping fetches the ping from one registry address: check is https (443,
// TLS with name as SNI) or http (80, Host = name). The answer must be a 200
// whose JSON echoes the nonce and whose addr, when given, is the address
// dialled.
func (p *Prober) Ping(ctx context.Context, server, name string, addr netip.Addr, check string) Result {
	addr = addr.Unmap()
	r := Result{Server: server, Target: name, Address: addr.String(), Family: FamilyOf(addr), Check: check}
	scheme, port := "https", 443
	if check == protocol.CheckHTTP {
		scheme, port = "http", 80
	}
	if res := p.route(addr); res != "" {
		r.Result = res
		return r
	}
	ctx, cancel := context.WithTimeout(ctx, p.timeout())
	defer cancel()
	n := p.nonce()
	spec := fetchSpec{scheme: scheme, host: name, port: port,
		path: protocol.PingPath + "?n=" + n, addrs: []netip.Addr{addr}, nonce: n, checkAddr: true}
	r.URL = spec.url()
	r.Phases = map[string]time.Duration{}
	t0 := time.Now()
	r.Result, r.Detail, r.You = p.fetch(ctx, &spec, r.Phases)
	r.Phases[protocol.PhaseTotal] = time.Since(t0)
	return r
}

// TCP connects to one address on a port.
func (p *Prober) TCP(ctx context.Context, server, name string, addr netip.Addr, port int) Result {
	addr = addr.Unmap()
	r := Result{Server: server, Target: name, Address: addr.String(), Family: FamilyOf(addr),
		Check: protocol.CheckTCPPrefix + strconv.Itoa(port)}
	if res := p.route(addr); res != "" {
		r.Result = res
		return r
	}
	ctx, cancel := context.WithTimeout(ctx, p.timeout())
	defer cancel()
	t0 := time.Now()
	conn, err := p.Dial(ctx, "tcp", netip.AddrPortFrom(addr, uint16(port)).String())
	d := time.Since(t0)
	if err != nil {
		r.Result, r.Detail = ClassifyDial(err), err.Error()
		r.Phases = map[string]time.Duration{protocol.PhaseTotal: d}
		return r
	}
	platform.CountConn(ctx, conn).Close()
	r.Result = protocol.ResultOK
	r.Phases = map[string]time.Duration{protocol.PhaseConnect: d, protocol.PhaseTotal: d}
	return r
}

// Site fetches a URL by name, as the vantage resolves it, end to end, once
// per family. For the ping path the nonce is checked as for Ping; for any
// other URL any HTTP answer is ok. When required (the target's own name),
// a family the name has no answer in is dns_mismatch; otherwise that
// family is skipped.
func (p *Prober) Site(ctx context.Context, server, rawURL string, families []string, required bool) []Result {
	return p.byName(ctx, server, rawURL, families, required, protocol.CheckSite, false)
}

// Control fetches the control's ping by name, once per family the control
// has an address in and the vantage a route to that address. A failure to
// resolve it is reported for every family the vantage has a route for.
func (p *Prober) Control(ctx context.Context, rawURL string) []Result {
	return p.byName(ctx, "", rawURL, protocol.Families, false, CheckControl, true)
}

// routedFamilies are the families the vantage has a route for at all
// (ipv4 when it has none): whom an unresolvable control is reported for.
func (p *Prober) routedFamilies() map[string]bool {
	m := map[string]bool{}
	for _, f := range protocol.Families {
		if p.FamilyRouted(f) {
			m[f] = true
		}
	}
	if len(m) == 0 {
		m[protocol.FamilyIPv4] = true
	}
	return m
}

func (p *Prober) byName(ctx context.Context, server, rawURL string, families []string, required bool, check string, control bool) []Result {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return []Result{{Server: server, Target: rawURL, Family: protocol.FamilyIPv4, Check: check,
			Result: protocol.ResultError, Detail: "bad URL", URL: rawURL}}
	}
	host := u.Hostname()
	port := 443
	if u.Scheme == "http" {
		port = 80
	}
	if u.Port() != "" {
		port, _ = strconv.Atoi(u.Port())
	}
	isPing := u.Path == protocol.PingPath

	var answers []netip.Addr
	var dnsDur time.Duration
	var dnsErr error
	byIP := false
	if a, err := netip.ParseAddr(host); err == nil {
		answers, byIP = []netip.Addr{a.Unmap()}, true
	} else {
		lctx, cancel := context.WithTimeout(ctx, p.timeout())
		t0 := time.Now()
		answers, dnsErr = p.Resolver.LookupNetIP(lctx, "ip", host)
		dnsDur = time.Since(t0)
		cancel()
	}
	got := splitFamilies(answers)
	var routed map[string]bool
	if control && dnsErr != nil && len(answers) == 0 {
		routed = p.routedFamilies()
	}
	var out []Result
	for _, f := range families {
		if routed != nil && !routed[f] {
			continue
		}
		r := Result{Server: server, Target: host, Family: f, Check: check, URL: rawURL}
		phases := map[string]time.Duration{}
		if !byIP {
			phases[protocol.PhaseDNS] = dnsDur
		}
		switch {
		case dnsErr != nil && len(answers) == 0:
			r.Result, r.Detail = ClassifyDNS(dnsErr), dnsErr.Error()
			phases[protocol.PhaseTotal] = dnsDur
			r.Phases = phases
			out = append(out, r)
			continue
		case len(got[f]) == 0:
			if required {
				r.Result, r.Detail = protocol.ResultDNSMismatch, "no "+f+" answer"
				phases[protocol.PhaseTotal] = dnsDur
				r.Phases = phases
				out = append(out, r)
			}
			continue
		}
		if res := p.route(got[f][0]); res != "" {
			if res == protocol.ResultNoFamily && control {
				continue
			}
			r.Result = res
			out = append(out, r)
			continue
		}
		fctx, cancel := context.WithTimeout(ctx, p.timeout())
		spec := fetchSpec{scheme: u.Scheme, host: host, port: port, path: u.RequestURI(), addrs: got[f]}
		if isPing {
			spec.nonce = p.nonce()
			q := u.Query()
			q.Set("n", spec.nonce)
			spec.path = u.EscapedPath() + "?" + q.Encode()
		}
		t0 := time.Now()
		r.Result, r.Detail, r.You = p.fetch(fctx, &spec, phases)
		cancel()
		phases[protocol.PhaseTotal] = dnsDur + time.Since(t0)
		r.Phases = phases
		if control { // for display only: control.success carries no address
			if spec.dialled.IsValid() {
				r.Address = spec.dialled.String()
			} else {
				r.Address = got[f][0].String()
			}
		}
		out = append(out, r)
	}
	return out
}

type fetchSpec struct {
	scheme    string
	host      string
	port      int
	path      string
	addrs     []netip.Addr
	nonce     string // "" when not a ping: any HTTP answer is ok
	checkAddr bool
	dialled   netip.Addr
}

func (s *fetchSpec) hostport() string {
	if (s.scheme == "https" && s.port == 443) || (s.scheme == "http" && s.port == 80) {
		return bracket(s.host)
	}
	return net.JoinHostPort(s.host, strconv.Itoa(s.port))
}

func (s *fetchSpec) url() string { return s.scheme + "://" + s.hostport() + s.path }

func bracket(h string) string {
	if strings.Contains(h, ":") {
		return "[" + h + "]"
	}
	return h
}

// firstByteReader notes when the first byte of the answer arrived.
type firstByteReader struct {
	r     io.Reader
	n     int64
	first time.Time
}

func (f *firstByteReader) Read(b []byte) (int, error) {
	n, err := f.r.Read(b)
	if n > 0 && f.n == 0 {
		f.first = time.Now()
	}
	f.n += int64(n)
	return n, err
}

// fetch dials s's addresses in turn, does TLS when https, sends one GET and
// reads the answer, filling phases (connect, tls, ttfb). It returns the
// result, a detail for a failure, and the ping's you.
func (p *Prober) fetch(ctx context.Context, s *fetchSpec, phases map[string]time.Duration) (result, detail string, you netip.Addr) {
	// Connect.
	t0 := time.Now()
	var conn net.Conn
	var err error
	for _, a := range s.addrs {
		conn, err = p.Dial(ctx, "tcp", netip.AddrPortFrom(a, uint16(s.port)).String())
		if err == nil {
			s.dialled = a
			break
		}
		if ctx.Err() != nil {
			break
		}
	}
	if conn == nil {
		if err == nil {
			err = fmt.Errorf("no address to dial")
		}
		return ClassifyDial(err), err.Error(), you
	}
	phases[protocol.PhaseConnect] = time.Since(t0)
	conn = platform.CountConn(ctx, conn)
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}

	// TLS.
	if s.scheme == "https" {
		t1 := time.Now()
		tc := tls.Client(conn, &tls.Config{
			ServerName: s.host,
			RootCAs:    p.RootCAs,
			NextProtos: []string{"http/1.1"},
			MinVersion: tls.VersionTLS12,
			// No ClientSessionCache: no resumption, a full handshake each time.
		})
		if err := tc.HandshakeContext(ctx); err != nil {
			return ClassifyTLS(err), err.Error(), you
		}
		phases[protocol.PhaseTLS] = time.Since(t1)
		conn = tc
	}

	// Request.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url(), nil)
	if err != nil {
		return protocol.ResultError, err.Error(), you
	}
	req.Host = s.hostport()
	req.Close = true
	if p.UserAgent != "" {
		req.Header.Set("User-Agent", p.UserAgent)
	}
	if s.nonce != "" {
		req.Header.Set("Accept", "application/json")
	}
	req.Header.Set("Cache-Control", "no-cache")
	bw := bufio.NewWriter(conn)
	if err := req.Write(bw); err == nil {
		err = bw.Flush()
		if err != nil {
			return classifyHTTP(err, 0), err.Error(), you
		}
	} else {
		return classifyHTTP(err, 0), err.Error(), you
	}
	wrote := time.Now()

	// Answer.
	fb := &firstByteReader{r: conn}
	resp, err := http.ReadResponse(bufio.NewReader(fb), req)
	if err != nil {
		return classifyHTTP(err, fb.n), err.Error(), you
	}
	defer resp.Body.Close()
	phases[protocol.PhaseTTFB] = fb.first.Sub(wrote)

	if s.nonce == "" {
		// A site: any HTTP answer means the site answered.
		return protocol.ResultOK, "", you
	}
	return checkPing(resp, s.nonce, s.checkAddr, s.dialled)
}

// checkPing judges a ping answer: a 200 whose JSON echoes the nonce and,
// when checkAddr and the answer names one, the address dialled. A 403 is
// http_refused, another status http_status, anything else that answered
// http_body.
func checkPing(resp *http.Response, nonce string, checkAddr bool, dialled netip.Addr) (result, detail string, you netip.Addr) {
	switch {
	case resp.StatusCode == http.StatusForbidden:
		return protocol.ResultHTTPRefused, resp.Status, you
	case resp.StatusCode != http.StatusOK:
		return protocol.ResultHTTPStatus, resp.Status, you
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPingBody))
	if err != nil {
		if isTimeout(err) {
			return protocol.ResultHTTPTimeout, err.Error(), you
		}
		return protocol.ResultHTTPBody, err.Error(), you
	}
	var ping protocol.Ping
	if err := json.Unmarshal(body, &ping); err != nil || ping.Elpan != "ping" {
		return protocol.ResultHTTPBody, "not a ping answer", you
	}
	if ping.N != nonce {
		return protocol.ResultHTTPBody, "nonce not echoed", you
	}
	if checkAddr && ping.Addr != "" {
		a, err := netip.ParseAddr(ping.Addr)
		if err != nil || a.Unmap() != dialled {
			return protocol.ResultHTTPBody, "answered by " + ping.Addr + ", not " + dialled.String(), you
		}
	}
	if a, err := netip.ParseAddr(ping.You); err == nil {
		you = a.Unmap()
	}
	return protocol.ResultOK, "", you
}

func contains(as []netip.Addr, a netip.Addr) bool {
	for _, b := range as {
		if b == a {
			return true
		}
	}
	return false
}

func joinAddrs(as []netip.Addr) string {
	ss := make([]string, len(as))
	for i, a := range as {
		ss[i] = a.String()
	}
	return strings.Join(ss, ",")
}

func sortByFamily(rs []Result) {
	// ipv4 before ipv6; stable and tiny.
	for i := 1; i < len(rs); i++ {
		for j := i; j > 0 && rs[j-1].Family == protocol.FamilyIPv6 && rs[j].Family == protocol.FamilyIPv4; j-- {
			rs[j-1], rs[j] = rs[j], rs[j-1]
		}
	}
}
