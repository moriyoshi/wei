//go:build windows

package guest

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// Windows networks. Fixed addresses are made with the IP Helper API
// (CreateUnicastIpAddressEntry), on the interface whose MAC address is asked
// for, and taken off again with DeleteUnicastIpAddressEntry when they are no
// longer wanted; only addresses the agent made are ever removed. DHCP is left
// as it is: an interface with no fixed address is reported, not configured. The
// forwarded ports are let through the firewall with rules of our own name
// (winfw.go). The transparent way out of an isolated machine: the default route through the gateway (CreateIpForwardEntry2,
// route.go), the resolvers of the interface (netsh, winnet_dns.go) and the names of peers in the hosts file; what the agent
// made is recorded, and only that is removed. UNPROVEN: none of this has run on Windows.

var (
	iphlpapi                    = windows.NewLazySystemDLL("iphlpapi.dll")
	procConvertIfIndexToLuid    = iphlpapi.NewProc("ConvertInterfaceIndexToLuid")
	procCreateUnicastIPAddrEnty = iphlpapi.NewProc("CreateUnicastIpAddressEntry")
	procDeleteUnicastIPAddrEnty = iphlpapi.NewProc("DeleteUnicastIpAddressEntry")
	procSetComputerNameEx       = kernel32.NewProc("SetComputerNameExW")
	procCreateIPForwardEntry2   = iphlpapi.NewProc("CreateIpForwardEntry2")
	procDeleteIPForwardEntry2   = iphlpapi.NewProc("DeleteIpForwardEntry2")
	procGetIPForwardEntry2      = iphlpapi.NewProc("GetIpForwardEntry2")
)

// A Windows agent says it keeps the names of peers (the hosts file), the default route and the resolvers of the transparent
// way out, and takes `isolated` (and does nothing for it: there is no wait-online service to hold the boot).
func init() {
	extraCapabilities = append(extraCapabilities, api.CapNetHosts, api.CapNetGateway, api.CapNetPeersRouted)
}

// defaultHostsFile is %SystemRoot%\System32\drivers\etc\hosts.
func defaultHostsFile() string {
	dir, err := windows.GetSystemDirectory()
	if err != nil || dir == "" {
		dir = `C:\Windows\System32`
	}
	return filepath.Join(dir, "drivers", "etc", "hosts")
}

// initResolver: the resolvers of a Windows machine are those of its interfaces (winnet_dns.go), set with netsh.exe.
func (n *netManager) initResolver() {}

// winRoutes is the machine's routing table through the IP Helper API: the default route 0.0.0.0/0 through a gateway, with
// the metric of route.go on top of the interface's own. The row is its own key (the interface, the prefix and the next hop).
// UNPROVEN: none of this has run on Windows; the layout of the row is checked against the header by hand (winnet.go).
type winRoutes struct{}

func (winRoutes) Has(luid uint64, gw netip.Addr) (bool, error) {
	row := newDefaultRouteRow(luid, gw)
	r, _, _ := procGetIPForwardEntry2.Call(uintptr(unsafe.Pointer(&row)))
	switch r {
	case 0:
		// A route of that key with another metric is somebody's: it is not ours to claim.
		return row.Metric == defaultRouteMetric, nil
	case errIPNotFound:
		return false, nil
	}
	return false, syscall.Errno(r)
}

func (winRoutes) Add(luid uint64, gw netip.Addr) error {
	row := newDefaultRouteRow(luid, gw)
	r, _, _ := procCreateIPForwardEntry2.Call(uintptr(unsafe.Pointer(&row)))
	switch r {
	case 0:
		return nil
	case errObjectAlreadyExists:
		return fmt.Errorf("a default route through %s with another metric is there already", gw)
	}
	return syscall.Errno(r)
}

func (winRoutes) Del(luid uint64, gw netip.Addr) error {
	row := newDefaultRouteRow(luid, gw)
	r, _, _ := procDeleteIPForwardEntry2.Call(uintptr(unsafe.Pointer(&row)))
	if r != 0 && r != errIPNotFound {
		return syscall.Errno(r)
	}
	return nil
}

// The routes of routed peers (a /32 address, the host's address on the link, the peers' network through it) are rows of the same kind; the
// row's key is the interface, the prefix and the next hop. UNPROVEN, like the rest: none of this has run on Windows, and the on-link next hop
// (0.0.0.0) is the part to doubt first.
func (winRoutes) HasStatic(luid uint64, dst netip.Prefix, via netip.Addr) (bool, error) {
	row := newRouteRow(luid, dst, via)
	r, _, _ := procGetIPForwardEntry2.Call(uintptr(unsafe.Pointer(&row)))
	switch r {
	case 0:
		return row.Metric == defaultRouteMetric, nil
	case errIPNotFound:
		return false, nil
	}
	return false, syscall.Errno(r)
}

func (winRoutes) AddStatic(luid uint64, dst netip.Prefix, via netip.Addr) error {
	row := newRouteRow(luid, dst, via)
	r, _, _ := procCreateIPForwardEntry2.Call(uintptr(unsafe.Pointer(&row)))
	switch r {
	case 0:
		return nil
	case errObjectAlreadyExists:
		return fmt.Errorf("a route to %s with another metric is there already", dst)
	}
	return syscall.Errno(r)
}

func (winRoutes) DelStatic(luid uint64, dst netip.Prefix, via netip.Addr) error {
	row := newRouteRow(luid, dst, via)
	r, _, _ := procDeleteIPForwardEntry2.Call(uintptr(unsafe.Pointer(&row)))
	if r != 0 && r != errIPNotFound {
		return syscall.Errno(r)
	}
	return nil
}

// netshDNS sets the resolvers of an interface with netsh.exe from the system folder (never from PATH).
type netshDNS struct{}

func (netshDNS) Set(iface string, servers []string) error {
	for _, args := range netshDNSArgs(iface, servers) {
		if err := netsh(args...); err != nil {
			return err
		}
	}
	return nil
}

func (netshDNS) Reset(iface string, had []string) error {
	for _, args := range netshDNSResetArgs(iface, had) {
		if err := netsh(args...); err != nil {
			return err
		}
	}
	return nil
}

const (
	computerNamePhysicalDNSHostname = 5
	errObjectAlreadyExists          = 5010 // ERROR_OBJECT_ALREADY_EXISTS
	errIPNotFound                   = 1168 // ERROR_NOT_FOUND
)

// setComputerName sets the host name; it takes effect at the next restart.
func setComputerName(name string) error {
	p, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	r, _, e := procSetComputerNameEx.Call(computerNamePhysicalDNSHostname, uintptr(unsafe.Pointer(p)))
	if r == 0 {
		return e
	}
	return nil
}

func ifLuid(index int) (uint64, error) {
	var luid uint64
	r, _, _ := procConvertIfIndexToLuid.Call(uintptr(index), uintptr(unsafe.Pointer(&luid)))
	if r != 0 {
		return 0, syscall.Errno(r)
	}
	return luid, nil
}

func addAddress(luid uint64, p netip.Prefix) error {
	row := newUnicastRow(luid, p)
	r, _, _ := procCreateUnicastIPAddrEnty.Call(uintptr(unsafe.Pointer(&row)))
	if r != 0 && r != errObjectAlreadyExists {
		return syscall.Errno(r)
	}
	return nil
}

func delAddress(luid uint64, p netip.Prefix) error {
	row := newUnicastRow(luid, p)
	r, _, _ := procDeleteUnicastIPAddrEnty.Call(uintptr(unsafe.Pointer(&row)))
	if r != 0 && r != errIPNotFound {
		return syscall.Errno(r)
	}
	return nil
}

func prefixesOf(ifc net.Interface) []string {
	out := []string{}
	addrs, err := ifc.Addrs()
	if err != nil {
		return out
	}
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(ipn.IP); ok {
				ones, _ := ipn.Mask.Size()
				out = append(out, netip.PrefixFrom(ip.Unmap(), ones).String())
			}
		}
	}
	return out
}

func (n *netManager) applyLocked() (*api.NetworkStatus, bool) {
	st := &api.NetworkStatus{Interfaces: []api.InterfaceStatus{}}
	changed := false
	if h := n.state.Hostname; h != "" {
		st.Hostname = h
		label, _, _ := strings.Cut(h, ".")
		if !strings.EqualFold(currentComputerName(), label) {
			if err := setComputerName(label); err != nil {
				st.Warnings = append(st.Warnings, "hostname: "+err.Error())
			} else {
				changed = true
				st.Warnings = append(st.Warnings, fmt.Sprintf("hostname: the name %q takes effect when the machine restarts", label))
			}
		}
	}

	// The names of the peers; `isolated` is accepted and ignored.
	if err := n.applyHostsBlock(); err != nil {
		st.Warnings = append(st.Warnings, "hosts: "+err.Error())
	}

	byMAC, err := interfacesByMAC()
	if err != nil {
		st.Warnings = append(st.Warnings, "listing interfaces: "+err.Error())
	}
	if n.state.Applied == nil {
		n.state.Applied = map[string][]string{}
	}
	if n.state.Routes == nil {
		n.state.Routes = map[string]string{}
	}
	if n.state.DNSSet == nil {
		n.state.DNSSet = map[string][]string{}
	}
	if n.state.PeerRoutes == nil {
		n.state.PeerRoutes = map[string]api.PeerRoute{}
	}
	var routes routeTable = winRoutes{}
	if n.routes != nil {
		routes = n.routes
	}
	wantStatic := map[string]bool{}
	configured := map[string]bool{}
	for _, ic := range n.state.Interfaces {
		configured[ic.MAC] = true
		is := api.InterfaceStatus{MAC: ic.MAC, Mode: mode(ic), Addresses: []string{}}
		ifc, found := byMAC[ic.MAC]
		is.Found = found
		if found {
			is.Name = ifc.Name
			is.Up = ifc.Flags&net.FlagUp != 0
		}
		if is.Mode == api.ModeStatic {
			wantStatic[ic.MAC] = true
			if !found {
				is.Error = "no interface with this MAC address"
			} else {
				c, err := n.applyStatic(ifc, ic)
				changed = changed || c
				if err != nil {
					is.Error = err.Error()
				}
			}
		}
		if found {
			is.Addresses = prefixesOf(ifc)
			switch is.Mode {
			case api.ModeStatic:
				is.Applied = is.Error == "" && containsAll(is.Addresses, ic.Addresses)
			case api.ModeDHCP:
				is.Applied = hasGlobal(is.Addresses)
			}
		}
		// The default route (route.go); the interface that no longer has a gateway has the route of ours taken away.
		var luid uint64
		if found {
			if l, err := ifLuid(ifc.Index); err != nil {
				is.Error = errOr(is.Error, fmt.Errorf("find the interface: %w", err))
				found = false
			} else {
				luid = l
			}
		}
		c, routed, err := reconcileRoutes(routes, luid, found, ic.MAC, ic.Gateway, ic.PeerRoute, n.state.Routes, n.state.PeerRoutes)
		changed = changed || c
		is.Routed = routed
		if err != nil {
			st.Warnings = append(st.Warnings, fmt.Sprintf("%s: %v", ic.MAC, err))
			is.Error = errOr(is.Error, err)
		}
		st.Interfaces = append(st.Interfaces, is)
	}
	// Interfaces that are no longer configured: the route of ours goes too.
	for mac := range n.state.Routes {
		if configured[mac] {
			continue
		}
		var luid uint64
		ifc, ok := byMAC[mac]
		if ok {
			if l, err := ifLuid(ifc.Index); err == nil {
				luid = l
			} else {
				ok = false
			}
		}
		c, _, err := reconcileRoutes(routes, luid, ok, mac, "", nil, n.state.Routes, n.state.PeerRoutes)
		changed = changed || c
		if err != nil {
			st.Warnings = append(st.Warnings, fmt.Sprintf("%s: %v", mac, err))
		}
	}
	for mac := range n.state.PeerRoutes {
		if configured[mac] {
			continue
		}
		var luid uint64
		ifc, ok := byMAC[mac]
		if ok {
			if l, err := ifLuid(ifc.Index); err == nil {
				luid = l
			} else {
				ok = false
			}
		}
		c, _, err := reconcilePeerRoute(routes, luid, ok, mac, nil, n.state.PeerRoutes)
		changed = changed || c
		if err != nil {
			st.Warnings = append(st.Warnings, fmt.Sprintf("%s: %v", mac, err))
		}
	}
	changed = n.applyWindowsDNS(st, byMAC) || changed
	// Interfaces that used to be static and no longer are: our addresses go.
	for mac, addrs := range n.state.Applied {
		if wantStatic[mac] {
			continue
		}
		if ifc, ok := byMAC[mac]; ok {
			if luid, err := ifLuid(ifc.Index); err == nil {
				for _, a := range addrs {
					if p, err := netip.ParsePrefix(a); err == nil && delAddress(luid, p) == nil {
						changed = true
					}
				}
			}
		}
		delete(n.state.Applied, mac)
	}

	if len(n.state.OpenPorts) > 0 || len(n.state.FWApplied) > 0 {
		now, problems := reconcileFirewall(netshFirewall{}, n.state.OpenPorts, n.state.FWApplied)
		if !slices.Equal(now, n.state.FWApplied) {
			n.state.FWApplied = now
			changed = true
		}
		st.Warnings = append(st.Warnings, problems...)
	}
	return st, changed
}

func errOr(cur string, err error) string {
	if cur != "" {
		return cur
	}
	return err.Error()
}

// applyWindowsDNS sets the resolvers of the interfaces that carry the transparent way out, and puts back what it set on the
// others (winnet_dns.go). The status says "netsh" when every interface it was to set has them, "not set" when not. The resolvers
// are the list the host sent, or the agent's own resolver while the machine is pointed at it (resolver_win.go).
func (n *netManager) applyWindowsDNS(st *api.NetworkStatus, byMAC map[string]net.Interface) bool {
	changed, failed, targets := n.reconcileWindowsDNS(n.dnsSetter(), st, byMAC)
	if len(n.state.DNS) > 0 {
		st.DNS = "netsh"
		if failed {
			st.DNS = "not set"
			if targets == 0 {
				st.Warnings = append(st.Warnings, "dns: no interface with a fixed address to set the resolvers on: resolvers not set")
			}
		}
	}
	return changed
}

// dnsSetter is what sets the interfaces' resolvers: netsh.exe, or the fake of a test.
func (n *netManager) dnsSetter() dnsSetter {
	if n.dns != nil {
		return n.dns
	}
	return netshDNS{}
}

// interfacesByMAC lists the machine's interfaces by MAC address (the first of any that share one).
func interfacesByMAC() (map[string]net.Interface, error) {
	byMAC := map[string]net.Interface{}
	ifs, err := net.Interfaces()
	if err != nil {
		return byMAC, err
	}
	for _, i := range ifs {
		if len(i.HardwareAddr) > 0 {
			if _, dup := byMAC[i.HardwareAddr.String()]; !dup {
				byMAC[i.HardwareAddr.String()] = i
			}
		}
	}
	return byMAC, nil
}

// setResolverDNS makes servers the resolvers of the interfaces the agent manages, in place of the host's list (resolver_win.go: the
// machine is pointed at the agent's own resolver), or takes them back when there are none, and says how it went. The interfaces' resolvers are
// kept by one owner: the record is DNSSet, and what was not set here is never reset.
func (n *netManager) setResolverDNS(servers []string) dnsOutcome {
	n.mu.Lock()
	defer n.mu.Unlock()
	was := slices.Clone(n.state.ResolverDNS)
	n.state.ResolverDNS = slices.Clone(servers)
	byMAC, err := interfacesByMAC()
	st := &api.NetworkStatus{}
	if err != nil {
		st.Warnings = append(st.Warnings, "listing interfaces: "+err.Error())
	}
	changed, failed, targets := n.reconcileWindowsDNS(n.dnsSetter(), st, byMAC)
	if changed || !slices.Equal(was, n.state.ResolverDNS) {
		_ = n.saveLocked()
	}
	out := dnsOutcome{Warnings: st.Warnings, Interfaces: targets}
	if len(servers) > 0 {
		out.Set = !failed && targets > 0
		if targets == 0 {
			out.Warnings = append(out.Warnings, "the machine has no interface with a fixed address to set the resolver on")
		}
	}
	return out
}

func (n *netManager) applyStatic(ifc net.Interface, ic api.InterfaceConfig) (bool, error) {
	luid, err := ifLuid(ifc.Index)
	if err != nil {
		return false, fmt.Errorf("find the interface: %w", err)
	}
	have := map[netip.Prefix]bool{}
	for _, s := range prefixesOf(ifc) {
		if p, err := netip.ParsePrefix(s); err == nil {
			have[p] = true
		}
	}
	changed := false
	var firstErr error
	for _, s := range ic.Addresses {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			firstErr = err
			continue
		}
		if have[p] {
			continue
		}
		if err := addAddress(luid, p); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("add %s: %w", s, err)
			}
			continue
		}
		changed = true
	}
	for _, old := range n.state.Applied[ic.MAC] {
		if slices.Contains(ic.Addresses, old) {
			continue
		}
		if p, err := netip.ParsePrefix(old); err == nil && delAddress(luid, p) == nil {
			changed = true
		}
	}
	if firstErr == nil {
		n.state.Applied[ic.MAC] = slices.Clone(ic.Addresses)
	} else if _, ok := n.state.Applied[ic.MAC]; !ok {
		n.state.Applied[ic.MAC] = nil
	}
	return changed, firstErr
}

func currentComputerName() string {
	var buf [256]uint16
	n := uint32(len(buf))
	if err := syscall.GetComputerName(&buf[0], &n); err != nil {
		return ""
	}
	return syscall.UTF16ToString(buf[:n])
}

// run applies the persisted state, and again every minute: Windows has no
// netlink to wait on, and a DHCP lease or a driver reset can take an address.
func (n *netManager) run(ctx context.Context) {
	n.reapply()
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-n.wake:
		case <-t.C:
			n.reapply()
		}
	}
}

// checkNetworkHere refuses nothing now: the agent keeps the names of peers, takes `isolated` (and ignores it: Windows has no
// wait-online service of ours to hold the boot), and the gateway and the resolvers; the firewall ports are its own.
func checkNetworkHere(cfg *api.NetworkConfig) error { return nil }

// netshFirewall makes the rules with netsh.exe from the system folder, never
// from PATH. The names and numbers it is given are ours (see fwRuleName).
type netshFirewall struct{}

func netshPath() string {
	dir, err := windows.GetSystemDirectory()
	if err != nil || dir == "" {
		dir = `C:\Windows\System32`
	}
	return filepath.Join(dir, "netsh.exe")
}

func netsh(args ...string) error {
	cmd := exec.Command(netshPath(), args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("netsh %s: %v: %s", args[2], err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (netshFirewall) Has(name string) (bool, error) {
	cmd := exec.Command(netshPath(), "advfirewall", "firewall", "show", "rule", "name="+name)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if err := cmd.Run(); err != nil {
		// Exit status 1 is "no rules match"; netsh has no other way to say it.
		if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 1 {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (netshFirewall) Add(name string, r api.PortRule) error {
	return netsh("advfirewall", "firewall", "add", "rule", "name="+name, "dir=in", "action=allow",
		"protocol="+strings.ToUpper(r.Protocol), "localport="+strconv.Itoa(r.Port), "profile=any", "enable=yes",
		"description=Opened by wei-agent for a port the host forwards")
}

func (netshFirewall) Remove(name string) error {
	return netsh("advfirewall", "firewall", "delete", "rule", "name="+name)
}
