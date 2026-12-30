// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package probe

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"

	"github.com/elpan-panel/elpan-observability-satellite/platform"
	"github.com/elpan-panel/elpan-observability-satellite/platform/linux"
	"github.com/elpan-panel/elpan-observability-satellite/protocol"
)

// fakePing is a ping socket: it answers echoes when answer is set.
type fakePing struct {
	mu       sync.Mutex
	answer   bool
	writeErr error
	replies  chan []byte
	deadline time.Time
}

func newFakePing(answer bool) *fakePing {
	return &fakePing{answer: answer, replies: make(chan []byte, 4)}
}

func (f *fakePing) WriteTo(b []byte, a net.Addr) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	m, err := icmp.ParseMessage(1, b)
	if err != nil {
		return 0, err
	}
	if f.answer {
		// Something else first (another socket's reply is never delivered
		// to a ping socket, but be strict), then the reply.
		other, _ := (&icmp.Message{Type: ipv4.ICMPTypeEchoReply, Body: &icmp.Echo{Seq: 1, Data: []byte("x")}}).Marshal(nil)
		f.replies <- other
		m.Type = ipv4.ICMPTypeEchoReply
		out, _ := m.Marshal(nil)
		f.replies <- out
	}
	return len(b), nil
}

func (f *fakePing) ReadFrom(b []byte) (int, net.Addr, error) {
	f.mu.Lock()
	dl := f.deadline
	f.mu.Unlock()
	select {
	case r := <-f.replies:
		return copy(b, r), &net.UDPAddr{}, nil
	case <-time.After(time.Until(dl)):
		return 0, nil, os.ErrDeadlineExceeded
	}
}

func (f *fakePing) Close() error        { return nil }
func (f *fakePing) LocalAddr() net.Addr { return &net.UDPAddr{} }
func (f *fakePing) SetDeadline(t time.Time) error {
	f.mu.Lock()
	f.deadline = t
	f.mu.Unlock()
	return nil
}
func (f *fakePing) SetReadDeadline(t time.Time) error  { return f.SetDeadline(t) }
func (f *fakePing) SetWriteDeadline(t time.Time) error { return nil }

func TestICMP(t *testing.T) {
	f := newFixture(t)
	f.p.Timeout = 200 * time.Millisecond
	sock := newFakePing(true)
	f.p.ListenICMP = func(string) (net.PacketConn, error) { return sock, nil }
	r, ok := f.p.ICMP(ctx(), "s", "srv.test", netip.MustParseAddr(v4))
	if !ok {
		t.Fatal("skipped")
	}
	want(t, r, protocol.ResultOK)
	if len(r.Phases) != 1 || r.Check != "icmp" || r.Address != v4 {
		t.Fatalf("%+v", r)
	}
	if _, ok := r.Phases["total"]; !ok {
		t.Fatal("no total")
	}

	sock = newFakePing(false)
	r, _ = f.p.ICMP(ctx(), "s", "srv.test", netip.MustParseAddr(v4))
	want(t, r, protocol.ResultICMPTimeout)

	sock = newFakePing(false)
	sock.writeErr = &net.OpError{Op: "write", Err: syscall.ENETUNREACH}
	r, _ = f.p.ICMP(ctx(), "s", "srv.test", netip.MustParseAddr(v4))
	want(t, r, protocol.ResultNetUnreachable)

	f.noV6 = true
	r, _ = f.p.ICMP(ctx(), "s", "srv.test", netip.MustParseAddr(v6))
	want(t, r, protocol.ResultNoFamily)
}

func TestICMPNotPermittedIsSkipped(t *testing.T) {
	f := newFixture(t)
	var denied []error
	f.p.ICMPDenied = func(err error) { denied = append(denied, err) }
	f.p.ListenICMP = func(string) (net.PacketConn, error) {
		return nil, errors.Join(platform.ErrICMPNotPermitted, syscall.EACCES)
	}
	if _, ok := f.p.ICMP(ctx(), "s", "srv.test", netip.MustParseAddr(v4)); ok {
		t.Fatal("reported though not permitted")
	}
	if len(denied) != 1 {
		t.Fatal("not told why")
	}
	f.p.ListenICMP = nil
	if _, ok := f.p.ICMP(ctx(), "s", "srv.test", netip.MustParseAddr(v4)); ok {
		t.Fatal("reported without ICMP")
	}
}

// TestICMPLoopback pings 127.0.0.1 with a real ping socket, where the host
// allows them (net.ipv4.ping_group_range).
func TestICMPLoopback(t *testing.T) {
	l := linux.New()
	c, err := l.ListenICMP("udp4")
	if err != nil {
		t.Skipf("no ping sockets here: %v", err)
	}
	c.Close()
	p := &Prober{ListenICMP: l.ListenICMP, Timeout: 2 * time.Second}
	r, ok := p.ICMP(ctx(), "s", "localhost", netip.MustParseAddr("127.0.0.1"))
	if !ok {
		t.Fatal("skipped")
	}
	want(t, r, protocol.ResultOK)
}
