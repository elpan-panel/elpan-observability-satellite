// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

//go:build linux || android

package android

import (
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"

	"github.com/elpan-panel/elpan-observability-satellite/platform"
)

// listenICMP opens a datagram ping socket (network udp4 or udp6), lets
// bind bind it to a network before anything is sent, and returns it as a
// packet socket that takes *net.UDPAddr destinations, as the icmp check
// writes them.
func listenICMP(network string, bind func(fd uintptr) error) (net.PacketConn, error) {
	family, proto := syscall.AF_INET, syscall.IPPROTO_ICMP
	var sa syscall.Sockaddr = &syscall.SockaddrInet4{}
	if network == "udp6" {
		family, proto = syscall.AF_INET6, syscall.IPPROTO_ICMPV6
		sa = &syscall.SockaddrInet6{}
	}
	fd, err := syscall.Socket(family, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC|syscall.SOCK_NONBLOCK, proto)
	if err != nil {
		if errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM) ||
			errors.Is(err, syscall.EPROTONOSUPPORT) || errors.Is(err, syscall.EAFNOSUPPORT) {
			return nil, fmt.Errorf("%w: %v", platform.ErrICMPNotPermitted, err)
		}
		return nil, os.NewSyscallError("socket", err)
	}
	if err := bind(uintptr(fd)); err != nil {
		syscall.Close(fd)
		return nil, err
	}
	if err := syscall.Bind(fd, sa); err != nil {
		syscall.Close(fd)
		return nil, os.NewSyscallError("bind", err)
	}
	f := os.NewFile(uintptr(fd), "icmp")
	defer f.Close() // FilePacketConn dups it
	return net.FilePacketConn(f)
}
