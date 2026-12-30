// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"text/tabwriter"
	"time"

	"github.com/elpan-panel/elpan-observability-satellite/probe"
	"github.com/elpan-panel/elpan-observability-satellite/protocol"
	"github.com/elpan-panel/elpan-observability-satellite/round"
)

func ms(r probe.Result, phase string) string {
	d, ok := r.Phases[phase]
	if !ok {
		return "-"
	}
	return fmt.Sprintf("%.1f", float64(d)/float64(time.Millisecond))
}

// ispByResult maps each result to the name of the ISP it was filed under.
func ispByResult(groups []round.Group) map[*probe.Result]string {
	m := map[*probe.Result]string{}
	for gi := range groups {
		g := &groups[gi]
		for i := range g.Control {
			m[&g.Control[i]] = g.ISP.Name
		}
		for i := range g.Results {
			m[&g.Results[i]] = g.ISP.Name
		}
	}
	return m
}

func printTable(w io.Writer, rd round.Round, groups []round.Group, looked bool) {
	tw := tabwriter.NewWriter(w, 2, 8, 2, ' ', 0)
	fmt.Fprintln(tw, "SERVER\tTARGET\tADDRESS\tFAMILY\tCHECK\tRESULT\tDNS\tCONNECT\tTLS\tTTFB\tTOTAL\tYOU\tISP\tDETAIL")
	isp := ispByResult(groups)
	for gi := range groups {
		g := &groups[gi]
		rows := append([]*probe.Result{}, ptrs(g.Control)...)
		rows = append(rows, ptrs(g.Results)...)
		for _, r := range rows {
			you := "-"
			if r.You.IsValid() {
				you = r.You.String()
			}
			name := isp[r]
			if !looked && name == "unknown" {
				name = "(not looked up)"
			}
			server, target, addr := dash(r.Server), r.Target, dash(r.Address)
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
				server, target, addr, r.Family, r.Check, r.Result,
				ms(*r, protocol.PhaseDNS), ms(*r, protocol.PhaseConnect), ms(*r, protocol.PhaseTLS),
				ms(*r, protocol.PhaseTTFB), ms(*r, protocol.PhaseTotal), you, name, r.Detail)
		}
	}
	tw.Flush()
	fmt.Fprintf(w, "\nround: %d checks, %d failed, control %s, %s, %d bytes; times in ms\n",
		len(rd.Results), rd.Failed(), okWord(rd.ControlOK()), rd.Duration.Round(time.Millisecond), rd.Bytes)
	if rd.Offline() {
		fmt.Fprintln(w, "offline: the control and every target failed (a daemon would not report this round)")
	}
}

func ptrs(rs []probe.Result) []*probe.Result {
	out := make([]*probe.Result, len(rs))
	for i := range rs {
		out[i] = &rs[i]
	}
	return out
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func okWord(b bool) string {
	if b {
		return "ok"
	}
	return "FAILED"
}

func printJSON(w io.Writer, rd round.Round, groups []round.Group) {
	type row struct {
		Server, Target, Address, Family, Check, Result, ISP, You, Detail string
		Ms                                                               map[string]float64
	}
	var rows []row
	for _, g := range groups {
		for _, r := range append(append([]probe.Result{}, g.Control...), g.Results...) {
			x := row{Server: r.Server, Target: r.Target, Address: r.Address, Family: r.Family,
				Check: r.Check, Result: r.Result, ISP: g.ISP.Name, Detail: r.Detail, Ms: map[string]float64{}}
			if r.You.IsValid() {
				x.You = r.You.String()
			}
			for k, d := range r.Phases {
				x.Ms[k] = float64(d) / float64(time.Millisecond)
			}
			rows = append(rows, x)
		}
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(map[string]any{"start": rd.Start, "duration_ms": rd.Duration.Milliseconds(),
		"bytes": rd.Bytes, "control_ok": rd.ControlOK(), "results": rows})
}
