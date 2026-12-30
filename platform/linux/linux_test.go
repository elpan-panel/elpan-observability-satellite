// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package linux

import (
	"net/netip"
	"os"
	"path/filepath"
	"testing"
)

func put(t *testing.T, root, rel, data string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

const route4 = `Iface	Destination	Gateway 	Flags	RefCnt	Use	Metric	Mask		MTU	Window	IRTT
eth0	00000000	0101A8C0	0003	0	0	100	00000000	0	0	0
eth0	0001A8C0	00000000	0001	0	0	100	00FFFFFF	0	0	0
`

const route6 = `fd6211df03bb00000000000000000000 40 00000000000000000000000000000000 00 00000000000000000000000000000000 00000100 00000011 00000000 00000001 eth0
00000000000000000000000000000000 00 00000000000000000000000000000000 00 fe800000000000000000000000000001 00000400 00000001 00000000 00000003 eth0
00000000000000000000000000000000 00 00000000000000000000000000000000 00 00000000000000000000000000000000 ffffffff 00000001 00000000 00200200 lo
`

func TestDefaultRoutes(t *testing.T) {
	r4 := DefaultRoutes4(route4)
	if len(r4) != 1 || r4[0].Iface != "eth0" || r4[0].Gateway != "0101A8C0" {
		t.Fatalf("%+v", r4)
	}
	r6 := DefaultRoutes6(route6)
	if len(r6) != 1 || r6[0].Iface != "eth0" {
		t.Fatalf("%+v (the lo reject route is not a default route)", r6)
	}
}

func TestNetworkAndFingerprint(t *testing.T) {
	root := t.TempDir()
	put(t, root, "proc/net/route", route4)
	put(t, root, "proc/net/ipv6_route", route6)
	put(t, root, "sys/class/net/eth0/type", "1\n")
	put(t, root, "sys/class/net/eth0/uevent", "INTERFACE=eth0\nIFINDEX=2\n")
	ifs := []Iface{{Name: "lo", Up: true, Loop: true, Addrs: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/8")}},
		{Name: "eth0", Up: true, Addrs: []netip.Prefix{netip.MustParsePrefix("192.168.1.10/24")}}}
	p := &Platform{Root: root, Interfaces: func() ([]Iface, error) { return ifs, nil }}
	a := p.Network()
	if a.OfflineReason != "uplink" || a.Attributes["network.connection.type"] != "wired" {
		t.Fatalf("%+v", a)
	}
	ifs[1].Addrs = []netip.Prefix{netip.MustParsePrefix("192.168.1.11/24")}
	if b := p.Network(); b.Fingerprint == a.Fingerprint {
		t.Fatal("a new address did not change the fingerprint")
	}
	put(t, root, "sys/class/net/eth0/wireless/x", "")
	if c := p.Network(); c.Attributes["network.connection.type"] != "wifi" {
		t.Fatalf("%+v", c)
	}
}

func TestOfflineReason(t *testing.T) {
	up := Iface{Name: "eth0", Up: true}
	if r := OfflineReason([]Iface{{Name: "lo", Up: true, Loop: true}, {Name: "eth0"}}, false); r != "no_link" {
		t.Fatal(r)
	}
	if r := OfflineReason([]Iface{up}, false); r != "no_address" {
		t.Fatal(r)
	}
	up.Addrs = []netip.Prefix{netip.MustParsePrefix("fe80::1/64"), netip.MustParsePrefix("169.254.3.4/16")}
	if r := OfflineReason([]Iface{up}, true); r != "no_address" {
		t.Fatal("link-local addresses count as an address: " + r)
	}
	up.Addrs = append(up.Addrs, netip.MustParsePrefix("10.0.0.5/24"))
	if r := OfflineReason([]Iface{up}, false); r != "no_route" {
		t.Fatal(r)
	}
	if r := OfflineReason([]Iface{up}, true); r != "uplink" {
		t.Fatal(r)
	}
}

func TestLoadAndUndervoltage(t *testing.T) {
	root := t.TempDir()
	p := &Platform{Root: root}
	if _, ok := p.Undervoltage(); ok {
		t.Fatal("undervoltage on a machine without the flag")
	}
	if _, ok := p.Load(); ok {
		t.Fatal("load without /proc/loadavg")
	}
	put(t, root, "proc/loadavg", "0.42 0.30 0.20 1/123 4567\n")
	if l, ok := p.Load(); !ok || l != 0.42 {
		t.Fatal(l)
	}
	put(t, root, "sys/class/hwmon/hwmon0/name", "cpu_thermal\n")
	put(t, root, "sys/class/hwmon/hwmon1/name", "rpi_volt\n")
	put(t, root, "sys/class/hwmon/hwmon1/in0_lcrit_alarm", "1\n")
	if u, ok := p.Undervoltage(); !ok || !u {
		t.Fatal("undervoltage not seen")
	}
	put(t, root, "sys/class/hwmon/hwmon1/in0_lcrit_alarm", "0\n")
	if u, ok := p.Undervoltage(); !ok || u {
		t.Fatal("undervoltage stuck")
	}
}

func TestHardware(t *testing.T) {
	root := t.TempDir()
	put(t, root, "sys/firmware/devicetree/base/model", "Raspberry Pi Model B Plus Rev 1.2\x00")
	p := &Platform{Root: root}
	if h := p.Hardware(); h[:33] != "Raspberry Pi Model B Plus Rev 1.2" {
		t.Fatal(h)
	}
}

func TestHasRouteLoopback(t *testing.T) {
	// No packet is sent: a UDP connect only consults the routing table.
	if !New().HasRoute(netip.MustParseAddr("127.0.0.1")) {
		t.Fatal("no route to loopback")
	}
}
