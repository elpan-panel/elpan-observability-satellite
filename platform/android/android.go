// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

// Package android is the Platform for the Android app (reachability plan
// §3.7): one Platform per Android network the app measures (the cellular
// network it requests for a round, the Wi-Fi network when connected).
// Every socket it opens is bound to that network's handle
// (android.net.Network.getNetworkHandle(), with the NDK's
// android_setsocknetwork() on Android), and names are resolved by Go's own
// resolver sending plain DNS to that network's own servers
// (LinkProperties.getDnsServers()) over sockets bound to it: the carrier's
// resolver, whatever the phone's Private DNS setting says.
//
// What only Android knows (the handle, the network's DNS servers and
// addresses, metering, the carrier) comes from the app through Source. The
// clock is the system's (the phone has the network's time); there is no
// load average or undervoltage.
package android

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"net/netip"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/elpan-panel/elpan-observability-satellite/platform"
	"github.com/elpan-panel/elpan-observability-satellite/protocol"
)

// Transports.
const (
	Cell = "cell"
	WiFi = "wifi"
)

// Info is what the app says about one Android network now.
type Info struct {
	// Handle is Network.getNetworkHandle(); 0 when the network is not
	// there (not requested, not connected, or lost).
	Handle int64 `json:"handle"`
	// Transport is cell or wifi.
	Transport string `json:"transport"`
	// Interface is LinkProperties.getInterfaceName().
	Interface string `json:"interface,omitempty"`
	// Addresses are the network's own addresses with their prefix length
	// (LinkProperties.getLinkAddresses()).
	Addresses []string `json:"addresses,omitempty"`
	// DNS are the network's DNS servers (LinkProperties.getDnsServers()).
	DNS []string `json:"dns,omitempty"`
	// Metered: no NET_CAPABILITY_NOT_METERED. Cellular always counts as
	// metered.
	Metered bool `json:"metered"`
	// Subscription is the active data subscription id (cell).
	Subscription int64 `json:"subscription,omitempty"`
	// Carrier is the data SIM's operator name, MCC and MNC (cell).
	CarrierName string `json:"carrier_name,omitempty"`
	MCC         string `json:"mcc,omitempty"`
	MNC         string `json:"mnc,omitempty"`
	// Subtype is network.connection.subtype (lte, nr, …), when known.
	Subtype string `json:"subtype,omitempty"`
}

// Platform is one Android network.
type Platform struct {
	// Source reports the network now; it is asked on every Network() and
	// whenever the platform has no Info yet.
	Source func() Info
	// HardwareText is Hardware(): manufacturer, model, Android version.
	HardwareText string
	// Unbound makes a platform on the process's default network (handle
	// 0 means "whatever Android routes by"): for registering, which does
	// not measure anything.
	Unbound bool
	// Bind binds a socket to a network handle; nil means the NDK's
	// android_setsocknetwork (which fails off Android). For tests.
	Bind func(handle int64, fd uintptr) error
	// DNSPort is the DNS servers' port; 0 means 53. For tests.
	DNSPort uint16

	mu  sync.Mutex
	cur *Info
}

var _ platform.Platform = (*Platform)(nil)

// ErrNoNetwork is a dial on a network that is not there.
var ErrNoNetwork = errors.New("the network is not available")

// info is the last Info, asking Source when there is none.
func (p *Platform) info() Info {
	p.mu.Lock()
	cur := p.cur
	p.mu.Unlock()
	if cur != nil {
		return *cur
	}
	return p.refresh()
}

func (p *Platform) refresh() Info {
	var in Info
	if p.Source != nil {
		in = p.Source()
	}
	p.mu.Lock()
	p.cur = &in
	p.mu.Unlock()
	return in
}

// Refresh asks Source again (the app's network changed).
func (p *Platform) Refresh() { p.refresh() }

// DeviceID: none from the hardware; android-<26 base32> is made on first
// launch and kept in the app's storage.
func (p *Platform) DeviceID() (string, error) { return "", nil }

// Hardware is the phone, as the app describes it.
func (p *Platform) Hardware() string {
	if p.HardwareText != "" {
		return p.HardwareText
	}
	return "Android"
}

func (p *Platform) bind(handle int64, fd uintptr) error {
	if p.Bind != nil {
		return p.Bind(handle, fd)
	}
	return bindFD(handle, fd)
}

// control binds a socket to the network before it connects or binds.
func (p *Platform) control(_, _ string, c syscall.RawConn) error {
	if p.Unbound {
		return nil
	}
	h := p.info().Handle
	if h == 0 {
		return ErrNoNetwork
	}
	var berr error
	if err := c.Control(func(fd uintptr) { berr = p.bind(h, fd) }); err != nil {
		return err
	}
	return berr
}

// DialContext opens a connection on the network.
func (p *Platform) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	d := net.Dialer{KeepAlive: -1, Control: p.control}
	return d.DialContext(ctx, network, address)
}

// Resolver is Go's resolver, sending to the network's own DNS servers
// over sockets bound to the network.
func (p *Platform) Resolver() platform.Resolver {
	return &net.Resolver{PreferGo: true, Dial: p.dialDNS}
}

// dialDNS replaces the server Go's resolver picked (with no resolv.conf on
// Android it tries 127.0.0.1:53, then [::1]:53) with the network's first,
// then second DNS server.
func (p *Platform) dialDNS(ctx context.Context, network, address string) (net.Conn, error) {
	servers := DNSServers(p.info())
	if len(servers) == 0 {
		return nil, &net.DNSError{Err: "the network has no DNS servers", Name: address, IsTemporary: true}
	}
	port := p.DNSPort
	if port == 0 {
		port = 53
	}
	c, err := p.DialContext(ctx, network, netip.AddrPortFrom(pickServer(address, servers), port).String())
	if err != nil {
		return nil, err
	}
	return platform.CountConn(ctx, c), nil
}

// pickServer maps the server Go's resolver chose to one of the network's:
// its second default ([::1]:53) to the network's second server.
func pickServer(address string, servers []netip.Addr) netip.Addr {
	i := 0
	if host, _, err := net.SplitHostPort(address); err == nil && host == "::1" {
		i = 1
	}
	return servers[i%len(servers)]
}

// DNSServers parses a network's DNS servers, skipping what is not an
// address.
func DNSServers(in Info) []netip.Addr {
	var out []netip.Addr
	for _, s := range in.DNS {
		s = strings.TrimSpace(s)
		if i := strings.IndexByte(s, '%'); i >= 0 { // a zone on a link-local server
			s = s[:i]
		}
		if a, err := netip.ParseAddr(s); err == nil {
			out = append(out, a.Unmap())
		}
	}
	return out
}

// HasRoute connects a UDP socket bound to the network: a route and a
// source address are picked, and nothing is sent.
func (p *Platform) HasRoute(addr netip.Addr) bool {
	if !p.Unbound && p.info().Handle == 0 {
		return false
	}
	network := "udp4"
	if addr.Unmap().Is6() {
		network = "udp6"
	}
	d := net.Dialer{Control: p.control}
	c, err := d.Dial(network, netip.AddrPortFrom(addr.Unmap(), 53).String())
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// ListenUDP opens an unconnected UDP socket on the network, for QUIC.
func (p *Platform) ListenUDP(ctx context.Context, network string) (net.PacketConn, error) {
	lc := net.ListenConfig{Control: p.control}
	return lc.ListenPacket(ctx, network, ":0")
}

// ListenICMP opens a datagram ping socket bound to the network. Android
// lets apps open them (its ping_group_range covers every group).
func (p *Platform) ListenICMP(network string) (net.PacketConn, error) {
	return listenICMP(network, func(fd uintptr) error {
		if p.Unbound {
			return nil
		}
		h := p.info().Handle
		if h == 0 {
			return ErrNoNetwork
		}
		return p.bind(h, fd)
	})
}

// Network describes the network now, asking the app.
func (p *Platform) Network() platform.NetworkState {
	return State(p.refresh())
}

// State is the NetworkState of an Info.
func State(in Info) platform.NetworkState {
	st := platform.NetworkState{
		Fingerprint: Fingerprint(in),
		Metered:     in.Metered || in.Transport == Cell,
		Attributes:  Attributes(in),
	}
	switch {
	case in.Handle == 0:
		st.OfflineReason = protocol.OfflineNoLink
	case len(in.Addresses) == 0:
		st.OfflineReason = protocol.OfflineNoAddress
	default:
		st.OfflineReason = protocol.OfflineUplink
	}
	return st
}

// Attributes are the resource attributes of a network: the connection
// type, and on cellular the data SIM's carrier.
func Attributes(in Info) map[string]string {
	m := map[string]string{}
	if in.Transport == Cell || in.Transport == WiFi {
		m[protocol.AttrConnType] = in.Transport
	}
	if in.Transport == Cell {
		set := func(k, v string) {
			if v = strings.TrimSpace(v); v != "" {
				m[k] = v
			}
		}
		set(protocol.AttrCarrierName, in.CarrierName)
		set(protocol.AttrCarrierMCC, in.MCC)
		set(protocol.AttrCarrierMNC, in.MNC)
		set(protocol.AttrConnSubtype, in.Subtype)
	}
	return m
}

// Fingerprint changes when the network the platform measures becomes
// another one: on cellular the data SIM (subscription, MCC/MNC; not the
// addresses, which are new each time the network is requested), on Wi-Fi
// the network's prefixes and DNS servers (not the host part, which
// rotates with IPv6 privacy addresses). Not the handle, which is new on
// every request.
func Fingerprint(in Info) string {
	var parts []string
	switch in.Transport {
	case Cell:
		parts = []string{Cell, strconv.FormatInt(in.Subscription, 10), in.MCC + in.MNC}
	default:
		parts = []string{in.Transport, in.Interface}
		var pfx []string
		for _, a := range in.Addresses {
			if p, err := netip.ParsePrefix(strings.TrimSpace(a)); err == nil && !p.Addr().IsLinkLocalUnicast() {
				pfx = append(pfx, p.Masked().String())
			}
		}
		sort.Strings(pfx)
		parts = append(parts, strings.Join(pfx, ","))
		var dns []string
		for _, d := range DNSServers(in) {
			dns = append(dns, d.String())
		}
		sort.Strings(dns)
		parts = append(parts, strings.Join(dns, ","))
	}
	if in.Handle == 0 {
		parts = append(parts, "down")
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return hex.EncodeToString(sum[:8])
}

// Load: not applicable on a phone.
func (p *Platform) Load() (float64, bool) { return 0, false }

// Undervoltage: no such flag on a phone.
func (p *Platform) Undervoltage() (bool, bool) { return false, false }

// ClockSynced: the phone keeps the network's time.
func (p *Platform) ClockSynced() (synced, known bool) { return true, true }

func wrapBindErr(err error) error {
	if err == nil {
		return nil
	}
	return os.NewSyscallError("android_setsocknetwork", err)
}
