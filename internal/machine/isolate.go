package machine

import (
	"crypto/sha256"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/product"
)

// Isolation (docs/egress.md, .agents/docs/design/egress.md): a machine with isolation `alone` has no network card; one with
// `peers` has a card on a bridge of its environment's own. The host has one address on that bridge, the gateway of the machines
// (10.99.<h>.1), and its firewall (the wei-isolate program) answers nothing there but the two ports of the daemon's transparent
// way out, and only to the cards of the machines.

const (
	// KeyIsolated marks an isolated network of ours with the environment it is for.
	KeyIsolated = product.ConfigKeyPrefix + "isolated"
	// KeyPeerMode is the mark on an isolated network of ours that says its routed peers are restricted ("restricted"; absent: open). It is kept
	// with the network, so that a daemon that lost its rules still holds the machines apart. Only the networks we made have it.
	KeyPeerMode = product.ConfigKeyPrefix + "peer_mode"
	// PeerModeRestricted is its value.
	PeerModeRestricted = "restricted"
	// KeyEgress is the record on an instance of what its isolation was made to be (EgressRecord).
	KeyEgress = product.ConfigKeyPrefix + "egress"
	// KeyMasks lists the devices of the instance that hide a network card of a profile (type none), so that they can be
	// taken away again when the machine is no longer isolated.
	KeyMasks = product.ConfigKeyPrefix + "masked-nics"
	// DevIso is the isolated card.
	DevIso = DevicePrefix + "iso0"
)

// EgressRecord is what an instance says of its isolation.
type EgressRecord struct {
	Isolation string `json:"isolation"`
	// Bridge and Address are those of a `peers` machine.
	Bridge  string `json:"bridge,omitempty"`
	Address string `json:"address,omitempty"`
	// Forced: the level is what the daemon's configuration made of a spec that said less (or nothing).
	Forced bool `json:"forced,omitempty"`
	// Via is the way out the machine was made with ("none", "proxy" or "transparent"); ViaDefault says that the spec did not
	// name it (it is the default of the isolation); ProxyPort is the proxy's loopback port (0: the default).
	Via        string `json:"via,omitempty"`
	ViaDefault bool   `json:"via_default,omitempty"`
	ProxyPort  int    `json:"proxy_port,omitempty"`
	// PeerNetwork is the level of the peers' network the machine was made for (filtered, routed or open); empty for a machine made before
	// there were levels, which is read as filtered (PeerNetworkOf) and re-planned at its next `up`.
	PeerNetwork string `json:"peer_network,omitempty"`
}

// PeerNetworkOf is the level of the peers' network a record says: its own, or filtered for a record that has none (nothing is released
// yet, so a machine made before the levels existed is simply read as having the default and made again at its next `up`).
func (r EgressRecord) PeerNetworkOf() provapi.PeerNetwork {
	if r.Isolation != string(provapi.IsolationPeers) {
		return ""
	}
	if r.PeerNetwork == "" {
		return provapi.PeerFiltered
	}
	return provapi.PeerNetwork(r.PeerNetwork)
}

// HostPort is the name of the host's end of a `peers` machine's card: the veth of a container, the tap of a virtual machine. It is
// fixed on the card (the NIC key host_name), so that the firewall can pin the port before the machine's first frame: "wp" and ten hex
// digits of a hash of the instance (the limit of an interface name is 15 characters).
func HostPort(instance string) string {
	sum := sha256.Sum256([]byte("wei-port\x00" + instance))
	return fmt.Sprintf("wp%x", sum[:5])
}

var portName = regexp.MustCompile(`^wp[0-9a-f]{10}$`)

// ValidPortName reports whether name has the shape HostPort gives. The host's firewall program accepts no other name for a port.
func ValidPortName(name string) bool { return portName.MatchString(name) }

// IsolatedBridgeName names the isolated network of an environment: "iso" and 8 hex digits of a hash of its name, so that it
// is short (interface names are limited to 15 characters) and the same every time. Unlike the private bridges
// (BridgeName), it is one for each environment.
func IsolatedBridgeName(env string) string {
	sum := sha256.Sum256([]byte("wei-iso\x00" + env))
	return fmt.Sprintf("iso%x", sum[:4])
}

var isolatedName = regexp.MustCompile(`^iso[0-9a-f]{8}$`)

// ValidIsolatedName reports whether name has the shape IsolatedBridgeName gives. The host's firewall program accepts no
// other name, whoever asks.
func ValidIsolatedName(name string) bool { return isolatedName.MatchString(name) }

// IsolatedSubnet is the subnet of the peers of an environment: 10.99.<h>.0/24, h being the first byte of the same hash. The
// bridge has no address on the host, so nothing there can overlap; it is the same shape in every environment on purpose.
func IsolatedSubnet(env string) netip.Prefix {
	sum := sha256.Sum256([]byte("wei-iso\x00" + env))
	return netip.PrefixFrom(netip.AddrFrom4([4]byte{10, 99, sum[0], 0}), 24)
}

// IsolatedGateway is the host's address on the isolated network of an environment, the gateway and resolver of its machines
// when they have the transparent way out: 10.99.<h>.1. The only address the host has there.
func IsolatedGateway(env string) netip.Addr {
	b := IsolatedSubnet(env).Addr().As4()
	b[3] = 1
	return netip.AddrFrom4(b)
}

// IsolatedBridgeConfig is the Incus config of the isolated network of an environment: the gateway as its one address, and
// nothing that Incus would do with it: no DHCP, no DNS service, no NAT, no firewall rules of its own, no routing, no IPv6
// (so nothing is served, translated or forwarded; the machines' addresses are set by the guest agent), and our marks.
func IsolatedBridgeConfig(env string) map[string]string {
	return map[string]string{
		KeyManaged:      "true",
		KeyIsolated:     env,
		"ipv4.address":  IsolatedGateway(env).String() + "/24",
		"ipv4.dhcp":     "false",
		"ipv4.nat":      "false",
		"ipv4.firewall": "false",
		"ipv4.routing":  "false",
		"dns.mode":      "none",
		"ipv6.address":  "none",
	}
}

// IsolatedConfigCurrent says whether the config of an isolated network is what IsolatedBridgeConfig makes now (a network of
// the first version had no address, and is brought up to date).
func IsolatedConfigCurrent(cfg map[string]string, env string) bool {
	for k, v := range IsolatedBridgeConfig(env) {
		if cfg[k] != v {
			return false
		}
	}
	return true
}

// IsOurIsolated reports whether a network is an isolated network we made (for any environment): ours by its marks, its name
// and its address, which is the gateway, or none for a network that an earlier version made.
func IsOurIsolated(cfg map[string]string, name string) bool {
	env := cfg[KeyIsolated]
	return cfg[KeyManaged] == "true" && env != "" && ValidIsolatedName(name) && IsolatedBridgeName(env) == name &&
		(cfg["ipv4.address"] == "none" || cfg["ipv4.address"] == IsolatedGateway(env).String()+"/24") && cfg["ipv6.address"] == "none"
}

// IsOurIsolatedFor is IsOurIsolated for the network of one environment.
func IsOurIsolatedFor(cfg map[string]string, name, env string) bool {
	return IsOurIsolated(cfg, name) && cfg[KeyIsolated] == env
}

// IsolatedMAC is the fixed address of the isolated card, so that the guest agent can find it before anything is configured.
func IsolatedMAC(instance string) string { return mac(instance, 100) }

// MaxIsolatedPeers is how many machines one environment's isolated network holds (.2 to .254).
const MaxIsolatedPeers = 253

// PlanIsolated plans the isolated card of a `peers` machine. taken are the addresses other machines of the environment
// have; prev is the address this one had (kept while it is free, so that a machine's address never changes by itself).
func PlanIsolated(instance, env string, taken []netip.Addr, prev netip.Addr, level provapi.PeerNetwork) (NICPlan, error) {
	sub := IsolatedSubnet(env)
	base := sub.Addr().As4()
	pick := func(n int) netip.Addr { return netip.AddrFrom4([4]byte{base[0], base[1], base[2], byte(n)}) }
	var ip netip.Addr
	if prev.IsValid() && sub.Contains(prev) && !slices.Contains(taken, prev) && prev.As4()[3] >= 2 && prev.As4()[3] <= 254 {
		ip = prev
	}
	for n := 2; !ip.IsValid() && n <= 254; n++ {
		if a := pick(n); !slices.Contains(taken, a) {
			ip = a
		}
	}
	if !ip.IsValid() {
		return NICPlan{}, fmt.Errorf("the isolated network of environment %q is full (%d machines)", env, MaxIsolatedPeers)
	}
	return IsolatedNIC(instance, env, ip, level), nil
}

// IsolatedNIC is the card of a `peers` machine that has the address ip.
func IsolatedNIC(instance, env string, ip netip.Addr, level provapi.PeerNetwork) NICPlan {
	n := NICPlan{
		Device: DevIso, IfName: "eth0", Bridge: IsolatedBridgeName(env), Subnet: IsolatedSubnet(env), MAC: IsolatedMAC(instance),
		IP: ip, AutoConfig: true, Isolated: true, Env: env, PeerNetwork: level,
	}
	// The host pins the port of a filtered machine, and of a routed one (routed peers are filtered ones with the segment taken away).
	if level == provapi.PeerFiltered || level == provapi.PeerRouted {
		n.Port = HostPort(instance)
	}
	return n
}

// IsolatedDevice is the device of the isolated card. None of Incus's own filters is set on it (security.mac_filtering and the
// others need the bridge tables of nftables, which not every kernel has): what keeps the host out is the host's own firewall table
// (wei_isolate), and what keeps a machine from passing for a peer is, for the level filtered, a chain of the table wei_ports on the host's
// end of the card, which the card is given the name of (host_name) so that the chain can be there before the machine's first frame.
// The level open has no such chain and no such name: the card is what it was. The level routed has both, and the card also has
// security.port_isolation, so that the port is isolated from the others of its bridge (Incus sets the kernel's per-port isolated flag; no frame
// goes from one machine to another, and the host routes between them).
func IsolatedDevice(n NICPlan, isVM bool) map[string]string {
	d := map[string]string{"type": "nic", "network": n.Bridge, "hwaddr": n.MAC}
	if !isVM {
		d["name"] = n.IfName
	}
	if n.Port != "" {
		d["host_name"] = n.Port
	}
	if n.PeerNetwork == provapi.PeerRouted {
		d["security.port_isolation"] = "true"
	}
	return d
}

// Masks returns the devices that hide the network cards of the profiles (and of the instance) so that the machine has
// none of them: each is a device of the same name with type none, which is how Incus takes away what a profile gives.
func Masks(names []string) map[string]map[string]string {
	out := map[string]map[string]string{}
	for _, n := range names {
		out[n] = map[string]string{"type": "none"}
	}
	return out
}

// CardsOf lists the names of the network cards a set of devices has, except ours.
func CardsOf(devices map[string]map[string]string) []string {
	var out []string
	for name, d := range devices {
		if d["type"] == "nic" && !strings.HasPrefix(name, DevicePrefix) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// EgressOf is the spec's egress object as it is kept and hashed: nothing for a machine that is not isolated.
func EgressOf(spec provapi.MachineSpec) *provapi.EgressSpec {
	if spec.EffectiveIsolation() == provapi.IsolationNone {
		return nil
	}
	e := provapi.EgressSpec{Isolation: spec.EffectiveIsolation(), Via: spec.EffectiveVia(), PeerNetwork: spec.EffectivePeerNetwork()}
	// What a restart is needed for: the level, the way out, the level of the peers' network (always said for peers, so that a machine made
	// before the levels existed is out of date and gets its card's host-side name at the next `up`) and the proxy's port. The rules and `ask` are the daemon's to keep,
	// and change while the machine runs.
	if e.Via == provapi.EgressProxy && spec.Egress != nil && spec.Egress.ProxyPort != DefaultProxyPort {
		e.ProxyPort = spec.Egress.ProxyPort
	}
	return &e
}

// DefaultProxyPort is the port of the proxy in the machine when the spec says none.
const DefaultProxyPort = 3128

// ProxyPortOf is the proxy's port the spec asks for.
func ProxyPortOf(spec provapi.MachineSpec) int {
	if spec.Egress != nil && spec.Egress.ProxyPort != 0 {
		return spec.Egress.ProxyPort
	}
	return DefaultProxyPort
}

// ViaOf is the way out the spec asks for: its own, or the default of its isolation (transparent for peers, the proxy for alone,
// none when it is not isolated).
func ViaOf(spec provapi.MachineSpec) provapi.EgressVia { return spec.EffectiveVia() }
