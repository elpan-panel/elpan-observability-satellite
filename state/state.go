// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package state

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"github.com/elpan-panel/elpan-observability-satellite/identity"
	"github.com/elpan-panel/elpan-observability-satellite/protocol"
)

// File names in the store.
const (
	FileDevice       = "device"
	FileSecret       = "secret"
	FileHash         = "credential_hash"
	FileRegistration = "registration.json"
	FileConfig       = "config.json"
	FilePrefixes     = "prefixes.json"
	FileOffline      = "offline.json"
	FileUsage        = "usage.json"
	DirQueue         = "queue"
)

func readText(s Store, name string) (string, error) {
	b, err := s.Read(name)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// createOrRead writes value to name unless it exists, and returns what the
// file holds afterwards (another process may have won the race).
func createOrRead(s Store, name, value string, perm fs.FileMode) (string, error) {
	if err := s.Create(name, []byte(value+"\n"), perm); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	return readText(s, name)
}

// LoadIdentity loads the satellite's identity, making what is missing on
// first start: the device id (unless the platform or the operator gives
// one in device), the secret and its bcrypt hash. kind is what a generated
// device id is prefixed with.
func LoadIdentity(s Store, device, kind string) (identity.Identity, error) {
	var id identity.Identity
	var err error
	switch {
	case device != "":
		if !identity.ValidDeviceID(device) {
			return id, fmt.Errorf("device id %q does not have the form %s", device, protocol.DeviceIDPattern)
		}
		id.Device = device
	default:
		id.Device, err = readText(s, FileDevice)
		if errors.Is(err, fs.ErrNotExist) {
			gen, gerr := identity.NewDeviceID(kind)
			if gerr != nil {
				return id, fmt.Errorf("%w (a %s satellite needs ELPAN_SATELLITE_DEVICE)", gerr, kind)
			}
			id.Device, err = createOrRead(s, FileDevice, gen, ModePublic)
		}
		if err != nil {
			return id, err
		}
	}

	id.Secret, err = readText(s, FileSecret)
	if errors.Is(err, fs.ErrNotExist) {
		gen, gerr := identity.NewSecret()
		if gerr != nil {
			return id, gerr
		}
		id.Secret, err = createOrRead(s, FileSecret, gen, ModeSecret)
	}
	if err != nil {
		return id, err
	}
	if !identity.ValidSecret(id.Secret) {
		return id, errors.New("the stored secret is malformed; remove the state directory's secret file to make a new one (the satellite will need approving again)")
	}

	id.CredentialHash, err = readText(s, FileHash)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return id, err
	}
	if err != nil || !identity.HashMatches(id.CredentialHash, id.Secret) {
		h, herr := identity.HashSecret(id.Secret)
		if herr != nil {
			return id, herr
		}
		if err := s.Write(FileHash, []byte(h+"\n"), ModeSecret); err != nil {
			return id, err
		}
		id.CredentialHash = h
	}
	return id, id.Check()
}

// Registration is what the satellite last heard about its registration.
type Registration struct {
	// Endpoint is the central server it registered with; a different
	// endpoint means registering again.
	Endpoint string `json:"endpoint"`
	// State is pending, approved, rejected or closed; "" before the first
	// answer.
	State string `json:"state,omitempty"`
	// ID is the approved satellite id.
	ID string `json:"id,omitempty"`
	// FirstAsked is when it first asked to register (the poll schedule).
	FirstAsked time.Time `json:"first_asked,omitzero"`
	// Updated is when State last changed.
	Updated time.Time `json:"updated,omitzero"`
}

// Approved reports whether the registration is approved with an id.
func (r Registration) Approved() bool { return r.State == protocol.StateApproved && r.ID != "" }

// LoadRegistration reads the registration for endpoint; a record for
// another endpoint is not this one's.
func LoadRegistration(s Store, endpoint string) (Registration, error) {
	var r Registration
	b, err := s.Read(FileRegistration)
	if errors.Is(err, fs.ErrNotExist) {
		return Registration{Endpoint: endpoint}, nil
	}
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(b, &r); err != nil || r.Endpoint != endpoint {
		return Registration{Endpoint: endpoint}, nil
	}
	return r, nil
}

// SaveRegistration writes the registration.
func SaveRegistration(s Store, r Registration) error {
	return writeJSON(s, FileRegistration, r, ModeSecret)
}

// LoadConfig reads the last config, if any.
func LoadConfig(s Store) (*protocol.Config, error) {
	b, err := s.Read(FileConfig)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var c protocol.Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("stored config: %w", err)
	}
	return &c, nil
}

// SaveConfig writes the config when it differs from the stored one (the Pi's
// writable partition is written rarely).
func SaveConfig(s Store, c *protocol.Config) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if old, err := s.Read(FileConfig); err == nil && bytes.Equal(old, b) {
		return nil
	}
	return s.Write(FileConfig, b, ModePublic)
}

// OfflineSpan is one stretch of being offline (§3.9).
type OfflineSpan struct {
	Start  time.Time `json:"start"`
	End    time.Time `json:"end"`
	Reason string    `json:"reason"`
}

// Seconds is the span's length.
func (o OfflineSpan) Seconds() float64 { return o.End.Sub(o.Start).Seconds() }

// OfflineKeep is how long unreported offline spans are kept.
const OfflineKeep = 30 * 24 * time.Hour

// LoadOffline reads the unreported offline spans.
func LoadOffline(s Store) ([]OfflineSpan, error) {
	var spans []OfflineSpan
	b, err := s.Read(FileOffline)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &spans); err != nil {
		return nil, nil
	}
	return spans, nil
}

// SaveOffline writes the unreported offline spans, dropping those older
// than OfflineKeep.
func SaveOffline(s Store, spans []OfflineSpan, now time.Time) error {
	var keep []OfflineSpan
	for _, sp := range spans {
		if now.Sub(sp.End) <= OfflineKeep {
			keep = append(keep, sp)
		}
	}
	if len(keep) == 0 {
		return s.Remove(FileOffline)
	}
	return writeJSON(s, FileOffline, keep, ModePublic)
}

func writeJSON(s Store, name string, v any, perm fs.FileMode) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return s.Write(name, append(b, '\n'), perm)
}
