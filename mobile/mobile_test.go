// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package mobile

import (
	"bytes"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/elpan-panel/elpan-observability-satellite/probe"
	"github.com/elpan-panel/elpan-observability-satellite/protocol"
	"github.com/elpan-panel/elpan-observability-satellite/round"
	"github.com/elpan-panel/elpan-observability-satellite/state"
)

// xorSealer stands in for the Keystore: reversible, and visibly not the
// plaintext.
type xorSealer struct{ opened int }

func (x *xorSealer) Seal(b []byte) ([]byte, error) {
	out := make([]byte, len(b)+1)
	out[0] = 0x5a
	for i, c := range b {
		out[i+1] = c ^ 0x5a
	}
	return out, nil
}

func (x *xorSealer) Open(b []byte) ([]byte, error) {
	if len(b) == 0 || b[0] != 0x5a {
		return nil, errors.New("not ours")
	}
	x.opened++
	out := make([]byte, len(b)-1)
	for i, c := range b[1:] {
		out[i] = c ^ 0x5a
	}
	return out, nil
}

func TestSecretSealedAtRest(t *testing.T) {
	dir := t.TempDir()
	ds, err := state.OpenDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	sl := &xorSealer{}
	st := sealedStore{Store: ds, s: sl}
	id, err := state.LoadIdentity(st, "", protocol.KindAndroid)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(id.Device, "android-") || len(id.Device) != len("android-")+26 {
		t.Errorf("device id %q", id.Device)
	}
	raw, err := ds.Read(state.FileSecret)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(raw, []byte(sealPrefix)) || bytes.Contains(raw, []byte(id.Secret)) {
		t.Fatalf("the secret is not sealed at rest: %q", raw)
	}
	again, err := state.LoadIdentity(st, "", protocol.KindAndroid)
	if err != nil {
		t.Fatal(err)
	}
	if again.Secret != id.Secret || again.Device != id.Device || again.Pairing() != id.Pairing() {
		t.Error("the identity does not survive a restart")
	}
	if sl.opened == 0 {
		t.Error("the secret was read without opening it")
	}
	// Without the key (another phone, the plain directory) it cannot be read.
	if _, err := state.LoadIdentity(sealedStore{Store: ds, s: &brokenSealer{}}, "", protocol.KindAndroid); err == nil {
		t.Error("a secret sealed by another key opened")
	}
	// A plaintext secret is not taken.
	_ = ds.Write(state.FileSecret, []byte(id.Secret+"\n"), state.ModeSecret)
	if _, err := st.Read(state.FileSecret); !errors.Is(err, errNotSealed) {
		t.Errorf("plaintext secret: %v", err)
	}
	// Other files are stored as they are.
	_ = st.Write("x.json", []byte("{}"), state.ModePublic)
	if b, _ := ds.Read("x.json"); string(b) != "{}" {
		t.Errorf("x.json = %q", b)
	}
}

type brokenSealer struct{}

func (brokenSealer) Seal(b []byte) ([]byte, error) { return nil, errors.New("no key") }
func (brokenSealer) Open(b []byte) ([]byte, error) { return nil, errors.New("no key") }

func TestNetStoreSharesTheIdentity(t *testing.T) {
	root := state.NewMemStore()
	cell := netStore{root: root, prefix: "cell"}
	wifi := netStore{root: root, prefix: "wifi"}
	_ = cell.Write(state.FileRegistration, []byte("reg"), state.ModeSecret)
	_ = cell.Write(state.FileConfig, []byte("cellcfg"), state.ModePublic)
	_ = wifi.Write(state.FileConfig, []byte("wificfg"), state.ModePublic)
	_ = cell.Write(state.DirQueue+"/1.json", []byte("q"), state.ModePublic)
	if b, _ := wifi.Read(state.FileRegistration); string(b) != "reg" {
		t.Error("the registration is shared")
	}
	if b, _ := root.Read("cell/" + state.FileConfig); string(b) != "cellcfg" {
		t.Error("the config is the network's own")
	}
	if b, _ := wifi.Read(state.FileConfig); string(b) != "wificfg" {
		t.Error("each network its own config")
	}
	if l, _ := cell.List(state.DirQueue); len(l) != 1 || l[0] != "1.json" {
		t.Errorf("cell queue %v", l)
	}
	if l, _ := wifi.List(state.DirQueue); len(l) != 0 {
		t.Errorf("wifi queue %v", l)
	}
	for _, f := range []string{state.FileDevice, state.FileSecret, state.FileHash} {
		if cell.name(f) != f {
			t.Errorf("%s is not shared", f)
		}
	}
}

func res(target, family, check, result string) probe.Result {
	return probe.Result{Server: "srv1", Target: target, Family: family, Check: check, Result: result}
}

func TestSummarize(t *testing.T) {
	t0 := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	you := netip.MustParseAddr("203.0.113.189")
	rd := round.Round{Start: t0, Duration: 3 * time.Second, Bytes: 9000,
		Control: []probe.Result{{Family: "ipv4", Check: probe.CheckControl, Result: protocol.ResultOK, You: you}},
		Results: []probe.Result{
			res("a.example", "ipv4", "https", protocol.ResultOK),
			res("a.example", "ipv6", "https", protocol.ResultNoFamily),
			res("b.example", "ipv4", "https", protocol.ResultTCPTimeout),
			res("b.example", "ipv4", "dns", protocol.ResultOK),
		}}
	groups := []round.Group{{ISP: round.ISP{ASN: 64511, Name: "Example Mobile", Type: "mobile"}, Primary: true}}
	var last lastFile
	summarize(&last, rd, groups, nil)
	if last.Round == nil || !last.Round.Delivered || last.Round.Checks != 4 || last.Round.Failed != 1 {
		t.Fatalf("round %+v", last.Round)
	}
	if len(last.Round.You) != 1 || last.Round.You[0] != "203.0.113.189" {
		t.Errorf("you %v", last.Round.You)
	}
	a, b := last.Targets["srv1|a.example"], last.Targets["srv1|b.example"]
	if a == nil || !a.OK || a.Checks != 2 {
		t.Errorf("a: %+v (no_family is a success)", a)
	}
	if b == nil || b.OK || len(b.Failed) != 1 || b.Failed[0] != "https/ipv4=tcp_timeout" {
		t.Errorf("b: %+v", b)
	}
	// A later round checking only a (metered rotation) keeps b's result.
	rd2 := round.Round{Start: t0.Add(15 * time.Minute), Results: []probe.Result{res("a.example", "ipv4", "https", protocol.ResultTCPReset)}}
	summarize(&last, rd2, groups, errors.New("queued"))
	if last.Targets["srv1|b.example"] != b {
		t.Error("a target not checked this round keeps its last result")
	}
	if last.Targets["srv1|a.example"].OK || last.Round.Delivered || last.Round.Error == "" {
		t.Error("the new round replaces a's result and says it was not delivered")
	}
	// A week later b is gone (left the config).
	rd3 := round.Round{Start: t0.Add(8 * 24 * time.Hour), Results: []probe.Result{res("a.example", "ipv4", "https", protocol.ResultOK)}}
	summarize(&last, rd3, groups, nil)
	if _, ok := last.Targets["srv1|b.example"]; ok {
		t.Error("a target unchecked for a week is dropped")
	}
}

func TestCheckEndpoint(t *testing.T) {
	for _, ok := range []string{"https://obs.example.net", "https://obs.example.net/", "https://obs.example.org:8443"} {
		if err := CheckEndpoint(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "obs.example.net", "http://obs.example.net", "https://", "https://x/y", "https://u:p@x", "https://x/?a=1"} {
		if CheckEndpoint(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	c, err := parseConfig(`{"endpoint":"https://obs.example.net/","dir":"/d"}`)
	if err != nil || c.Endpoint != "https://obs.example.net" {
		t.Errorf("config %+v %v (trailing slash trimmed)", c, err)
	}
	if _, err := parseConfig(`{"endpoint":"https://obs.example.net"}`); err == nil {
		t.Error("no dir")
	}
}

// nopHost is a Host that is never asked anything in these tests.
type nopHost struct{ xorSealer }

func (*nopHost) NetworkInfo(string) string   { return "{}" }
func (*nopHost) AcquireCellular(int64) int64 { return 0 }
func (*nopHost) ReleaseCellular()            {}
func (*nopHost) Log(int64, string)           {}

// A background job leaves the registrar the app started alone (it would
// otherwise stop it, and the approval would go unseen until the next job),
// and dedicated mode too.
func TestRunOnceLeavesARunningRegistrar(t *testing.T) {
	cfg := `{"endpoint":"https://obs.example.net","dir":"` + t.TempDir() + `"}`
	for _, mode := range []string{ModeRegistering, ModeDedicated} {
		done := make(chan struct{})
		cancelled := false
		runMu.Lock()
		cur = &running{mode: mode, cancel: func() { cancelled = true }, done: done}
		runMu.Unlock()
		got, err := RunOnce(&nopHost{}, cfg, 5)
		if err != nil || !strings.Contains(got, "skipped") {
			t.Errorf("%s: RunOnce = %q, %v", mode, got, err)
		}
		if cancelled || Running() != mode {
			t.Errorf("%s: RunOnce stopped what ran", mode)
		}
		runMu.Lock()
		cur = nil
		runMu.Unlock()
		close(done)
	}
}

func TestUpdateURLFromTheConfig(t *testing.T) {
	root := state.NewMemStore()
	if u := updateURL(root); u != "" {
		t.Errorf("no config: %q", u)
	}
	cfg := func(net, js string) {
		_ = root.Write(net+"/"+state.FileConfig, []byte(js), state.ModePublic)
	}
	cfg("wifi", `{"satellite":{"id":"x"},"control":{"url":"https://obs.example.net/.well-known/elpan/ping"},"targets":[]}`)
	if u := updateURL(root); u != "" {
		t.Errorf("a config without updates: %q (no check)", u)
	}
	cfg("cell", `{"satellite":{"id":"x"},"control":{"url":""},"targets":[],"updates":{"android":"http://downloads.example.net/latest.json"}}`)
	if u := updateURL(root); u != "" {
		t.Errorf("not https: %q", u)
	}
	cfg("wifi", `{"satellite":{"id":"x"},"control":{"url":""},"targets":[],"updates":{"android":"https://downloads.example.net/satellite/android/latest.json"}}`)
	if u := updateURL(root); u != "https://downloads.example.net/satellite/android/latest.json" {
		t.Errorf("updates.android: %q", u)
	}
}

// An approved satellite starts no registrar: it would stand in the way of a
// background round (RunOnce skips while one runs).
func TestNoRegistrarWhenApproved(t *testing.T) {
	dir := t.TempDir()
	cfg := `{"endpoint":"https://obs.example.net","dir":"` + dir + `"}`
	st, err := state.OpenDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	_ = state.SaveRegistration(st, state.Registration{Endpoint: "https://obs.example.net", State: "approved", ID: "x"})
	if err := StartRegistration(&nopHost{}, cfg); err != nil {
		t.Fatal(err)
	}
	if m := Running(); m != "" {
		t.Errorf("approved, yet %q runs", m)
		Stop()
	}
}
