// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package satellite

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/elpan-panel/elpan-observability-satellite/central"
	"github.com/elpan-panel/elpan-observability-satellite/otlp"
	"github.com/elpan-panel/elpan-observability-satellite/protocol"
	"github.com/elpan-panel/elpan-observability-satellite/report"
	"github.com/elpan-panel/elpan-observability-satellite/round"
	"github.com/elpan-panel/elpan-observability-satellite/state"
)

// Retries of one report within a round, for a 429 or a 5xx.
var postDelays = []time.Duration{2 * time.Second, 8 * time.Second}

const maxRetryAfter = 30 * time.Second

func lookupIn(nets map[string]protocol.Network) func(netip.Addr) protocol.Network {
	return func(a netip.Addr) protocol.Network {
		if n, ok := nets[a.String()]; ok {
			return n
		}
		return protocol.UnknownNetwork
	}
}

// cachedNetworks maps a round's you addresses from the prefix cache only.
func (a *Agent) cachedNetworks(rd round.Round) map[string]protocol.Network {
	out := map[string]protocol.Network{}
	now := a.o.Now()
	for _, y := range rd.Yous() {
		if n, _, ok := a.prefixes.Lookup(y, now); ok {
			out[y.String()] = n
		}
	}
	return out
}

// resolveNetworks maps a round's you addresses to networks: the prefix
// cache, and POST /satellite/v1/network for what it does not hold fresh.
// When the lookup fails an expired entry is used, else the address is
// unknown.
func (a *Agent) resolveNetworks(ctx context.Context, rd round.Round) map[string]protocol.Network {
	out := a.cachedNetworks(rd)
	now := a.o.Now()
	var miss []netip.Addr
	for _, y := range rd.Yous() {
		if _, fresh, _ := a.prefixes.Lookup(y, now); !fresh {
			miss = append(miss, y)
		}
	}
	for len(miss) > 0 {
		n := min(len(miss), protocol.MaxNetworkAddresses)
		chunk := miss[:n]
		miss = miss[n:]
		nets, err := a.lookup(ctx, chunk)
		if err != nil {
			if errors.Is(err, central.ErrUnauthorized) {
				a.mu.Lock()
				a.lastSig = "" // make the next round's line visible
				a.mu.Unlock()
			}
			if !a.lookupFailing {
				a.lookupFailing = true
				a.log.Info("network lookup failed: this round's probes without a cached prefix are filed under ISP unknown",
					"err", err, "addresses", len(chunk))
			} else {
				a.log.Debug("network lookup failed", "err", err)
			}
			break
		}
		if a.lookupFailing {
			a.lookupFailing = false
			a.log.Info("network lookup works again")
		}
		for i, nw := range nets {
			if nw.Address == "" {
				nw.Address = chunk[i].String()
			}
			a.prefixes.Put(nw, now)
			nw.Address = ""
			out[chunk[i].String()] = nw
		}
	}
	if err := a.prefixes.Save(a.o.Store, now); err != nil {
		a.log.Error("cannot save the prefix cache", "err", err)
	}
	return out
}

// lookupTimeout bounds one network lookup: a dead pooled connection must
// not hold the round's report for the client's whole timeout.
const lookupTimeout = 10 * time.Second

// lookup asks the central server for the networks of addresses. A failure
// other than a 401 is retried once on a fresh connection: after a failover
// the pooled one may be dead without anything local having changed.
func (a *Agent) lookup(ctx context.Context, addrs []netip.Addr) ([]protocol.Network, error) {
	try := func() ([]protocol.Network, error) {
		c, cancel := context.WithTimeout(ctx, lookupTimeout)
		defer cancel()
		return a.client.Network(c, addrs)
	}
	nets, err := try()
	if err == nil || errors.Is(err, central.ErrUnauthorized) || ctx.Err() != nil {
		return nets, err
	}
	a.log.Debug("network lookup failed; retrying on a new connection", "err", err)
	a.client.CloseIdle()
	return try()
}

func (a *Agent) deliverRound(ctx context.Context, rd round.Round) error {
	nets := a.resolveNetworks(ctx, rd)
	groups := round.Attribute(rd, lookupIn(nets))
	data := a.account(rd) // metered or not as the round started
	m := round.Metered(groups)
	a.metered = &m
	err := a.report(ctx, rd, groups, data)
	a.logRound(rd, groups, err)
	if a.o.OnRound != nil {
		a.o.OnRound(rd, groups, err)
	}
	if errors.Is(err, central.ErrUnauthorized) {
		return errReregister
	}
	return nil
}

// report builds, sends or queues a round's report, then flushes the queue
// once the central server answers.
func (a *Agent) report(ctx context.Context, rd round.Round, groups []round.Group, data int64) error {
	ex := report.Extras{Bytes: data}
	if l, ok := a.o.Platform.Load(); ok {
		ex.Load = &l
		ex.Busy = report.IsBusy(l, runtime.NumCPU())
	}
	if u, ok := a.o.Platform.Undervoltage(); ok {
		ex.Undervoltage = &u
	}
	a.mu.Lock()
	ex.Offline = append([]state.OfflineSpan(nil), a.offline...)
	a.mu.Unlock()
	meta := report.Meta{ID: a.reg.ID, Kind: a.o.Kind, Version: a.o.Version,
		Attributes: a.o.Platform.Network().Attributes}
	req := report.Build(rd, groups, meta, ex)
	accepted, err := a.deliverOrQueue(ctx, rd.Start, req, true)
	// The offline spans are now either delivered or in the queue.
	if len(ex.Offline) > 0 {
		a.mu.Lock()
		a.offline = a.offline[len(ex.Offline):]
		rest := append([]state.OfflineSpan(nil), a.offline...)
		a.mu.Unlock()
		if serr := state.SaveOffline(a.o.Store, rest, a.o.Now()); serr != nil {
			a.log.Error("cannot save the offline spans", "err", serr)
		}
	}
	if err != nil {
		return err
	}
	if accepted {
		a.mu.Lock()
		a.status.LastDelivery = a.o.Now()
		a.mu.Unlock()
		return a.flush(ctx)
	}
	return nil
}

var (
	errDropped  = errors.New("400: the central server refused the payload")
	errTooLarge = errors.New("413: too large")
)

// post sends one body, retrying a 429 or 5xx when retry is set.
func (a *Agent) post(ctx context.Context, body []byte, retry bool) error {
	for i := 0; ; i++ {
		out, err := a.client.Metrics(ctx, body)
		if err == nil {
			switch out {
			case central.Rejected:
				return errDropped
			case central.TooLarge:
				return errTooLarge
			}
			return nil
		}
		var se *central.StatusError
		if !retry || i >= len(postDelays) || !errors.As(err, &se) || !central.Retryable(err) {
			return err
		}
		d := postDelays[i]
		if se.RetryAfter > 0 {
			d = min(se.RetryAfter, maxRetryAfter)
		}
		if werr := a.o.Sleep(ctx, d); werr != nil {
			return err
		}
	}
}

// deliverOrQueue sends a report; a 413 splits it, a 400 drops it, and
// anything retryable (and a 401) queues it under the round's time. It
// reports whether something was accepted.
func (a *Agent) deliverOrQueue(ctx context.Context, t time.Time, req *otlp.ExportMetricsServiceRequest, retry bool) (bool, error) {
	if req.Points() == 0 {
		return false, nil
	}
	body, err := otlp.Encode(req)
	if err != nil {
		return false, err
	}
	err = a.post(ctx, body, retry)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, errDropped):
		a.log.Warn("the central server refused a report as malformed (400); dropped", "points", req.Points())
		return false, nil
	case errors.Is(err, errTooLarge):
		parts := otlp.Split(req)
		if parts == nil {
			a.log.Warn("a single datapoint is too large for the central server (413); dropped")
			return false, nil
		}
		any := false
		var first error
		for i, p := range parts {
			ok, perr := a.deliverOrQueue(ctx, t.Add(time.Duration(i)), p, retry)
			any = any || ok
			if perr != nil && first == nil {
				first = perr
			}
		}
		return any, first
	}
	if qerr := a.queue.Push(t, body, a.o.Now()); qerr != nil {
		a.log.Error("cannot queue a report", "err", qerr)
	}
	return false, err
}

// flush sends the queue oldest first, then says so with POST flushed.
func (a *Agent) flush(ctx context.Context) error {
	if _, err := a.queue.Prune(a.o.Now()); err != nil {
		a.log.Error("cannot prune the queue", "err", err)
	}
	es, err := a.queue.Entries()
	if err != nil || len(es) == 0 {
		return err
	}
	sent := 0
	var ferr error
	for _, e := range es {
		body, err := a.queue.Get(e)
		if err != nil {
			_ = a.queue.Remove(e)
			continue
		}
		err = a.post(ctx, body, false)
		if errors.Is(err, errTooLarge) {
			req, derr := otlp.Decode(body)
			_ = a.queue.Remove(e)
			if derr != nil {
				continue
			}
			ok, perr := a.deliverOrQueue(ctx, e.Time, req, false)
			if ok {
				sent++
			}
			if perr != nil {
				ferr = perr
				break
			}
			continue
		}
		if err == nil {
			sent++
		} else if !errors.Is(err, errDropped) {
			ferr = err
			break
		}
		_ = a.queue.Remove(e)
	}
	if sent > 0 {
		a.log.Info("flushed queued rounds", "rounds", sent, "left", a.queue.Len())
		if err := a.client.Flushed(ctx); err != nil {
			if errors.Is(err, central.ErrUnauthorized) {
				return err
			}
			a.log.Warn("cannot say the queue was flushed", "err", err)
		}
	}
	return ferr
}

// logRound logs a round: at info when what failed, or the delivery,
// changed since the last round, or hourly; else at debug. Steady state is
// one line an hour.
func (a *Agent) logRound(rd round.Round, groups []round.Group, err error) {
	var fails []string
	for _, x := range rd.Control {
		if !x.OK() {
			fails = append(fails, "control/"+x.Family+"="+x.Result)
		}
	}
	for _, x := range rd.Results {
		if !x.Success() {
			fails = append(fails, fmt.Sprintf("%s/%s/%s/%s=%s", x.Target, x.Address, x.Family, x.Check, x.Result))
		}
	}
	sort.Strings(fails)
	var isps []string
	for _, g := range groups {
		isps = append(isps, g.ISP.Name)
	}
	delivery := "sent"
	if err != nil {
		delivery = "queued"
	}
	sig := strings.Join(fails, " ") + "|" + delivery + "|" + strings.Join(isps, ",")
	now := a.o.Now()
	attrs := []any{"checks", len(rd.Results), "failed", rd.Failed(), "control", rd.ControlOK(),
		"isp", strings.Join(isps, ","), "took", rd.Duration.Round(time.Millisecond), "bytes", rd.Bytes,
		"report", delivery}
	if err != nil {
		attrs = append(attrs, "err", err.Error(), "queued", a.queue.Len())
	}
	if len(fails) > 0 && len(fails) <= 8 {
		attrs = append(attrs, "failures", strings.Join(fails, " "))
	}
	a.mu.Lock()
	changed := sig != a.lastSig || now.Sub(a.lastInfo) >= time.Hour
	if changed {
		a.lastSig, a.lastInfo = sig, now
	}
	a.mu.Unlock()
	if changed {
		a.log.Info("round", attrs...)
	} else {
		a.log.Debug("round", attrs...)
	}
}
