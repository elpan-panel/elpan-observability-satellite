// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package android

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/elpan-panel/elpan-observability-satellite/platform"
	"github.com/elpan-panel/elpan-observability-satellite/protocol"
)

// binds records what the platform bound, in place of the NDK.
type binds struct {
	mu      sync.Mutex
	handles []int64
	err     error
}

func (b *binds) bind(h int64, fd uintptr) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.handles = append(b.handles, h)
	return b.err
}

func (b *binds) seen() []int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]int64(nil), b.handles...)
}

func cellInfo(h int64) Info {
	return Info{Handle: h, Transport: Cell, Interface: "rmnet_data0",
		Addresses:    []string{"10.64.0.2/30", "2001:db8:c::2/64"},
		DNS:          []string{"10.64.0.53", "2001:db8:c::53"},
		Subscription: 1, CarrierName: "Example Mobile", MCC: "001", MNC: "01"}
}

func wifiInfo(h int64) Info {
	return Info{Handle: h, Transport: WiFi, Interface: "wlan0",
		Addresses: []string{"fe80::2/64", "192.168.1.20/24"},
		DNS:       []string{"192.168.1.1"}}
}

func TestStateCell(t *testing.T) {
	st := State(cellInfo(42))
	if !st.Metered {
		t.Error("cellular must count as metered")
	}
	if st.OfflineReason != protocol.OfflineUplink {
		t.Errorf("offline reason %q", st.OfflineReason)
	}
	want := map[string]string{protocol.AttrConnType: "cell", protocol.AttrCarrierName: "Example Mobile",
		protocol.AttrCarrierMCC: "001", protocol.AttrCarrierMNC: "01"}
	if len(st.Attributes) != len(want) {
		t.Fatalf("attributes %v", st.Attributes)
	}
	for k, v := range want {
		if st.Attributes[k] != v {
			t.Errorf("%s = %q, want %q", k, st.Attributes[k], v)
		}
	}
	if r := State(Info{Transport: Cell}).OfflineReason; r != protocol.OfflineNoLink {
		t.Errorf("no handle: %q", r)
	}
	if r := State(Info{Handle: 1, Transport: Cell}).OfflineReason; r != protocol.OfflineNoAddress {
		t.Errorf("no address: %q", r)
	}
}

func TestStateWiFi(t *testing.T) {
	st := State(wifiInfo(7))
	if st.Metered {
		t.Error("Wi-Fi without the metered flag is not metered")
	}
	if len(st.Attributes) != 1 || st.Attributes[protocol.AttrConnType] != "wifi" {
		t.Errorf("attributes %v (no carrier on Wi-Fi)", st.Attributes)
	}
	in := wifiInfo(7)
	in.Metered = true // a phone's hotspot
	if !State(in).Metered {
		t.Error("metered Wi-Fi")
	}
}

func TestFingerprintCell(t *testing.T) {
	a := cellInfo(42)
	b := cellInfo(99) // requested again: new handle, new addresses
	b.Addresses = []string{"10.1.2.3/30"}
	if Fingerprint(a) != Fingerprint(b) {
		t.Error("a new request of the same SIM's network is not a network change")
	}
	c := cellInfo(42)
	c.Subscription, c.MCC, c.MNC = 2, "001", "02" // the data SIM switched
	if Fingerprint(a) == Fingerprint(c) {
		t.Error("a change of data SIM is a network change")
	}
	if Fingerprint(a) == Fingerprint(cellInfo(0)) {
		t.Error("the network going away is a change")
	}
}

func TestFingerprintWiFi(t *testing.T) {
	a := wifiInfo(7)
	b := wifiInfo(8)
	b.Addresses = []string{"192.168.1.77/24", "fe80::1/64"} // another lease, same network
	if Fingerprint(a) != Fingerprint(b) {
		t.Error("a new host address on the same prefix is not a network change")
	}
	c := wifiInfo(7)
	c.Addresses, c.DNS = []string{"10.0.0.5/24"}, []string{"10.0.0.1"} // another Wi-Fi
	if Fingerprint(a) == Fingerprint(c) {
		t.Error("another Wi-Fi network is a change")
	}
}

func TestDNSServers(t *testing.T) {
	got := DNSServers(Info{DNS: []string{"192.168.1.1", "fe80::1%wlan0", "bogus", " 2001:db8:c::53 "}})
	want := []string{"192.168.1.1", "fe80::1", "2001:db8:c::53"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i].String() != want[i] {
			t.Errorf("%d: %s, want %s", i, got[i], want[i])
		}
	}
	s := []netip.Addr{netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.2")}
	if pickServer("127.0.0.1:53", s) != s[0] || pickServer("[::1]:53", s) != s[1] {
		t.Error("Go's two default servers map to the network's first and second")
	}
	if one := s[:1]; pickServer("[::1]:53", one) != s[0] {
		t.Error("a single server takes both")
	}
}

func TestDialBindsToTheNetwork(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	b := &binds{}
	p := &Platform{Source: func() Info { return cellInfo(42) }, Bind: b.bind}
	c, err := p.DialContext(context.Background(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	if h := b.seen(); len(h) != 1 || h[0] != 42 {
		t.Fatalf("bound to %v, want [42]", h)
	}
	if !p.HasRoute(netip.MustParseAddr("127.0.0.1")) {
		t.Error("HasRoute on a bound network")
	}
	if h := b.seen(); len(h) != 2 || h[1] != 42 {
		t.Errorf("HasRoute bound to %v", h)
	}
}

func TestNoNetwork(t *testing.T) {
	b := &binds{}
	p := &Platform{Source: func() Info { return Info{Transport: Cell} }, Bind: b.bind}
	_, err := p.DialContext(context.Background(), "tcp", "127.0.0.1:9")
	if !errors.Is(err, ErrNoNetwork) {
		t.Fatalf("dial without the network: %v", err)
	}
	if p.HasRoute(netip.MustParseAddr("127.0.0.1")) {
		t.Error("no route without the network")
	}
	if len(b.seen()) != 0 {
		t.Error("nothing to bind to: handle 0 must never mean the default network")
	}
}

func TestBindRefused(t *testing.T) {
	b := &binds{err: errors.New("permission denied")}
	p := &Platform{Source: func() Info { return cellInfo(5) }, Bind: b.bind}
	if _, err := p.DialContext(context.Background(), "tcp", "127.0.0.1:9"); err == nil {
		t.Fatal("a refused bind must fail the dial, not fall back to the default network")
	}
	if p.HasRoute(netip.MustParseAddr("127.0.0.1")) {
		t.Error("HasRoute with a refused bind")
	}
}

func TestUnbound(t *testing.T) {
	b := &binds{}
	p := &Platform{Unbound: true, Bind: b.bind}
	if !p.HasRoute(netip.MustParseAddr("127.0.0.1")) {
		t.Error("the default network routes loopback")
	}
	if len(b.seen()) != 0 {
		t.Error("an unbound platform binds nothing")
	}
}

func TestRefresh(t *testing.T) {
	h := int64(1)
	p := &Platform{Source: func() Info { return cellInfo(h) }}
	if p.info().Handle != 1 {
		t.Fatal("first info")
	}
	h = 2
	if p.info().Handle != 1 {
		t.Error("info is cached between refreshes")
	}
	p.Network()
	if p.info().Handle != 2 {
		t.Error("Network() asks the app again")
	}
}

// fakeDNS answers A queries for one name on loopback UDP.
func fakeDNS(t *testing.T, name string, a [4]byte) (port uint16, queries func() int) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	var mu sync.Mutex
	n := 0
	go func() {
		buf := make([]byte, 1500)
		for {
			k, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			var p dnsmessage.Parser
			h, err := p.Start(buf[:k])
			if err != nil {
				continue
			}
			q, err := p.Question()
			if err != nil {
				continue
			}
			mu.Lock()
			n++
			mu.Unlock()
			bld := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: h.ID, Response: true, RecursionAvailable: true})
			bld.EnableCompression()
			_ = bld.StartQuestions()
			_ = bld.Question(q)
			_ = bld.StartAnswers()
			if q.Type == dnsmessage.TypeA && q.Name.String() == name {
				_ = bld.AResource(dnsmessage.ResourceHeader{Name: q.Name, Class: dnsmessage.ClassINET, TTL: 60},
					dnsmessage.AResource{A: a})
			}
			out, err := bld.Finish()
			if err == nil {
				_, _ = pc.WriteTo(out, from)
			}
		}
	}()
	return uint16(pc.LocalAddr().(*net.UDPAddr).Port), func() int { mu.Lock(); defer mu.Unlock(); return n }
}

func TestResolverAsksTheNetworksServer(t *testing.T) {
	port, queries := fakeDNS(t, "control.example.net.", [4]byte{192, 0, 2, 7})
	b := &binds{}
	in := wifiInfo(7)
	in.DNS = []string{"127.0.0.1"}
	p := &Platform{Source: func() Info { return in }, Bind: b.bind, DNSPort: port}
	var bytes atomic.Int64
	ctx, cancel := context.WithTimeout(platform.WithCounter(context.Background(), &bytes), 5*time.Second)
	defer cancel()
	got, err := p.Resolver().LookupNetIP(ctx, "ip4", "control.example.net")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != netip.MustParseAddr("192.0.2.7") {
		t.Fatalf("answers %v", got)
	}
	if queries() == 0 {
		t.Error("the network's server was not asked")
	}
	for _, h := range b.seen() {
		if h != 7 {
			t.Errorf("a DNS socket bound to %d, not the network", h)
		}
	}
	if len(b.seen()) == 0 {
		t.Error("the DNS socket was not bound to the network")
	}
	if bytes.Load() == 0 {
		t.Error("DNS bytes are counted")
	}
}

func TestResolverWithoutServers(t *testing.T) {
	in := cellInfo(3)
	in.DNS = nil
	p := &Platform{Source: func() Info { return in }, Bind: (&binds{}).bind}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := p.Resolver().LookupNetIP(ctx, "ip", "control.example.net"); err == nil {
		t.Fatal("no servers: the lookup must fail")
	}
}

func TestICMPBinds(t *testing.T) {
	b := &binds{}
	p := &Platform{Source: func() Info { return cellInfo(9) }, Bind: b.bind}
	c, err := p.ListenICMP("udp4")
	if errors.Is(err, platform.ErrICMPNotPermitted) {
		t.Skip("ping sockets not permitted on this host (ping_group_range)")
	}
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	if h := b.seen(); len(h) != 1 || h[0] != 9 {
		t.Errorf("bound to %v", h)
	}
	p0 := &Platform{Source: func() Info { return Info{Transport: Cell} }, Bind: b.bind}
	if _, err := p0.ListenICMP("udp4"); !errors.Is(err, ErrNoNetwork) {
		t.Errorf("no network: %v", err)
	}
}

func TestListenUDPBinds(t *testing.T) {
	b := &binds{}
	p := &Platform{Source: func() Info { return wifiInfo(11) }, Bind: b.bind}
	c, err := p.ListenUDP(context.Background(), "udp4")
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	if h := b.seen(); len(h) != 1 || h[0] != 11 {
		t.Errorf("bound to %v", h)
	}
}
