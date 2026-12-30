// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

// Package platform is the seam between the satellite's portable core
// (probes, rounds, reports, registration) and what differs per platform:
// where the device id comes from, which network the probes leave by, what
// is known about that network, and the machine's own load and power.
//
// The Linux implementation is in platform/linux. A Pi build, or a gomobile
// binding on Android (which binds sockets and DNS to the cellular network),
// supplies its own Platform.
package platform

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync/atomic"
)

// Resolver resolves names through the vantage's own resolver. Its method
// is net.Resolver's, so a *net.Resolver is a Resolver.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// Platform is what the core needs from the machine it runs on.
type Platform interface {
	// DeviceID is a device id the hardware provides (a Pi's rpi-<serial>-<mac>),
	// or "" when the platform has none and one is generated and kept in the
	// state directory.
	DeviceID() (string, error)
	// Hardware is a short free-text description of the machine, for
	// registration (at most 128 characters).
	Hardware() string
	// DialContext opens a connection on the network the satellite measures.
	DialContext(ctx context.Context, network, address string) (net.Conn, error)
	// Resolver is the vantage's own resolver.
	Resolver() Resolver
	// HasRoute reports whether the vantage has a route to addr. A family
	// with no route to anything is "no_family" at this vantage.
	HasRoute(addr netip.Addr) bool
	// Network describes the local network now.
	Network() NetworkState
	// Load is the 1-minute load average, when known.
	Load() (float64, bool)
	// Undervoltage is the power supply's under-voltage flag, when the
	// hardware has one.
	Undervoltage() (bool, bool)
	// ListenUDP opens an unconnected UDP socket ("udp4" or "udp6") on the
	// measured network, for QUIC.
	ListenUDP(ctx context.Context, network string) (net.PacketConn, error)
	// ListenICMP opens an unprivileged ICMP echo socket ("udp4" or "udp6":
	// a datagram ping socket). An error wrapping ErrICMPNotPermitted means
	// the platform does not allow it; the icmp check is then skipped.
	ListenICMP(network string) (net.PacketConn, error)
	// ClockSynced reports whether the system clock is synchronised. known
	// is false when the platform cannot tell (a container whose seccomp
	// filter refuses the question); the satellite then compares its clock
	// with the central server's Date instead.
	ClockSynced() (synced, known bool)
}

// ErrICMPNotPermitted is wrapped by ListenICMP when unprivileged ICMP is
// not allowed (on Linux: the group is outside net.ipv4.ping_group_range).
var ErrICMPNotPermitted = errors.New("unprivileged ICMP sockets are not permitted")

// NetworkState is what the platform can see of the local network.
type NetworkState struct {
	// Fingerprint changes when the local network changes (default routes,
	// addresses, interfaces): the config is fetched again.
	Fingerprint string
	// Metered is true when the platform knows the network is metered.
	Metered bool
	// OfflineReason is what to blame when nothing answers: no_link,
	// no_address, no_route, or uplink (everything local looks fine).
	OfflineReason string
	// Attributes are resource attributes the platform knows:
	// network.connection.type (wired, wifi, cell), and on phones
	// network.connection.subtype and network.carrier.*.
	Attributes map[string]string
}

type counterKey struct{}

// WithCounter returns a context under which connections wrapped by
// CountConn add the bytes they move to c, and to every counter of the
// enclosing contexts (a round's, a target's).
func WithCounter(ctx context.Context, c *atomic.Int64) context.Context {
	parent, _ := ctx.Value(counterKey{}).([]*atomic.Int64)
	chain := append(append([]*atomic.Int64(nil), parent...), c)
	return context.WithValue(ctx, counterKey{}, chain)
}

func counters(ctx context.Context) counterSet {
	c, _ := ctx.Value(counterKey{}).([]*atomic.Int64)
	return c
}

type counterSet []*atomic.Int64

func (cs counterSet) add(n int) {
	if n <= 0 {
		return
	}
	for _, c := range cs {
		c.Add(int64(n))
	}
}

// Count adds n bytes moved outside a wrapped connection (an ICMP echo) to
// the counters in ctx.
func Count(ctx context.Context, n int) { counters(ctx).add(n) }

// CountConn wraps conn so that the bytes it reads and writes are added to
// the counters in ctx, if any. Platforms wrap their resolver's connections
// with it; the prober wraps the ones it dials.
func CountConn(ctx context.Context, conn net.Conn) net.Conn {
	cs := counters(ctx)
	if len(cs) == 0 || conn == nil {
		return conn
	}
	if pc, ok := conn.(net.PacketConn); ok {
		return &countingPacketConn{countingConn{Conn: conn, n: cs}, pc}
	}
	return &countingConn{Conn: conn, n: cs}
}

// CountPacketConn wraps an unconnected packet socket (QUIC's) the same way.
func CountPacketConn(ctx context.Context, pc net.PacketConn) net.PacketConn {
	cs := counters(ctx)
	if len(cs) == 0 || pc == nil {
		return pc
	}
	return &countedPacket{PacketConn: pc, n: cs}
}

type countedPacket struct {
	net.PacketConn
	n counterSet
}

func (c *countedPacket) ReadFrom(b []byte) (int, net.Addr, error) {
	n, a, err := c.PacketConn.ReadFrom(b)
	c.n.add(n)
	return n, a, err
}

func (c *countedPacket) WriteTo(b []byte, a net.Addr) (int, error) {
	n, err := c.PacketConn.WriteTo(b, a)
	c.n.add(n)
	return n, err
}

type countingConn struct {
	net.Conn
	n counterSet
}

func (c *countingConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.n.add(n)
	return n, err
}

func (c *countingConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	c.n.add(n)
	return n, err
}

// countingPacketConn keeps the net.PacketConn side visible, which Go's
// resolver uses to tell UDP from TCP.
type countingPacketConn struct {
	countingConn
	pc net.PacketConn
}

func (c *countingPacketConn) ReadFrom(b []byte) (int, net.Addr, error) {
	n, a, err := c.pc.ReadFrom(b)
	c.n.add(n)
	return n, a, err
}

func (c *countingPacketConn) WriteTo(b []byte, a net.Addr) (int, error) {
	n, err := c.pc.WriteTo(b, a)
	c.n.add(n)
	return n, err
}
