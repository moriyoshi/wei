//go:build !linux

package egress

import (
	"errors"
	"net"
	"net/netip"
	"syscall"
)

func originalDst(*net.TCPConn) (netip.AddrPort, error) {
	return netip.AddrPort{}, errors.New("the original destination of a redirected connection is read on Linux only")
}

func listenControl(network, address string, c syscall.RawConn) error { return nil }
