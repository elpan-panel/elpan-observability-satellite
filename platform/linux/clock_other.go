// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

//go:build !linux

package linux

// ClockSynced cannot ask the kernel off Linux.
func (p *Platform) ClockSynced() (synced, known bool) {
	if p.Adjtimex != nil {
		return p.Adjtimex()
	}
	return false, false
}
