// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

//go:build linux

package linux

import (
	"golang.org/x/sys/unix"
)

// maxErrorLimit is the kernel's NTP_PHASE_LIMIT in microseconds: the
// maximum error it reports once nothing disciplines the clock.
const maxErrorLimit = 16_000_000

// ClockSynced asks the kernel, read-only (adjtimex with modes 0, which
// needs no privilege): synchronised when the clock state is not
// TIME_ERROR, STA_UNSYNC is clear and the maximum error is under the
// kernel's limit. known is false when the call is refused (a seccomp
// filter).
func (p *Platform) ClockSynced() (synced, known bool) {
	if p.Adjtimex != nil {
		return p.Adjtimex()
	}
	var tx unix.Timex
	state, err := unix.Adjtimex(&tx)
	if err != nil {
		return false, false
	}
	return state != unix.TIME_ERROR && tx.Status&unix.STA_UNSYNC == 0 && tx.Maxerror < maxErrorLimit, true
}
