// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

// Package protocol holds the wire types of the satellite protocol, the
// contract between a satellite and the central server. The authority is
// elpan-observability's docs/satellite-protocol.md; nothing here may add to it.
package protocol

import (
	"regexp"
	"strconv"
)

// The base path of every central server call.
const BasePath = "/satellite/v1/"

// PingPath is the ping endpoint every Elpan edge, and the central server,
// answers.
const PingPath = "/.well-known/elpan/ping"

// Kinds of satellite.
const (
	KindRPi     = "rpi"
	KindOCI     = "oci"
	KindAndroid = "android"
	KindCenter  = "center"
)

// Registration states.
const (
	StatePending  = "pending"
	StateApproved = "approved"
	StateRejected = "rejected"
	StateClosed   = "closed"
)

// Checks.
const (
	CheckDNS   = "dns"
	CheckHTTP  = "http"
	CheckHTTPS = "https"
	CheckSite  = "site"
	CheckH3    = "h3"
	CheckICMP  = "icmp"
	// A tcp check is "tcp:<port>".
	CheckTCPPrefix = "tcp:"
)

// Address families as reported in the family attribute.
const (
	FamilyIPv4 = "ipv4"
	FamilyIPv6 = "ipv6"
)

// Families in reporting order.
var Families = []string{FamilyIPv4, FamilyIPv6}

// Results: the value of the result attribute.
const (
	ResultOK              = "ok"
	ResultDNSNXDomain     = "dns_nxdomain"
	ResultDNSServfail     = "dns_servfail"
	ResultDNSTimeout      = "dns_timeout"
	ResultDNSMismatch     = "dns_mismatch"
	ResultNetUnreachable  = "net_unreachable"
	ResultTCPTimeout      = "tcp_timeout"
	ResultTCPRefused      = "tcp_refused"
	ResultTCPReset        = "tcp_reset"
	ResultTLSTimeout      = "tls_timeout"
	ResultTLSReset        = "tls_reset"
	ResultTLSUntrusted    = "tls_untrusted"
	ResultTLSNameMismatch = "tls_name_mismatch"
	ResultHTTPTimeout     = "http_timeout"
	ResultHTTPRefused     = "http_refused"
	ResultHTTPStatus      = "http_status"
	ResultHTTPBody        = "http_body"
	ResultQUICTimeout     = "quic_timeout"
	ResultQUICError       = "quic_error"
	ResultICMPTimeout     = "icmp_timeout"
	ResultNoFamily        = "no_family"
	ResultError           = "error"
)

// Results lists every result value, in the protocol's order.
var Results = []string{
	ResultOK, ResultDNSNXDomain, ResultDNSServfail, ResultDNSTimeout,
	ResultDNSMismatch, ResultNetUnreachable, ResultTCPTimeout, ResultTCPRefused,
	ResultTCPReset, ResultTLSTimeout, ResultTLSReset, ResultTLSUntrusted,
	ResultTLSNameMismatch, ResultHTTPTimeout, ResultHTTPRefused,
	ResultHTTPStatus, ResultHTTPBody, ResultQUICTimeout, ResultQUICError,
	ResultICMPTimeout, ResultNoFamily, ResultError,
}

// Duration phases.
const (
	PhaseDNS     = "dns"
	PhaseConnect = "connect"
	PhaseTLS     = "tls"
	PhaseTTFB    = "ttfb"
	PhaseTotal   = "total"
)

// Phases in reporting order.
var Phases = []string{PhaseDNS, PhaseConnect, PhaseTLS, PhaseTTFB, PhaseTotal}

// Offline reasons.
const (
	OfflineNoLink    = "no_link"
	OfflineNoAddress = "no_address"
	OfflineNoRoute   = "no_route"
	OfflineUplink    = "uplink"
)

// Network types.
const (
	NetFixed   = "fixed"
	NetMobile  = "mobile"
	NetUnknown = "unknown"
)

// Identity forms.
var (
	DeviceIDPattern    = regexp.MustCompile(`^(rpi|oci|android)-[a-z0-9-]{4,80}$`)
	SatelliteIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	NoncePattern       = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
)

// RegisterRequest is the body of POST /satellite/v1/register.
type RegisterRequest struct {
	Device         string `json:"device"`
	Kind           string `json:"kind"`
	CredentialHash string `json:"credential_hash"`
	Pairing        string `json:"pairing"`
	Hardware       string `json:"hardware"`
	Version        string `json:"version"`
}

// RegisterResponse is the answer to a registration.
type RegisterResponse struct {
	State string `json:"state"`
	Poll  int    `json:"poll,omitempty"`
	ID    string `json:"id,omitempty"`
	Error string `json:"error,omitempty"`
}

// Config is the answer to GET /satellite/v1/config.
type Config struct {
	Satellite SatelliteInfo `json:"satellite"`
	Network   *Network      `json:"network,omitempty"`
	Control   Control       `json:"control"`
	Targets   []Target      `json:"targets"`
	// Updates says where this operator publishes satellite software
	// (optional).
	Updates *Updates `json:"updates,omitempty"`
}

// Updates is the config's updates section.
type Updates struct {
	// Android is the URL of the app's latest.json ({"versionCode",
	// "versionName", "url", "sha256"}).
	Android string `json:"android,omitempty"`
}

// SatelliteInfo is the config's satellite section.
type SatelliteInfo struct {
	ID              string `json:"id"`
	Kind            string `json:"kind,omitempty"`
	Interval        int    `json:"interval,omitempty"`
	IntervalMetered int    `json:"interval_metered,omitempty"`
	// MeteredBudgetBytes is what the satellite may move in a calendar month
	// (UTC) while metered; 0 is no limit.
	MeteredBudgetBytes int64 `json:"metered_budget_bytes,omitempty"`
}

// Control is the target that is not ours to judge.
type Control struct {
	URL string `json:"url"`
}

// Target is one server to probe.
type Target struct {
	Server    string   `json:"server"`
	Name      string   `json:"name"`
	Addresses []string `json:"addresses"`
	Checks    []string `json:"checks"`
	Sites     []string `json:"sites,omitempty"`
}

// Network is one network lookup: the config's network section, or one
// entry of the answer to POST /satellite/v1/network.
type Network struct {
	Address     string `json:"address,omitempty"`
	AddressSeen bool   `json:"address_seen,omitempty"`
	Prefix      string `json:"prefix,omitempty"`
	ASN         int64  `json:"asn"`
	Org         string `json:"org,omitempty"`
	ISP         string `json:"isp,omitempty"`
	Type        string `json:"type,omitempty"`
}

// ASNString is the ASN as the elpan.net.asn attribute carries it.
func (n Network) ASNString() string { return strconv.FormatInt(n.ASN, 10) }

// NetworkRequest is the body of POST /satellite/v1/network.
type NetworkRequest struct {
	Addresses []string `json:"addresses"`
}

// MaxNetworkAddresses is the most addresses one lookup may carry.
const MaxNetworkAddresses = 64

// NetworkResponse is its answer, in the request's order.
type NetworkResponse struct {
	Networks []Network `json:"networks"`
}

// Ping is the ping endpoint's answer.
type Ping struct {
	Elpan string  `json:"elpan"`
	N     string  `json:"n"`
	Addr  string  `json:"addr"`
	You   string  `json:"you"`
	T     float64 `json:"t"`
}

// Metric names.
const (
	MetricReachSuccess   = "elpan.reach.success"
	MetricReachResult    = "elpan.reach.result"
	MetricReachDuration  = "elpan.reach.duration"
	MetricControlSuccess = "elpan.satellite.control.success"
	MetricRoundDuration  = "elpan.satellite.round.duration"
	MetricData           = "elpan.satellite.data"
	MetricLoad           = "elpan.satellite.load"
	MetricUndervoltage   = "elpan.satellite.undervoltage"
	MetricOffline        = "elpan.satellite.offline"
)

// Resource attribute keys.
const (
	AttrSatelliteID      = "elpan.satellite.id"
	AttrSatelliteKind    = "elpan.satellite.kind"
	AttrSatelliteVersion = "elpan.satellite.version"
	AttrNetASN           = "elpan.net.asn"
	AttrNetISP           = "elpan.net.isp"
	AttrNetType          = "elpan.net.type"
	AttrConnType         = "network.connection.type"
	AttrConnSubtype      = "network.connection.subtype"
	AttrCarrierName      = "network.carrier.name"
	AttrCarrierMCC       = "network.carrier.mcc"
	AttrCarrierMNC       = "network.carrier.mnc"
)

// Datapoint attribute keys.
const (
	AttrServerID = "elpan.server.id"
	AttrTarget   = "target"
	AttrAddress  = "address"
	AttrFamily   = "family"
	AttrCheck    = "check"
	AttrResult   = "result"
	AttrPhase    = "phase"
	AttrReason   = "reason"
)

// Unattributed is the ISP of failures that cannot be attributed.
var Unattributed = Network{ASN: 0, ISP: "unattributed", Type: NetUnknown}

// UnknownNetwork is what an address the lookup does not know maps to.
var UnknownNetwork = Network{ASN: 0, ISP: "unknown", Type: NetUnknown}
