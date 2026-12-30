// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package central

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/elpan-panel/elpan-observability-satellite/protocol"
)

func client(t *testing.T, h http.HandlerFunc) *Client {
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return &Client{Endpoint: s.URL + "/", HTTP: s.Client(), User: "sat", Password: "pw"}
}

func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC)
	if d := RetryAfter("7", now); d != 7*time.Second {
		t.Fatal(d)
	}
	if d := RetryAfter(now.Add(time.Minute).Format(http.TimeFormat), now); d != time.Minute {
		t.Fatal(d)
	}
	if d := RetryAfter("soon", now); d != 0 {
		t.Fatal(d)
	}
}

func TestRegisterAnswers(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		code  int
		body  string
		hdr   string
		state string
		isErr bool
		retry time.Duration
	}{
		{200, `{"state":"pending","poll":60}`, "", "pending", false, 0},
		{200, `{"state":"approved","id":"sin-home-01"}`, "", "approved", false, 0},
		{200, `{"state":"approved","id":"Bad Id"}`, "", "", true, 0},
		{200, `{"state":"rejected","poll":3600}`, "", "rejected", false, 0},
		{403, `{"state":"closed"}`, "3600", "closed", false, time.Hour},
		{400, `{"error":"pairing must be XXXX-XXXX"}`, "", "", true, 0},
		{429, ``, "60", "", true, time.Minute},
	}
	for _, c := range cases {
		cl := client(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/satellite/v1/register" || r.Method != "POST" {
				t.Errorf("%s %s", r.Method, r.URL.Path)
			}
			if _, _, ok := r.BasicAuth(); ok {
				t.Error("registration carries a credential")
			}
			if c.hdr != "" {
				w.Header().Set("Retry-After", c.hdr)
			}
			w.WriteHeader(c.code)
			w.Write([]byte(c.body))
		})
		res, err := cl.Register(ctx, protocol.RegisterRequest{Device: "oci-x"})
		if (err != nil) != c.isErr || (err == nil && res.Response.State != c.state) || res.RetryAfter != c.retry {
			t.Fatalf("%d %s: %+v %v", c.code, c.body, res, err)
		}
	}
}

func TestAuthenticatedCalls(t *testing.T) {
	ctx := context.Background()
	code := 401
	cl := client(t, func(w http.ResponseWriter, r *http.Request) {
		if u, p, _ := r.BasicAuth(); u != "sat" || p != "pw" {
			t.Errorf("auth %q %q", u, p)
		}
		w.WriteHeader(code)
		if code == 200 && r.URL.Path == "/satellite/v1/network" {
			w.Write([]byte(`{"networks":[]}`))
		}
	})
	if _, err := cl.Config(ctx); !errors.Is(err, ErrUnauthorized) {
		t.Fatal(err)
	}
	if _, err := cl.Metrics(ctx, []byte{}); !errors.Is(err, ErrUnauthorized) {
		t.Fatal(err)
	}
	for c, want := range map[int]MetricsOutcome{200: Accepted, 400: Rejected, 413: TooLarge} {
		code = c
		if out, err := cl.Metrics(ctx, []byte{}); err != nil || out != want {
			t.Fatalf("%d: %v %v", c, out, err)
		}
	}
	code = 503
	if _, err := cl.Metrics(ctx, []byte{}); !Retryable(err) {
		t.Fatalf("503 not retryable: %v", err)
	}
	code = 200
	if _, err := cl.Network(ctx, []netip.Addr{netip.MustParseAddr("192.0.2.1")}); err == nil {
		t.Fatal("an answer with the wrong number of networks was accepted")
	}
	if _, err := cl.Network(ctx, make([]netip.Addr, 65)); err == nil {
		t.Fatal("65 addresses were sent")
	}
}

func TestDateSkew(t *testing.T) {
	ahead := 10 * time.Minute
	cl := client(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", time.Now().Add(ahead).UTC().Format(http.TimeFormat))
		w.Write([]byte(`{"state":"pending","poll":60}`))
	})
	if _, _, ok := cl.DateSkew(); ok {
		t.Fatal("a skew before any answer")
	}
	if _, err := cl.Register(context.Background(), protocol.RegisterRequest{}); err != nil {
		t.Fatal(err)
	}
	skew, unc, ok := cl.DateSkew()
	if !ok || skew < ahead-2*time.Second || skew > ahead+time.Second || unc < time.Second {
		t.Fatalf("skew %v ± %v", skew, unc)
	}
}
