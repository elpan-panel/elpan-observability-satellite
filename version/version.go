// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

// Package version holds the software version, set at build time with
// -ldflags "-X github.com/elpan-panel/elpan-observability-satellite/version.Version=...".
package version

// Version is the satellite's version, sent at registration and as
// elpan.satellite.version.
var Version = "0.1.0-dev"
