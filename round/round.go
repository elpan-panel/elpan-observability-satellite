// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

// Package round runs a round (the control, then every target's checks) and
// files each probe under the ISP it left by (reachability plan §3.8).
package round

import (
	"context"
	"net/netip"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/elpan-panel/elpan-observability-satellite/platform"
	"github.com/elpan-panel/elpan-observability-satellite/probe"
	"github.com/elpan-panel/elpan-observability-satellite/protocol"
)

// DefaultConcurrency is how many checks run at once: 2, or 1 on a single
// core, where checks running together would wait for each other's CPU and
// show it as network time (§3.6).
func DefaultConcurrency() int {
	if runtime.NumCPU() == 1 {
		return 1
	}
	return 2
}

// Runner runs rounds.
type Runner struct {
	Prober      *probe.Prober
	Concurrency int
}

// Round is what one round saw.
type Round struct {
	Start    time.Time
	Duration time.Duration
	// Bytes is what the round's probes moved; ControlBytes the control's
	// part and TargetBytes each checked target's, by index in the config.
	Bytes        int64
	ControlBytes int64
	TargetBytes  map[int]int64
	Control      []probe.Result
	Results      []probe.Result
}

// ControlOK reports whether the control answered in some family.
func (r Round) ControlOK() bool {
	for _, c := range r.Control {
		if c.OK() {
			return true
		}
	}
	return false
}

// AnyTargetOK reports whether any target check got a real answer
// (no_family does not count).
func (r Round) AnyTargetOK() bool {
	for _, c := range r.Results {
		if c.OK() {
			return true
		}
	}
	return false
}

// Offline reports whether the round saw nothing at all: the control and
// every target failed (§3.9). Such a round is not reported or queued.
func (r Round) Offline() bool { return !r.ControlOK() && !r.AnyTargetOK() }

// Failed counts the target checks that did not succeed.
func (r Round) Failed() int {
	n := 0
	for _, c := range r.Results {
		if !c.Success() {
			n++
		}
	}
	return n
}

// Run runs a round against a config: the control first, then the targets.
func (rn *Runner) Run(ctx context.Context, cfg *protocol.Config) Round {
	return rn.RunTargets(ctx, cfg, nil)
}

// RunTargets runs a round that checks only the targets at the given
// indexes (nil: all of them), after the control.
func (rn *Runner) RunTargets(ctx context.Context, cfg *protocol.Config, sel []int) Round {
	start := time.Now()
	var n, nc atomic.Int64
	ctx = platform.WithCounter(ctx, &n)
	rd := Round{Start: start, TargetBytes: map[int]int64{}}
	if cfg.Control.URL != "" {
		rd.Control = rn.Prober.Control(platform.WithCounter(ctx, &nc), cfg.Control.URL)
	}
	if sel == nil {
		sel = make([]int, len(cfg.Targets))
		for i := range sel {
			sel[i] = i
		}
	}
	type unit struct {
		target int
		job    Job
	}
	var units []unit
	counts := make([]atomic.Int64, len(cfg.Targets))
	for _, ti := range sel {
		if ti < 0 || ti >= len(cfg.Targets) {
			continue
		}
		for _, j := range targetJobs(rn.Prober, cfg.Targets[ti]) {
			units = append(units, unit{ti, j})
		}
	}
	out := make([][]probe.Result, len(units))
	conc := rn.Concurrency
	if conc <= 0 {
		conc = DefaultConcurrency()
	}
	sem := make(chan struct{}, conc)
	var wg sync.WaitGroup
	for i, u := range units {
		if ctx.Err() != nil {
			break
		}
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-sem; wg.Done() }()
			out[i] = u.job(platform.WithCounter(ctx, &counts[u.target]))
		}()
	}
	wg.Wait()
	for _, rs := range out {
		rd.Results = append(rd.Results, rs...)
	}
	for _, ti := range sel {
		if ti >= 0 && ti < len(counts) {
			rd.TargetBytes[ti] = counts[ti].Load()
		}
	}
	rd.Duration = time.Since(start)
	rd.Bytes = n.Load()
	rd.ControlBytes = nc.Load()
	return rd
}

// ControlOnly checks only the control: what an offline satellite does, and
// a metered one whose month's budget is spent.
func (rn *Runner) ControlOnly(ctx context.Context, cfg *protocol.Config) Round {
	return rn.RunTargets(ctx, cfg, []int{})
}

// Job is one unit of a round's work.
type Job func(ctx context.Context) []probe.Result

// Jobs expands targets into the round's checks, in a stable order. Checks
// the satellite does not know are skipped.
func Jobs(p *probe.Prober, targets []protocol.Target) []Job {
	var jobs []Job
	for _, t := range targets {
		jobs = append(jobs, targetJobs(p, t)...)
	}
	return jobs
}

// targetJobs is one target's checks.
func targetJobs(p *probe.Prober, t protocol.Target) []Job {
	var jobs []Job
	{
		reg := probe.ParseAddresses(t.Addresses)
		var fams []string
		seen := map[string]bool{}
		for _, a := range reg {
			if f := probe.FamilyOf(a); !seen[f] {
				seen[f] = true
				fams = append(fams, f)
			}
		}
		if len(fams) == 0 {
			fams = []string{protocol.FamilyIPv4, protocol.FamilyIPv6}
		}
		for _, check := range t.Checks {
			switch {
			case check == protocol.CheckDNS:
				jobs = append(jobs, func(ctx context.Context) []probe.Result {
					return p.DNS(ctx, t.Server, t.Name, reg)
				})
			case check == protocol.CheckHTTPS || check == protocol.CheckHTTP:
				for _, a := range reg {
					jobs = append(jobs, func(ctx context.Context) []probe.Result {
						return []probe.Result{p.Ping(ctx, t.Server, t.Name, a, check)}
					})
				}
			case check == protocol.CheckSite:
				own := "https://" + t.Name + protocol.PingPath
				jobs = append(jobs, func(ctx context.Context) []probe.Result {
					return p.Site(ctx, t.Server, own, fams, true)
				})
				for _, s := range t.Sites {
					jobs = append(jobs, func(ctx context.Context) []probe.Result {
						return p.Site(ctx, t.Server, s, fams, false)
					})
				}
			case check == protocol.CheckH3:
				for _, a := range reg {
					jobs = append(jobs, func(ctx context.Context) []probe.Result {
						return []probe.Result{p.H3(ctx, t.Server, t.Name, a)}
					})
				}
			case check == protocol.CheckICMP:
				for _, a := range reg {
					jobs = append(jobs, func(ctx context.Context) []probe.Result {
						if r, ok := p.ICMP(ctx, t.Server, t.Name, a); ok {
							return []probe.Result{r}
						}
						return nil // not allowed here: not reported
					})
				}
			case strings.HasPrefix(check, protocol.CheckTCPPrefix):
				port, err := strconv.Atoi(strings.TrimPrefix(check, protocol.CheckTCPPrefix))
				if err != nil || port < 1 || port > 65535 {
					continue
				}
				for _, a := range reg {
					jobs = append(jobs, func(ctx context.Context) []probe.Result {
						return []probe.Result{p.TCP(ctx, t.Server, t.Name, a, port)}
					})
				}
			}
		}
	}
	return jobs
}

// Yous lists the distinct public addresses the round's successful pings
// left from, control first.
func (r Round) Yous() []netip.Addr {
	var out []netip.Addr
	seen := map[netip.Addr]bool{}
	for _, rs := range [][]probe.Result{r.Control, r.Results} {
		for _, x := range rs {
			if x.OK() && x.You.IsValid() && !seen[x.You] {
				seen[x.You] = true
				out = append(out, x.You)
			}
		}
	}
	return out
}

// CheckCount is how many probe jobs a target's checks make (dns once,
// the others once per address): what a target costs, roughly, before it
// has been measured.
func CheckCount(t protocol.Target) int { return len(targetJobs(&probe.Prober{}, t)) }
