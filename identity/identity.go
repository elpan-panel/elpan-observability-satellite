// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

// Package identity makes and checks a satellite's identity: its device id,
// its secret, the bcrypt hash of the secret it registers with and the
// pairing code an operator compares (satellite protocol, "Identity").
package identity

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/bcrypt"

	"github.com/elpan-panel/elpan-observability-satellite/protocol"
)

// BcryptCost is the cost of the credential hash.
const BcryptCost = 10

var lowerBase32 = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// NewDeviceID makes a random device id for kind (oci or android):
// "<kind>-" and 128 random bits as 26 lowercase base32 characters.
func NewDeviceID(kind string) (string, error) {
	if kind != protocol.KindOCI && kind != protocol.KindAndroid {
		return "", fmt.Errorf("no generated device id for kind %q", kind)
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return kind + "-" + lowerBase32.EncodeToString(b[:]), nil
}

// ValidDeviceID reports whether id has the protocol's device id form.
func ValidDeviceID(id string) bool { return protocol.DeviceIDPattern.MatchString(id) }

// NewSecret makes a secret: 32 random bytes, base64url without padding.
func NewSecret() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// ValidSecret reports whether s has the secret's form.
func ValidSecret(s string) bool {
	if len(s) != 43 {
		return false
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	return err == nil && len(b) == 32
}

// HashSecret is the credential hash: bcrypt of the secret's characters.
func HashSecret(secret string) (string, error) {
	h, err := bcrypt.GenerateFromPassword([]byte(secret), BcryptCost)
	if err != nil {
		return "", err
	}
	return string(h), nil
}

// HashMatches reports whether hash is a bcrypt hash of secret.
func HashMatches(hash, secret string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(secret)) == nil
}

// PairingCode is the first 8 characters of base32 (RFC 4648, uppercase,
// no padding) of SHA-256 of the secret's characters, as XXXX-XXXX.
func PairingCode(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	s := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:])
	return s[:4] + "-" + s[4:8]
}

// Identity is what a satellite is known by.
type Identity struct {
	Device         string
	Secret         string
	CredentialHash string
}

// Pairing is the identity's pairing code.
func (id Identity) Pairing() string { return PairingCode(id.Secret) }

// Check verifies that the identity's parts are well formed and agree.
func (id Identity) Check() error {
	if !ValidDeviceID(id.Device) {
		return fmt.Errorf("device id %q does not have the form %s", id.Device, protocol.DeviceIDPattern)
	}
	if !ValidSecret(id.Secret) {
		return errors.New("the secret is not 32 bytes of base64url")
	}
	if !strings.HasPrefix(id.CredentialHash, "$2") || !HashMatches(id.CredentialHash, id.Secret) {
		return errors.New("the credential hash is not the secret's")
	}
	return nil
}
