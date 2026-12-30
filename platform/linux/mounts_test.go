// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package linux

import "testing"

const mountinfo = `1203 1100 0:73 / / rw,relatime - overlay overlay rw
1250 1203 0:31 /alice/.local/share/containers/storage/volumes/3f2a9c0e5b1d4e6f8a7b9c0d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e0f/_data /var/lib/elpan-satellite rw,nosuid,nodev,relatime master:1 - btrfs /dev/nvme0n1p3 rw
1251 1203 0:31 /alice/.local/share/containers/storage/volumes/elpan-satellite/_data /var/lib/named rw - btrfs /dev/nvme0n1p3 rw
1252 1203 0:31 /srv/sat\040state /var/lib/bind rw - btrfs /dev/nvme0n1p3 rw
`

func TestAnonymousVolume(t *testing.T) {
	if !AnonymousVolume(mountinfo, "/var/lib/elpan-satellite/") {
		t.Fatal("an anonymous volume was not seen")
	}
	if AnonymousVolume(mountinfo, "/var/lib/named") || AnonymousVolume(mountinfo, "/var/lib/bind") {
		t.Fatal("a named volume or a bind mount is anonymous")
	}
	if AnonymousVolume(mountinfo, "/var/lib/none") {
		t.Fatal("an unmounted directory is anonymous")
	}
}
