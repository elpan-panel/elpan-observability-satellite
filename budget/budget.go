// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

// Package budget keeps a metered satellite under its monthly data budget
// (satellite protocol, metered_budget_bytes): the control every round, the
// targets in rotation, as many per round as the rest of the month allows,
// and only the control once the month's budget is spent.
package budget

import (
	"math"
	"time"
)

// DefaultCheckBytes is the first estimate of what one check on one address
// costs before it has been measured: mostly a TLS handshake's certificate
// chain (reachability plan §3.4, 5–6 KB per address).
const DefaultCheckBytes = 6000

// Usage is the month's count, kept in the state directory.
type Usage struct {
	Month string `json:"month"` // "2006-01", UTC
	Used  int64  `json:"used"`  // bytes moved this month while metered
}

// Month names the calendar month (UTC) of t.
func Month(t time.Time) string { return t.UTC().Format("2006-01") }

// monthEnd is the start of the month after t's.
func monthEnd(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month()+1, 1, 0, 0, 0, 0, time.UTC)
}

// Item is a target as the planner sees it.
type Item struct {
	Key      string // stable across rounds: the server and the name
	Estimate int64  // bytes, before it has been measured
}

// Planner decides which targets each metered round checks. The zero value
// is ready; Usage is loaded into it.
type Planner struct {
	Usage Usage

	next     int
	credit   float64
	control  float64            // what the control costs a round, measured
	overhead float64            // what the rest costs a round (the central server)
	cost     map[string]float64 // what each target costs, measured
}

func (p *Planner) roll(now time.Time) {
	if m := Month(now); p.Usage.Month != m {
		p.Usage = Usage{Month: m}
		p.credit = 0
	}
}

// Add counts bytes moved while metered.
func (p *Planner) Add(now time.Time, n int64) {
	p.roll(now)
	p.Usage.Used += n
}

// Spent reports whether the month's budget is used up.
func (p *Planner) Spent(now time.Time, budget int64) bool {
	p.roll(now)
	return budget > 0 && p.Usage.Used >= budget
}

// Allowance is what one round may spend: what is left of the month's
// budget over the rounds left in it.
func (p *Planner) Allowance(now time.Time, budget int64, interval time.Duration) float64 {
	p.roll(now)
	left := budget - p.Usage.Used
	if left <= 0 {
		return 0
	}
	rounds := math.Max(1, float64(monthEnd(now).Sub(now))/float64(max(interval, time.Second)))
	return float64(left) / rounds
}

func (p *Planner) estimate(it Item) float64 {
	if c, ok := p.cost[it.Key]; ok {
		return c
	}
	if it.Estimate > 0 {
		return float64(it.Estimate)
	}
	return DefaultCheckBytes
}

// Plan returns the indexes of the targets to check this round, in
// rotation. budget 0 means no limit: all of them. A spent budget means
// none (the control only).
func (p *Planner) Plan(now time.Time, budget int64, interval time.Duration, items []Item) []int {
	if budget <= 0 {
		all := make([]int, len(items))
		for i := range all {
			all[i] = i
		}
		return all
	}
	if p.Spent(now, budget) || len(items) == 0 {
		return nil
	}
	allow := p.Allowance(now, budget, interval)
	ctrl := p.control
	if ctrl == 0 {
		ctrl = DefaultCheckBytes
	}
	most := 0.0
	for _, it := range items {
		most = math.Max(most, p.estimate(it))
	}
	// Credit carries over, so a target dearer than one round's allowance
	// is still checked every few rounds; it is capped so that a quiet
	// stretch does not turn into a burst.
	p.credit = math.Min(p.credit+allow, allow+most) - ctrl - p.overhead
	if p.next >= len(items) {
		p.next = 0
	}
	var sel []int
	for n := 0; n < len(items); n++ {
		i := (p.next + n) % len(items)
		c := p.estimate(items[i])
		if p.credit < c {
			break
		}
		p.credit -= c
		sel = append(sel, i)
	}
	if len(sel) > 0 {
		p.next = (sel[len(sel)-1] + 1) % len(items)
	}
	// Whatever this round leaves stays as credit; what the control and the
	// overhead were short of is owed by the next rounds.
	return sel
}

func ema(old, v float64) float64 {
	if old == 0 {
		return v
	}
	return 0.7*old + 0.3*v
}

// Observe learns from a round what the control, each checked target and
// the rest (the central server) cost.
func (p *Planner) Observe(control int64, targets map[string]int64, overhead int64) {
	if control > 0 {
		p.control = ema(p.control, float64(control))
	}
	p.overhead = ema(p.overhead, float64(overhead))
	if p.cost == nil {
		p.cost = map[string]float64{}
	}
	for k, v := range targets {
		if v > 0 {
			p.cost[k] = ema(p.cost[k], float64(v))
		}
	}
}
