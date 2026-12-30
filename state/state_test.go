// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package state

import (
	"errors"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/elpan-panel/elpan-observability-satellite/protocol"
)

func stores(t *testing.T) map[string]Store {
	d, err := OpenDir(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	return map[string]Store{"dir": d, "mem": NewMemStore()}
}

func TestStoreBasics(t *testing.T) {
	for name, s := range stores(t) {
		t.Run(name, func(t *testing.T) {
			if _, err := s.Read("x"); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("missing read: %v", err)
			}
			if err := s.Create("x", []byte("1"), ModeSecret); err != nil {
				t.Fatal(err)
			}
			if err := s.Create("x", []byte("2"), ModeSecret); !errors.Is(err, fs.ErrExist) {
				t.Fatalf("second create: %v", err)
			}
			if err := s.Write("x", []byte("3"), ModeSecret); err != nil {
				t.Fatal(err)
			}
			if b, _ := s.Read("x"); string(b) != "3" {
				t.Fatalf("read %q", b)
			}
			_ = s.Write("queue/b", nil, ModePublic)
			_ = s.Write("queue/a", nil, ModePublic)
			if l, _ := s.List("queue"); len(l) != 2 || l[0] != "a" {
				t.Fatalf("list %v", l)
			}
			if err := s.Remove("nope"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDirStoreModesAndNoLeftovers(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LoadIdentity(s, "", "oci"); err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]os.FileMode{FileSecret: 0o600, FileHash: 0o600, FileDevice: 0o644} {
		st, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != mode {
			t.Fatalf("%s mode %v", name, st.Mode().Perm())
		}
	}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if e.Name()[0] == '.' {
			t.Fatalf("left behind %s", e.Name())
		}
	}
}

func TestOpenDirRefusesReadOnly(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	if _, err := OpenDir(dir); err == nil {
		t.Fatal("a read-only state directory was accepted")
	}
}

func TestIdentityIsStable(t *testing.T) {
	s := NewMemStore()
	a, err := LoadIdentity(s, "", "oci")
	if err != nil {
		t.Fatal(err)
	}
	b, err := LoadIdentity(s, "", "oci")
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatalf("identity changed: %+v %+v", a, b)
	}
	// A given device id takes the place of the generated one; the secret stays.
	c, err := LoadIdentity(s, "rpi-10000000a3b4c5d6-dca632a1b2c3", "rpi")
	if err != nil {
		t.Fatal(err)
	}
	if c.Device != "rpi-10000000a3b4c5d6-dca632a1b2c3" || c.Secret != a.Secret {
		t.Fatalf("%+v", c)
	}
	if _, err := LoadIdentity(s, "Not An Id", "oci"); err == nil {
		t.Fatal("a malformed device id was accepted")
	}
	if _, err := LoadIdentity(NewMemStore(), "", "rpi"); err == nil {
		t.Fatal("an rpi without a device id got one generated")
	}
}

func TestIdentityRehashesAForeignHash(t *testing.T) {
	s := NewMemStore()
	a, _ := LoadIdentity(s, "", "oci")
	_ = s.Write(FileHash, []byte("$2a$10$abcdefghijklmnopqrstuuJb0iIUtGy1WwsM9DSuaEkmUQ7uOJ4Sa"), ModeSecret)
	b, err := LoadIdentity(s, "", "oci")
	if err != nil {
		t.Fatal(err)
	}
	if b.Secret != a.Secret || b.CredentialHash == "$2a$10$abcdefghijklmnopqrstuuJb0iIUtGy1WwsM9DSuaEkmUQ7uOJ4Sa" {
		t.Fatal("a hash of another secret was kept")
	}
}

func TestRegistrationIsPerEndpoint(t *testing.T) {
	s := NewMemStore()
	r := Registration{Endpoint: "https://a.test", State: protocol.StateApproved, ID: "sin-home-01"}
	if err := SaveRegistration(s, r); err != nil {
		t.Fatal(err)
	}
	got, _ := LoadRegistration(s, "https://a.test")
	if !got.Approved() || got.ID != "sin-home-01" {
		t.Fatalf("%+v", got)
	}
	got, _ = LoadRegistration(s, "https://b.test")
	if got.Approved() {
		t.Fatal("approved at another endpoint")
	}
}

func TestPrefixCache(t *testing.T) {
	s := NewMemStore()
	now := time.Now()
	c := LoadPrefixes(s)
	c.Put(protocol.Network{Address: "198.51.100.2", Prefix: "198.51.100.0/24", ASN: 64496, ISP: "Example Fiber", Type: "fixed"}, now)
	c.Put(protocol.Network{Address: "198.51.100.129", Prefix: "198.51.100.128/25", ASN: 64500, ISP: "Narrow", Type: "fixed"}, now)
	c.Put(protocol.Network{Address: "192.0.2.9", ASN: 0, ISP: "unknown", Type: "unknown"}, now) // no prefix: the address
	if err := c.Save(s, now); err != nil {
		t.Fatal(err)
	}
	c = LoadPrefixes(s)
	n, fresh, ok := c.Lookup(netip.MustParseAddr("198.51.100.200"), now)
	if !ok || !fresh || n.ISP != "Narrow" {
		t.Fatalf("longest match: %+v %v %v", n, fresh, ok)
	}
	if n.Address != "" {
		t.Fatal("an address was kept in the cache")
	}
	n, _, ok = c.Lookup(netip.MustParseAddr("198.51.100.90"), now)
	if !ok || n.ISP != "Example Fiber" {
		t.Fatalf("%+v", n)
	}
	if _, _, ok := c.Lookup(netip.MustParseAddr("192.0.2.9"), now); !ok {
		t.Fatal("the /32 of an unknown address was not cached")
	}
	if _, fresh, ok := c.Lookup(netip.MustParseAddr("198.51.100.90"), now.Add(25*time.Hour)); !ok || fresh {
		t.Fatal("a day-old entry is fresh, or gone")
	}
	if _, _, ok := c.Lookup(netip.MustParseAddr("10.0.0.1"), now); ok {
		t.Fatal("found an address in no prefix")
	}
}

func TestQueue(t *testing.T) {
	s := NewMemStore()
	q := NewQueue(s)
	q.MaxEntries = 3
	now := time.Now()
	for i := range 5 {
		if err := q.Push(now.Add(time.Duration(i)*time.Minute), []byte{byte(i)}, now.Add(5*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	es, _ := q.Entries()
	if len(es) != 3 {
		t.Fatalf("%d entries", len(es))
	}
	if b, _ := q.Get(es[0]); b[0] != 2 {
		t.Fatalf("oldest kept is %d, want 2 (the two oldest dropped)", b[0])
	}
	// A day later everything is too old.
	if n, _ := q.Prune(now.Add(25 * time.Hour)); n != 3 || q.Len() != 0 {
		t.Fatalf("pruned %d, left %d", n, q.Len())
	}
}

func TestOfflineSpans(t *testing.T) {
	s := NewMemStore()
	now := time.Now()
	spans := []OfflineSpan{
		{Start: now.Add(-40 * 24 * time.Hour), End: now.Add(-40*24*time.Hour + time.Hour), Reason: "uplink"},
		{Start: now.Add(-time.Hour), End: now, Reason: "no_link"},
	}
	if err := SaveOffline(s, spans, now); err != nil {
		t.Fatal(err)
	}
	got, _ := LoadOffline(s)
	if len(got) != 1 || got[0].Reason != "no_link" || got[0].Seconds() != 3600 {
		t.Fatalf("%+v", got)
	}
	_ = SaveOffline(s, nil, now)
	if got, _ := LoadOffline(s); len(got) != 0 {
		t.Fatal("not cleared")
	}
}

func TestConfigRoundTrip(t *testing.T) {
	s := NewMemStore()
	if c, err := LoadConfig(s); c != nil || err != nil {
		t.Fatal("a config from nowhere")
	}
	c := &protocol.Config{Satellite: protocol.SatelliteInfo{ID: "x", Interval: 60},
		Control: protocol.Control{URL: "https://obs.test/.well-known/elpan/ping"}}
	if err := SaveConfig(s, c); err != nil {
		t.Fatal(err)
	}
	got, err := LoadConfig(s)
	if err != nil || got.Control.URL != c.Control.URL {
		t.Fatalf("%+v %v", got, err)
	}
}
