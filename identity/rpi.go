// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package identity

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrNotRPi is returned by RPiDeviceID on a machine that is not a
// Raspberry Pi (no serial number or no firmware MAC address).
var ErrNotRPi = errors.New("not a Raspberry Pi: no SoC serial or no firmware MAC address in the device tree")

// RPiDeviceID builds a Raspberry Pi's device id, rpi-<serial>-<mac>, from
// the hardware (reachability plan §2.2): the SoC serial from the device
// tree (else Serial in /proc/cpuinfo), and the MAC address the firmware
// writes into the device tree for the onboard Ethernet (the ethernet0
// alias), else for the onboard Wi-Fi. Never from an interface: a USB
// adapter, which can be swapped, must not become the identity.
//
// root is the filesystem root to read from ("/" on a real Pi; a test
// directory in tests).
func RPiDeviceID(root string) (string, error) {
	serial, err := rpiSerial(root)
	if err != nil {
		return "", err
	}
	mac, err := rpiMAC(root)
	if err != nil {
		return "", err
	}
	id := "rpi-" + serial + "-" + mac
	if !ValidDeviceID(id) {
		return "", fmt.Errorf("built device id %q does not have the protocol's form", id)
	}
	return id, nil
}

// RPiModel is the board's model as the firmware names it, or "".
func RPiModel(root string) string {
	b, err := os.ReadFile(filepath.Join(root, "sys/firmware/devicetree/base/model"))
	if err != nil {
		return ""
	}
	return cstring(b)
}

func rpiSerial(root string) (string, error) {
	if b, err := os.ReadFile(filepath.Join(root, "sys/firmware/devicetree/base/serial-number")); err == nil {
		if s := normSerial(cstring(b)); s != "" {
			return s, nil
		}
	}
	f, err := os.Open(filepath.Join(root, "proc/cpuinfo"))
	if err != nil {
		return "", ErrNotRPi
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if ok && strings.TrimSpace(k) == "Serial" {
			if s := normSerial(v); s != "" {
				return s, nil
			}
		}
	}
	return "", ErrNotRPi
}

func normSerial(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return ""
		}
	}
	if strings.Trim(s, "0") == "" {
		return ""
	}
	return s
}

// The device tree aliases to read a MAC from, in order: the onboard
// Ethernet, then the onboard Wi-Fi on a board without Ethernet.
var macAliases = []string{"ethernet0", "wifi0", "wlan0"}

func rpiMAC(root string) (string, error) {
	base := filepath.Join(root, "sys/firmware/devicetree/base")
	for _, alias := range macAliases {
		p, err := os.ReadFile(filepath.Join(base, "aliases", alias))
		if err != nil {
			continue
		}
		node := cstring(p)
		if !strings.HasPrefix(node, "/") {
			continue
		}
		for _, prop := range []string{"local-mac-address", "mac-address"} {
			b, err := os.ReadFile(filepath.Join(base, filepath.FromSlash(node), prop))
			if err != nil || len(b) != 6 || bytes.Equal(b, make([]byte, 6)) {
				continue
			}
			return fmt.Sprintf("%02x%02x%02x%02x%02x%02x", b[0], b[1], b[2], b[3], b[4], b[5]), nil
		}
	}
	return "", ErrNotRPi
}

// cstring is a device tree string property: NUL-terminated.
func cstring(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return strings.TrimSpace(string(b))
}
