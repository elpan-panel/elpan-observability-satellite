// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package mobile

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io/fs"
	"strings"

	"github.com/elpan-panel/elpan-observability-satellite/state"
)

// Sealer encrypts and decrypts under a key the app keeps in the Android
// Keystore (the Host's Seal and Open).
type Sealer interface {
	Seal(data []byte) ([]byte, error)
	Open(data []byte) ([]byte, error)
}

// sealPrefix marks a sealed file: "ks1:" and the base64 of the sealed
// bytes (the IV and the AES-GCM ciphertext).
const sealPrefix = "ks1:"

// sealedStore keeps the secret encrypted at rest: a copy of the app's data
// (a backup, a rooted phone's file dump) does not carry it to another
// device, since the key never leaves the phone's Keystore.
type sealedStore struct {
	state.Store
	s Sealer
}

func (st sealedStore) seal(name string, data []byte) ([]byte, error) {
	if name != state.FileSecret {
		return data, nil
	}
	b, err := st.s.Seal(data)
	if err != nil {
		return nil, err
	}
	return []byte(sealPrefix + base64.StdEncoding.EncodeToString(b) + "\n"), nil
}

var errNotSealed = errors.New("the stored secret is not sealed by this app")

func (st sealedStore) Read(name string) ([]byte, error) {
	b, err := st.Store.Read(name)
	if err != nil || name != state.FileSecret {
		return b, err
	}
	s, ok := strings.CutPrefix(string(bytes.TrimSpace(b)), sealPrefix)
	if !ok {
		return nil, errNotSealed
	}
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, errNotSealed
	}
	return st.s.Open(raw)
}

func (st sealedStore) Write(name string, data []byte, perm fs.FileMode) error {
	b, err := st.seal(name, data)
	if err != nil {
		return err
	}
	return st.Store.Write(name, b, perm)
}

func (st sealedStore) Create(name string, data []byte, perm fs.FileMode) error {
	b, err := st.seal(name, data)
	if err != nil {
		return err
	}
	return st.Store.Create(name, b, perm)
}

// shared are the files every network's agent shares: one satellite, one
// identity, one registration.
var shared = map[string]bool{
	state.FileDevice: true, state.FileSecret: true, state.FileHash: true, state.FileRegistration: true,
}

// netStore is one network's view of the store: the identity and the
// registration are the satellite's, the rest (config, prefix cache, queue,
// offline spans, the metered month) the network's own, under <net>/.
type netStore struct {
	root   state.Store
	prefix string
}

func (n netStore) name(s string) string {
	if shared[s] {
		return s
	}
	return n.prefix + "/" + s
}

func (n netStore) Read(name string) ([]byte, error) { return n.root.Read(n.name(name)) }
func (n netStore) Write(name string, data []byte, perm fs.FileMode) error {
	return n.root.Write(n.name(name), data, perm)
}
func (n netStore) Create(name string, data []byte, perm fs.FileMode) error {
	return n.root.Create(n.name(name), data, perm)
}
func (n netStore) Remove(name string) error          { return n.root.Remove(n.name(name)) }
func (n netStore) List(dir string) ([]string, error) { return n.root.List(n.name(dir)) }
func (n netStore) Persistent() bool                  { return n.root.Persistent() }
