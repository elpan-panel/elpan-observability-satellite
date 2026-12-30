// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package report

import (
	"encoding/json"
	"flag"
	"net/netip"
	"os"
	"testing"
	"time"

	"github.com/elpan-panel/elpan-observability-satellite/otlp"
	"github.com/elpan-panel/elpan-observability-satellite/probe"
	"github.com/elpan-panel/elpan-observability-satellite/protocol"
	"github.com/elpan-panel/elpan-observability-satellite/round"
	"github.com/elpan-panel/elpan-observability-satellite/state"
)

var update = flag.Bool("update", false, "rewrite the golden files")

func ms(n int) time.Duration { return time.Duration(n) * time.Millisecond }

func sample() *otlp.ExportMetricsServiceRequest {
	start := time.Unix(1761300000, 123000000).UTC()
	r := round.Round{
		Start:    start,
		Duration: ms(1500),
		Bytes:    12345,
		Control: []probe.Result{
			{Check: probe.CheckControl, Family: "ipv4", Result: "ok", You: netip.MustParseAddr("198.51.100.2")},
			{Check: probe.CheckControl, Family: "ipv6", Result: "tcp_timeout"},
		},
		Results: []probe.Result{
			{Server: "srv1", Target: "control.srv1.example", Address: "203.0.113.10", Family: "ipv4", Check: "https",
				Result: "ok", You: netip.MustParseAddr("198.51.100.2"),
				Phases: map[string]time.Duration{"connect": ms(20), "tls": ms(45), "ttfb": ms(21), "total": ms(90)}},
			{Server: "srv1", Target: "control.srv1.example", Address: "", Family: "ipv4", Check: "dns",
				Result: "dns_mismatch", Phases: map[string]time.Duration{"dns": ms(12), "total": ms(12)}},
			{Server: "srv1", Target: "control.srv1.example", Address: "2001:db8::10", Family: "ipv6", Check: "https",
				Result: "no_family"},
		},
	}
	lookup := func(a netip.Addr) protocol.Network {
		return protocol.Network{ASN: 64496, ISP: "Example Fiber", Type: "fixed"}
	}
	groups := round.Attribute(r, lookup)
	load := 0.25
	uv := false
	return Build(r, groups, Meta{ID: "sin-home-01", Kind: "oci", Version: "0.1.0",
		Attributes: map[string]string{"network.connection.type": "wired", "ignored": "x"}},
		Extras{Load: &load, Undervoltage: &uv, Offline: []state.OfflineSpan{
			{Start: start.Add(-10 * time.Minute), End: start.Add(-time.Minute), Reason: "uplink"},
		}})
}

func TestGolden(t *testing.T) {
	got, err := json.MarshalIndent(sample(), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	const path = "testdata/round.json"
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("encoding differs from %s (go test ./report -update to accept):\n%s", path, got)
	}
}

func TestShape(t *testing.T) {
	req := sample()
	// The v6 failure and the no_family are filed under Example Fiber (one ISP
	// in v4; v6 saw none, so v6 is unattributed).
	if len(req.ResourceMetrics) != 2 {
		t.Fatalf("%d resources", len(req.ResourceMetrics))
	}
	names := map[string]bool{}
	for _, rm := range req.ResourceMetrics {
		for _, sm := range rm.ScopeMetrics {
			for _, m := range sm.Metrics {
				names[m.Name] = true
				for _, p := range m.Gauge.DataPoints {
					if p.TimeUnixNano == "" || (p.AsInt == nil) == (p.AsDouble == nil) {
						t.Fatalf("bad point in %s: %+v", m.Name, p)
					}
				}
			}
		}
	}
	for _, n := range []string{"elpan.reach.success", "elpan.reach.result", "elpan.reach.duration",
		"elpan.satellite.control.success", "elpan.satellite.round.duration", "elpan.satellite.data",
		"elpan.satellite.load", "elpan.satellite.undervoltage", "elpan.satellite.offline"} {
		if !names[n] {
			t.Fatalf("no %s", n)
		}
	}
	if len(names) != 9 {
		t.Fatalf("unexpected metric names %v", names)
	}
}

func TestEncodeSplit(t *testing.T) {
	req := sample()
	body, err := otlp.Encode(req)
	if err != nil {
		t.Fatal(err)
	}
	back, err := otlp.Decode(body)
	if err != nil {
		t.Fatal(err)
	}
	if back.Points() != req.Points() {
		t.Fatalf("%d points after a round trip, want %d", back.Points(), req.Points())
	}
	// Split until single points: nothing lost, nothing duplicated.
	var leaves []*otlp.ExportMetricsServiceRequest
	var walk func(r *otlp.ExportMetricsServiceRequest)
	walk = func(r *otlp.ExportMetricsServiceRequest) {
		parts := otlp.Split(r)
		if parts == nil {
			leaves = append(leaves, r)
			return
		}
		for _, p := range parts {
			walk(p)
		}
	}
	walk(req)
	total := 0
	for _, l := range leaves {
		if l.Points() != 1 {
			t.Fatalf("leaf with %d points", l.Points())
		}
		if len(l.ResourceMetrics[0].Resource.Attributes) == 0 {
			t.Fatal("a split part lost its resource")
		}
		total++
	}
	if total != req.Points() {
		t.Fatalf("%d leaves, %d points", total, req.Points())
	}
}

func TestBusyRoundHasNoDurations(t *testing.T) {
	if !IsBusy(3.1, 2) || IsBusy(3.0, 2) || IsBusy(1, 0) {
		t.Fatal("busy threshold")
	}
	start := time.Unix(1761300000, 0)
	r := round.Round{Start: start, Duration: ms(900), Bytes: 100,
		Results: []probe.Result{{Server: "s", Target: "t", Address: "192.0.2.1", Family: "ipv4", Check: "https",
			Result: "ok", Phases: map[string]time.Duration{"connect": ms(5), "total": ms(30)}}}}
	groups := round.Attribute(r, func(netip.Addr) protocol.Network { return protocol.UnknownNetwork })
	load := 7.5
	req := Build(r, groups, Meta{ID: "x", Kind: "oci", Version: "v"}, Extras{Busy: true, Load: &load, Bytes: 4242})
	names := map[string]int{}
	var data string
	for _, m := range req.ResourceMetrics[0].ScopeMetrics[0].Metrics {
		names[m.Name] = len(m.Gauge.DataPoints)
		if m.Name == "elpan.satellite.data" {
			data = *m.Gauge.DataPoints[0].AsInt
		}
	}
	if names["elpan.reach.duration"] != 0 || names["elpan.reach.success"] != 1 || names["elpan.reach.result"] != 1 ||
		names["elpan.satellite.load"] != 1 {
		t.Fatalf("busy round: %v", names)
	}
	if data != "4242" {
		t.Fatalf("data %s: the central server's bytes are not in it", data)
	}
}
