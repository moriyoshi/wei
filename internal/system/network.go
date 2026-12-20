package system

import (
	"bufio"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/lxc/incus-os/incus-osd/api"
)

// route is one IPv4 route from /proc/net/route.
type route struct {
	iface string
	dest  netip.Prefix
	via   netip.Addr
}

// readRoutes parses /proc/net/route. A host without it (or with IPv6 only)
// yields no routes, which only affects the reported role of an interface.
func (h *Host) readRoutes() []route {
	f, err := os.Open(h.path("proc/net/route"))
	if err != nil {
		return nil
	}
	defer f.Close()
	return parseRoutes(f)
}

func parseRoutes(r io.Reader) []route {
	var out []route
	sc := bufio.NewScanner(r)
	sc.Scan() // header
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 8 {
			continue
		}
		flags, err := strconv.ParseUint(f[3], 16, 32)
		if err != nil || flags&1 == 0 { // RTF_UP
			continue
		}
		dest, ok1 := hexIPv4(f[1])
		gw, ok2 := hexIPv4(f[2])
		mask, ok3 := hexIPv4(f[7])
		if !ok1 || !ok2 || !ok3 {
			continue
		}
		m := mask.As4()
		ones, bits := net.IPMask(m[:]).Size()
		if bits == 0 { // non-contiguous mask
			continue
		}
		rt := route{iface: f[0], dest: netip.PrefixFrom(dest, ones)}
		if !gw.IsUnspecified() {
			rt.via = gw
		}
		out = append(out, rt)
	}
	return out
}

// hexIPv4 decodes /proc/net/route's host-order hex words.
func hexIPv4(s string) (netip.Addr, bool) {
	n, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return netip.Addr{}, false
	}
	var b [4]byte
	binary.LittleEndian.PutUint32(b[:], uint32(n))
	return netip.AddrFrom4(b), true
}

// UsedIPv4Prefixes lists the IPv4 networks that are already in use on this
// host: every interface address and every route. Bootstrap uses it to pick a
// bridge subnet that clashes with nothing, which matters because every WSL
// distro shares one network namespace.
func (h *Host) UsedIPv4Prefixes() ([]netip.Prefix, error) {
	var used []netip.Prefix
	ifs, err := h.net.Interfaces()
	if err != nil {
		return nil, err
	}
	for _, ifi := range ifs {
		addrs, err := h.net.Addrs(ifi)
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if p, ok := ipnetPrefix(a); ok && p.Addr().Is4() {
				used = append(used, p.Masked())
			}
		}
	}
	for _, rt := range h.readRoutes() {
		if rt.dest.Bits() > 0 { // the default route covers everything
			used = append(used, rt.dest)
		}
	}
	return used, nil
}

// InterfaceNames returns the names of all interfaces (for bridge-name checks).
func (h *Host) InterfaceNames() ([]string, error) {
	ifs, err := h.net.Interfaces()
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(ifs))
	for _, i := range ifs {
		names = append(names, i.Name)
	}
	return names, nil
}

func ipnetPrefix(a net.Addr) (netip.Prefix, bool) {
	n, ok := a.(*net.IPNet)
	if !ok {
		return netip.Prefix{}, false
	}
	ip, ok := netip.AddrFromSlice(n.IP)
	if !ok {
		return netip.Prefix{}, false
	}
	ones, _ := n.Mask.Size()
	return netip.PrefixFrom(ip.Unmap(), ones), true
}

func (h *Host) ifaceFile(name string, parts ...string) string {
	b, _ := os.ReadFile(h.path(append([]string{"sys/class/net", name}, parts...)...))
	return strings.TrimSpace(string(b))
}

func (h *Host) ifaceStat(name, stat string) int {
	n, _ := strconv.ParseInt(h.ifaceFile(name, "statistics", stat), 10, 64)
	return int(n)
}

// Network builds GET /1.0/system/network. It never fails: incusd calls it for
// `incus network list` and gives up on the whole listing if it errors, so
// whatever can be read is returned and the rest is left out.
//
// The roles are derived, not configured (there is no network manager here to
// configure): every interface except loopback and veth pairs gets "instances",
// the same set incusd lists on a host that isn't IncusOS, and the interface
// holding the default route also gets "management".
func (h *Host) Network() api.SystemNetwork {
	ret := api.SystemNetwork{
		Config: &api.SystemNetworkConfig{
			DNS:  &api.SystemNetworkDNS{Hostname: h.Hostname()},
			Time: &api.SystemNetworkTime{Timezone: h.timezone()},
		},
		State: api.SystemNetworkState{Interfaces: map[string]api.SystemNetworkInterfaceState{}},
	}
	h.fillDNS(ret.Config.DNS)

	ifs, err := h.net.Interfaces()
	if err != nil {
		h.log.Warn("listing network interfaces failed", "error", err)
		return ret
	}
	routes := h.readRoutes()
	defaultIface := ""
	for _, rt := range routes {
		if rt.dest.Bits() == 0 && rt.via.IsValid() {
			defaultIface = rt.iface
			break
		}
	}
	for _, ifi := range ifs {
		st := api.SystemNetworkInterfaceState{
			Hwaddr: ifi.HardwareAddr.String(),
			MTU:    ifi.MTU,
			State:  h.linkState(ifi),
			Type:   h.linkType(ifi),
			Stats: api.SystemNetworkInterfaceStats{
				RXBytes: h.ifaceStat(ifi.Name, "rx_bytes"), RXErrors: h.ifaceStat(ifi.Name, "rx_errors"),
				TXBytes: h.ifaceStat(ifi.Name, "tx_bytes"), TXErrors: h.ifaceStat(ifi.Name, "tx_errors"),
			},
		}
		if speed, err := strconv.Atoi(h.ifaceFile(ifi.Name, "speed")); err == nil && speed > 0 {
			st.Speed = strconv.Itoa(speed) + "Mbit/s"
		}
		addrs, err := h.net.Addrs(ifi)
		if err != nil {
			h.log.Warn("reading interface addresses failed", "interface", ifi.Name, "error", err)
		}
		for _, a := range addrs {
			if p, ok := ipnetPrefix(a); ok {
				st.Addresses = append(st.Addresses, p.Addr().String())
			}
		}
		for _, rt := range routes {
			if rt.iface != ifi.Name {
				continue
			}
			r := api.SystemNetworkRoute{To: rt.dest.String()}
			if rt.dest.Bits() == 0 {
				r.To = "default"
			}
			if rt.via.IsValid() {
				r.Via = rt.via.String()
			}
			st.Routes = append(st.Routes, r)
		}
		if ifi.Flags&net.FlagLoopback == 0 && !strings.HasPrefix(ifi.Name, "veth") {
			st.Roles = append(st.Roles, api.SystemNetworkInterfaceRoleInstances)
		}
		if ifi.Name == defaultIface {
			st.Roles = append(st.Roles, api.SystemNetworkInterfaceRoleManagement)
		}
		ret.State.Interfaces[ifi.Name] = st
	}
	return ret
}

func (h *Host) linkState(ifi net.Interface) string {
	switch h.ifaceFile(ifi.Name, "operstate") {
	case "up":
		return "up"
	case "down", "lowerlayerdown", "notpresent":
		return "down"
	}
	// Loopback and some virtual links report "unknown" while working.
	if ifi.Flags&net.FlagUp != 0 {
		return "up"
	}
	return "down"
}

func (h *Host) linkType(ifi net.Interface) string {
	if ifi.Flags&net.FlagLoopback != 0 {
		return "loopback"
	}
	if st, err := os.Stat(h.path("sys/class/net", ifi.Name, "bridge")); err == nil && st.IsDir() {
		return "bridge"
	}
	return "interface"
}

func (h *Host) timezone() string {
	if tz, err := h.readTrim("etc/timezone"); err == nil && tz != "" {
		return tz
	}
	if dest, err := os.Readlink(h.path("etc/localtime")); err == nil {
		if _, after, ok := strings.Cut(dest, "zoneinfo/"); ok && after != "" {
			return after
		}
	}
	return "UTC"
}

func (h *Host) fillDNS(d *api.SystemNetworkDNS) {
	f, err := os.Open(h.path("etc/resolv.conf"))
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "nameserver":
			d.Nameservers = append(d.Nameservers, fields[1])
		case "search":
			d.SearchDomains = append(d.SearchDomains, fields[1:]...)
		}
	}
	sort.Strings(d.SearchDomains)
}
