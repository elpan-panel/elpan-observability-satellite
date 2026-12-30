// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

//go:build android && cgo

package android

/*
#cgo LDFLAGS: -landroid
#include <android/multinetwork.h>
#include <errno.h>

static int elpan_setsocknetwork(net_handle_t h, int fd) {
	return android_setsocknetwork(h, fd) == 0 ? 0 : errno;
}
*/
import "C"

import "syscall"

// bindFD binds a socket to an Android network (NDK, API 23+): EPERM for a
// network this app may not use, ENONET for one that is gone.
func bindFD(handle int64, fd uintptr) error {
	if rc := C.elpan_setsocknetwork(C.net_handle_t(handle), C.int(fd)); rc != 0 {
		return wrapBindErr(syscall.Errno(rc))
	}
	return nil
}
