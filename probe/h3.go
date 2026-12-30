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
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"

	"github.com/elpan-panel/elpan-observability-satellite/platform"
	"github.com/elpan-panel/elpan-observability-satellite/protocol"
)

// H3 fetches the ping over HTTP/3 from one registry address: QUIC to UDP
// 443, TLS with name as SNI, the same body checks as https. Its phases are
// connect (the QUIC and TLS handshake together), ttfb and total. Every
// check is a new QUIC connection: no session resumption, no 0-RTT. (A
// program embedding the prober should set QUIC_GO_DISABLE_RECEIVE_BUFFER_WARNING,
// as the CLI does: the counted socket hides the UDP buffer controls.)
func (p *Prober) H3(ctx context.Context, server, name string, addr netip.Addr) Result {
	addr = addr.Unmap()
	r := Result{Server: server, Target: name, Address: addr.String(), Family: FamilyOf(addr), Check: protocol.CheckH3}
	if res := p.route(addr); res != "" {
		r.Result = res
		return r
	}
	if p.ListenUDP == nil {
		r.Result, r.Detail = protocol.ResultError, "no UDP on this platform"
		return r
	}
	ctx, cancel := context.WithTimeout(ctx, p.timeout())
	defer cancel()
	nonce := p.nonce()
	r.URL = "https://" + bracket(name) + protocol.PingPath + "?n=" + nonce
	r.Phases = map[string]time.Duration{}
	t0 := time.Now()
	r.Result, r.Detail, r.You = p.h3(ctx, name, addr, nonce, r.URL, r.Phases)
	r.Phases[protocol.PhaseTotal] = time.Since(t0)
	return r
}

func (p *Prober) h3(ctx context.Context, name string, addr netip.Addr, nonce, rawURL string, phases map[string]time.Duration) (result, detail string, you netip.Addr) {
	network := "udp4"
	if addr.Is6() {
		network = "udp6"
	}
	pc, err := p.ListenUDP(ctx, network)
	if err != nil {
		return protocol.ResultError, err.Error(), you
	}
	pc = platform.CountPacketConn(ctx, pc)
	defer pc.Close()

	t0 := time.Now()
	tlsConf := &tls.Config{
		ServerName: name,
		RootCAs:    p.RootCAs,
		NextProtos: []string{http3.NextProtoH3},
		MinVersion: tls.VersionTLS13,
		// No ClientSessionCache: no resumption, so no 0-RTT either.
	}
	qconf := &quic.Config{
		HandshakeIdleTimeout: p.timeout(),
		MaxIdleTimeout:       p.timeout(),
	}
	conn, err := quic.Dial(ctx, pc, net.UDPAddrFromAddrPort(netip.AddrPortFrom(addr, 443)), tlsConf, qconf)
	if err != nil {
		return ClassifyQUIC(err), err.Error(), you
	}
	defer conn.CloseWithError(0, "")
	phases[protocol.PhaseConnect] = time.Since(t0)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return protocol.ResultError, err.Error(), you
	}
	if p.UserAgent != "" {
		req.Header.Set("User-Agent", p.UserAgent)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cache-Control", "no-cache")
	tw := time.Now()
	cc := (&http3.Transport{}).NewClientConn(conn)
	resp, err := cc.RoundTrip(req)
	if err != nil {
		return classifyH3Request(err), err.Error(), you
	}
	defer resp.Body.Close()
	phases[protocol.PhaseTTFB] = time.Since(tw)
	return checkPing(resp, nonce, true, addr)
}

// ClassifyQUIC maps a QUIC handshake error: no answer at all is
// quic_timeout (UDP blocked or dropped); a certificate or a TLS alert is
// tls_*; anything else QUIC refused is quic_error.
func ClassifyQUIC(err error) string {
	var he x509.HostnameError
	if errors.As(err, &he) {
		return protocol.ResultTLSNameMismatch
	}
	if isTimeout(err) {
		return protocol.ResultQUICTimeout
	}
	var (
		ua  x509.UnknownAuthorityError
		ci  x509.CertificateInvalidError
		cve *tls.CertificateVerificationError
		te  *quic.TransportError
	)
	switch {
	case errors.As(err, &ua), errors.As(err, &ci), errors.As(err, &cve):
		return protocol.ResultTLSUntrusted
	case errors.As(err, &te) && te.ErrorCode >= 0x100 && te.ErrorCode < 0x200:
		// CRYPTO_ERROR: a TLS alert, the server's or our own.
		return protocol.ResultTLSUntrusted
	case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH):
		return protocol.ResultNetUnreachable
	}
	return protocol.ResultQUICError
}

// classifyH3Request maps an error after the handshake.
func classifyH3Request(err error) string {
	var ae *quic.ApplicationError
	var se *quic.StreamError
	var he *http3.Error
	switch {
	case isTimeout(err):
		return protocol.ResultHTTPTimeout
	case errors.As(err, &se), errors.As(err, &he), errors.As(err, &ae):
		// The request stream reset, or the connection closed, without an
		// answer: the edge refused it.
		return protocol.ResultHTTPRefused
	}
	return protocol.ResultQUICError
}
