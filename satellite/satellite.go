// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

// Package satellite is the satellite daemon: it registers and waits for
// approval, fetches its config, runs rounds, files them by ISP, reports
// them, queues what cannot be delivered and keeps offline spans (the
// reachability plan §2.2, §3). It holds no global state and never exits
// the process, so a gomobile binding or a Pi build can drive it.
package satellite

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/elpan-panel/elpan-observability-satellite/budget"
	"github.com/elpan-panel/elpan-observability-satellite/central"
	"github.com/elpan-panel/elpan-observability-satellite/identity"
	"github.com/elpan-panel/elpan-observability-satellite/platform"
	"github.com/elpan-panel/elpan-observability-satellite/probe"
	"github.com/elpan-panel/elpan-observability-satellite/protocol"
	"github.com/elpan-panel/elpan-observability-satellite/round"
	"github.com/elpan-panel/elpan-observability-satellite/state"
)

// Defaults when the config leaves them out.
const (
	DefaultInterval        = 60 * time.Second
	DefaultIntervalMetered = 15 * time.Minute
	ConfigRefresh          = time.Hour
	configRetry            = 5 * time.Minute
)

// Options configure an Agent.
type Options struct {
	// Endpoint is the central server's base URL (ELPAN_SATELLITE_ENDPOINT).
	Endpoint string
	// Kind is rpi, oci, android or center.
	Kind string
	// Version is the software version.
	Version string
	// Device is a device id given from outside (ELPAN_SATELLITE_DEVICE); ""
	// means the platform's, else a generated one kept in the store.
	Device string
	// Store holds the state.
	Store state.Store
	// Platform is the machine.
	Platform platform.Platform
	// RootCAs verifies the central server and the probes; nil means the
	// system roots.
	RootCAs *x509.CertPool
	// Logger logs events; nil discards them.
	Logger *slog.Logger
	// Concurrency is how many checks run at once; 0 means the default.
	Concurrency int
	// CheckTimeout bounds one check; 0 means probe.DefaultTimeout.
	CheckTimeout time.Duration
	// OnRound, when set, is told of every round the daemon delivered or
	// queued (err is the delivery's), after it is logged: for an app that
	// shows the last round.
	OnRound func(rd round.Round, groups []round.Group, err error)

	// For tests: the central server's HTTP client, the clock, sleeping and
	// the jitter source.
	HTTPClient *http.Client
	Now        func() time.Time
	Sleep      func(ctx context.Context, d time.Duration) error
	Jitter     func() float64
}

// Agent is one satellite.
type Agent struct {
	o        Options
	log      *slog.Logger
	id       identity.Identity
	client   *central.Client
	runner   *round.Runner
	prefixes *state.PrefixCache
	queue    *state.Queue

	mu        sync.Mutex
	reg       state.Registration
	cfg       *protocol.Config
	cfgNext   time.Time
	fp        string
	offline   []state.OfflineSpan
	metered   *bool
	status    Status
	lastSig   string
	lastInfo  time.Time
	healthDue time.Time
	regLogged string
	errLogged string

	// extraBytes counts what moves outside a round's probes: the central
	// server, the offline control checks. It is added to the next round's
	// elpan.satellite.data.
	extraBytes   atomic.Int64
	planner      budget.Planner
	budgetLogged string
	icmpOnce     sync.Once
	clockOK      bool
	clockWaiting bool
	clockPoll    time.Time

	lookupFailing bool
}

// Status is what the satellite says about itself (`id`, /healthz).
type Status struct {
	Device       string    `json:"device"`
	Pairing      string    `json:"pairing"`
	State        string    `json:"state"` // unregistered, pending, rejected, closed, approved
	ID           string    `json:"id,omitempty"`
	Offline      bool      `json:"offline"`
	LastRound    time.Time `json:"last_round,omitzero"`
	LastDelivery time.Time `json:"last_delivery,omitzero"`
	Queued       int       `json:"queued"`
	Version      string    `json:"version"`
}

// New makes an Agent: it loads (or makes, on first start) the identity.
func New(o Options) (*Agent, error) {
	if o.Endpoint == "" {
		return nil, errors.New("no endpoint")
	}
	if o.Store == nil || o.Platform == nil {
		return nil, errors.New("a store and a platform are required")
	}
	if o.Kind == "" {
		o.Kind = protocol.KindOCI
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Sleep == nil {
		o.Sleep = sleep
	}
	if o.Jitter == nil {
		o.Jitter = rand.Float64
	}
	log := o.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	id, err := LoadIdentity(o)
	if err != nil {
		return nil, err
	}
	reg, err := state.LoadRegistration(o.Store, o.Endpoint)
	if err != nil {
		return nil, err
	}
	a := &Agent{
		o:        o,
		log:      log,
		id:       id,
		prefixes: state.LoadPrefixes(o.Store),
		queue:    state.NewQueue(o.Store),
		reg:      reg,
	}
	hc := o.HTTPClient
	if hc == nil {
		// The central server's bytes count too (the metered budget).
		counted := platform.WithCounter(context.Background(), &a.extraBytes)
		hc = central.NewHTTPClient(o.RootCAs, func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := o.Platform.DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return platform.CountConn(counted, c), nil
		})
	}
	ua := "elpan-satellite/" + o.Version
	pr := probe.New(o.Platform, o.RootCAs, ua)
	pr.Timeout = o.CheckTimeout
	pr.ICMPDenied = func(err error) {
		a.icmpOnce.Do(func() {
			log.Info("icmp checks skipped: this platform does not allow unprivileged ICMP", "err", err)
		})
	}
	a.client = &central.Client{Endpoint: o.Endpoint, HTTP: hc, UserAgent: ua, Password: id.Secret}
	a.runner = &round.Runner{Prober: pr, Concurrency: o.Concurrency}
	if b, err := o.Store.Read(state.FileUsage); err == nil {
		_ = json.Unmarshal(b, &a.planner.Usage)
	}
	a.offline, _ = state.LoadOffline(o.Store)
	a.cfg, err = state.LoadConfig(o.Store)
	if err != nil {
		log.Warn("ignoring the stored config", "err", err)
	}
	a.status = Status{Device: id.Device, Pairing: id.Pairing(), Version: o.Version}
	a.syncStatus()
	return a, nil
}

// LoadIdentity loads or makes the identity the options describe.
func LoadIdentity(o Options) (identity.Identity, error) {
	device := o.Device
	if device == "" && o.Platform != nil {
		d, err := o.Platform.DeviceID()
		if err != nil {
			return identity.Identity{}, err
		}
		device = d
	}
	prefix := o.Kind
	if prefix == protocol.KindCenter {
		prefix = protocol.KindOCI
	}
	return state.LoadIdentity(o.Store, device, prefix)
}

// Identity is the satellite's identity.
func (a *Agent) Identity() identity.Identity { return a.id }

// Prober is the agent's prober.
func (a *Agent) Prober() *probe.Prober { return a.runner.Prober }

// Status is the satellite's status now.
func (a *Agent) Status() Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.status
	s.Queued = a.queue.Len()
	return s
}

func (a *Agent) syncStatus() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.status.State = a.reg.State
	if a.status.State == "" {
		a.status.State = "unregistered"
	}
	a.status.ID = ""
	if a.reg.Approved() {
		a.status.ID = a.reg.ID
	}
}

func sleep(ctx context.Context, d time.Duration) error {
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

// wait sleeps, telling /healthz when the next sign of life is due.
func (a *Agent) wait(ctx context.Context, d time.Duration) error {
	a.mu.Lock()
	a.healthDue = a.o.Now().Add(d + 15*time.Minute)
	a.mu.Unlock()
	return a.o.Sleep(ctx, d)
}

var errReregister = errors.New("register again")

// Run is the daemon: register until approved, then run rounds until ctx
// is done. It returns nil when ctx is cancelled.
func (a *Agent) Run(ctx context.Context) error {
	a.log.Info("starting", "version", a.o.Version, "kind", a.o.Kind, "device", a.id.Device,
		"pairing", a.id.Pairing(), "endpoint", a.o.Endpoint, "persistent", a.o.Store.Persistent())
	for ctx.Err() == nil {
		if !a.reg.Approved() {
			if err := a.register(ctx); err != nil {
				break
			}
		}
		err := a.serve(ctx)
		if errors.Is(err, errReregister) {
			a.log.Warn("the central server no longer accepts this satellite's credential; registering again",
				"id", a.reg.ID)
			a.setRegistration(state.Registration{Endpoint: a.o.Endpoint, FirstAsked: a.o.Now()})
			continue
		}
		if err != nil && ctx.Err() == nil {
			return err
		}
	}
	return nil
}

func (a *Agent) setRegistration(r state.Registration) {
	a.mu.Lock()
	a.reg = r
	a.mu.Unlock()
	if err := state.SaveRegistration(a.o.Store, r); err != nil {
		a.log.Error("cannot save the registration", "err", err)
	}
	a.syncStatus()
}

// pendingPoll is the poll interval while pending when the server gives
// none: every minute for the first hour, then every five (§2.2).
func (a *Agent) pendingPoll() time.Duration {
	if a.o.Now().Sub(a.reg.FirstAsked) < time.Hour {
		return time.Minute
	}
	return 5 * time.Minute
}

func secs(n int, def time.Duration) time.Duration {
	if n > 0 {
		return time.Duration(n) * time.Second
	}
	return def
}

// Register asks to be let in until approved, as Run does first: for a
// platform that registers on one network and measures on others (the
// Android app). It returns nil on approval, or ctx's error.
func (a *Agent) Register(ctx context.Context) error { return a.register(ctx) }

// register asks to be let in until approved. It returns only on approval
// (nil) or when ctx is done.
func (a *Agent) register(ctx context.Context) error {
	if a.reg.FirstAsked.IsZero() {
		r := a.reg
		r.FirstAsked = a.o.Now()
		a.setRegistration(r)
	}
	hw := a.o.Platform.Hardware()
	req := protocol.RegisterRequest{
		Device: a.id.Device, Kind: a.o.Kind, CredentialHash: a.id.CredentialHash,
		Pairing: a.id.Pairing(), Hardware: trim(hw, 128), Version: trim(a.o.Version, 128),
	}
	backoff := 30 * time.Second
	for {
		res, err := a.client.Register(ctx, req)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var wait time.Duration
		var se *central.StatusError
		switch {
		case err == nil:
			backoff = 30 * time.Second
			st := res.Response.State
			r := a.reg
			if r.State != st {
				r.State, r.Updated = st, a.o.Now()
			}
			switch st {
			case protocol.StateApproved:
				r.ID = res.Response.ID
				a.setRegistration(r)
				a.log.Info("approved", "id", r.ID)
				return nil
			case protocol.StatePending:
				wait = secs(res.Response.Poll, a.pendingPoll())
			case protocol.StateRejected:
				wait = secs(res.Response.Poll, time.Hour)
			default: // closed
				wait = time.Hour
				if res.RetryAfter > 0 {
					wait = res.RetryAfter
				}
			}
			a.setRegistration(r)
			if a.regLogged != st {
				a.regLogged = st
				a.log.Info("registration "+st, "device", a.id.Device, "pairing", a.id.Pairing(), "next", wait)
			}
		case errors.As(err, &se) && se.Code == http.StatusTooManyRequests:
			wait = se.RetryAfter
			if wait <= 0 {
				wait = 5 * time.Minute
			}
			a.log.Warn("registration rate-limited", "retry", wait)
		case errors.As(err, &se) && se.Code == http.StatusBadRequest:
			wait = time.Hour
			a.log.Error("the central server refuses the registration as malformed", "err", err, "retry", wait)
		default:
			wait = backoff
			backoff = min(backoff*2, 5*time.Minute)
			a.logErr("cannot register", err, wait)
		}
		if err := a.wait(ctx, wait); err != nil {
			return err
		}
	}
}

// logErr logs a failure once until it changes.
func (a *Agent) logErr(msg string, err error, retry time.Duration) {
	s := msg + ": " + err.Error()
	if s == a.errLogged {
		a.log.Debug(msg, "err", err, "retry", retry)
		return
	}
	a.errLogged = s
	a.log.Warn(msg, "err", err, "retry", retry)
}

func trim(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// refreshConfig fetches the config; on failure the last one stays.
func (a *Agent) refreshConfig(ctx context.Context, why string) error {
	cfg, err := a.client.Config(ctx)
	now := a.o.Now()
	if errors.Is(err, central.ErrUnauthorized) {
		return errReregister
	}
	if err != nil {
		a.cfgNext = now.Add(configRetry)
		if a.cfg != nil {
			a.logErr("cannot fetch the config; using the last one", err, configRetry)
		} else {
			a.logErr("cannot fetch the config, and none is stored", err, configRetry)
		}
		return err
	}
	a.errLogged = ""
	a.cfgNext = now.Add(ConfigRefresh)
	if cfg.Satellite.ID != "" && cfg.Satellite.ID != a.reg.ID {
		a.log.Warn("the config names another satellite id; reporting as the approved one",
			"config", cfg.Satellite.ID, "approved", a.reg.ID)
	}
	changed := a.cfg == nil || len(a.cfg.Targets) != len(cfg.Targets) || a.cfg.Control != cfg.Control
	a.cfg = cfg
	a.metered = nil // the next round decides again, from the config's network first
	if err := state.SaveConfig(a.o.Store, cfg); err != nil {
		a.log.Error("cannot save the config", "err", err)
	}
	if changed {
		a.log.Info("config", "why", why, "targets", len(cfg.Targets), "control", cfg.Control.URL,
			"interval", cfg.Satellite.Interval)
	} else {
		a.log.Debug("config", "why", why)
	}
	return nil
}

// serve runs rounds while approved; errReregister on a 401.
func (a *Agent) serve(ctx context.Context) error {
	a.client.User = a.reg.ID
	a.fp = a.o.Platform.Network().Fingerprint
	if err := a.refreshConfig(ctx, "start"); errors.Is(err, errReregister) {
		return err
	}
	backoff := 30 * time.Second
	for a.cfg == nil {
		if err := a.wait(ctx, backoff); err != nil {
			return err
		}
		backoff = min(backoff*2, configRetry)
		if err := a.refreshConfig(ctx, "start"); errors.Is(err, errReregister) {
			return err
		}
	}
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// No rounds on an unsynchronised clock: certificate checks and
		// timestamps depend on it. Registering and the config go on.
		if !a.clockGate() {
			if !a.o.Now().Before(a.clockPoll) {
				a.clockPoll = a.o.Now().Add(30 * time.Second)
				if err := a.refreshConfig(ctx, "clock"); errors.Is(err, errReregister) {
					return err
				}
			}
			if err := a.wait(ctx, 10*time.Second); err != nil {
				return err
			}
			continue
		}
		if fp := a.o.Platform.Network().Fingerprint; fp != a.fp {
			a.fp = fp
			a.client.CloseIdle() // the pooled connections left by the old network
			if err := a.refreshConfig(ctx, "network change"); errors.Is(err, errReregister) {
				return err
			}
		} else if !a.o.Now().Before(a.cfgNext) {
			if err := a.refreshConfig(ctx, "refresh"); errors.Is(err, errReregister) {
				return err
			}
		}

		rd := a.runner.RunTargets(ctx, a.cfg, a.plan())
		if ctx.Err() != nil {
			return ctx.Err()
		}
		a.mu.Lock()
		a.status.LastRound = rd.Start
		a.mu.Unlock()
		if rd.Offline() {
			if err := a.offlineWait(ctx, rd.Start); err != nil {
				return err
			}
			a.client.CloseIdle() // whatever was pooled did not survive the outage
			continue             // the first full round right after the control answers
		}
		if err := a.deliverRound(ctx, rd); errors.Is(err, errReregister) {
			return err
		}
		next := rd.Start.Add(a.interval())
		if err := a.wait(ctx, max(next.Sub(a.o.Now()), time.Second)); err != nil {
			return err
		}
	}
}

// isMetered: the platform says so, else the last round's ISP is mobile,
// else the config's network is.
func (a *Agent) isMetered() bool {
	if a.o.Platform.Network().Metered {
		return true
	}
	if a.metered != nil {
		return *a.metered
	}
	return a.cfg.Network != nil && a.cfg.Network.Type == protocol.NetMobile
}

// baseInterval is the time between round starts, unjittered.
func (a *Agent) baseInterval() time.Duration {
	if a.isMetered() {
		return secs(a.cfg.Satellite.IntervalMetered, DefaultIntervalMetered)
	}
	return secs(a.cfg.Satellite.Interval, DefaultInterval)
}

// interval is the time between round starts, jittered by ±10%.
func (a *Agent) interval() time.Duration {
	return time.Duration(float64(a.baseInterval()) * (0.9 + 0.2*a.o.Jitter()))
}

func targetKey(t protocol.Target) string { return t.Server + "|" + t.Name }

// plan picks the round's targets: all of them (nil), unless metered with a
// budget, when they go in rotation, and none once the month's budget is
// spent (the control only).
func (a *Agent) plan() []int {
	limit := a.cfg.Satellite.MeteredBudgetBytes
	if limit <= 0 || !a.isMetered() {
		return nil
	}
	now := a.o.Now()
	items := make([]budget.Item, len(a.cfg.Targets))
	for i, t := range a.cfg.Targets {
		items[i] = budget.Item{Key: targetKey(t), Estimate: int64(round.CheckCount(t)) * budget.DefaultCheckBytes}
	}
	sel := a.planner.Plan(now, limit, a.baseInterval(), items)
	if sel == nil {
		sel = []int{}
	}
	if a.planner.Spent(now, limit) {
		if m := budget.Month(now); a.budgetLogged != m {
			a.budgetLogged = m
			a.log.Warn("the month's data budget is spent: checking only the control until the month turns",
				"used", a.planner.Usage.Used, "budget", limit)
		}
	} else if len(sel) < len(items) {
		a.log.Debug("metered: targets in rotation", "checked", len(sel), "of", len(items),
			"used", a.planner.Usage.Used, "budget", limit)
	}
	return sel
}

// account counts a round's bytes, and the central server's since the last
// round, against the month when metered, and learns what each part costs.
// It returns the round's elpan.satellite.data.
func (a *Agent) account(rd round.Round) int64 {
	extra := a.extraBytes.Swap(0)
	total := rd.Bytes + extra
	if a.cfg == nil {
		return total
	}
	per := map[string]int64{}
	for i, n := range rd.TargetBytes {
		if i < len(a.cfg.Targets) {
			per[targetKey(a.cfg.Targets[i])] = n
		}
	}
	a.planner.Observe(rd.ControlBytes, per, extra)
	if a.isMetered() {
		a.planner.Add(a.o.Now(), total)
		b, _ := json.Marshal(a.planner.Usage)
		if err := a.o.Store.Write(state.FileUsage, append(b, '\n'), state.ModePublic); err != nil {
			a.log.Error("cannot save the month's data use", "err", err)
		}
	}
	return total
}

// Usage is the month's metered data use.
func (a *Agent) Usage() budget.Usage { return a.planner.Usage }

// ClockTolerance is how far the clock may be from the central server's
// Date and still count as synchronised.
const ClockTolerance = 2 * time.Minute

// ClockSynced: the kernel says so, else the clock agrees with the central
// server's last Date within ClockTolerance (allowing for the round trip).
func (a *Agent) ClockSynced() (bool, string) {
	if s, known := a.o.Platform.ClockSynced(); known && s {
		return true, "kernel"
	}
	if skew, unc, ok := a.client.DateSkew(); ok {
		d := skew
		if d < 0 {
			d = -d
		}
		if d <= ClockTolerance+unc {
			return true, "central server's Date"
		}
		return false, "off by " + skew.Round(time.Second).String() + " from the central server's Date"
	}
	return false, "the kernel does not say it is synchronised, and the central server has not answered yet"
}

// clockGate reports whether rounds may run, logging each change once.
func (a *Agent) clockGate() bool {
	ok, why := a.ClockSynced()
	switch {
	case ok && !a.clockOK:
		a.log.Info("clock synchronised", "source", why)
	case !ok && !a.clockWaiting:
		a.log.Warn("waiting for the clock to be synchronised before probing", "why", why)
	}
	a.clockOK, a.clockWaiting = ok, !ok
	return ok
}

// offlineWait is the offline state (§3.9): only the control is checked,
// with backoff from 30 s to 2 min, until it answers. The span is recorded
// and reported with the next round.
func (a *Agent) offlineWait(ctx context.Context, start time.Time) error {
	reason := a.o.Platform.Network().OfflineReason
	if reason == "" {
		reason = protocol.OfflineUplink
	}
	a.log.Warn("offline: the control and every target failed; checking only the control until it answers",
		"reason", reason)
	a.mu.Lock()
	a.status.Offline = true
	a.mu.Unlock()
	backoff := 30 * time.Second
	for {
		if err := a.wait(ctx, backoff); err != nil {
			return err
		}
		backoff = min(backoff*2, 2*time.Minute)
		var back bool
		if a.cfg.Control.URL != "" {
			rd := a.runner.ControlOnly(ctx, a.cfg)
			a.extraBytes.Add(rd.Bytes)
			back = rd.ControlOK()
		} else {
			rd := a.runner.Run(ctx, a.cfg)
			a.extraBytes.Add(rd.Bytes)
			back = rd.AnyTargetOK()
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if back {
			break
		}
	}
	end := a.o.Now()
	span := state.OfflineSpan{Start: start, End: end, Reason: reason}
	a.mu.Lock()
	a.offline = append(a.offline, span)
	a.status.Offline = false
	a.mu.Unlock()
	if err := state.SaveOffline(a.o.Store, a.offline, end); err != nil {
		a.log.Error("cannot save the offline span", "err", err)
	}
	a.log.Info("back online", "offline", end.Sub(start).Round(time.Second), "reason", reason)
	return nil
}

// Config is the config in use (nil before the first).
func (a *Agent) Config() *protocol.Config { return a.cfg }

// SetConfig replaces the config in use (once --config-file).
func (a *Agent) SetConfig(c *protocol.Config) { a.cfg = c }

// Approved reports whether the satellite is approved.
func (a *Agent) Approved() bool { return a.reg.Approved() }

// FetchConfig fetches the config once (for `once`).
func (a *Agent) FetchConfig(ctx context.Context) error {
	if !a.reg.Approved() {
		return errors.New("not approved yet")
	}
	a.client.User = a.reg.ID
	if err := a.refreshConfig(ctx, "once"); err != nil {
		if errors.Is(err, errReregister) {
			return central.ErrUnauthorized
		}
		if a.cfg == nil {
			return err
		}
		a.log.Warn("using the stored config", "err", err)
	}
	return nil
}

// Once runs one round against the current config. With useCentral the
// you addresses are looked up on the central server, and with send the
// round is reported (and the queue flushed) as the daemon would.
func (a *Agent) Once(ctx context.Context, useCentral, send bool) (round.Round, []round.Group, error) {
	if a.cfg == nil {
		return round.Round{}, nil, errors.New("no config")
	}
	rd := a.runner.Run(ctx, a.cfg)
	var nets map[string]protocol.Network
	if useCentral {
		nets = a.resolveNetworks(ctx, rd)
	} else {
		nets = a.cachedNetworks(rd)
	}
	groups := round.Attribute(rd, lookupIn(nets))
	if send {
		if !a.reg.Approved() {
			return rd, groups, errors.New("not approved: nothing sent")
		}
		a.client.User = a.reg.ID
		if err := a.report(ctx, rd, groups, a.account(rd)); err != nil {
			return rd, groups, fmt.Errorf("report: %w", err)
		}
	}
	return rd, groups, nil
}
