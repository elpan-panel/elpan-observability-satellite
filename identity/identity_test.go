// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package identity

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestNewDeviceID(t *testing.T) {
	re := regexp.MustCompile(`^oci-[a-z2-7]{26}$`)
	a, err := NewDeviceID("oci")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := NewDeviceID("oci")
	if !re.MatchString(a) || !ValidDeviceID(a) {
		t.Fatalf("bad id %q", a)
	}
	if a == b {
		t.Fatal("two generated ids are equal")
	}
	if _, err := NewDeviceID("rpi"); err == nil {
		t.Fatal("rpi ids are not generated")
	}
}

func TestSecretHashPairing(t *testing.T) {
	s, err := NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	if len(s) != 43 || !ValidSecret(s) {
		t.Fatalf("bad secret %q", s)
	}
	h, err := HashSecret(s)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$2a$10$") {
		t.Fatalf("hash %q is not bcrypt cost 10", h)
	}
	id := Identity{Device: "oci-abcdefghijklmnopqrstuvwxyz", Secret: s, CredentialHash: h}
	if err := id.Check(); err != nil {
		t.Fatal(err)
	}
	id.Secret, _ = NewSecret()
	if err := id.Check(); err == nil {
		t.Fatal("a hash of another secret passes")
	}
}

func TestPairingCodeKnownValue(t *testing.T) {
	// SHA-256("AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA") computed independently:
	// echo -n 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA' | sha256sum | xxd -r -p | base32
	got := PairingCode(strings.Repeat("A", 43))
	if !regexp.MustCompile(`^[A-Z2-7]{4}-[A-Z2-7]{4}$`).MatchString(got) {
		t.Fatalf("pairing %q", got)
	}
	if got != pairingKnown {
		t.Fatalf("pairing %q, want %q", got, pairingKnown)
	}
}

func writeFile(t *testing.T, root, rel string, data []byte) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRPiDeviceIDFromDeviceTree(t *testing.T) {
	root := t.TempDir()
	dt := "sys/firmware/devicetree/base/"
	writeFile(t, root, dt+"serial-number", []byte("10000000a3b4c5d6\x00"))
	writeFile(t, root, dt+"model", []byte("Raspberry Pi Model B Plus Rev 1.2\x00"))
	node := "/soc/usb@7e980000/usbport@1/usbport@1/ethernet@1"
	writeFile(t, root, dt+"aliases/ethernet0", []byte(node+"\x00"))
	writeFile(t, root, dt+node[1:]+"/local-mac-address", []byte{0xdc, 0xa6, 0x32, 0xa1, 0xb2, 0xc3})
	id, err := RPiDeviceID(root)
	if err != nil {
		t.Fatal(err)
	}
	if id != "rpi-10000000a3b4c5d6-dca632a1b2c3" {
		t.Fatalf("id %q", id)
	}
	if m := RPiModel(root); m != "Raspberry Pi Model B Plus Rev 1.2" {
		t.Fatalf("model %q", m)
	}
}

func TestRPiDeviceIDSerialFromCpuinfoAndWifi(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "proc/cpuinfo", []byte("processor\t: 0\nHardware\t: BCM2835\nSerial\t\t: 00000000FFEE0011\n"))
	dt := "sys/firmware/devicetree/base/"
	writeFile(t, root, dt+"aliases/wifi0", []byte("/soc/mmc@7e300000/wifi@1\x00"))
	writeFile(t, root, dt+"soc/mmc@7e300000/wifi@1/local-mac-address", []byte{0xb8, 0x27, 0xeb, 0, 1, 2})
	id, err := RPiDeviceID(root)
	if err != nil {
		t.Fatal(err)
	}
	if id != "rpi-00000000ffee0011-b827eb000102" {
		t.Fatalf("id %q", id)
	}
}

func TestRPiDeviceIDNotAPi(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "proc/cpuinfo", []byte("processor\t: 0\nmodel name\t: Intel\n"))
	if _, err := RPiDeviceID(root); err == nil {
		t.Fatal("a PC has a Pi device id")
	}
	// A serial but only an all-zero MAC: no identity.
	dt := "sys/firmware/devicetree/base/"
	writeFile(t, root, dt+"serial-number", []byte("10000000a3b4c5d6\x00"))
	writeFile(t, root, dt+"aliases/ethernet0", []byte("/eth\x00"))
	writeFile(t, root, dt+"eth/local-mac-address", make([]byte, 6))
	if _, err := RPiDeviceID(root); err == nil {
		t.Fatal("a zero MAC makes an identity")
	}
}

const pairingKnown = "B4AH-HBNW"
