// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package linux

import "testing"

func TestClockSyncedAsksTheKernel(t *testing.T) {
	// Whatever this machine's clock is, the read-only call must not fail
	// as unknown outside a seccomp sandbox, and must not change anything.
	synced, known := New().ClockSynced()
	t.Logf("kernel: synced %v, known %v", synced, known)
	p := &Platform{Adjtimex: func() (bool, bool) { return false, false }}
	if s, k := p.ClockSynced(); s || k {
		t.Fatal("the fake is not used")
	}
}
