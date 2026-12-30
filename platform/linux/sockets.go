// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package linux

import (
	"context"
	"errors"
	"fmt"
	"net"
	"syscall"

	"golang.org/x/net/icmp"

	"github.com/elpan-panel/elpan-observability-satellite/platform"
)

// ListenUDP opens an unconnected UDP socket for QUIC.
func (p *Platform) ListenUDP(ctx context.Context, network string) (net.PacketConn, error) {
	var lc net.ListenConfig
	return lc.ListenPacket(ctx, network, ":0")
}

// ListenICMP opens a datagram ping socket: no privilege, but the process's
// group must be inside net.ipv4.ping_group_range (which also governs IPv6).
func (p *Platform) ListenICMP(network string) (net.PacketConn, error) {
	addr := "0.0.0.0"
	if network == "udp6" {
		addr = "::"
	}
	c, err := icmp.ListenPacket(network, addr)
	if err != nil {
		if errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM) ||
			errors.Is(err, syscall.EPROTONOSUPPORT) || errors.Is(err, syscall.EAFNOSUPPORT) {
			return nil, fmt.Errorf("%w: %v (net.ipv4.ping_group_range)", platform.ErrICMPNotPermitted, err)
		}
		return nil, err
	}
	return c, nil
}
