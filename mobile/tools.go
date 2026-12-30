// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

//go:build tools

package mobile

// gomobile bind needs golang.org/x/mobile/bind in the module graph; this
// keeps it there without the core module (../go.mod) depending on it.
import _ "golang.org/x/mobile/bind"
