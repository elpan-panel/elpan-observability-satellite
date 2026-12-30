// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package budget

import (
	"fmt"
	"testing"
	"time"
)

func items(n int) []Item {
	out := make([]Item, n)
	for i := range out {
		out[i] = Item{Key: fmt.Sprintf("t%d", i), Estimate: 24000}
	}
	return out
}

var t0 = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)

func TestNoLimit(t *testing.T) {
	var p Planner
	if sel := p.Plan(t0, 0, time.Minute, items(5)); len(sel) != 5 {
		t.Fatalf("%v", sel)
	}
}

// simulate runs a month of rounds, each target costing what it is
// estimated at, the control 6 KB and the report 2 KB.
func simulate(t *testing.T, budget int64, interval time.Duration, n int) (p *Planner, checked []int, rounds int) {
	p = &Planner{}
	its := items(n)
	checked = make([]int, n)
	for now := t0; Month(now) == "2026-10"; now = now.Add(interval) {
		sel := p.Plan(now, budget, interval, its)
		per := map[string]int64{}
		used := int64(6000 + 2000)
		for _, i := range sel {
			checked[i]++
			per[its[i].Key] = its[i].Estimate
			used += its[i].Estimate
		}
		p.Observe(6000, per, 2000)
		p.Add(now, used)
		rounds++
	}
	return p, checked, rounds
}

func TestRotationStaysUnderBudget(t *testing.T) {
	// 10 targets at 24 KB, every 15 min: unbudgeted ~710 MB a month.
	const budget = 100 << 20
	p, checked, rounds := simulate(t, budget, 15*time.Minute, 10)
	if p.Usage.Used > budget {
		t.Fatalf("used %d of %d", p.Usage.Used, budget)
	}
	if p.Usage.Used < budget*8/10 {
		t.Fatalf("used only %d of %d: the budget is wasted", p.Usage.Used, budget)
	}
	min, max := checked[0], checked[0]
	for _, c := range checked {
		min, max = minInt(min, c), maxInt(max, c)
	}
	if min == 0 || max-min > 1 {
		t.Fatalf("rotation uneven: %v over %d rounds", checked, rounds)
	}
}

func TestRotationOrder(t *testing.T) {
	p := &Planner{}
	its := items(4)
	// An allowance of about one target a round: 0, 1, 2, 3, 0, ...
	budget := int64(float64(30000) * (float64(31*24*time.Hour) / float64(time.Minute)))
	var order []int
	now := t0
	for range 6 {
		sel := p.Plan(now, budget, time.Minute, its)
		order = append(order, sel...)
		p.Observe(6000, nil, 0)
		now = now.Add(time.Minute)
	}
	want := []int{0, 1, 2, 3, 0, 1}
	if fmt.Sprint(order[:6]) != fmt.Sprint(want) {
		t.Fatalf("order %v", order)
	}
}

func TestADearTargetIsStillChecked(t *testing.T) {
	// One round's allowance is less than the one target costs: it is
	// checked every few rounds, never skipped for good.
	p := &Planner{}
	its := []Item{{Key: "big", Estimate: 60000}}
	budget := int64(float64(30000) * (float64(31*24*time.Hour) / float64(time.Minute)))
	n := 0
	now := t0
	for range 20 {
		n += len(p.Plan(now, budget, time.Minute, its))
		p.Observe(6000, nil, 0)
		now = now.Add(time.Minute)
	}
	if n < 4 || n > 10 {
		t.Fatalf("checked %d times in 20 rounds", n)
	}
}

func TestCutOffAndMonthTurn(t *testing.T) {
	p := &Planner{}
	its := items(3)
	now := time.Date(2026, 10, 31, 23, 0, 0, 0, time.UTC)
	p.Add(now, 1000)
	if !p.Spent(now, 1000) {
		t.Fatal("not spent")
	}
	if sel := p.Plan(now, 1000, time.Minute, its); sel != nil {
		t.Fatalf("checked %v with the budget spent", sel)
	}
	next := time.Date(2026, 11, 1, 0, 0, 1, 0, time.UTC)
	if p.Spent(next, 1000) || p.Usage.Month != "2026-11" || p.Usage.Used != 0 {
		t.Fatalf("the month did not turn: %+v", p.Usage)
	}
}

func TestLearnsCosts(t *testing.T) {
	p := &Planner{}
	p.Observe(5000, map[string]int64{"a": 1000}, 0)
	p.Observe(5000, map[string]int64{"a": 2000}, 0)
	if c := p.estimate(Item{Key: "a", Estimate: 99999}); c != 1300 {
		t.Fatalf("cost %v", c)
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
