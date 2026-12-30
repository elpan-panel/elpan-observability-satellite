// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

// Package state keeps what a satellite must remember: its identity, its
// registration, the last config, the prefix cache, the queue of rounds not
// yet delivered and the offline spans not yet reported (reachability plan
// §3.5, §3.9). Files are written atomically; secrets are mode 0600.
package state

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// Store is where state lives: a directory, or memory for an ephemeral
// satellite. Names are slash-separated paths relative to the store.
type Store interface {
	// Read returns a file's content, or an error wrapping fs.ErrNotExist.
	Read(name string) ([]byte, error)
	// Write replaces a file atomically.
	Write(name string, data []byte, perm fs.FileMode) error
	// Create writes a file that must not exist yet; an error wrapping
	// fs.ErrExist when it does.
	Create(name string, data []byte, perm fs.FileMode) error
	// Remove deletes a file; a missing file is not an error.
	Remove(name string) error
	// List returns the names of the files in a directory, sorted.
	List(dir string) ([]string, error)
	// Persistent reports whether the state survives a restart.
	Persistent() bool
}

// Modes.
const (
	ModeSecret fs.FileMode = 0o600
	ModePublic fs.FileMode = 0o644
)

// DirStore is a Store in a directory.
type DirStore struct{ Dir string }

// OpenDir opens a state directory, creating it, and checks that it is
// writable: a satellite without writable state would register as a new
// device on every start.
func OpenDir(dir string) (*DirStore, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("state directory %s: %w", dir, err)
	}
	s := &DirStore{Dir: dir}
	probe := ".write-test"
	if err := s.Write(probe, []byte("ok\n"), ModeSecret); err != nil {
		return nil, fmt.Errorf("state directory %s is not writable: %w", dir, err)
	}
	_ = s.Remove(probe)
	return s, nil
}

func (s *DirStore) path(name string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(name))
	if filepath.IsAbs(clean) || clean == "." || strings.HasPrefix(clean, "..") {
		return "", fmt.Errorf("bad state name %q", name)
	}
	return filepath.Join(s.Dir, clean), nil
}

func (s *DirStore) Persistent() bool { return true }

func (s *DirStore) Read(name string) ([]byte, error) {
	p, err := s.path(name)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(p)
}

// tmpWrite writes data to a temporary file beside p, synced.
func tmpWrite(p string, data []byte, perm fs.FileMode) (string, error) {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(filepath.Dir(p), "."+filepath.Base(p)+".tmp*")
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			f.Close()
			os.Remove(tmp)
		}
	}()
	if err := f.Chmod(perm); err != nil {
		return "", err
	}
	if _, err := f.Write(data); err != nil {
		return "", err
	}
	if err := f.Sync(); err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	ok = true
	return tmp, nil
}

func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
}

func (s *DirStore) Write(name string, data []byte, perm fs.FileMode) error {
	p, err := s.path(name)
	if err != nil {
		return err
	}
	tmp, err := tmpWrite(p, data, perm)
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		os.Remove(tmp)
		return err
	}
	syncDir(filepath.Dir(p))
	return nil
}

func (s *DirStore) Create(name string, data []byte, perm fs.FileMode) error {
	p, err := s.path(name)
	if err != nil {
		return err
	}
	tmp, err := tmpWrite(p, data, perm)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	// A hard link publishes the complete file, or fails if one exists.
	if err := os.Link(tmp, p); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return err
		}
		// A filesystem without hard links: an exclusive create.
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
		if err != nil {
			return err
		}
		if _, err := f.Write(data); err != nil {
			f.Close()
			os.Remove(p)
			return err
		}
		if err := f.Sync(); err != nil {
			f.Close()
			return err
		}
		return f.Close()
	}
	syncDir(filepath.Dir(p))
	return nil
}

func (s *DirStore) Remove(name string) error {
	p, err := s.path(name)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (s *DirStore) List(dir string) ([]string, error) {
	p, err := s.path(dir)
	if err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if e.Type().IsRegular() && !strings.HasPrefix(e.Name(), ".") {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

// MemStore is a Store in memory, for ELPAN_SATELLITE_EPHEMERAL=1 and tests.
type MemStore struct {
	mu    sync.Mutex
	files map[string][]byte
}

// NewMemStore makes an empty MemStore.
func NewMemStore() *MemStore { return &MemStore{files: map[string][]byte{}} }

func (m *MemStore) Persistent() bool { return false }

func (m *MemStore) Read(name string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.files[name]
	if !ok {
		return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrNotExist}
	}
	return append([]byte(nil), b...), nil
}

func (m *MemStore) Write(name string, data []byte, _ fs.FileMode) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.files[name] = append([]byte(nil), data...)
	return nil
}

func (m *MemStore) Create(name string, data []byte, _ fs.FileMode) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.files[name]; ok {
		return &fs.PathError{Op: "create", Path: name, Err: fs.ErrExist}
	}
	m.files[name] = append([]byte(nil), data...)
	return nil
}

func (m *MemStore) Remove(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.files, name)
	return nil
}

func (m *MemStore) List(dir string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	prefix := strings.TrimSuffix(dir, "/") + "/"
	var out []string
	for k := range m.files {
		if rest, ok := strings.CutPrefix(k, prefix); ok && !strings.Contains(rest, "/") {
			out = append(out, rest)
		}
	}
	sort.Strings(out)
	return out, nil
}
