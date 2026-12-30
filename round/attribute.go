// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package round

import (
	"net/netip"

	"github.com/elpan-panel/elpan-observability-satellite/probe"
	"github.com/elpan-panel/elpan-observability-satellite/protocol"
)

// ISP is the network a probe is filed under: the elpan.net.* resource
// attributes.
type ISP struct {
	ASN  int64
	Name string
	Type string
}

// ISPOf is the ISP of a network lookup.
func ISPOf(n protocol.Network) ISP {
	isp := ISP{ASN: n.ASN, Name: n.ISP, Type: n.Type}
	if isp.Name == "" {
		isp.Name = protocol.UnknownNetwork.ISP
	}
	if isp.Type == "" {
		isp.Type = protocol.NetUnknown
	}
	return isp
}

// Unattributed is the ISP of failures that cannot be attributed.
var Unattributed = ISPOf(protocol.Unattributed)

// Group is a round's probes that left by one ISP: one OTLP resource.
type Group struct {
	ISP     ISP
	Control []probe.Result
	Results []probe.Result
	// Primary marks the group that carries the satellite's own metrics
	// (round duration, data, load, undervoltage, offline spans).
	Primary bool
}

// Attribute files every probe of a round under an ISP (§3.8):
//
//   - a successful ping under the ISP of the address it left from (you);
//   - anything else (a failure, a dns or tcp check, a site that is not a
//     ping, no_family) under the ISP of the same round's successful pings
//     in its address family, the control's first;
//   - a no_family result, when its family saw no ISP (as it does not: the
//     vantage has no route in it), under the other family's ISP if that
//     saw exactly one;
//   - unattributed when its family saw no ISP, or two (a failover during
//     the round, or a router balancing over two lines).
//
// lookup maps a you address to its network. The primary group is the
// control's ISP (IPv4 first), else the ISP with the most probes, else
// unattributed. Groups come in order of first appearance, unattributed
// last.
func Attribute(r Round, lookup func(netip.Addr) protocol.Network) []Group {
	famISPs := map[string][]ISP{}
	ispOf := map[netip.Addr]ISP{}
	addISP := func(fam string, isp ISP) {
		for _, x := range famISPs[fam] {
			if x == isp {
				return
			}
		}
		famISPs[fam] = append(famISPs[fam], isp)
	}
	for _, rs := range [][]probe.Result{r.Control, r.Results} {
		for _, x := range rs {
			if x.OK() && x.You.IsValid() {
				isp, ok := ispOf[x.You]
				if !ok {
					isp = ISPOf(lookup(x.You))
					ispOf[x.You] = isp
				}
				addISP(x.Family, isp)
			}
		}
	}
	file := func(x probe.Result) ISP {
		if x.OK() && x.You.IsValid() {
			return ispOf[x.You]
		}
		if isps := famISPs[x.Family]; len(isps) == 1 {
			return isps[0]
		}
		if x.Result == protocol.ResultNoFamily {
			// The vantage network has no route in this family: it is the
			// other family's network, when that one saw a single ISP.
			if isps := famISPs[otherFamily(x.Family)]; len(isps) == 1 {
				return isps[0]
			}
		}
		return Unattributed
	}

	var groups []*Group
	index := map[ISP]*Group{}
	get := func(isp ISP) *Group {
		if g, ok := index[isp]; ok {
			return g
		}
		g := &Group{ISP: isp}
		index[isp] = g
		groups = append(groups, g)
		return g
	}
	for _, x := range r.Control {
		g := get(file(x))
		g.Control = append(g.Control, x)
	}
	for _, x := range r.Results {
		g := get(file(x))
		g.Results = append(g.Results, x)
	}

	// The primary group.
	var primary *Group
	for _, fam := range protocol.Families {
		for _, c := range r.Control {
			if c.Family == fam && c.OK() && c.You.IsValid() {
				primary = index[ispOf[c.You]]
				break
			}
		}
		if primary != nil {
			break
		}
	}
	if primary == nil {
		for _, g := range groups {
			if g.ISP == Unattributed {
				continue
			}
			if primary == nil || len(g.Results)+len(g.Control) > len(primary.Results)+len(primary.Control) {
				primary = g
			}
		}
	}
	if primary == nil {
		primary = get(Unattributed)
	}
	primary.Primary = true

	out := make([]Group, 0, len(groups))
	var un *Group
	for _, g := range groups {
		if g.ISP == Unattributed {
			un = g
			continue
		}
		out = append(out, *g)
	}
	if un != nil {
		out = append(out, *un)
	}
	return out
}

// Metered reports whether the round's primary ISP is a mobile network.
func Metered(groups []Group) bool {
	for _, g := range groups {
		if g.Primary {
			return g.ISP.Type == protocol.NetMobile
		}
	}
	return false
}

func otherFamily(f string) string {
	if f == protocol.FamilyIPv4 {
		return protocol.FamilyIPv6
	}
	return protocol.FamilyIPv4
}
