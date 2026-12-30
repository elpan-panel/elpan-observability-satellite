// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package satellite

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/elpan-panel/elpan-observability-satellite/protocol"
	"github.com/elpan-panel/elpan-observability-satellite/round"
)

// The Android app registers on the default network with Register, then
// runs one agent per network and shows each one's last round (OnRound).
func TestRegisterThenOnRound(t *testing.T) {
	h := newHarness(t)
	h.c.register = []func(http.ResponseWriter, protocol.RegisterRequest){
		answer(200, `{"state":"pending","poll":1}`),
		answer(200, `{"state":"approved","id":"lab-sat-01"}`),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var rounds []round.Round
	var groups [][]round.Group
	var errs []error
	opts := Options{
		Endpoint: h.c.srv.URL, Kind: protocol.KindAndroid, Version: "0.1.0-test",
		Store: h.store, Platform: h.p, Concurrency: 1, CheckTimeout: 2 * time.Second,
		Logger: newTestLogger(&h.logs),
		Sleep: func(ctx context.Context, d time.Duration) error {
			if d >= 30*time.Second && len(rounds) > 0 {
				cancel() // the interval after the first round
			}
			return ctx.Err()
		},
		Jitter: func() float64 { return 0.5 },
		OnRound: func(rd round.Round, g []round.Group, err error) {
			rounds = append(rounds, rd)
			groups = append(groups, g)
			errs = append(errs, err)
		},
	}
	reg, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(ctx); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if !reg.Approved() || len(h.c.regReqs) != 2 {
		t.Fatalf("approved %v after %d requests", reg.Approved(), len(h.c.regReqs))
	}
	if d := reg.Identity().Device; d[:len("android-")] != "android-" {
		t.Errorf("device id %q", d)
	}
	if len(h.c.bodies) != 0 || len(rounds) != 0 {
		t.Fatal("Register measures nothing")
	}

	// A second agent on the same store is approved already and only measures.
	a, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	if a.Identity() != reg.Identity() {
		t.Fatal("the agents share one identity")
	}
	if err := a.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if len(h.c.regReqs) != 2 {
		t.Errorf("the approved agent registered again (%d requests)", len(h.c.regReqs))
	}
	if len(rounds) != 1 || errs[0] != nil {
		t.Fatalf("OnRound: %d rounds, errs %v", len(rounds), errs)
	}
	if len(groups[0]) == 0 || groups[0][0].ISP.Name != "Example Fiber" {
		t.Errorf("groups %+v", groups[0])
	}
	if !rounds[0].ControlOK() || len(h.c.bodies) != 1 {
		t.Errorf("control ok %v, %d reports", rounds[0].ControlOK(), len(h.c.bodies))
	}
}
