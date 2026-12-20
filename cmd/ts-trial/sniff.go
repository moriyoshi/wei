package main

import (
	"fmt"
	"net"
	"net/netip"
	"os"
	"syscall"
	"time"
)

func htons(v uint16) uint16 { return v<<8 | v>>8 }

// sniff prints one line for every packet that leaves through the interface, until
// killed: the trial runs in a namespace whose only way out is a dummy interface,
// so this is the list of everything that tried to leave.
func sniff(ifname string) error {
	ifi, err := net.InterfaceByName(ifname)
	if err != nil {
		return err
	}
	fd, err := syscall.Socket(syscall.AF_PACKET, syscall.SOCK_DGRAM, int(htons(syscall.ETH_P_ALL)))
	if err != nil {
		return err
	}
	if err := syscall.Bind(fd, &syscall.SockaddrLinklayer{Protocol: htons(syscall.ETH_P_ALL), Ifindex: ifi.Index}); err != nil {
		return err
	}
	buf := make([]byte, 65536)
	for {
		n, from, err := syscall.Recvfrom(fd, buf, 0)
		if err != nil {
			return err
		}
		// Only what we send: outgoing packets are PACKET_OUTGOING (4).
		if ll, ok := from.(*syscall.SockaddrLinklayer); ok && ll.Pkttype != syscall.PACKET_OUTGOING {
			continue
		}
		fmt.Fprintf(os.Stdout, "%s %s\n", time.Now().Format("15:04:05.000"), describe(buf[:n]))
	}
}

func describe(p []byte) string {
	if len(p) < 1 {
		return "empty"
	}
	var src, dst netip.Addr
	var proto byte
	var l4 []byte
	switch p[0] >> 4 {
	case 4:
		if len(p) < 20 {
			return "short ipv4"
		}
		ihl := int(p[0]&15) * 4
		src, _ = netip.AddrFromSlice(p[12:16])
		dst, _ = netip.AddrFromSlice(p[16:20])
		proto, l4 = p[9], p[min(ihl, len(p)):]
	case 6:
		if len(p) < 40 {
			return "short ipv6"
		}
		src, _ = netip.AddrFromSlice(p[8:24])
		dst, _ = netip.AddrFromSlice(p[24:40])
		proto, l4 = p[6], p[40:]
	default:
		return fmt.Sprintf("non-ip %x", p[:min(8, len(p))])
	}
	port := ""
	if (proto == 6 || proto == 17) && len(l4) >= 4 {
		port = fmt.Sprintf(":%d", int(l4[2])<<8|int(l4[3]))
	}
	if proto == 17 && port == ":53" && len(l4) > 20 {
		port += " " + dnsName(l4[8:])
	}
	name := map[byte]string{6: "tcp", 17: "udp", 1: "icmp", 58: "icmp6"}[proto]
	if name == "" {
		name = fmt.Sprint("proto", proto)
	}
	extra := ""
	if proto == 6 && len(l4) >= 14 && l4[13]&2 != 0 {
		extra = " SYN"
	}
	return fmt.Sprintf("%s %s > %s%s len=%d%s", name, src, dst, port, len(p), extra)
}

// dnsName reads the first question of a DNS query.
func dnsName(m []byte) string {
	if len(m) < 13 {
		return ""
	}
	typ := ""
	var name []byte
	for i := 12; i < len(m); {
		l := int(m[i])
		if l == 0 {
			if i+3 < len(m) {
				typ = fmt.Sprintf(" type=%d", int(m[i+1])<<8|int(m[i+2]))
			}
			break
		}
		if i+1+l > len(m) {
			break
		}
		if len(name) > 0 {
			name = append(name, '.')
		}
		name = append(name, m[i+1:i+1+l]...)
		i += 1 + l
	}
	return "q=" + string(name) + typ
}
