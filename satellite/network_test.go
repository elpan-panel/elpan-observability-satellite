// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package satellite

import (
	"strings"
	"testing"
	"time"

	"github.com/elpan-panel/elpan-observability-satellite/otlp"
)

func ispsOf(b *otlp.ExportMetricsServiceRequest) []string {
	var out []string
	for _, rm := range b.ResourceMetrics {
		for _, kv := range rm.Resource.Attributes {
			if kv.Key == "elpan.net.isp" {
				out = append(out, *kv.Value.StringValue)
			}
		}
	}
	return out
}

func TestLookupRetriedOnAFreshConnection(t *testing.T) {
	h := newHarness(t)
	approved(h)
	h.c.netFail = 1
	h.onSleep = func(int, time.Duration) bool { return false }
	h.start()
	if h.c.lookups != 2 {
		t.Fatalf("%d lookups; events %v", h.c.lookups, h.c.events)
	}
	if got := strings.Join(ispsOf(h.c.bodies[0]), ","); got != "Example Fiber" {
		t.Fatalf("the round is filed under %s", got)
	}
	if strings.Contains(h.logs.String(), "network lookup failed:") {
		t.Fatal("a lookup that the retry saved was logged as failed")
	}
}

func TestLookupThatKeepsFailing(t *testing.T) {
	h := newHarness(t)
	approved(h)
	h.c.netFail = 100
	h.onSleep = func(n int, d time.Duration) bool { return len(h.c.bodies) < 2 }
	h.start()
	if got := strings.Join(ispsOf(h.c.bodies[0]), ","); got != "unknown" {
		t.Fatalf("filed under %s", got)
	}
	if n := strings.Count(h.logs.String(), "level=INFO msg=\"network lookup failed:"); n != 1 {
		t.Fatalf("logged at info %d times:\n%s", n, h.logs.String())
	}
	// Each round tried twice.
	if h.c.lookups != 4 {
		t.Fatalf("%d lookups for two rounds", h.c.lookups)
	}
}

// remoteOf is the client address of the last request to path before the
// i-th request.
func remoteBefore(rs []string, i int, path string) string {
	for j := i - 1; j >= 0; j-- {
		if p, addr, _ := strings.Cut(rs[j], " "); p == path {
			return addr
		}
	}
	return ""
}

func TestNetworkChangeDropsPooledConnections(t *testing.T) {
	h := newHarness(t)
	approved(h)
	var before int
	h.onSleep = func(n int, d time.Duration) bool {
		if n == 1 {
			h.c.mu.Lock()
			before = len(h.c.remotes)
			h.c.mu.Unlock()
			h.p.mu.Lock()
			h.p.fp = "net-b" // a failover: the local network changed
			h.p.mu.Unlock()
		}
		return n < 2
	}
	h.start()
	// The first request after the change is the config fetch, on a new
	// connection, not the one the first round's report used.
	first := h.c.remotes[before]
	if !strings.HasPrefix(first, "config ") {
		t.Fatalf("after the change: %v", h.c.remotes[before:])
	}
	_, addr, _ := strings.Cut(first, " ")
	if addr == remoteBefore(h.c.remotes, before, "metrics") {
		t.Fatalf("the config went over the old network's connection %s", addr)
	}
}

func TestOfflineSpanDropsPooledConnections(t *testing.T) {
	h := newHarness(t)
	approved(h)
	h.ctl.set(false)
	h.tgt.set(false)
	offline := 0
	h.onSleep = func(n int, d time.Duration) bool {
		h.c.mu.Lock()
		got := len(h.c.bodies)
		h.c.mu.Unlock()
		if got > 0 {
			return false
		}
		if d >= 30*time.Second && d <= 2*time.Minute {
			if offline++; offline == 2 {
				h.ctl.set(true)
				h.tgt.set(true)
			}
		}
		return true
	}
	h.start()
	// The start's config fetch, then (after the span) the network lookup on
	// a new connection.
	var cfg, after string
	for _, r := range h.c.remotes {
		p, addr, _ := strings.Cut(r, " ")
		if p == "config" && cfg == "" {
			cfg = addr
		}
		if p == "network" && after == "" {
			after = addr
		}
	}
	if cfg == "" || after == "" || cfg == after {
		t.Fatalf("requests %v", h.c.remotes)
	}
}
