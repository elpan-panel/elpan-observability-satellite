// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

//go:build !(android && cgo)

package android

import "errors"

// bindFD: binding to an Android network needs Android (and cgo); tests
// set Platform.Bind.
func bindFD(handle int64, fd uintptr) error {
	return wrapBindErr(errors.New("binding to an Android network needs Android"))
}
