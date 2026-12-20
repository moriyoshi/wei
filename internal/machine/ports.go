package machine

import (
	"fmt"
	"net"
	"strconv"
)

// PortRequest is a forwarded port as the spec asks for it.
type PortRequest struct {
	Guest       int
	Host        int
	HostIP      string // already defaulted to the server's forward address
	Protocol    string // "tcp" or "udp"
	AutoCorrect bool
}

// PlannedPort is a request with its final host port.
type PlannedPort struct {
	Guest     int
	Host      int // final
	HostIP    string
	Protocol  string
	Requested int
	Corrected bool
}

// PortProbe tells the planner what is already taken.
type PortProbe struct {
	// InUse reports whether something listens on ip:port. For a machine that
	// is being restarted its own earlier listeners are gone already.
	InUse func(ip string, port int, proto string) bool
	// Reserved reports ports no machine may take (the web UI, Incus's API).
	Reserved func(ip string, port int, proto string) bool
}

// PlanPorts fixes the host port of every request. A taken port fails with a
// message that names it and says what to do, unless the request asks for
// auto_correct, in which case the next free port above it is used. Ports
// chosen for earlier requests count as taken for later ones, so two requests
// never end up on the same port.
func PlanPorts(reqs []PortRequest, probe PortProbe) ([]PlannedPort, error) {
	claimed := map[string]bool{}
	key := func(ip string, port int, proto string) string { return proto + "|" + ip + "|" + strconv.Itoa(port) }
	busy := func(r PortRequest, port int) bool {
		if claimed[key(r.HostIP, port, r.Protocol)] {
			return true
		}
		if probe.Reserved != nil && probe.Reserved(r.HostIP, port, r.Protocol) {
			return true
		}
		return probe.InUse != nil && probe.InUse(r.HostIP, port, r.Protocol)
	}
	out := make([]PlannedPort, 0, len(reqs))
	for _, r := range reqs {
		host := r.Host
		if busy(r, host) {
			if !r.AutoCorrect {
				return nil, fmt.Errorf("host port %d/%s on %s is already in use (forwarding guest port %d); "+
					"stop whatever uses it, pick another port, or set auto_correct", r.Host, r.Protocol, r.HostIP, r.Guest)
			}
			found := false
			for p := r.Host + 1; p <= 65535; p++ {
				if !busy(r, p) {
					host, found = p, true
					break
				}
			}
			if !found {
				return nil, fmt.Errorf("no free host port above %d/%s on %s for guest port %d", r.Host, r.Protocol, r.HostIP, r.Guest)
			}
		}
		claimed[key(r.HostIP, host, r.Protocol)] = true
		out = append(out, PlannedPort{Guest: r.Guest, Host: host, HostIP: r.HostIP, Protocol: r.Protocol,
			Requested: r.Host, Corrected: host != r.Host})
	}
	return out, nil
}

// Records converts a plan to what is stored on the instance.
func Records(plan []PlannedPort) []PortRecord {
	out := make([]PortRecord, len(plan))
	for i, p := range plan {
		out[i] = PortRecord{Guest: p.Guest, Host: p.Host, HostIP: p.HostIP, Protocol: p.Protocol, Requested: p.Requested}
	}
	return out
}

// ListenAddr formats ip:port, bracketing IPv6.
func ListenAddr(ip string, port int) string { return net.JoinHostPort(ip, strconv.Itoa(port)) }

// HostProbe checks real host listeners by trying to bind.
func HostProbe(reserved func(ip string, port int, proto string) bool) PortProbe {
	return PortProbe{Reserved: reserved, InUse: func(ip string, port int, proto string) bool {
		addr := ListenAddr(ip, port)
		switch proto {
		case "udp":
			c, err := net.ListenPacket("udp", addr)
			if err != nil {
				return true
			}
			_ = c.Close()
		default:
			l, err := net.Listen("tcp", addr)
			if err != nil {
				return true
			}
			l.Close()
		}
		return false
	}}
}
