// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

// Package mobile is the gomobile binding of the satellite for the Android
// app (reachability plan §3.7). The app (Kotlin) supplies a Host: what
// only Android can do (request and release the cellular network, describe
// a network, seal the secret under a Keystore key, log). This package runs
// the satellite on it:
//
//   - one registrar on the phone's default network registers the satellite
//     (kind android, device id android-<26 base32>) until it is approved;
//   - then one satellite.Agent per network, each its own network context
//     with its own ISP attribution, config, queue, offline spans and metered
//     month: the cellular network, requested for each round and released
//     after it, and the Wi-Fi network when the phone is connected to one.
//     They share the identity and the registration.
//
// Dedicated mode (Start/Stop) runs them until stopped, the rounds at the
// config's intervals; it is driven from a foreground service. Background
// mode (RunOnce) runs one round of each network and returns, from a
// WorkManager job every 15 minutes. Status reads what the app shows.
//
// The API is what gomobile binds: strings, int64, []byte, error and the
// Host interface; structured values are JSON.
package mobile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/elpan-panel/elpan-observability-satellite/central"
	"github.com/elpan-panel/elpan-observability-satellite/platform"
	"github.com/elpan-panel/elpan-observability-satellite/platform/android"
	"github.com/elpan-panel/elpan-observability-satellite/protocol"
	"github.com/elpan-panel/elpan-observability-satellite/satellite"
	"github.com/elpan-panel/elpan-observability-satellite/state"
	"github.com/elpan-panel/elpan-observability-satellite/version"
)

// Host is the app's side, implemented in Kotlin.
type Host interface {
	// NetworkInfo describes a network now as JSON (android.Info):
	// "cell", the cellular network this app acquired (handle 0 when none),
	// with the data SIM's subscription and carrier; "wifi", the Wi-Fi
	// network the phone is connected to (handle 0 when none).
	NetworkInfo(transport string) string
	// AcquireCellular requests the cellular network (TRANSPORT_CELLULAR,
	// NET_CAPABILITY_INTERNET) and waits up to timeoutMs for it; it
	// returns the network's handle, or 0 (no SIM, mobile data off, no
	// coverage), in which case nothing stays requested.
	AcquireCellular(timeoutMs int64) int64
	// ReleaseCellular releases the request.
	ReleaseCellular()
	// Seal encrypts under the app's Android Keystore key; Open decrypts.
	Seal(data []byte) ([]byte, error)
	Open(data []byte) ([]byte, error)
	// Log writes a line to the app's log (level: 0 debug, 1 info, 2 warn,
	// 3 error).
	Log(level int64, msg string)
}

// Timings.
const (
	acquireTimeout = 15 * time.Second
	// shortWait: in background mode the agent's waits up to this are
	// waited out (a retry, the first offline backoff); a longer one (the
	// next round, the next registration poll) ends the run.
	shortWait  = 30 * time.Second
	wifiPoll   = 15 * time.Second
	retryAfter = time.Minute
)

// Modes.
const (
	ModeDedicated   = "dedicated"
	ModeBackground  = "background"
	ModeRegistering = "registering"
)

var errStop = errors.New("the background run is over")

// Version is the satellite's version.
func Version() string { return version.Version }

// appConfig is what the app passes.
type appConfig struct {
	Endpoint string `json:"endpoint"`
	// Dir is the state directory (the app's no-backup files directory).
	Dir string `json:"dir"`
	// Hardware is the phone: manufacturer, model, Android version.
	Hardware string `json:"hardware"`
}

func parseConfig(s string) (appConfig, error) {
	var c appConfig
	if err := json.Unmarshal([]byte(s), &c); err != nil {
		return c, fmt.Errorf("bad config: %w", err)
	}
	c.Endpoint = strings.TrimRight(strings.TrimSpace(c.Endpoint), "/")
	if err := CheckEndpoint(c.Endpoint); err != nil {
		return c, err
	}
	if c.Dir == "" {
		return c, errors.New("no state directory")
	}
	return c, nil
}

// CheckEndpoint returns an error for an endpoint the app should not take:
// not an https URL with a host and nothing else.
func CheckEndpoint(endpoint string) error {
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || u.Scheme != "https" || u.Host == "" || (u.Path != "" && u.Path != "/") ||
		u.RawQuery != "" || u.User != nil {
		return fmt.Errorf("the endpoint must be https://<host> (got %q)", endpoint)
	}
	return nil
}

// app is one configured satellite on one Host.
type app struct {
	h    Host
	cfg  appConfig
	root state.Store
	hc   *http.Client
	// centralBytes counts the central server's traffic (on the default
	// network: Wi-Fi when there is one), for the app's data figures.
	centralBytes atomic.Int64

	mu     sync.Mutex
	agents map[string]*satellite.Agent
}

func newApp(h Host, cfgJSON string) (*app, error) {
	cfg, err := parseConfig(cfgJSON)
	if err != nil {
		return nil, err
	}
	dir, err := state.OpenDir(cfg.Dir)
	if err != nil {
		return nil, err
	}
	a := &app{h: h, cfg: cfg, root: sealedStore{Store: dir, s: h}, agents: map[string]*satellite.Agent{}}
	counted := platform.WithCounter(context.Background(), &a.centralBytes)
	var d net.Dialer
	// The central server is reached on the default network, not the one
	// measured: on Wi-Fi it costs the SIM nothing.
	a.hc = central.NewHTTPClient(nil, func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := d.DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return platform.CountConn(counted, c), nil
	})
	return a, nil
}

// logWriter sends slog's text lines to the Host.
type logWriter struct{ h Host }

func (w logWriter) Write(p []byte) (int, error) {
	line := strings.TrimSpace(string(p))
	lvl := int64(1)
	switch {
	case strings.Contains(line, "level=DEBUG"):
		lvl = 0
	case strings.Contains(line, "level=WARN"):
		lvl = 2
	case strings.Contains(line, "level=ERROR"):
		lvl = 3
	}
	w.h.Log(lvl, line)
	return len(p), nil
}

func (a *app) logger(netName string) *slog.Logger {
	l := slog.New(slog.NewTextHandler(logWriter{a.h}, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if netName != "" {
		l = l.With("net", netName)
	}
	return l
}

// agent makes the agent of one network ("" is the registrar, on the root
// of the store).
func (a *app) agent(netName string, p platform.Platform, sleep func(context.Context, time.Duration) error) (*satellite.Agent, error) {
	var st state.Store = a.root
	var onRound func(rd roundT, groups []groupT, err error)
	if netName != "" {
		st = netStore{root: a.root, prefix: netName}
		onRound = a.onRound(netName)
	}
	ag, err := satellite.New(satellite.Options{
		Endpoint: a.cfg.Endpoint, Kind: protocol.KindAndroid, Version: version.Version,
		Store: st, Platform: p, Logger: a.logger(netName), HTTPClient: a.hc,
		Sleep: sleep, OnRound: onRound,
	})
	if err != nil {
		return nil, err
	}
	if netName != "" {
		a.mu.Lock()
		a.agents[netName] = ag
		a.mu.Unlock()
	}
	return ag, nil
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// register runs the registrar until approved (true), or until ctx ends or
// sleep stops it (false).
func (a *app) register(ctx context.Context, sleep func(context.Context, time.Duration) error) bool {
	reg, err := a.agent("", &android.Platform{Unbound: true, HardwareText: a.cfg.Hardware}, sleep)
	if err != nil {
		a.h.Log(3, "cannot start: "+err.Error())
		return false
	}
	if reg.Approved() {
		return true
	}
	return reg.Register(ctx) == nil
}

// cellNet is the cellular network, acquired for rounds and released while
// the agent sleeps.
type cellNet struct {
	h      Host
	mu     sync.Mutex
	handle int64
}

func (c *cellNet) acquire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.handle == 0 {
		c.handle = c.h.AcquireCellular(acquireTimeout.Milliseconds())
	}
}

func (c *cellNet) release() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.handle != 0 {
		c.h.ReleaseCellular()
		c.handle = 0
	}
}

func parseInfo(s, transport string) android.Info {
	var in android.Info
	_ = json.Unmarshal([]byte(s), &in)
	in.Transport = transport
	return in
}

func (c *cellNet) info() android.Info {
	in := parseInfo(c.h.NetworkInfo(android.Cell), android.Cell)
	c.mu.Lock()
	if c.handle == 0 {
		in.Handle = 0 // not ours to use unless requested
	}
	c.mu.Unlock()
	return in
}

func (a *app) wifiInfo() android.Info {
	return parseInfo(a.h.NetworkInfo(android.WiFi), android.WiFi)
}

// hasSIM: an active data subscription (Subscription < 0 is none).
func (a *app) hasSIM() bool {
	return parseInfo(a.h.NetworkInfo(android.Cell), android.Cell).Subscription >= 0
}

// runCell runs the cellular network's agent: until ctx ends, or, in the
// background, for one round.
func (a *app) runCell(ctx context.Context, background bool) {
	for ctx.Err() == nil {
		if !a.hasSIM() {
			if background {
				return
			}
			_ = sleepCtx(ctx, 5*time.Minute)
			continue
		}
		cell := &cellNet{h: a.h}
		p := &android.Platform{Source: cell.info, HardwareText: a.cfg.Hardware}
		sleep := func(ctx context.Context, d time.Duration) error {
			if background && d > shortWait {
				return errStop
			}
			cell.release()
			if err := sleepCtx(ctx, d); err != nil {
				return err
			}
			cell.acquire()
			p.Refresh()
			return nil
		}
		ag, err := a.agent(android.Cell, p, sleep)
		if err != nil {
			a.h.Log(3, "cell: "+err.Error())
			return
		}
		cell.acquire()
		p.Refresh()
		err = ag.Run(ctx)
		cell.release()
		if background || ctx.Err() != nil {
			return
		}
		if err != nil {
			a.h.Log(2, "cell: "+err.Error())
		}
		_ = sleepCtx(ctx, retryAfter)
	}
}

func (a *app) waitWiFi(ctx context.Context) error {
	for a.wifiInfo().Handle == 0 {
		if err := sleepCtx(ctx, wifiPoll); err != nil {
			return err
		}
	}
	return nil
}

// runWiFi runs the Wi-Fi network's agent while the phone is on Wi-Fi.
func (a *app) runWiFi(ctx context.Context, background bool) {
	for ctx.Err() == nil {
		if background && a.wifiInfo().Handle == 0 {
			return
		}
		if err := a.waitWiFi(ctx); err != nil {
			return
		}
		p := &android.Platform{Source: a.wifiInfo, HardwareText: a.cfg.Hardware}
		sleep := func(ctx context.Context, d time.Duration) error {
			if background && d > shortWait {
				return errStop
			}
			if err := sleepCtx(ctx, d); err != nil {
				return err
			}
			if background && a.wifiInfo().Handle == 0 {
				return errStop
			}
			if err := a.waitWiFi(ctx); err != nil {
				return err
			}
			p.Refresh()
			return nil
		}
		ag, err := a.agent(android.WiFi, p, sleep)
		if err != nil {
			a.h.Log(3, "wifi: "+err.Error())
			return
		}
		err = ag.Run(ctx)
		if background || ctx.Err() != nil {
			return
		}
		if err != nil {
			a.h.Log(2, "wifi: "+err.Error())
		}
		_ = sleepCtx(ctx, retryAfter)
	}
}

// measure runs both networks' agents.
func (a *app) measure(ctx context.Context, background bool) {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); a.runCell(ctx, background) }()
	go func() { defer wg.Done(); a.runWiFi(ctx, background) }()
	wg.Wait()
	a.saveData()
}

// running is what runs now.
type running struct {
	mode   string
	app    *app
	cancel context.CancelFunc
	done   chan struct{}
}

var (
	runMu sync.Mutex
	cur   *running
)

func stopLocked() {
	if cur == nil {
		return
	}
	r := cur
	cur = nil
	r.cancel()
	runMu.Unlock()
	<-r.done
	runMu.Lock()
}

// Start runs the satellite in dedicated mode until Stop: registering
// until approved, then both networks' rounds at the config's intervals.
// It replaces whatever was running.
func Start(h Host, cfgJSON string) error {
	a, err := newApp(h, cfgJSON)
	if err != nil {
		return err
	}
	runMu.Lock()
	defer runMu.Unlock()
	stopLocked()
	ctx, cancel := context.WithCancel(context.Background())
	r := &running{mode: ModeDedicated, app: a, cancel: cancel, done: make(chan struct{})}
	cur = r
	go func() {
		defer close(r.done)
		if a.register(ctx, nil) {
			a.measure(ctx, false)
		}
	}()
	return nil
}

// StartRegistration registers (while the app is open, in background
// mode) until approved, unless it is approved already or something
// already runs.
func StartRegistration(h Host, cfgJSON string) error {
	a, err := newApp(h, cfgJSON)
	if err != nil {
		return err
	}
	if reg, err := state.LoadRegistration(a.root, a.cfg.Endpoint); err == nil && reg.Approved() {
		return nil // nothing to do: a registrar would only stand in a background round's way
	}
	runMu.Lock()
	defer runMu.Unlock()
	if cur != nil {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &running{mode: ModeRegistering, app: a, cancel: cancel, done: make(chan struct{})}
	cur = r
	go func() {
		defer close(r.done)
		a.register(ctx, nil)
		runMu.Lock()
		if cur == r {
			cur = nil
		}
		runMu.Unlock()
		cancel()
	}()
	return nil
}

// Stop stops whatever runs and waits for it (the cellular network is
// released).
func Stop() {
	runMu.Lock()
	defer runMu.Unlock()
	stopLocked()
}

// Running is the mode running now: dedicated, background, registering, or
// "".
func Running() string {
	runMu.Lock()
	defer runMu.Unlock()
	if cur == nil {
		return ""
	}
	return cur.mode
}

// RunOnce is background mode's job: register if not yet approved (one
// attempt), else one round on each network (cellular, and Wi-Fi when
// connected), within timeoutSec. It does nothing while dedicated mode
// runs, nor while the app's registrar does. It returns what it did, or
// why it did nothing.
func RunOnce(h Host, cfgJSON string, timeoutSec int64) (string, error) {
	a, err := newApp(h, cfgJSON)
	if err != nil {
		return "", err
	}
	runMu.Lock()
	if cur != nil {
		// Dedicated mode measures by itself; a registrar the app started
		// is already asking, every minute (stopping it would leave the
		// approval unseen until the next job).
		mode := cur.mode
		runMu.Unlock()
		return "skipped: " + mode + " runs", nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutSec)*time.Second)
	defer cancel()
	r := &running{mode: ModeBackground, app: a, cancel: cancel, done: make(chan struct{})}
	cur = r
	runMu.Unlock()
	defer func() {
		runMu.Lock()
		if cur == r {
			cur = nil
		}
		runMu.Unlock()
		close(r.done)
	}()
	stopper := func(ctx context.Context, d time.Duration) error {
		if d > shortWait {
			return errStop
		}
		return sleepCtx(ctx, d)
	}
	if !a.register(ctx, stopper) {
		return "registering", nil
	}
	a.measure(ctx, true)
	return "measured", nil
}
