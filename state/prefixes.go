// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package state

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/netip"
	"sync"
	"time"

	"github.com/elpan-panel/elpan-observability-satellite/protocol"
)

// PrefixTTL is how long a network lookup is trusted (protocol: 24 hours).
const PrefixTTL = 24 * time.Hour

// prefixStale is how long an expired lookup is still used when the central
// server cannot be asked again.
const prefixStale = 7 * 24 * time.Hour

// PrefixEntry is one cached network lookup.
type PrefixEntry struct {
	Prefix  string           `json:"prefix"`
	Network protocol.Network `json:"network"`
	Fetched time.Time        `json:"fetched"`
}

// PrefixCache maps the addresses probes left from to their networks, by the
// prefix the lookup matched, so a CGNAT that changes address on every
// connection costs a lookup per range, not per probe.
type PrefixCache struct {
	mu      sync.Mutex
	entries []PrefixEntry
	parsed  []netip.Prefix
	dirty   bool
}

// LoadPrefixes reads the cache from the store.
func LoadPrefixes(s Store) *PrefixCache {
	c := &PrefixCache{}
	b, err := s.Read(FilePrefixes)
	if err != nil {
		return c
	}
	var es []PrefixEntry
	if json.Unmarshal(b, &es) == nil {
		for _, e := range es {
			c.put(e)
		}
	}
	c.dirty = false
	return c
}

// Save writes the cache when it changed, dropping entries too old to use.
func (c *PrefixCache) Save(s Store, now time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.dirty {
		return nil
	}
	var keep []PrefixEntry
	var parsed []netip.Prefix
	for i, e := range c.entries {
		if now.Sub(e.Fetched) <= prefixStale {
			keep = append(keep, e)
			parsed = append(parsed, c.parsed[i])
		}
	}
	c.entries, c.parsed = keep, parsed
	if len(keep) == 0 {
		c.dirty = false
		err := s.Remove(FilePrefixes)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	b, err := json.MarshalIndent(keep, "", "  ")
	if err != nil {
		return err
	}
	if err := s.Write(FilePrefixes, append(b, '\n'), ModePublic); err != nil {
		return err
	}
	c.dirty = false
	return nil
}

func (c *PrefixCache) put(e PrefixEntry) {
	p, err := netip.ParsePrefix(e.Prefix)
	if err != nil {
		a, aerr := netip.ParseAddr(e.Network.Address)
		if aerr != nil {
			return
		}
		a = a.Unmap()
		p = netip.PrefixFrom(a, a.BitLen())
		e.Prefix = p.String()
	}
	p = p.Masked()
	e.Network.Address = "" // never kept: the cache is by prefix
	for i, q := range c.parsed {
		if q == p {
			c.entries[i] = e
			c.dirty = true
			return
		}
	}
	c.entries = append(c.entries, e)
	c.parsed = append(c.parsed, p)
	c.dirty = true
}

// Put caches a lookup answer.
func (c *PrefixCache) Put(n protocol.Network, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.put(PrefixEntry{Prefix: n.Prefix, Network: n, Fetched: now})
}

// Lookup finds the most specific cached prefix holding a. fresh is false
// for an entry older than PrefixTTL (usable only when a new lookup fails).
func (c *PrefixCache) Lookup(a netip.Addr, now time.Time) (n protocol.Network, fresh, found bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	a = a.Unmap()
	best := -1
	for i, p := range c.parsed {
		if p.Contains(a) && (best < 0 || p.Bits() > c.parsed[best].Bits()) {
			best = i
		}
	}
	if best < 0 {
		return n, false, false
	}
	e := c.entries[best]
	return e.Network, now.Sub(e.Fetched) <= PrefixTTL, true
}

// Len is the number of cached prefixes.
func (c *PrefixCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}
