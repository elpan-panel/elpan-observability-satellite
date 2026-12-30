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
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quic-go/quic-go/http3"

	"github.com/elpan-panel/elpan-observability-satellite/platform"
	"github.com/elpan-panel/elpan-observability-satellite/protocol"
)

// natConn is a UDP socket on loopback that sends what is addressed to a
// registry address to a test server instead, and makes the answers look as
// if they came from the registry address.
type natConn struct {
	c    *net.UDPConn // not embedded: quic-go would use its sendmsg path
	mu   sync.Mutex
	to   map[string]*net.UDPAddr // virtual -> real
	from map[string]*net.UDPAddr // real -> virtual
}

func (n *natConn) WriteTo(b []byte, a net.Addr) (int, error) {
	n.mu.Lock()
	real, ok := n.to[a.String()]
	n.mu.Unlock()
	if !ok {
		return len(b), nil // unrouted: dropped
	}
	return n.c.WriteTo(b, real)
}

func (n *natConn) Close() error                       { return n.c.Close() }
func (n *natConn) LocalAddr() net.Addr                { return n.c.LocalAddr() }
func (n *natConn) SetDeadline(t time.Time) error      { return n.c.SetDeadline(t) }
func (n *natConn) SetReadDeadline(t time.Time) error  { return n.c.SetReadDeadline(t) }
func (n *natConn) SetWriteDeadline(t time.Time) error { return n.c.SetWriteDeadline(t) }

func (n *natConn) ReadFrom(b []byte) (int, net.Addr, error) {
	k, a, err := n.c.ReadFrom(b)
	if err == nil {
		n.mu.Lock()
		if v, ok := n.from[a.String()]; ok {
			a = v
		}
		n.mu.Unlock()
	}
	return k, a, err
}

// h3Fixture routes registry addresses' UDP 443 to loopback servers.
type h3Fixture struct {
	*fixture
	routes map[string]*net.UDPAddr
}

func newH3Fixture(t *testing.T) *h3Fixture {
	f := &h3Fixture{fixture: newFixture(t), routes: map[string]*net.UDPAddr{}}
	f.p.ListenUDP = func(ctx context.Context, network string) (net.PacketConn, error) {
		c, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			return nil, err
		}
		nc := &natConn{c: c, to: map[string]*net.UDPAddr{}, from: map[string]*net.UDPAddr{}}
		for v, r := range f.routes {
			nc.to[v] = r
			nc.from[r.String()] = net.UDPAddrFromAddrPort(netip.MustParseAddrPort(v))
		}
		return nc, nil
	}
	return f
}

func (f *h3Fixture) serveH3(t *testing.T, virtual string, cert tls.Certificate, h http.Handler) {
	pc, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	srv := &http3.Server{Handler: h, TLSConfig: http3.ConfigureTLSConfig(&tls.Config{Certificates: []tls.Certificate{cert}})}
	go func() { _ = srv.Serve(pc) }()
	t.Cleanup(func() { srv.Close(); pc.Close() })
	f.routes[virtual] = pc.LocalAddr().(*net.UDPAddr)
}

// silent is a UDP socket that reads and never answers: UDP dropped.
func (f *h3Fixture) silent(t *testing.T, virtual string) {
	pc, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		buf := make([]byte, 2048)
		for {
			if _, _, err := pc.ReadFrom(buf); err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() { pc.Close() })
	f.routes[virtual] = pc.LocalAddr().(*net.UDPAddr)
}

func TestH3OK(t *testing.T) {
	f := newH3Fixture(t)
	f.serveH3(t, v4+":443", f.ca.leaf(t, "srv.test"), pingHandler(v4, you))
	var n atomic.Int64
	r := f.p.H3(platform.WithCounter(ctx(), &n), "srv1", "srv.test", netip.MustParseAddr(v4))
	want(t, r, protocol.ResultOK)
	if r.You.String() != you || r.Check != "h3" || r.Address != v4 {
		t.Fatalf("%+v", r)
	}
	for _, ph := range []string{"connect", "ttfb", "total"} {
		if _, ok := r.Phases[ph]; !ok {
			t.Fatalf("phase %s missing: %v", ph, r.Phases)
		}
	}
	if _, ok := r.Phases["tls"]; ok {
		t.Fatal("h3 has a separate tls phase")
	}
	if n.Load() < 1000 {
		t.Fatalf("%d bytes counted for a QUIC handshake", n.Load())
	}
}

func TestH3Results(t *testing.T) {
	other := newCA(t, "interposed")
	cases := []struct {
		name string
		set  func(f *h3Fixture, t *testing.T)
		want string
	}{
		{"wrong nonce", func(f *h3Fixture, t *testing.T) {
			f.serveH3(t, v4+":443", f.ca.leaf(t, "srv.test"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"elpan":"ping","n":"cached","you":%q}`, you)
			}))
		}, protocol.ResultHTTPBody},
		{"status", func(f *h3Fixture, t *testing.T) {
			f.serveH3(t, v4+":443", f.ca.leaf(t, "srv.test"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusBadGateway)
			}))
		}, protocol.ResultHTTPStatus},
		{"refused", func(f *h3Fixture, t *testing.T) {
			f.serveH3(t, v4+":443", f.ca.leaf(t, "srv.test"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusForbidden)
			}))
		}, protocol.ResultHTTPRefused},
		{"untrusted", func(f *h3Fixture, t *testing.T) {
			f.serveH3(t, v4+":443", other.leaf(t, "srv.test"), pingHandler(v4, you))
		}, protocol.ResultTLSUntrusted},
		{"name mismatch", func(f *h3Fixture, t *testing.T) {
			f.serveH3(t, v4+":443", f.ca.leaf(t, "other.test"), pingHandler(v4, you))
		}, protocol.ResultTLSNameMismatch},
		{"udp dropped", func(f *h3Fixture, t *testing.T) { f.silent(t, v4+":443") }, protocol.ResultQUICTimeout},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newH3Fixture(t)
			f.p.Timeout = 500 * time.Millisecond
			c.set(f, t)
			want(t, f.p.H3(ctx(), "s", "srv.test", netip.MustParseAddr(v4)), c.want)
		})
	}
}

func TestH3QUICError(t *testing.T) {
	f := newH3Fixture(t)
	// A server that speaks no QUIC version we do: it answers the Initial
	// with a Version Negotiation packet offering only a reserved version.
	pc, _ := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	t.Cleanup(func() { pc.Close() })
	go func() {
		buf := make([]byte, 2048)
		for {
			n, a, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			if n < 7 || buf[0]&0x80 == 0 {
				continue
			}
			// long header: flags, version(4), dcid len, dcid, scid len, scid
			dl := int(buf[5])
			dcid := buf[6 : 6+dl]
			sl := int(buf[6+dl])
			scid := buf[7+dl : 7+dl+sl]
			vn := []byte{0xc0, 0, 0, 0, 0, byte(sl)}
			vn = append(vn, scid...)
			vn = append(vn, byte(dl))
			vn = append(vn, dcid...)
			vn = append(vn, 0x1a, 0x2a, 0x3a, 0x4a) // a reserved version only
			_, _ = pc.WriteTo(vn, a)
		}
	}()
	f.routes[v4+":443"] = pc.LocalAddr().(*net.UDPAddr)
	f.p.Timeout = 2 * time.Second
	want(t, f.p.H3(ctx(), "s", "srv.test", netip.MustParseAddr(v4)), protocol.ResultQUICError)
}

func TestH3NoFamily(t *testing.T) {
	f := newH3Fixture(t)
	f.noV6 = true
	r := f.p.H3(ctx(), "s", "srv.test", netip.MustParseAddr(v6))
	want(t, r, protocol.ResultNoFamily)
}
