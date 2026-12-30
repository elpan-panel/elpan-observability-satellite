// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

// Package central is the satellite's client of the central server's
// /satellite/v1/ API (satellite protocol).
package central

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/elpan-panel/elpan-observability-satellite/protocol"
)

// ErrUnauthorized is a 401 on an authenticated call: register again.
var ErrUnauthorized = errors.New("401 unauthorized: the central server does not know this satellite's credential")

// StatusError is an answer other than the expected ones.
type StatusError struct {
	Code       int
	RetryAfter time.Duration
	Body       string
}

func (e *StatusError) Error() string {
	s := fmt.Sprintf("central server answered %d", e.Code)
	if e.Body != "" {
		s += ": " + e.Body
	}
	return s
}

// Retryable reports whether a call that failed with err is worth retrying
// later: a network error, a 429 or a 5xx.
func Retryable(err error) bool {
	var se *StatusError
	if errors.As(err, &se) {
		return se.Code == http.StatusTooManyRequests || se.Code >= 500
	}
	return err != nil && !errors.Is(err, ErrUnauthorized)
}

// Client talks to one central server.
type Client struct {
	// Endpoint is the central server's base URL, e.g. https://obs.example.net.
	Endpoint string
	// HTTP is the client to use.
	HTTP *http.Client
	// User and Password are the basic-auth credential (the satellite id and
	// its secret) for the authenticated calls.
	User, Password string
	// UserAgent is sent with every request.
	UserAgent string

	mu      sync.Mutex
	skew    time.Duration // the server's Date minus our clock at mid-request
	rtt     time.Duration
	skewSet bool
}

// CloseIdle drops the pooled connections to the central server. After a
// local network change, a failover or an offline span they are dead (the
// NAT that carried them is gone), and the next request on one would fail
// or hang.
func (c *Client) CloseIdle() { c.HTTP.CloseIdleConnections() }

// DateSkew is the central server's clock minus ours, from the Date of its
// last answer, and the uncertainty of that figure: half the round trip and
// the Date's one-second resolution.
func (c *Client) DateSkew() (skew, uncertainty time.Duration, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.skew, c.rtt/2 + time.Second, c.skewSet
}

func (c *Client) noteDate(h http.Header, sent, got time.Time) {
	d, err := http.ParseTime(h.Get("Date"))
	if err != nil {
		return
	}
	rtt := got.Sub(sent)
	c.mu.Lock()
	c.skew, c.rtt, c.skewSet = d.Sub(sent.Add(rtt/2)), rtt, true
	c.mu.Unlock()
}

// NewHTTPClient makes the HTTP client for the central server: TLS verified
// against roots, no proxy from the environment (the satellite measures its
// own network as it is), keep-alive allowed.
func NewHTTPClient(roots *x509.CertPool, dial func(ctx context.Context, network, address string) (net.Conn, error)) *http.Client {
	tr := &http.Transport{
		Proxy:                 nil,
		TLSClientConfig:       &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConns:          2,
		ForceAttemptHTTP2:     true,
	}
	if dial != nil {
		tr.DialContext = dial
	}
	return &http.Client{
		Transport: tr,
		Timeout:   60 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (c *Client) url(path string) string {
	return strings.TrimRight(c.Endpoint, "/") + protocol.BasePath + path
}

func (c *Client) do(ctx context.Context, method, path, ctype string, body []byte, auth bool, hdr map[string]string) (*http.Response, []byte, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.url(path), rd)
	if err != nil {
		return nil, nil, err
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	if c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	if auth {
		req.SetBasicAuth(c.User, c.Password)
	}
	sent := time.Now()
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	c.noteDate(resp.Header, sent, time.Now())
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp, nil, err
	}
	if auth && resp.StatusCode == http.StatusUnauthorized {
		return resp, b, ErrUnauthorized
	}
	return resp, b, nil
}

func statusErr(resp *http.Response, body []byte) *StatusError {
	e := &StatusError{Code: resp.StatusCode, RetryAfter: RetryAfter(resp.Header.Get("Retry-After"), time.Now())}
	var j struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &j) == nil && j.Error != "" {
		e.Body = j.Error
	}
	return e
}

// RetryAfter parses a Retry-After header: seconds, or an HTTP date.
func RetryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if s, err := strconv.Atoi(v); err == nil && s >= 0 {
		return time.Duration(s) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil && t.After(now) {
		return t.Sub(now)
	}
	return 0
}

// RegisterResult is the outcome of a registration call.
type RegisterResult struct {
	// Response is the parsed answer: state pending, approved (with ID),
	// rejected, or closed (a 403).
	Response protocol.RegisterResponse
	// Code is the HTTP status.
	Code int
	// RetryAfter is from a 429.
	RetryAfter time.Duration
}

// Register asks to be let in. A 200 or 403 is a result; a 400, a 429, a 5xx
// or a network failure is an error (a *StatusError for the statuses), and
// the result still carries the code and Retry-After.
func (c *Client) Register(ctx context.Context, r protocol.RegisterRequest) (RegisterResult, error) {
	var res RegisterResult
	body, _ := json.Marshal(r)
	resp, b, err := c.do(ctx, http.MethodPost, "register", "application/json", body, false, nil)
	if err != nil {
		return res, err
	}
	res.Code = resp.StatusCode
	switch resp.StatusCode {
	case http.StatusOK:
		if err := json.Unmarshal(b, &res.Response); err != nil {
			return res, fmt.Errorf("registration answer: %w", err)
		}
		switch res.Response.State {
		case protocol.StatePending, protocol.StateRejected:
			return res, nil
		case protocol.StateApproved:
			if !protocol.SatelliteIDPattern.MatchString(res.Response.ID) {
				return res, fmt.Errorf("approved with a malformed satellite id %q", res.Response.ID)
			}
			return res, nil
		}
		return res, fmt.Errorf("registration answer has state %q", res.Response.State)
	case http.StatusForbidden:
		_ = json.Unmarshal(b, &res.Response)
		res.Response.State = protocol.StateClosed
		res.RetryAfter = RetryAfter(resp.Header.Get("Retry-After"), time.Now())
		return res, nil
	}
	se := statusErr(resp, b)
	res.RetryAfter = se.RetryAfter
	return res, se
}

// Config fetches the config.
func (c *Client) Config(ctx context.Context) (*protocol.Config, error) {
	resp, b, err := c.do(ctx, http.MethodGet, "config", "", nil, true, map[string]string{"Accept": "application/json"})
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, statusErr(resp, b)
	}
	var cfg protocol.Config
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	if cfg.Control.URL == "" && len(cfg.Targets) == 0 {
		return nil, errors.New("config has neither a control nor targets")
	}
	return &cfg, nil
}

// Network looks up the networks of up to 64 addresses.
func (c *Client) Network(ctx context.Context, addrs []netip.Addr) ([]protocol.Network, error) {
	if len(addrs) > protocol.MaxNetworkAddresses {
		return nil, fmt.Errorf("%d addresses, at most %d", len(addrs), protocol.MaxNetworkAddresses)
	}
	req := protocol.NetworkRequest{Addresses: make([]string, len(addrs))}
	for i, a := range addrs {
		req.Addresses[i] = a.String()
	}
	body, _ := json.Marshal(req)
	resp, b, err := c.do(ctx, http.MethodPost, "network", "application/json", body, true, nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, statusErr(resp, b)
	}
	var nr protocol.NetworkResponse
	if err := json.Unmarshal(b, &nr); err != nil {
		return nil, fmt.Errorf("network answer: %w", err)
	}
	if len(nr.Networks) != len(addrs) {
		return nil, fmt.Errorf("network answer has %d entries for %d addresses", len(nr.Networks), len(addrs))
	}
	return nr.Networks, nil
}

// MetricsOutcome is what the central server did with a metrics body.
type MetricsOutcome int

const (
	// Accepted: 200 (or any 2xx).
	Accepted MetricsOutcome = iota
	// Rejected: 400, a bad payload; drop it.
	Rejected
	// TooLarge: 413; split it.
	TooLarge
)

// Metrics posts a gzipped OTLP/HTTP JSON body. It returns Accepted,
// Rejected or TooLarge, or an error: ErrUnauthorized, a *StatusError for a
// 429 or 5xx (retry with backoff), or a network error.
func (c *Client) Metrics(ctx context.Context, gz []byte) (MetricsOutcome, error) {
	resp, b, err := c.do(ctx, http.MethodPost, "metrics", "application/json", gz, true,
		map[string]string{"Content-Encoding": "gzip"})
	if err != nil {
		return 0, err
	}
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return Accepted, nil
	case resp.StatusCode == http.StatusBadRequest:
		return Rejected, nil
	case resp.StatusCode == http.StatusRequestEntityTooLarge:
		return TooLarge, nil
	}
	return 0, statusErr(resp, b)
}

// Flushed says that a batch of late rounds has been accepted.
func (c *Client) Flushed(ctx context.Context) error {
	resp, b, err := c.do(ctx, http.MethodPost, "flushed", "", nil, true, nil)
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return statusErr(resp, b)
	}
	return nil
}
