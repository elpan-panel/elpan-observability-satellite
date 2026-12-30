// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

// Package otlp is the part of the OpenTelemetry metrics data model a
// satellite sends (gauges of numbers with string attributes), in the OTLP
// JSON encoding: lowerCamelCase field names, 64-bit integers as decimal
// strings, enums as integers. Hand-rolled, so the satellite needs no
// protobuf dependency.
package otlp

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"strconv"
	"time"
)

// ExportMetricsServiceRequest is the body of an OTLP/HTTP metrics export.
type ExportMetricsServiceRequest struct {
	ResourceMetrics []ResourceMetrics `json:"resourceMetrics"`
}

// ResourceMetrics is one resource's metrics.
type ResourceMetrics struct {
	Resource     Resource       `json:"resource"`
	ScopeMetrics []ScopeMetrics `json:"scopeMetrics"`
}

// Resource is the entity the metrics are about.
type Resource struct {
	Attributes []KeyValue `json:"attributes"`
}

// ScopeMetrics is one instrumentation scope's metrics.
type ScopeMetrics struct {
	Scope   Scope    `json:"scope"`
	Metrics []Metric `json:"metrics"`
}

// Scope names what produced the metrics.
type Scope struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

// Metric is one metric; only gauges are sent.
type Metric struct {
	Name  string `json:"name"`
	Unit  string `json:"unit,omitempty"`
	Gauge *Gauge `json:"gauge,omitempty"`
}

// Gauge holds a gauge's datapoints.
type Gauge struct {
	DataPoints []NumberDataPoint `json:"dataPoints"`
}

// NumberDataPoint is one value at one time. Exactly one of AsDouble and
// AsInt is set; AsInt is an int64 as a decimal string.
type NumberDataPoint struct {
	Attributes   []KeyValue `json:"attributes,omitempty"`
	TimeUnixNano string     `json:"timeUnixNano"`
	AsDouble     *float64   `json:"asDouble,omitempty"`
	AsInt        *string    `json:"asInt,omitempty"`
}

// KeyValue is an attribute.
type KeyValue struct {
	Key   string   `json:"key"`
	Value AnyValue `json:"value"`
}

// AnyValue is an attribute value; only strings are sent.
type AnyValue struct {
	StringValue *string `json:"stringValue,omitempty"`
}

// Str makes a string attribute.
func Str(k, v string) KeyValue { return KeyValue{Key: k, Value: AnyValue{StringValue: &v}} }

// Nanos is a timestamp in the encoding's form.
func Nanos(t time.Time) string { return strconv.FormatInt(t.UnixNano(), 10) }

// Double makes a datapoint with a floating-point value.
func Double(t time.Time, v float64, attrs ...KeyValue) NumberDataPoint {
	return NumberDataPoint{Attributes: attrs, TimeUnixNano: Nanos(t), AsDouble: &v}
}

// Int makes a datapoint with an integer value.
func Int(t time.Time, v int64, attrs ...KeyValue) NumberDataPoint {
	s := strconv.FormatInt(v, 10)
	return NumberDataPoint{Attributes: attrs, TimeUnixNano: Nanos(t), AsInt: &s}
}

// Points counts a request's datapoints.
func (r *ExportMetricsServiceRequest) Points() int {
	n := 0
	for _, rm := range r.ResourceMetrics {
		for _, sm := range rm.ScopeMetrics {
			for _, m := range sm.Metrics {
				if m.Gauge != nil {
					n += len(m.Gauge.DataPoints)
				}
			}
		}
	}
	return n
}

// Encode marshals a request as gzipped JSON, the body the satellite sends.
func Encode(r *ExportMetricsServiceRequest) ([]byte, error) {
	j, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(j); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Decode reads a body made by Encode.
func Decode(body []byte) (*ExportMetricsServiceRequest, error) {
	zr, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	j, err := io.ReadAll(zr)
	if err != nil {
		return nil, err
	}
	var r ExportMetricsServiceRequest
	if err := json.Unmarshal(j, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// Split halves a request for a 413: by resource when it has more than one,
// else by datapoints. It returns nil when the request cannot be split (one
// datapoint).
func Split(r *ExportMetricsServiceRequest) []*ExportMetricsServiceRequest {
	if len(r.ResourceMetrics) > 1 {
		h := len(r.ResourceMetrics) / 2
		return []*ExportMetricsServiceRequest{
			{ResourceMetrics: r.ResourceMetrics[:h]},
			{ResourceMetrics: r.ResourceMetrics[h:]},
		}
	}
	if len(r.ResourceMetrics) == 0 || r.Points() < 2 {
		return nil
	}
	// One resource: flatten its datapoints into (scope, metric, point)
	// and split the list in two.
	rm := r.ResourceMetrics[0]
	type ref struct{ s, m, p int }
	var refs []ref
	for si, sm := range rm.ScopeMetrics {
		for mi, m := range sm.Metrics {
			if m.Gauge == nil {
				continue
			}
			for pi := range m.Gauge.DataPoints {
				refs = append(refs, ref{si, mi, pi})
			}
		}
	}
	build := func(part []ref) *ExportMetricsServiceRequest {
		out := ResourceMetrics{Resource: rm.Resource}
		scopeIdx := map[int]int{}
		metricIdx := map[[2]int]int{}
		for _, x := range part {
			si, ok := scopeIdx[x.s]
			if !ok {
				out.ScopeMetrics = append(out.ScopeMetrics, ScopeMetrics{Scope: rm.ScopeMetrics[x.s].Scope})
				si = len(out.ScopeMetrics) - 1
				scopeIdx[x.s] = si
			}
			src := rm.ScopeMetrics[x.s].Metrics[x.m]
			mi, ok := metricIdx[[2]int{x.s, x.m}]
			if !ok {
				out.ScopeMetrics[si].Metrics = append(out.ScopeMetrics[si].Metrics,
					Metric{Name: src.Name, Unit: src.Unit, Gauge: &Gauge{}})
				mi = len(out.ScopeMetrics[si].Metrics) - 1
				metricIdx[[2]int{x.s, x.m}] = mi
			}
			g := out.ScopeMetrics[si].Metrics[mi].Gauge
			g.DataPoints = append(g.DataPoints, src.Gauge.DataPoints[x.p])
		}
		return &ExportMetricsServiceRequest{ResourceMetrics: []ResourceMetrics{out}}
	}
	h := len(refs) / 2
	return []*ExportMetricsServiceRequest{build(refs[:h]), build(refs[h:])}
}
