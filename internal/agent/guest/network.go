package guest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// netState is persisted so the agent can restore addresses at boot without
// the supervisor, and remember which addresses it added in order to remove
// them when they stop being wanted.
type netState struct {
	Hostname   string                `json:"hostname,omitempty"`
	Interfaces []api.InterfaceConfig `json:"interfaces,omitempty"`
	Applied    map[string][]string   `json:"applied,omitempty"` // MAC -> CIDRs the agent added
	// OpenPorts are the firewall rules wanted (Windows) and FWApplied those the
	// agent made, which are the only ones it ever removes.
	OpenPorts []api.PortRule `json:"open_ports,omitempty"`
	FWApplied []api.PortRule `json:"fw_applied,omitempty"`
	// Hosts are the names of the machine's peers, kept as a marked block of the hosts file; Isolated keeps the boot from
	// waiting for a network that never comes (hosts.go).
	Hosts    []api.HostEntry `json:"hosts,omitempty"`
	Isolated bool            `json:"isolated,omitempty"`
	// DNS are the resolvers wanted (resolver_unix.go, winnet_dns.go).
	DNS []string `json:"dns,omitempty"`
	// Routes are the default routes the agent made, by MAC address: the gateway of each. They are the only routes it ever
	// removes (route.go).
	Routes map[string]string `json:"routes,omitempty"`
	// PeerRoutes are the routes to the peers the agent made (routed peers), by MAC address. Like Routes, the only ones it ever removes.
	PeerRoutes map[string]api.PeerRoute `json:"peer_routes,omitempty"`
	// DNSSet are the resolvers the agent set on an interface, by MAC address (Windows: they are kept per interface, and a
	// DHCP interface is put back when the list is cleared).
	DNSSet map[string][]string `json:"dns_set,omitempty"`
	// ResolverDNS is the address of the agent's own resolver while the Windows machine is pointed at it (resolver_win.go): the interfaces get it
	// as their DNS server in place of DNS, which is what the host asked for an agent that has no resolver. Kept here so that the interfaces keep it
	// across a restart of the agent, and so that one owner sets and takes back the interfaces' resolvers.
	ResolverDNS []string `json:"resolver_dns,omitempty"`
}

// dnsWanted is the list of resolvers the Windows interfaces are to have: the agent's own resolver while the machine is pointed at it, else the list
// the host sent in the network configuration.
func (s *netState) dnsWanted() []string {
	if len(s.ResolverDNS) > 0 {
		return s.ResolverDNS
	}
	return s.DNS
}

type netManager struct {
	path string
	log  logger

	hostnameFile, hostsFile string // overridable for tests
	// The resolvers (resolver_unix.go): the resolv.conf, the directory of systemd-resolved's drop-ins, and whether
	// systemd-resolved is running. Overridable for tests.
	resolvConf, resolvedDropInDir string
	resolvedActive                func() bool
	// routes is the routing table; nil is the machine's own (route_unix.go). A test gives a fake.
	routes routeTable
	// dns sets the resolvers of an interface (Windows, winnet_dns.go); nil is netsh.exe. A test gives a fake.
	dns dnsSetter //nolint:unused // the Windows build and its tests use it
	// The boot's wait for a network (isolated_unix.go): where the drop-ins go, where units are looked for, whether systemd runs,
	// and how systemctl is run. Overridable for tests.
	unitDir    string
	unitSearch []string
	hasSystemd func() bool
	systemctl  func(args ...string) string

	mu    sync.Mutex
	state netState
	wake  chan struct{}
}

func newNetManager(stateDir string, log logger) *netManager {
	n := &netManager{
		path:         filepath.Join(stateDir, "network.json"),
		log:          log,
		hostnameFile: "/etc/hostname",
		hostsFile:    defaultHostsFile(),
		wake:         make(chan struct{}, 1),
	}
	n.initIsolated()
	n.initResolver()
	if b, err := os.ReadFile(n.path); err == nil {
		if err := json.Unmarshal(b, &n.state); err != nil {
			log.Printf("network state unreadable, ignoring: %v", err)
			n.state = netState{}
		}
	}
	return n
}

// ValidateNetworkConfig normalises and checks a request.
func ValidateNetworkConfig(cfg *api.NetworkConfig) error {
	if cfg.Hostname != "" {
		if err := api.ValidHostname(cfg.Hostname); err != nil {
			return err
		}
	}
	if len(cfg.Interfaces) > 32 {
		return errors.New("too many interfaces")
	}
	ports, err := validateOpenPorts(cfg.OpenPorts)
	if err != nil {
		return err
	}
	cfg.OpenPorts = ports
	if err := validateHosts(cfg.Hosts); err != nil {
		return err
	}
	dns, err := validateDNS(cfg.DNS)
	if err != nil {
		return err
	}
	cfg.DNS = dns
	seen := map[string]bool{}
	for i := range cfg.Interfaces {
		ic := &cfg.Interfaces[i]
		mac, err := api.NormalizeMAC(ic.MAC)
		if err != nil {
			return err
		}
		if seen[mac] {
			return fmt.Errorf("interface %s listed twice", mac)
		}
		seen[mac] = true
		ic.MAC = mac
		if len(ic.Addresses) > 16 {
			return fmt.Errorf("interface %s: too many addresses", mac)
		}
		var norm []string
		for _, a := range ic.Addresses {
			p, err := netip.ParsePrefix(strings.TrimSpace(a))
			if err != nil {
				return fmt.Errorf("interface %s: address %q must be in CIDR notation", mac, a)
			}
			ip := p.Addr()
			if ip.IsUnspecified() || ip.IsLoopback() || ip.IsMulticast() || ip.IsLinkLocalUnicast() {
				return fmt.Errorf("interface %s: address %s is not usable", mac, a)
			}
			if p.Bits() == 0 {
				return fmt.Errorf("interface %s: address %s has no prefix length", mac, a)
			}
			s := p.String()
			if !slices.Contains(norm, s) {
				norm = append(norm, s)
			}
		}
		ic.Addresses = norm
		if ic.PeerRoute != nil {
			pr, err := validatePeerRoute(*ic)
			if err != nil {
				return fmt.Errorf("interfaces/%d/peer_route: %v", i, err)
			}
			ic.PeerRoute = &pr
		}
		if ic.Gateway != "" {
			gw, err := validateGateway(*ic)
			if err != nil {
				return fmt.Errorf("interfaces/%d/gateway: %v", i, err)
			}
			ic.Gateway = gw
		}
	}
	return nil
}

// maxDNS is how many resolvers a machine gets (the resolver library of a Linux guest reads three).
const maxDNS = 3

// validateDNS checks the resolvers of a request and returns them in their canonical form: addresses a resolver is reached at,
// not the machine itself, not a link-local or multicast one (it would need a zone, or means no server).
func validateDNS(dns []string) ([]string, error) {
	if len(dns) > maxDNS {
		return nil, fmt.Errorf("dns: more than %d resolvers", maxDNS)
	}
	var out []string
	seen := map[netip.Addr]bool{}
	for i, s := range dns {
		ip, err := netip.ParseAddr(strings.TrimSpace(s))
		if err != nil || ip.Zone() != "" || ip.Is4In6() || ip.IsUnspecified() || ip.IsLoopback() || ip.IsMulticast() || ip.IsLinkLocalUnicast() {
			return nil, fmt.Errorf("dns/%d: %q is not a usable resolver address", i, s)
		}
		if seen[ip] {
			return nil, fmt.Errorf("dns/%d: %s is listed twice", i, ip)
		}
		seen[ip] = true
		out = append(out, ip.String())
	}
	return out, nil
}

// validateGateway checks the gateway of an interface (its Addresses are already normalised) and returns it in its canonical
// form. It is an IPv4 unicast address on the link of one of the interface's own addresses, and none of them.
func validateGateway(ic api.InterfaceConfig) (string, error) {
	if mode(ic) != api.ModeStatic {
		return "", errors.New("needs fixed addresses on an interface the agent manages: a DHCP or unmanaged interface has no route of ours")
	}
	gw, err := netip.ParseAddr(strings.TrimSpace(ic.Gateway))
	if err != nil || !gw.Is4() {
		return "", fmt.Errorf("%q is not an IPv4 address", ic.Gateway)
	}
	if gw.IsUnspecified() || gw.IsLoopback() || gw.IsMulticast() || gw.IsLinkLocalUnicast() || gw == netip.AddrFrom4([4]byte{255, 255, 255, 255}) {
		return "", fmt.Errorf("%s is not a unicast address", gw)
	}
	if ic.PeerRoute != nil && ic.PeerRoute.Via == gw.String() {
		// The host's address is on the link by a route of its own (validatePeerRoute has seen that it is not the interface's), so no subnet of
		// the interface's addresses has to hold it: the addresses are /32.
		return gw.String(), nil
	}
	for _, a := range ic.Addresses {
		p, err := netip.ParsePrefix(a)
		if err != nil || !p.Addr().Is4() || !p.Contains(gw) {
			continue
		}
		if p.Addr() == gw {
			return "", fmt.Errorf("%s is the address of the interface itself", gw)
		}
		// The network address and the broadcast address of a subnet that has them are no gateway either.
		if p.Bits() <= 30 {
			base := p.Masked().Addr().As4()
			last := base
			for i := p.Bits(); i < 32; i++ {
				last[i/8] |= 1 << (7 - i%8)
			}
			if gw == netip.AddrFrom4(base) || gw == netip.AddrFrom4(last) {
				return "", fmt.Errorf("%s is the network or broadcast address of %s", gw, p.Masked())
			}
		}
		return gw.String(), nil
	}
	return "", fmt.Errorf("%s is in none of the subnets of the interface's addresses", gw)
}

// validatePeerRoute checks the peer route of an interface (its Addresses are already normalised) and returns it in its canonical form: the
// host's address is an IPv4 unicast address that is none of the interface's own and that no address of the interface already has on its link
// (that would make the routes pointless: the kernel would find the peers on the link and ask for them), inside the peers' network.
func validatePeerRoute(ic api.InterfaceConfig) (api.PeerRoute, error) {
	pr := *ic.PeerRoute
	if mode(ic) != api.ModeStatic {
		return pr, errors.New("needs fixed addresses on an interface the agent manages: a DHCP or unmanaged interface has no route of ours")
	}
	via, err := netip.ParseAddr(strings.TrimSpace(pr.Via))
	if err != nil || !via.Is4() {
		return pr, fmt.Errorf("via %q is not an IPv4 address", pr.Via)
	}
	if via.IsUnspecified() || via.IsLoopback() || via.IsMulticast() || via.IsLinkLocalUnicast() || via == netip.AddrFrom4([4]byte{255, 255, 255, 255}) {
		return pr, fmt.Errorf("via %s is not a unicast address", via)
	}
	nets, err := netip.ParsePrefix(strings.TrimSpace(pr.Network))
	if err != nil || !nets.Addr().Is4() {
		return pr, fmt.Errorf("network %q is not an IPv4 network in CIDR notation", pr.Network)
	}
	if nets.Bits() < 8 || nets.Bits() > 30 {
		return pr, fmt.Errorf("network %s: the prefix length is outside 8-30", nets)
	}
	nets = nets.Masked()
	if !nets.Contains(via) {
		return pr, fmt.Errorf("via %s is not inside the network %s", via, nets)
	}
	found := false
	for _, a := range ic.Addresses {
		p, err := netip.ParsePrefix(a)
		if err != nil || !p.Addr().Is4() {
			continue
		}
		found = true
		if p.Addr() == via {
			return pr, fmt.Errorf("via %s is the address of the interface itself", via)
		}
		if p.Masked().Contains(via) {
			return pr, fmt.Errorf("the address %s already has %s on its own link; routed peers need /32 addresses, which have none", a, via)
		}
	}
	if !found {
		return pr, errors.New("needs an IPv4 address on the interface")
	}
	return api.PeerRoute{Network: nets.String(), Via: via.String()}, nil
}

func mode(ic api.InterfaceConfig) string {
	switch {
	case !ic.AutoConfig:
		return api.ModeUnmanaged
	case len(ic.Addresses) == 0:
		return api.ModeDHCP
	}
	return api.ModeStatic
}

func (n *netManager) set(cfg api.NetworkConfig) (*api.NetworkStatus, error) {
	if err := ValidateNetworkConfig(&cfg); err != nil {
		return nil, badf("%v", err)
	}
	if err := checkNetworkHere(&cfg); err != nil {
		return nil, err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.state.Hostname = cfg.Hostname
	n.state.Interfaces = cfg.Interfaces
	n.state.OpenPorts = cfg.OpenPorts
	n.state.Hosts, n.state.Isolated = cfg.Hosts, cfg.Isolated
	n.state.DNS = cfg.DNS
	st, changed := n.applyLocked()
	if err := n.saveLocked(); err != nil {
		st.Warnings = append(st.Warnings, "network state not persisted: "+err.Error())
	}
	_ = changed
	select {
	case n.wake <- struct{}{}: // let the watcher notice a changed MAC set
	default:
	}
	return st, nil
}

func (n *netManager) saveLocked() error {
	return writeJSONFile(n.path, &n.state, 0o600)
}

// reapply is called at start and from the watcher. It reports whether it had
// to change anything.
func (n *netManager) reapply() (*api.NetworkStatus, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	st, changed := n.applyLocked()
	if changed {
		_ = n.saveLocked()
	}
	return st, changed
}

func (n *netManager) managedMACs() map[string]bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	m := map[string]bool{}
	for _, ic := range n.state.Interfaces {
		if mode(ic) == api.ModeStatic {
			m[ic.MAC] = true
		}
	}
	return m
}

// pending lists configured interfaces that are not yet in the wanted state,
// judged from an interface snapshot.
func (n *netManager) pending(ifs []api.Interface) []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []string
	for _, ic := range n.state.Interfaces {
		m := mode(ic)
		if m == api.ModeUnmanaged {
			continue
		}
		var cur *api.Interface
		for i := range ifs {
			if ifs[i].MAC == ic.MAC {
				cur = &ifs[i]
				break
			}
		}
		if cur == nil {
			out = append(out, ic.MAC+": interface not found")
			continue
		}
		switch m {
		case api.ModeStatic:
			norm := make([]string, 0, len(cur.Addresses))
			for _, a := range cur.Addresses {
				if p, err := netip.ParsePrefix(a); err == nil {
					norm = append(norm, p.String())
				}
			}
			if !containsAll(norm, ic.Addresses) {
				out = append(out, cur.Name+": addresses not applied")
			}
		case api.ModeDHCP:
			if !hasGlobal(cur.Addresses) {
				out = append(out, cur.Name+": no address assigned yet")
			}
		}
	}
	return out
}

func containsAll(have, want []string) bool {
	for _, w := range want {
		if !slices.Contains(have, w) {
			return false
		}
	}
	return true
}

func hasGlobal(addrs []string) bool {
	for _, s := range addrs {
		if p, err := netip.ParsePrefix(s); err == nil && p.Addr().IsGlobalUnicast() {
			return true
		}
	}
	return false
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// hostsMarker tags the /etc/hosts line the agent owns, so it can be replaced
// without touching anyone else's entries.
const hostsMarker = "# wei"

// applyHostsBlock makes the hosts file carry the peers' names. It writes only when the block differs.
func (n *netManager) applyHostsBlock() error {
	hostsMu.Lock()
	defer hostsMu.Unlock()
	b, err := os.ReadFile(n.hostsFile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(n.state.Hosts) == 0 && !strings.Contains(string(b), peersMarker) {
		return nil
	}
	if out := UpdateHostsBlockEOL(string(b), n.state.Hosts); out != string(b) {
		return writeFileAtomic(n.hostsFile, []byte(out), 0o644)
	}
	return nil
}
