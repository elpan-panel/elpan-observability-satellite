// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package mobile

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/elpan-panel/elpan-observability-satellite/budget"
	"github.com/elpan-panel/elpan-observability-satellite/identity"
	"github.com/elpan-panel/elpan-observability-satellite/platform/android"
	"github.com/elpan-panel/elpan-observability-satellite/round"
	"github.com/elpan-panel/elpan-observability-satellite/state"
	"github.com/elpan-panel/elpan-observability-satellite/version"
)

type (
	roundT = round.Round
	groupT = round.Group
)

// Files the app keeps beside the satellite's own.
const (
	fileLast = "last.json"    // <net>/last.json: the last round, and each target's last result
	fileData = "appdata.json" // this month's bytes per network and the central server's
)

// targetKeep is how long a target's last result is shown after it was
// last checked (a target that left the config disappears after it).
const targetKeep = 7 * 24 * time.Hour

type checkOut struct {
	Server  string `json:"server,omitempty"`
	Target  string `json:"target,omitempty"`
	Address string `json:"address,omitempty"`
	Family  string `json:"family"`
	Check   string `json:"check,omitempty"`
	Result  string `json:"result"`
	Detail  string `json:"detail,omitempty"`
}

type ispOut struct {
	Name    string `json:"name"`
	ASN     int64  `json:"asn"`
	Type    string `json:"type"`
	Primary bool   `json:"primary,omitempty"`
}

type roundOut struct {
	Time      time.Time  `json:"time"`
	Took      float64    `json:"took_s"`
	Bytes     int64      `json:"bytes"`
	Checks    int        `json:"checks"`
	Failed    int        `json:"failed"`
	Delivered bool       `json:"delivered"`
	Error     string     `json:"error,omitempty"`
	ISPs      []ispOut   `json:"isps"`
	You       []string   `json:"you,omitempty"`
	Control   []checkOut `json:"control"`
}

// targetOut is a target's last result: ok when every check succeeded.
type targetOut struct {
	Server string    `json:"server"`
	Name   string    `json:"name"`
	Time   time.Time `json:"time"`
	OK     bool      `json:"ok"`
	Checks int       `json:"checks"`
	Failed []string  `json:"failed,omitempty"` // check/family=result
}

type lastFile struct {
	Round   *roundOut             `json:"round,omitempty"`
	Targets map[string]*targetOut `json:"targets,omitempty"`
}

type dataFile struct {
	Month   string `json:"month"`
	Cell    int64  `json:"cell"`
	WiFi    int64  `json:"wifi"`
	Central int64  `json:"central"`
}

func readJSON(st state.Store, name string, v any) error {
	b, err := st.Read(name)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func writeJSON(st state.Store, name string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return st.Write(name, append(b, '\n'), state.ModePublic)
}

// summarize turns a round into what the app shows, merging each checked
// target's result into the last results.
func summarize(last *lastFile, rd round.Round, groups []round.Group, err error) {
	ro := &roundOut{Time: rd.Start, Took: rd.Duration.Seconds(), Bytes: rd.Bytes,
		Checks: len(rd.Results), Failed: rd.Failed(), Delivered: err == nil, ISPs: []ispOut{}}
	if err != nil {
		ro.Error = err.Error()
	}
	for _, g := range groups {
		ro.ISPs = append(ro.ISPs, ispOut{Name: g.ISP.Name, ASN: g.ISP.ASN, Type: g.ISP.Type, Primary: g.Primary})
	}
	for _, y := range rd.Yous() {
		ro.You = append(ro.You, y.String())
	}
	for _, c := range rd.Control {
		ro.Control = append(ro.Control, checkOut{Address: c.Address, Family: c.Family, Result: c.Result, Detail: c.Detail})
	}
	last.Round = ro
	if last.Targets == nil {
		last.Targets = map[string]*targetOut{}
	}
	seen := map[string]*targetOut{}
	for _, x := range rd.Results {
		k := x.Server + "|" + x.Target
		t := seen[k]
		if t == nil {
			t = &targetOut{Server: x.Server, Name: x.Target, Time: rd.Start, OK: true}
			seen[k] = t
		}
		t.Checks++
		if !x.Success() {
			t.OK = false
			t.Failed = append(t.Failed, x.Check+"/"+x.Family+"="+x.Result)
		}
	}
	for k, t := range seen {
		sort.Strings(t.Failed)
		last.Targets[k] = t
	}
	for k, t := range last.Targets {
		if rd.Start.Sub(t.Time) > targetKeep {
			delete(last.Targets, k)
		}
	}
}

// onRound keeps the network's last round and this month's bytes.
func (a *app) onRound(netName string) func(rd round.Round, groups []round.Group, err error) {
	return func(rd round.Round, groups []round.Group, err error) {
		a.mu.Lock()
		defer a.mu.Unlock()
		var last lastFile
		_ = readJSON(a.root, netName+"/"+fileLast, &last)
		summarize(&last, rd, groups, err)
		if werr := writeJSON(a.root, netName+"/"+fileLast, &last); werr != nil {
			a.h.Log(3, "cannot save the last round: "+werr.Error())
		}
		a.addDataLocked(netName, rd.Bytes, rd.Start)
	}
}

// addDataLocked adds bytes to this month's figures, with the central
// server's since the last save.
func (a *app) addDataLocked(netName string, n int64, now time.Time) {
	var d dataFile
	_ = readJSON(a.root, fileData, &d)
	if m := budget.Month(now); d.Month != m {
		d = dataFile{Month: m}
	}
	switch netName {
	case android.Cell:
		d.Cell += n
	case android.WiFi:
		d.WiFi += n
	}
	d.Central += a.centralBytes.Swap(0)
	if err := writeJSON(a.root, fileData, &d); err != nil {
		a.h.Log(3, "cannot save the data figures: "+err.Error())
	}
}

func (a *app) saveData() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.addDataLocked("", 0, time.Now())
}

// Status JSON.

type budgetOut struct {
	Used  int64  `json:"used"`
	Limit int64  `json:"limit"`
	Month string `json:"month"`
}

type netOut struct {
	Running  bool         `json:"running"`
	Offline  bool         `json:"offline"`
	Queued   int          `json:"queued"`
	ISP      string       `json:"isp,omitempty"`
	ISPType  string       `json:"isp_type,omitempty"`
	ASN      int64        `json:"asn,omitempty"`
	Interval int          `json:"interval,omitempty"`
	Budget   *budgetOut   `json:"budget,omitempty"`
	Round    *roundOut    `json:"round,omitempty"`
	Targets  []*targetOut `json:"targets"`
}

type statusOut struct {
	Version  string             `json:"version"`
	Endpoint string             `json:"endpoint"`
	Device   string             `json:"device,omitempty"`
	Pairing  string             `json:"pairing,omitempty"`
	State    string             `json:"state"` // unregistered, registering, pending, rejected, closed, approved
	ID       string             `json:"id,omitempty"`
	Running  string             `json:"running"`
	Data     dataFile           `json:"data"`
	Networks map[string]*netOut `json:"networks"`
	Error    string             `json:"error,omitempty"`
}

// The pairing code needs the secret, which the Keystore opens: once per
// state directory.
var (
	pairMu    sync.Mutex
	pairCache = map[string][2]string{}
)

func (a *app) identityText() (device, pairing string) {
	pairMu.Lock()
	defer pairMu.Unlock()
	if v, ok := pairCache[a.cfg.Dir]; ok {
		return v[0], v[1]
	}
	d, err := a.root.Read(state.FileDevice)
	if err != nil {
		return "", ""
	}
	s, err := a.root.Read(state.FileSecret)
	if err != nil {
		return strings.TrimSpace(string(d)), ""
	}
	device, pairing = strings.TrimSpace(string(d)), identity.PairingCode(strings.TrimSpace(string(s)))
	pairCache[a.cfg.Dir] = [2]string{device, pairing}
	return device, pairing
}

// Status is what the app shows, as JSON: the registration, what runs, and
// per network the current ISP, the last round, each target's last result,
// the metered month and the queue.
func Status(h Host, cfgJSON string) string {
	out := statusOut{Version: version.Version, Networks: map[string]*netOut{}, State: "unregistered"}
	cfg, err := parseConfig(cfgJSON)
	if err != nil {
		out.Error = err.Error()
		b, _ := json.Marshal(out)
		return string(b)
	}
	out.Endpoint = cfg.Endpoint
	var live *app
	runMu.Lock()
	if cur != nil && cur.app.cfg.Dir == cfg.Dir {
		out.Running = cur.mode
		live = cur.app
	}
	runMu.Unlock()
	a := &app{h: h, cfg: cfg, root: sealedStore{Store: &state.DirStore{Dir: cfg.Dir}, s: h}}
	out.Device, out.Pairing = a.identityText()
	if reg, err := state.LoadRegistration(a.root, cfg.Endpoint); err == nil {
		switch {
		case reg.State != "":
			out.State = reg.State
		case !reg.FirstAsked.IsZero():
			out.State = "registering"
		}
		if reg.Approved() {
			out.ID = reg.ID
		}
	}
	if err := readJSON(a.root, fileData, &out.Data); err != nil && !errors.Is(err, fs.ErrNotExist) {
		out.Error = err.Error()
	}
	if m := budget.Month(time.Now()); out.Data.Month != m {
		out.Data = dataFile{Month: m}
	}
	if live != nil {
		out.Data.Central += live.centralBytes.Load()
	}
	for _, n := range []string{android.Cell, android.WiFi} {
		no := &netOut{Targets: []*targetOut{}}
		ns := netStore{root: a.root, prefix: n}
		var last lastFile
		if readJSON(a.root, n+"/"+fileLast, &last) == nil {
			no.Round = last.Round
			for _, t := range last.Targets {
				no.Targets = append(no.Targets, t)
			}
			sort.Slice(no.Targets, func(i, j int) bool {
				if no.Targets[i].Server != no.Targets[j].Server {
					return no.Targets[i].Server < no.Targets[j].Server
				}
				return no.Targets[i].Name < no.Targets[j].Name
			})
			if last.Round != nil {
				for _, g := range last.Round.ISPs {
					if g.Primary || no.ISP == "" {
						no.ISP, no.ISPType, no.ASN = g.Name, g.Type, g.ASN
					}
				}
			}
		}
		if c, err := state.LoadConfig(ns); err == nil && c != nil {
			if n == android.Cell {
				no.Interval = c.Satellite.IntervalMetered
				var u budget.Usage
				_ = readJSON(ns, state.FileUsage, &u)
				if u.Month != budget.Month(time.Now()) {
					u = budget.Usage{Month: budget.Month(time.Now())}
				}
				no.Budget = &budgetOut{Used: u.Used, Limit: c.Satellite.MeteredBudgetBytes, Month: u.Month}
			} else {
				no.Interval = c.Satellite.Interval
			}
		}
		if live != nil {
			live.mu.Lock()
			ag := live.agents[n]
			live.mu.Unlock()
			if ag != nil {
				st := ag.Status()
				no.Running, no.Offline, no.Queued = true, st.Offline, st.Queued
			}
		}
		out.Networks[n] = no
	}
	b, _ := json.Marshal(out)
	return string(b)
}

// UpdateURL is where the operator publishes the app's latest.json (the
// central server's config, updates.android), or "" when it says nothing:
// no update check then. Nothing of a deployment is built into the app.
func UpdateURL(h Host, cfgJSON string) string {
	cfg, err := parseConfig(cfgJSON)
	if err != nil {
		return ""
	}
	return updateURL(&state.DirStore{Dir: cfg.Dir})
}

func updateURL(root state.Store) string {
	for _, n := range []string{android.Cell, android.WiFi} {
		c, err := state.LoadConfig(netStore{root: root, prefix: n})
		if err != nil || c == nil || c.Updates == nil {
			continue
		}
		if u, err := url.Parse(c.Updates.Android); err == nil && u.Scheme == "https" && u.Host != "" {
			return c.Updates.Android
		}
	}
	return ""
}
