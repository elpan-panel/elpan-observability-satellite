// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package round

import (
	"net/netip"
	"testing"

	"github.com/elpan-panel/elpan-observability-satellite/probe"
	"github.com/elpan-panel/elpan-observability-satellite/protocol"
)

var nets = map[string]protocol.Network{
	"198.51.100.2":   {ASN: 64496, ISP: "Example Fiber", Type: "fixed"},
	"198.51.100.3":   {ASN: 64496, ISP: "Example Fiber", Type: "fixed"},
	"2001:db8:a::5":  {ASN: 64496, ISP: "Example Fiber", Type: "fixed"},
	"203.0.113.6":    {ASN: 64511, ISP: "Example Mobile", Type: "mobile"},
	"2001:470:1::99": {ASN: 6939, ISP: "AS6939 Hurricane Electric", Type: "unknown"},
}

func lookup(a netip.Addr) protocol.Network {
	if n, ok := nets[a.String()]; ok {
		return n
	}
	return protocol.UnknownNetwork
}

func ok(fam, you string) probe.Result {
	r := probe.Result{Family: fam, Check: "https", Result: "ok", Target: "t"}
	if you != "" {
		r.You = netip.MustParseAddr(you)
	}
	return r
}

func fail(fam string) probe.Result {
	return probe.Result{Family: fam, Check: "https", Result: "tcp_timeout", Target: "t"}
}

func ctl(r probe.Result) probe.Result { r.Check = probe.CheckControl; return r }

func groupOf(t *testing.T, gs []Group, isp string) *Group {
	t.Helper()
	for i := range gs {
		if gs[i].ISP.Name == isp {
			return &gs[i]
		}
	}
	t.Fatalf("no group %s in %+v", isp, gs)
	return nil
}

func TestOneISP(t *testing.T) {
	r := Round{
		Control: []probe.Result{ctl(ok("ipv4", "198.51.100.2")), ctl(ok("ipv6", "2001:db8:a::5"))},
		Results: []probe.Result{ok("ipv4", "198.51.100.3"), fail("ipv4"), fail("ipv6"),
			{Family: "ipv4", Check: "dns", Result: "ok"}, {Family: "ipv6", Check: "https", Result: "no_family"}},
	}
	gs := Attribute(r, lookup)
	if len(gs) != 1 {
		t.Fatalf("%d groups: %+v", len(gs), gs)
	}
	g := gs[0]
	if g.ISP != (ISP{64496, "Example Fiber", "fixed"}) || !g.Primary || len(g.Control) != 2 || len(g.Results) != 5 {
		t.Fatalf("%+v", g)
	}
}

func TestFamiliesLeaveByDifferentISPs(t *testing.T) {
	// IPv4 by the home ISP, IPv6 by a tunnel.
	r := Round{
		Control: []probe.Result{ctl(ok("ipv4", "198.51.100.2")), ctl(ok("ipv6", "2001:470:1::99"))},
		Results: []probe.Result{fail("ipv4"), fail("ipv6"), ok("ipv6", "2001:470:1::99")},
	}
	gs := Attribute(r, lookup)
	if len(gs) != 2 {
		t.Fatalf("%d groups", len(gs))
	}
	ih := groupOf(t, gs, "Example Fiber")
	he := groupOf(t, gs, "AS6939 Hurricane Electric")
	if !ih.Primary || he.Primary {
		t.Fatal("the primary is not the control's IPv4 ISP")
	}
	if len(ih.Results) != 1 || ih.Results[0].Family != "ipv4" {
		t.Fatalf("ipv4 failure not under Example Fiber: %+v", ih.Results)
	}
	if len(he.Results) != 2 {
		t.Fatalf("ipv6 under HE: %+v", he.Results)
	}
}

func TestFailoverDuringTheRound(t *testing.T) {
	// IPv4 left by Example Fiber for the control, then by the LTE backup:
	// IPv4 failures are unattributed. IPv6 saw one ISP.
	r := Round{
		Control: []probe.Result{ctl(ok("ipv4", "198.51.100.2")), ctl(ok("ipv6", "2001:db8:a::5"))},
		Results: []probe.Result{ok("ipv4", "203.0.113.6"), fail("ipv4"), fail("ipv6")},
	}
	gs := Attribute(r, lookup)
	if len(gs) != 3 {
		t.Fatalf("%d groups: %+v", len(gs), gs)
	}
	if gs[len(gs)-1].ISP != Unattributed {
		t.Fatal("unattributed is not last")
	}
	un := groupOf(t, gs, "unattributed")
	if len(un.Results) != 1 || un.Results[0].Family != "ipv4" || un.Results[0].OK() {
		t.Fatalf("%+v", un.Results)
	}
	if un.ISP.ASN != 0 || un.ISP.Type != "unknown" {
		t.Fatalf("unattributed is %+v", un.ISP)
	}
	ih := groupOf(t, gs, "Example Fiber")
	if !ih.Primary || len(ih.Results) != 1 || ih.Results[0].Family != "ipv6" {
		t.Fatalf("%+v", ih)
	}
	ind := groupOf(t, gs, "Example Mobile")
	if len(ind.Results) != 1 || !ind.Results[0].OK() {
		t.Fatalf("%+v", ind)
	}
	if Metered(gs) {
		t.Fatal("metered while the primary is fixed")
	}
}

func TestBlindRound(t *testing.T) {
	r := Round{
		Control: []probe.Result{ctl(fail("ipv4"))},
		Results: []probe.Result{fail("ipv4"), fail("ipv6")},
	}
	gs := Attribute(r, lookup)
	if len(gs) != 1 || gs[0].ISP != Unattributed || !gs[0].Primary {
		t.Fatalf("%+v", gs)
	}
	if !r.Offline() {
		t.Fatal("not offline")
	}
}

func TestFamilyWithoutSuccessIsUnattributed(t *testing.T) {
	r := Round{
		Control: []probe.Result{ctl(fail("ipv4"))},
		Results: []probe.Result{ok("ipv4", "203.0.113.6"), ok("ipv4", "203.0.113.6"), fail("ipv6")},
	}
	gs := Attribute(r, lookup)
	ind := groupOf(t, gs, "Example Mobile")
	if !ind.Primary || len(ind.Results) != 2 || len(ind.Control) != 1 {
		t.Fatalf("control failure not under the IPv4 ISP, or not primary: %+v", ind)
	}
	un := groupOf(t, gs, "unattributed")
	if len(un.Results) != 1 || un.Results[0].Family != "ipv6" {
		t.Fatalf("%+v", un)
	}
	if !Metered(gs) {
		t.Fatal("primary Example Mobile (mobile) is not metered")
	}
	if r.Offline() {
		t.Fatal("offline with targets answering")
	}
}

func TestUnknownAddress(t *testing.T) {
	r := Round{Control: []probe.Result{ctl(ok("ipv4", "192.0.2.1"))}}
	gs := Attribute(r, lookup)
	if gs[0].ISP != (ISP{0, "unknown", "unknown"}) {
		t.Fatalf("%+v", gs[0].ISP)
	}
}

func TestJobs(t *testing.T) {
	p := &probe.Prober{}
	targets := []protocol.Target{{
		Server: "srv1", Name: "control.srv1.example",
		Addresses: []string{"203.0.113.10", "2001:db8::10", "bogus"},
		Checks:    []string{"dns", "http", "https", "site", "h3", "icmp", "tcp:465", "tcp:x"},
		Sites:     []string{"https://www.example.com/"},
	}}
	// dns 1 + http 2 + https 2 + site 2 (own + one site) + h3 2 + icmp 2 + tcp:465 2.
	if n := len(Jobs(p, targets)); n != 13 {
		t.Fatalf("%d jobs", n)
	}
}

func TestYous(t *testing.T) {
	r := Round{
		Control: []probe.Result{ctl(ok("ipv4", "198.51.100.2"))},
		Results: []probe.Result{ok("ipv4", "198.51.100.2"), ok("ipv4", "198.51.100.3"), fail("ipv4")},
	}
	if y := r.Yous(); len(y) != 2 || y[0].String() != "198.51.100.2" {
		t.Fatalf("%v", y)
	}
}

func noFamily(fam string) probe.Result {
	return probe.Result{Family: fam, Check: "https", Result: "no_family", Target: "t"}
}

func TestNoFamilyGoesToTheOtherFamilysISP(t *testing.T) {
	// A network without IPv6: its no_family results belong to the IPv4 ISP.
	r := Round{
		Control: []probe.Result{ctl(ok("ipv4", "198.51.100.2"))},
		Results: []probe.Result{ok("ipv4", "198.51.100.3"), noFamily("ipv6"), noFamily("ipv6"), fail("ipv6")},
	}
	gs := Attribute(r, lookup)
	ih := groupOf(t, gs, "Example Fiber")
	if len(ih.Results) != 3 {
		t.Fatalf("Example Fiber %+v", ih.Results)
	}
	// A real IPv6 failure (not no_family) still has no IPv6 ISP.
	un := groupOf(t, gs, "unattributed")
	if len(un.Results) != 1 || un.Results[0].Result != "tcp_timeout" {
		t.Fatalf("unattributed %+v", un.Results)
	}

	// IPv4 saw two ISPs: no single one to give no_family to.
	r.Results = append(r.Results, ok("ipv4", "203.0.113.6"))
	gs = Attribute(r, lookup)
	if un := groupOf(t, gs, "unattributed"); len(un.Results) != 3 {
		t.Fatalf("with two IPv4 ISPs: %+v", un.Results)
	}

	// Nothing succeeded at all: unattributed.
	gs = Attribute(Round{Results: []probe.Result{noFamily("ipv6"), fail("ipv4")}}, lookup)
	if len(gs) != 1 || gs[0].ISP != Unattributed {
		t.Fatalf("%+v", gs)
	}
}
