// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package satellite

import (
	"encoding/json"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/elpan-panel/elpan-observability-satellite/budget"
	"github.com/elpan-panel/elpan-observability-satellite/otlp"
	"github.com/elpan-panel/elpan-observability-satellite/round"
	"github.com/elpan-panel/elpan-observability-satellite/state"
)

func metricPoints(b *otlp.ExportMetricsServiceRequest) map[string]int {
	out := map[string]int{}
	for _, rm := range b.ResourceMetrics {
		for _, sm := range rm.ScopeMetrics {
			for _, m := range sm.Metrics {
				out[m.Name] += len(m.Gauge.DataPoints)
			}
		}
	}
	return out
}

func TestNoRoundsOnAnUnsynchronisedClock(t *testing.T) {
	h := newHarness(t)
	approved(h)
	h.p.clock = func() (bool, bool) { return false, false } // seccomp: cannot tell
	h.c.dateSkew = 10 * time.Minute
	h.onSleep = func(n int, d time.Duration) bool {
		h.c.mu.Lock()
		defer h.c.mu.Unlock()
		if n == 3 {
			if len(h.c.bodies) != 0 {
				t.Errorf("probed on a clock 10 minutes off")
			}
			h.c.dateSkew = 20 * time.Second // within two minutes now
			h.a.clockPoll = time.Time{}     // ask again at once
		}
		return len(h.c.bodies) == 0
	}
	h.start()
	if len(h.c.bodies) != 1 {
		t.Fatalf("%d reports", len(h.c.bodies))
	}
	logs := h.logs.String()
	if strings.Count(logs, "waiting for the clock") != 1 || strings.Count(logs, "clock synchronised") != 1 ||
		!strings.Contains(logs, "source=\"central server's Date\"") {
		t.Fatalf("clock logs:\n%s", logs)
	}
	// The config was fetched meanwhile.
	if !strings.Contains(strings.Join(h.c.events, ","), "config,config") {
		t.Fatalf("events %v", h.c.events)
	}
}

func TestKernelClockIsEnough(t *testing.T) {
	h := newHarness(t)
	approved(h)
	h.c.dateSkew = time.Hour // ignored: the kernel says synchronised
	h.onSleep = func(int, time.Duration) bool { return false }
	h.start()
	if len(h.c.bodies) != 1 || !strings.Contains(h.logs.String(), "source=kernel") {
		t.Fatalf("%d reports\n%s", len(h.c.bodies), h.logs.String())
	}
}

func TestMeteredBudgetCutOff(t *testing.T) {
	h := newHarness(t)
	approved(h)
	h.c.cfg.Network.Type = "mobile"
	h.c.netType = "mobile"
	h.c.cfg.Satellite.MeteredBudgetBytes = 1 // spent by the first round
	rounds := 0
	h.onSleep = func(n int, d time.Duration) bool {
		if d >= 10*time.Minute { // the metered interval: a round finished
			rounds++
		}
		return rounds < 3
	}
	h.start()
	if len(h.c.bodies) != 3 {
		t.Fatalf("%d reports; events %v", len(h.c.bodies), h.c.events)
	}
	for i, b := range h.c.bodies {
		pts := metricPoints(b)
		if pts["elpan.reach.success"] != 0 || pts["elpan.satellite.control.success"] != 1 || pts["elpan.satellite.data"] != 1 {
			t.Fatalf("report %d checked targets on a spent budget: %v", i, pts)
		}
	}
	if !strings.Contains(h.logs.String(), "budget is spent") {
		t.Fatal("not told the budget is spent")
	}
	var u budget.Usage
	b, err := h.store.Read(state.FileUsage)
	if err != nil || json.Unmarshal(b, &u) != nil || u.Used < 1000 || u.Month != budget.Month(time.Now()) {
		t.Fatalf("usage %s %v", b, err)
	}
	// The second round's data includes the first report's POST: more than
	// the control's own few hundred bytes.
	if d := dataOf(h.c.bodies[1]); d < 1000 {
		t.Fatalf("data %d: the central server's bytes are not counted", d)
	}
}

func dataOf(b *otlp.ExportMetricsServiceRequest) int64 {
	for _, rm := range b.ResourceMetrics {
		for _, sm := range rm.ScopeMetrics {
			for _, m := range sm.Metrics {
				if m.Name == "elpan.satellite.data" {
					var n int64
					_ = json.Unmarshal([]byte(*m.Gauge.DataPoints[0].AsInt), &n)
					return n
				}
			}
		}
	}
	return -1
}

func TestUnmeteredBudgetIsIgnored(t *testing.T) {
	h := newHarness(t)
	approved(h)
	h.c.cfg.Satellite.MeteredBudgetBytes = 1 // fixed line: no limit applies
	h.onSleep = func(int, time.Duration) bool { return false }
	h.start()
	if pts := metricPoints(h.c.bodies[0]); pts["elpan.reach.success"] != 1 {
		t.Fatalf("%v", pts)
	}
	if _, err := h.store.Read(state.FileUsage); err == nil {
		t.Fatal("unmetered bytes counted against the budget")
	}
}

func TestBusyRound(t *testing.T) {
	h := newHarness(t)
	approved(h)
	h.p.load = 1.6*float64(runtime.NumCPU()) + 0.1
	h.onSleep = func(int, time.Duration) bool { return false }
	h.start()
	pts := metricPoints(h.c.bodies[0])
	if pts["elpan.reach.duration"] != 0 || pts["elpan.reach.success"] != 1 || pts["elpan.satellite.load"] != 1 {
		t.Fatalf("busy round: %v", pts)
	}
}

func TestRunTargetsCountsPerTarget(t *testing.T) {
	h := newHarness(t)
	h.c.cfg.Targets = append(h.c.cfg.Targets, h.c.cfg.Targets[0])
	h.c.cfg.Targets[1].Server = "second"
	approved(h)
	h.onSleep = func(int, time.Duration) bool { return false }
	h.start()
	rd := h.a.runner.RunTargets(t.Context(), &h.c.cfg, []int{1})
	if len(rd.Results) != 1 || rd.Results[0].Server != "second" {
		t.Fatalf("%+v", rd.Results)
	}
	if rd.TargetBytes[1] <= 0 || rd.ControlBytes <= 0 || rd.Bytes != rd.TargetBytes[1]+rd.ControlBytes {
		t.Fatalf("bytes: total %d control %d target %v", rd.Bytes, rd.ControlBytes, rd.TargetBytes)
	}
	if n := round.CheckCount(h.c.cfg.Targets[0]); n != 1 {
		t.Fatalf("check count %d", n)
	}
}
