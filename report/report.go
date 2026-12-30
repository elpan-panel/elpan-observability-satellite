// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

// Package report turns a round into the OTLP request the satellite sends:
// one ResourceMetrics per ISP the round's probes left by, gauges only, every
// datapoint stamped with the time of its round (satellite protocol,
// "POST /satellite/v1/metrics").
package report

import (
	"sort"
	"strconv"

	"github.com/elpan-panel/elpan-observability-satellite/otlp"
	"github.com/elpan-panel/elpan-observability-satellite/probe"
	"github.com/elpan-panel/elpan-observability-satellite/protocol"
	"github.com/elpan-panel/elpan-observability-satellite/round"
	"github.com/elpan-panel/elpan-observability-satellite/state"
)

// ScopeName is the instrumentation scope of everything the satellite sends.
const ScopeName = "elpan-satellite"

// Meta is the satellite's side of the resource attributes.
type Meta struct {
	ID      string
	Kind    string
	Version string
	// Attributes are the platform's: network.connection.type and, on
	// phones, network.connection.subtype and network.carrier.*.
	Attributes map[string]string
}

// Extras are the satellite's own measurements, carried by the primary
// group.
type Extras struct {
	// Busy marks a round taken while the satellite's own CPU was busy: it
	// reports success and result, but no durations.
	Busy bool
	// Bytes is what the round moved, the probes' and the central server's
	// (elpan.satellite.data); 0 means the round's probe bytes.
	Bytes        int64
	Load         *float64
	Undervoltage *bool
	Offline      []state.OfflineSpan
}

// BusyLoad is the 1-minute load average per core above which a round is
// busy (satellite protocol).
const BusyLoad = 1.5

// IsBusy reports whether a load average on so many cores makes a round busy.
func IsBusy(load float64, cpus int) bool { return cpus > 0 && load/float64(cpus) > BusyLoad }

// Build makes the request for a round whose probes are filed in groups.
func Build(r round.Round, groups []round.Group, meta Meta, ex Extras) *otlp.ExportMetricsServiceRequest {
	req := &otlp.ExportMetricsServiceRequest{}
	for _, g := range groups {
		ms := groupMetrics(r, g, ex)
		if len(ms) == 0 {
			continue
		}
		req.ResourceMetrics = append(req.ResourceMetrics, otlp.ResourceMetrics{
			Resource: otlp.Resource{Attributes: resourceAttrs(meta, g.ISP)},
			ScopeMetrics: []otlp.ScopeMetrics{{
				Scope:   otlp.Scope{Name: ScopeName, Version: meta.Version},
				Metrics: ms,
			}},
		})
	}
	return req
}

func resourceAttrs(meta Meta, isp round.ISP) []otlp.KeyValue {
	attrs := []otlp.KeyValue{
		otlp.Str(protocol.AttrSatelliteID, meta.ID),
		otlp.Str(protocol.AttrSatelliteKind, meta.Kind),
		otlp.Str(protocol.AttrSatelliteVersion, meta.Version),
		otlp.Str(protocol.AttrNetASN, strconv.FormatInt(isp.ASN, 10)),
		otlp.Str(protocol.AttrNetISP, isp.Name),
		otlp.Str(protocol.AttrNetType, isp.Type),
	}
	keys := make([]string, 0, len(meta.Attributes))
	for k := range meta.Attributes {
		switch k {
		case protocol.AttrConnType, protocol.AttrConnSubtype, protocol.AttrCarrierName,
			protocol.AttrCarrierMCC, protocol.AttrCarrierMNC:
			if meta.Attributes[k] != "" {
				keys = append(keys, k)
			}
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		attrs = append(attrs, otlp.Str(k, meta.Attributes[k]))
	}
	return attrs
}

func probeAttrs(x probe.Result) []otlp.KeyValue {
	return []otlp.KeyValue{
		otlp.Str(protocol.AttrServerID, x.Server),
		otlp.Str(protocol.AttrTarget, x.Target),
		otlp.Str(protocol.AttrAddress, x.Address),
		otlp.Str(protocol.AttrFamily, x.Family),
		otlp.Str(protocol.AttrCheck, x.Check),
	}
}

func with(attrs []otlp.KeyValue, kv otlp.KeyValue) []otlp.KeyValue {
	out := make([]otlp.KeyValue, len(attrs), len(attrs)+1)
	copy(out, attrs)
	return append(out, kv)
}

func b2i(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func groupMetrics(r round.Round, g round.Group, ex Extras) []otlp.Metric {
	t := r.Start
	var success, result, duration []otlp.NumberDataPoint
	for _, x := range g.Results {
		a := probeAttrs(x)
		success = append(success, otlp.Int(t, b2i(x.Success()), a...))
		result = append(result, otlp.Int(t, 1, with(a, otlp.Str(protocol.AttrResult, x.Result))...))
		if x.Result == protocol.ResultNoFamily || ex.Busy {
			continue // no durations for no_family, nor in a busy round
		}
		for _, ph := range protocol.Phases {
			if d, ok := x.Phases[ph]; ok {
				duration = append(duration, otlp.Double(t, d.Seconds(), with(a, otlp.Str(protocol.AttrPhase, ph))...))
			}
		}
	}
	var control []otlp.NumberDataPoint
	for _, c := range g.Control {
		control = append(control, otlp.Int(t, b2i(c.OK()), otlp.Str(protocol.AttrFamily, c.Family)))
	}

	var ms []otlp.Metric
	add := func(name, unit string, pts []otlp.NumberDataPoint) {
		if len(pts) > 0 {
			ms = append(ms, otlp.Metric{Name: name, Unit: unit, Gauge: &otlp.Gauge{DataPoints: pts}})
		}
	}
	add(protocol.MetricReachSuccess, "", success)
	add(protocol.MetricReachResult, "", result)
	add(protocol.MetricReachDuration, "s", duration)
	add(protocol.MetricControlSuccess, "", control)
	if g.Primary {
		add(protocol.MetricRoundDuration, "s", []otlp.NumberDataPoint{otlp.Double(t, r.Duration.Seconds())})
		bytes := ex.Bytes
		if bytes == 0 {
			bytes = r.Bytes
		}
		add(protocol.MetricData, "By", []otlp.NumberDataPoint{otlp.Int(t, bytes)})
		if ex.Load != nil {
			add(protocol.MetricLoad, "", []otlp.NumberDataPoint{otlp.Double(t, *ex.Load)})
		}
		if ex.Undervoltage != nil {
			add(protocol.MetricUndervoltage, "", []otlp.NumberDataPoint{otlp.Int(t, b2i(*ex.Undervoltage))})
		}
		var off []otlp.NumberDataPoint
		for _, sp := range ex.Offline {
			off = append(off, otlp.Double(sp.End, sp.Seconds(), otlp.Str(protocol.AttrReason, sp.Reason)))
		}
		add(protocol.MetricOffline, "s", off)
	}
	return ms
}
