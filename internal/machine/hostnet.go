package machine

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
)

// HostRoutes lists the host's IPv4 interface addresses and kernel routes, for
// CheckSubnet. It reads /proc/net/route rather than speaking netlink: that
// needs no extra module and gives the same destinations.
func HostRoutes() ([]HostRoute, error) {
	var out []HostRoute
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	for _, ifc := range ifaces {
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok {
				if p, ok := prefixOf(ipn); ok {
					out = append(out, HostRoute{Dest: p, Link: ifc.Name})
				}
			}
		}
	}
	f, err := os.Open("/proc/net/route")
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, err
	}
	defer f.Close()
	routes, err := parseProcRoutes(f)
	if err != nil {
		return nil, err
	}
	return append(out, routes...), nil
}

func prefixOf(n *net.IPNet) (netip.Prefix, bool) {
	ip, ok := netip.AddrFromSlice(n.IP)
	if !ok || !ip.Unmap().Is4() {
		return netip.Prefix{}, false
	}
	ones, _ := n.Mask.Size()
	return netip.PrefixFrom(ip.Unmap(), ones).Masked(), true
}

// parseProcRoutes reads the format of /proc/net/route: addresses are
// little-endian hex.
func parseProcRoutes(r *os.File) ([]HostRoute, error) {
	var out []HostRoute
	sc := bufio.NewScanner(r)
	sc.Scan() // header
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 8 {
			continue
		}
		dest, err1 := strconv.ParseUint(f[1], 16, 32)
		mask, err2 := strconv.ParseUint(f[7], 16, 32)
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("malformed route line %q", sc.Text())
		}
		var d [4]byte
		binary.LittleEndian.PutUint32(d[:], uint32(dest))
		// The mask is little-endian too: count its bits in network order.
		var mb [4]byte
		binary.LittleEndian.PutUint32(mb[:], uint32(mask))
		ones := 0
		for _, b := range mb {
			for ; b&0x80 != 0; b <<= 1 {
				ones++
			}
		}
		out = append(out, HostRoute{Dest: netip.PrefixFrom(netip.AddrFrom4(d), ones).Masked(), Link: f[0]})
	}
	return out, sc.Err()
}
