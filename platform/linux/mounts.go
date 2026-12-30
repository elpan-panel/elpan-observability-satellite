// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package linux

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// An anonymous container volume: docker's and podman's are a directory
// named by 64 hex characters, with the data in _data.
var anonVolume = regexp.MustCompile(`/volumes/[0-9a-f]{64}/_data$`)

// AnonymousVolume reports whether dir is mounted from an anonymous
// container volume, the one a runtime makes for the image's VOLUME when no
// volume is given. Such a state directory is lost when the container is
// recreated, so the satellite would come back as a new device.
func AnonymousVolume(mountinfo, dir string) bool {
	dir = filepath.Clean(dir)
	sc := bufio.NewScanner(strings.NewReader(mountinfo))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	anon := false
	for sc.Scan() {
		// id parent major:minor root mountpoint options ... - fstype source superopts
		f := strings.Fields(sc.Text())
		if len(f) < 5 || unescape(f[4]) != dir {
			continue
		}
		anon = anonVolume.MatchString(unescape(f[3])) // the last mount on dir wins
	}
	return anon
}

// unescape undoes mountinfo's octal escapes of space, tab, newline and backslash.
func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	r := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	return r.Replace(s)
}

// StateOnAnonymousVolume reads this process's mountinfo.
func StateOnAnonymousVolume(dir string) bool {
	b, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return false
	}
	return AnonymousVolume(string(b), dir)
}
