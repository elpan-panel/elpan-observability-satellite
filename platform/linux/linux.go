// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

// Package linux is the Platform for Linux: a container with host
// networking, a Pi, any Linux box. It reads /proc and /sys under Root.
package linux

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/elpan-panel/elpan-observability-satellite/identity"
	"github.com/elpan-panel/elpan-observability-satellite/platform"
	"github.com/elpan-panel/elpan-observability-satellite/protocol"
)

// Platform is the Linux platform.
type Platform struct {
	// Root is where /proc and /sys are read from ("/" normally).
	Root string
	// Interfaces lists the network interfaces; nil means net.Interfaces.
	Interfaces func() ([]Iface, error)
	// Adjtimex answers ClockSynced in place of the kernel (tests).
	Adjtimex func() (synced, known bool)

	dialer   net.Dialer
	resolver *net.Resolver
}

// Iface is what the platform needs to know of an interface.
type Iface struct {
	Name  string
	Up    bool // administratively up and running (carrier)
	Loop  bool
	MAC   string
	Addrs []netip.Prefix
}

var _ platform.Platform = (*Platform)(nil)

// New makes the Linux platform.
func New() *Platform {
	p := &Platform{Root: "/"}
	p.dialer = net.Dialer{Timeout: 30 * time.Second, KeepAlive: -1}
	p.resolver = &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			c, err := p.dialer.DialContext(ctx, network, address)
			if err != nil {
				return nil, err
			}
			return platform.CountConn(ctx, c), nil
		},
	}
	return p
}

func (p *Platform) path(rel string) string { return filepath.Join(p.Root, rel) }

func (p *Platform) read(rel string) string {
	b, err := os.ReadFile(p.path(rel))
	if err != nil {
		return ""
	}
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return strings.TrimSpace(string(b))
}

// DeviceID: none on Linux. A Pi's host passes the id it reads
// (`elpan-satellite device-id --rpi`) as ELPAN_SATELLITE_DEVICE, since a
// container does not see the device tree.
func (p *Platform) DeviceID() (string, error) { return "", nil }

// RPiDeviceID reads a Pi's device id from the hardware.
func (p *Platform) RPiDeviceID() (string, error) { return identity.RPiDeviceID(p.Root) }

// Hardware describes the machine: the device tree model (a Pi), else the
// DMI vendor and product, with the OS and architecture.
func (p *Platform) Hardware() string {
	arch := runtime.GOARCH
	if arch == "arm" {
		arch = "arm/v" + goarm()
	}
	suffix := "(linux/" + arch + ")"
	if m := identity.RPiModel(p.Root); m != "" {
		return m + " " + suffix
	}
	v, n := p.read("sys/class/dmi/id/sys_vendor"), p.read("sys/class/dmi/id/product_name")
	if s := strings.TrimSpace(v + " " + n); s != "" {
		return s + " " + suffix
	}
	return "linux/" + arch
}

func (p *Platform) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return p.dialer.DialContext(ctx, network, address)
}

func (p *Platform) Resolver() platform.Resolver { return p.resolver }

// HasRoute asks the kernel's routing table: connecting a UDP socket picks
// a route and a source address without sending anything.
func (p *Platform) HasRoute(addr netip.Addr) bool {
	network := "udp4"
	if addr.Unmap().Is6() {
		network = "udp6"
	}
	c, err := net.DialUDP(network, nil, net.UDPAddrFromAddrPort(netip.AddrPortFrom(addr.Unmap(), 53)))
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func (p *Platform) ifaces() []Iface {
	if p.Interfaces != nil {
		l, _ := p.Interfaces()
		return l
	}
	l, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []Iface
	for _, i := range l {
		x := Iface{Name: i.Name, Loop: i.Flags&net.FlagLoopback != 0,
			Up: i.Flags&net.FlagUp != 0 && i.Flags&net.FlagRunning != 0, MAC: i.HardwareAddr.String()}
		as, _ := i.Addrs()
		for _, a := range as {
			if n, ok := a.(*net.IPNet); ok {
				ip, _ := netip.AddrFromSlice(n.IP)
				ones, _ := n.Mask.Size()
				x.Addrs = append(x.Addrs, netip.PrefixFrom(ip.Unmap(), ones))
			}
		}
		out = append(out, x)
	}
	return out
}

// Route is a default route.
type Route struct {
	Iface   string
	Gateway string
}

// DefaultRoutes4 parses /proc/net/route for default routes.
func DefaultRoutes4(data string) []Route {
	var out []Route
	sc := bufio.NewScanner(strings.NewReader(data))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		// Iface Destination Gateway Flags RefCnt Use Metric Mask ...
		if len(f) < 8 || f[0] == "Iface" {
			continue
		}
		flags, _ := strconv.ParseUint(f[3], 16, 32)
		if f[1] == "00000000" && f[7] == "00000000" && flags&1 != 0 { // RTF_UP
			out = append(out, Route{Iface: f[0], Gateway: f[2]})
		}
	}
	return out
}

// DefaultRoutes6 parses /proc/net/ipv6_route for default routes.
func DefaultRoutes6(data string) []Route {
	var out []Route
	sc := bufio.NewScanner(strings.NewReader(data))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		// dest destlen src srclen nexthop metric refcnt use flags iface
		if len(f) < 10 {
			continue
		}
		flags, _ := strconv.ParseUint(f[8], 16, 32)
		const rtfUp, rtfReject = 0x1, 0x200
		if f[0] == strings.Repeat("0", 32) && f[1] == "00" && flags&rtfUp != 0 && flags&rtfReject == 0 && f[9] != "lo" {
			out = append(out, Route{Iface: f[9], Gateway: f[4]})
		}
	}
	return out
}

// Network describes the local network.
func (p *Platform) Network() platform.NetworkState {
	r4 := DefaultRoutes4(p.read("proc/net/route"))
	r6 := DefaultRoutes6(p.read("proc/net/ipv6_route"))
	ifs := p.ifaces()

	h := sha256.New()
	for _, r := range append(append([]Route{}, r4...), r6...) {
		fmt.Fprintf(h, "route %s %s\n", r.Iface, r.Gateway)
	}
	var lines []string
	for _, i := range ifs {
		if i.Loop || !i.Up {
			continue
		}
		for _, a := range i.Addrs {
			lines = append(lines, i.Name+" "+a.String())
		}
	}
	sort.Strings(lines)
	for _, l := range lines {
		fmt.Fprintln(h, l)
	}

	st := platform.NetworkState{
		Fingerprint:   hex.EncodeToString(h.Sum(nil))[:16],
		OfflineReason: OfflineReason(ifs, len(r4)+len(r6) > 0),
		Attributes:    map[string]string{},
	}
	var dflt string
	if len(r4) > 0 {
		dflt = r4[0].Iface
	} else if len(r6) > 0 {
		dflt = r6[0].Iface
	}
	if t := p.ConnectionType(dflt); t != "" {
		st.Attributes[protocol.AttrConnType] = t
	}
	return st
}

// OfflineReason names what is missing locally: no interface with a link,
// no global address, no default route; else the uplink beyond the router.
func OfflineReason(ifs []Iface, defaultRoute bool) string {
	link, addr := false, false
	for _, i := range ifs {
		if i.Loop || !i.Up {
			continue
		}
		link = true
		for _, a := range i.Addrs {
			if ad := a.Addr(); ad.IsGlobalUnicast() || (ad.Is4() && !ad.IsLinkLocalUnicast() && !ad.IsLoopback()) {
				addr = true
			}
		}
	}
	switch {
	case !link:
		return protocol.OfflineNoLink
	case !addr:
		return protocol.OfflineNoAddress
	case !defaultRoute:
		return protocol.OfflineNoRoute
	}
	return protocol.OfflineUplink
}

// ConnectionType is network.connection.type for an interface: wifi,
// cell, wired, or "" when unknown.
func (p *Platform) ConnectionType(iface string) string {
	if iface == "" || strings.Contains(iface, "/") {
		return ""
	}
	base := "sys/class/net/" + iface
	if _, err := os.Stat(p.path(base + "/wireless")); err == nil {
		return "wifi"
	}
	if _, err := os.Stat(p.path(base + "/phy80211")); err == nil {
		return "wifi"
	}
	uevent := p.read(base + "/uevent")
	if strings.Contains(uevent, "DEVTYPE=wwan") || strings.HasPrefix(iface, "wwan") {
		return "cell"
	}
	if strings.Contains(uevent, "DEVTYPE=wlan") {
		return "wifi"
	}
	if p.read(base+"/type") == "1" { // ARPHRD_ETHER, a bridge or VLAN on one included
		return "wired"
	}
	return ""
}

// Load is the 1-minute load average.
func (p *Platform) Load() (float64, bool) {
	f := strings.Fields(p.read("proc/loadavg"))
	if len(f) == 0 {
		return 0, false
	}
	v, err := strconv.ParseFloat(f[0], 64)
	return v, err == nil
}

// Undervoltage reads a Pi's firmware under-voltage flag: the hwmon named
// rpi_volt, in0_lcrit_alarm. Absent elsewhere.
func (p *Platform) Undervoltage() (bool, bool) {
	dirs, _ := filepath.Glob(p.path("sys/class/hwmon/*"))
	for _, d := range dirs {
		rel, _ := filepath.Rel(p.Root, d)
		if p.read(rel+"/name") != "rpi_volt" {
			continue
		}
		switch p.read(rel + "/in0_lcrit_alarm") {
		case "0":
			return false, true
		case "1":
			return true, true
		}
	}
	return false, false
}
