//go:build linux

package egress

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"syscall"
)

// soOriginalDst is SO_ORIGINAL_DST of the netfilter (linux/netfilter_ipv4.h): the destination a connection had before the firewall
// redirected it. Reading it needs no privilege.
const soOriginalDst = 80

// originalDst returns where a redirected connection was going. The kernel fills a struct sockaddr_in; Go's syscall package has no
// call for it, but the one for an IPv6 multicast request returns the same bytes (16 of 20): family, port, address.
func originalDst(c *net.TCPConn) (netip.AddrPort, error) {
	rc, err := c.SyscallConn()
	if err != nil {
		return netip.AddrPort{}, err
	}
	var out netip.AddrPort
	var serr error
	if err := rc.Control(func(fd uintptr) {
		m, e := syscall.GetsockoptIPv6Mreq(int(fd), syscall.SOL_IP, soOriginalDst)
		if e != nil {
			serr = e
			return
		}
		b := m.Multiaddr
		if binary.NativeEndian.Uint16(b[0:2]) != syscall.AF_INET { // the family is in host order
			serr = fmt.Errorf("the original destination is of family %d, not IPv4", binary.NativeEndian.Uint16(b[0:2]))
			return
		}
		out = netip.AddrPortFrom(netip.AddrFrom4([4]byte(b[4:8])), binary.BigEndian.Uint16(b[2:4]))
	}); err != nil {
		return netip.AddrPort{}, err
	}
	if serr != nil {
		if errors.Is(serr, syscall.ENOENT) {
			return netip.AddrPort{}, errors.New("the connection was not redirected (it came to this address directly)")
		}
		return netip.AddrPort{}, serr
	}
	return out, nil
}

// freebind is IP_FREEBIND: a socket may be bound to an address that is not (yet) on this computer, such as the gateway of an
// isolated network whose bridge Incus has not brought up. Setting it needs no privilege.
const freebind = 15

func listenControl(network, address string, c syscall.RawConn) error {
	var serr error
	if err := c.Control(func(fd uintptr) {
		serr = syscall.SetsockoptInt(int(fd), syscall.SOL_IP, freebind, 1)
	}); err != nil {
		return err
	}
	return serr
}
