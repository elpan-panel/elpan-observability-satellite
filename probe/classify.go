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
	"io"
	"net"
	"os"
	"syscall"

	"github.com/elpan-panel/elpan-observability-satellite/protocol"
)

func isTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func isReset(err error) bool {
	return errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ECONNABORTED)
}

func isClosed(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || isReset(err)
}

// ClassifyDNS maps a resolver error to dns_nxdomain, dns_timeout or
// dns_servfail.
func ClassifyDNS(err error) string {
	var de *net.DNSError
	if errors.As(err, &de) {
		switch {
		case de.IsNotFound:
			return protocol.ResultDNSNXDomain
		case de.IsTimeout:
			return protocol.ResultDNSTimeout
		}
		return protocol.ResultDNSServfail
	}
	if isTimeout(err) {
		return protocol.ResultDNSTimeout
	}
	return protocol.ResultDNSServfail
}

// ClassifyDial maps a TCP connect error.
func ClassifyDial(err error) string {
	switch {
	case isTimeout(err):
		return protocol.ResultTCPTimeout
	case errors.Is(err, syscall.ECONNREFUSED):
		return protocol.ResultTCPRefused
	case errors.Is(err, syscall.ECONNRESET):
		return protocol.ResultTCPReset
	case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH),
		errors.Is(err, syscall.EADDRNOTAVAIL):
		return protocol.ResultNetUnreachable
	}
	return protocol.ResultError
}

// ClassifyTLS maps a TLS handshake error: a certificate for another name is
// tls_name_mismatch; a certificate that does not verify, an alert from the
// server or something that does not speak TLS is tls_untrusted; a reset or
// close mid-handshake is tls_reset.
func ClassifyTLS(err error) string {
	var he x509.HostnameError
	if errors.As(err, &he) {
		return protocol.ResultTLSNameMismatch
	}
	if isTimeout(err) {
		return protocol.ResultTLSTimeout
	}
	var (
		ua  x509.UnknownAuthorityError
		ci  x509.CertificateInvalidError
		cve *tls.CertificateVerificationError
		rh  tls.RecordHeaderError
		ae  tls.AlertError
		oe  *net.OpError
	)
	switch {
	case errors.As(err, &ua), errors.As(err, &ci), errors.As(err, &cve),
		errors.As(err, &rh), errors.As(err, &ae):
		return protocol.ResultTLSUntrusted
	case errors.As(err, &oe) && oe.Op == "remote error":
		// An alert from the server (crypto/tls reports it as a "remote
		// error" OpError around an unexported alert type).
		return protocol.ResultTLSUntrusted
	case isClosed(err):
		return protocol.ResultTLSReset
	}
	return protocol.ResultError
}

// classifyHTTP maps an error after the handshake: writing the request or
// reading the answer. received is how many bytes of answer arrived.
func classifyHTTP(err error, received int64) string {
	switch {
	case isTimeout(err):
		return protocol.ResultHTTPTimeout
	case received == 0 && isClosed(err):
		// Closed without an answer after the request: the edge's ban.
		return protocol.ResultHTTPRefused
	case received > 0 && !isClosed(err):
		// Bytes that are not HTTP: something else answered.
		return protocol.ResultHTTPBody
	case isClosed(err):
		return protocol.ResultHTTPRefused
	}
	return protocol.ResultError
}
