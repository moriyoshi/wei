package tailnetsim

import (
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"syscall"
)

func htons(v uint16) uint16 { return v<<8 | v>>8 }

// meter lists the packets that leave through an interface: the simulation runs
// in a namespace whose only way out is a dummy interface, so this is everything
// that tried to leave. Neighbour and router discovery of the interface itself
// are not counted: they are the kernel talking to nothing.
type meter struct {
	mu   sync.Mutex
	seen map[string]int
	n    int
}

func startMeter(ifname string, log *slog.Logger) (*meter, error) {
	ifi, err := net.InterfaceByName(ifname)
	if err != nil {
		return nil, err
	}
	fd, err := syscall.Socket(syscall.AF_PACKET, syscall.SOCK_DGRAM, int(htons(syscall.ETH_P_ALL)))
	if err != nil {
		return nil, fmt.Errorf("the meter: %w", err)
	}
	if err := syscall.Bind(fd, &syscall.SockaddrLinklayer{Protocol: htons(syscall.ETH_P_ALL), Ifindex: ifi.Index}); err != nil {
		return nil, err
	}
	m := &meter{seen: map[string]int{}}
	go func() {
		buf := make([]byte, 65536)
		for {
			n, from, err := syscall.Recvfrom(fd, buf, 0)
			if err != nil {
				return
			}
			if ll, ok := from.(*syscall.SockaddrLinklayer); ok && ll.Pkttype != syscall.PACKET_OUTGOING {
				continue
			}
			d, ok := describe(buf[:n])
			if !ok {
				continue
			}
			m.mu.Lock()
			m.seen[d]++
			m.n++
			m.mu.Unlock()
			log.Warn("a packet tried to leave", "packet", d)
		}
	}()
	return m, nil
}

func (m *meter) count() int { m.mu.Lock(); defer m.mu.Unlock(); return m.n }

func (m *meter) lines() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for k, v := range m.seen {
		out = append(out, fmt.Sprintf("%dx %s", v, k))
	}
	sort.Strings(out)
	return out
}

// describe summarises an IP packet; ok is false for what is not counted.
func describe(p []byte) (string, bool) {
	if len(p) < 1 {
		return "", false
	}
	var src, dst netip.Addr
	var proto byte
	var l4 []byte
	switch p[0] >> 4 {
	case 4:
		if len(p) < 20 {
			return "short ipv4", true
		}
		ihl := int(p[0]&15) * 4
		src, _ = netip.AddrFromSlice(p[12:16])
		dst, _ = netip.AddrFromSlice(p[16:20])
		proto, l4 = p[9], p[min(ihl, len(p)):]
	case 6:
		if len(p) < 40 {
			return "short ipv6", true
		}
		src, _ = netip.AddrFromSlice(p[8:24])
		dst, _ = netip.AddrFromSlice(p[24:40])
		proto, l4 = p[6], p[40:]
		if proto == 58 && len(l4) > 0 && (l4[0] >= 133 && l4[0] <= 137 || l4[0] == 143) {
			return "", false // router and neighbour discovery, multicast listener reports
		}
		if dst.IsMulticast() && proto == 58 {
			return "", false
		}
	default:
		return fmt.Sprintf("non-ip %x", p[:min(8, len(p))]), true
	}
	port := ""
	if (proto == 6 || proto == 17) && len(l4) >= 4 {
		port = fmt.Sprintf(":%d", int(l4[2])<<8|int(l4[3]))
	}
	name := map[byte]string{6: "tcp", 17: "udp", 1: "icmp", 58: "icmp6"}[proto]
	if name == "" {
		name = fmt.Sprint("proto", proto)
	}
	return strings.TrimSpace(fmt.Sprintf("%s %s > %s%s", name, src, dst, port)), true
}
