// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package probe

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"net"
	"net/netip"
	"syscall"
	"time"

	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"

	"github.com/elpan-panel/elpan-observability-satellite/platform"
	"github.com/elpan-panel/elpan-observability-satellite/protocol"
)

// ICMP sends one echo request to one address and waits for its reply. Its
// phase is total only. When the platform does not allow unprivileged ICMP
// it reports nothing (ok is false), and calls ICMPDenied with the reason.
func (p *Prober) ICMP(ctx context.Context, server, name string, addr netip.Addr) (r Result, ok bool) {
	addr = addr.Unmap()
	r = Result{Server: server, Target: name, Address: addr.String(), Family: FamilyOf(addr), Check: protocol.CheckICMP}
	if p.ListenICMP == nil {
		return r, false
	}
	if res := p.route(addr); res != "" {
		r.Result = res
		return r, true
	}
	network, proto := "udp4", 1
	var typ, reply icmp.Type = ipv4.ICMPTypeEcho, ipv4.ICMPTypeEchoReply
	if addr.Is6() {
		network, proto = "udp6", 58
		typ, reply = ipv6.ICMPTypeEchoRequest, ipv6.ICMPTypeEchoReply
	}
	conn, err := p.ListenICMP(network)
	if err != nil {
		if errors.Is(err, platform.ErrICMPNotPermitted) {
			if p.ICMPDenied != nil {
				p.ICMPDenied(err)
			}
			return r, false
		}
		r.Result, r.Detail = protocol.ResultError, err.Error()
		return r, true
	}
	defer conn.Close()

	timeout := p.timeout()
	if dl, ok := ctx.Deadline(); ok && time.Until(dl) < timeout {
		timeout = time.Until(dl)
	}
	data := make([]byte, 16)
	_, _ = rand.Read(data)
	seq := int(data[0])<<8 | int(data[1])
	msg := icmp.Message{Type: typ, Body: &icmp.Echo{ID: int(data[2]), Seq: seq, Data: data}}
	wire, err := msg.Marshal(nil) // the kernel fills the ID and, for IPv6, the checksum
	if err != nil {
		r.Result, r.Detail = protocol.ResultError, err.Error()
		return r, true
	}
	ipHeader := 20
	if addr.Is6() {
		ipHeader = 40
	}
	t0 := time.Now()
	_ = conn.SetDeadline(t0.Add(timeout))
	if _, err := conn.WriteTo(wire, &net.UDPAddr{IP: addr.AsSlice()}); err != nil {
		r.Result, r.Detail = classifyICMP(err), err.Error()
		r.Phases = map[string]time.Duration{protocol.PhaseTotal: time.Since(t0)}
		return r, true
	}
	platform.Count(ctx, len(wire)+ipHeader)
	buf := make([]byte, 1500)
	for {
		n, _, err := conn.ReadFrom(buf)
		if err != nil {
			r.Result, r.Detail = classifyICMP(err), err.Error()
			r.Phases = map[string]time.Duration{protocol.PhaseTotal: time.Since(t0)}
			return r, true
		}
		platform.Count(ctx, n+ipHeader)
		m, err := icmp.ParseMessage(proto, buf[:n])
		if err != nil || m.Type != reply {
			continue
		}
		if e, ok := m.Body.(*icmp.Echo); ok && e.Seq == seq && bytes.Equal(e.Data, data) {
			r.Result = protocol.ResultOK
			r.Phases = map[string]time.Duration{protocol.PhaseTotal: time.Since(t0)}
			return r, true
		}
	}
}

func classifyICMP(err error) string {
	switch {
	case isTimeout(err):
		return protocol.ResultICMPTimeout
	case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH),
		errors.Is(err, syscall.EADDRNOTAVAIL):
		return protocol.ResultNetUnreachable
	}
	return protocol.ResultError
}
