package machine

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	provapi "github.com/moriyoshi/wei/api"
	"net/netip"
	"strings"
)

// DefaultDHCPSubnet is the subnet of private networks that don't name an
// address. It is Vagrant's own default for host-only DHCP networks, so a
// Vagrantfile that relies on it behaves the same here.
const DefaultDHCPSubnet = "172.28.128.0"

// PrivateRequest is one private_network entry of a machine.
type PrivateRequest struct {
	IP         string // empty: DHCP
	Prefix     int
	AutoConfig bool
}

// NICPlan is one network card of a machine on a managed bridge.
type NICPlan struct {
	Device     string // device name on the instance
	IfName     string // name inside a container
	Bridge     string
	Subnet     netip.Prefix
	MAC        string
	IP         netip.Addr // invalid for DHCP
	AutoConfig bool
	// Isolated: the card of a `peers` machine on its environment's isolated network (isolate.go).
	Isolated bool
	// Env is the environment whose isolated network the card is on (Isolated only).
	Env string
	// PeerNetwork is the level of the peers' network the card is made for (Isolated only).
	PeerNetwork provapi.PeerNetwork
	// Port is the name of the host's end of the card (Isolated, filtered or routed only; HostPort): the firewall pins the port by it.
	Port string
}

// Bridge is a managed bridge and the address Incus gives it.
type Bridge struct {
	Name    string
	Subnet  netip.Prefix
	Gateway netip.Prefix // the bridge's own address with the subnet's prefix length
}

// BridgeName names the managed bridge of a subnet. It is deterministic so
// every environment on the same subnet shares one bridge, and short because
// interface names are limited to 15 characters.
func BridgeName(subnet netip.Prefix) string {
	sum := sha256.Sum256([]byte(subnet.Masked().String()))
	return fmt.Sprintf("prv%x", sum[:4])
}

// PlanNICs resolves a machine's private networks into cards. The subnet of a
// request is the one its address lies in, or DefaultDHCPSubnet when it has
// none. instance seeds the MAC addresses, which are fixed so the guest agent
// can find a card by MAC before the guest has configured anything.
func PlanNICs(instance string, reqs []PrivateRequest) ([]NICPlan, error) {
	out := make([]NICPlan, 0, len(reqs))
	for i, r := range reqs {
		if r.Prefix < 8 || r.Prefix > 30 {
			return nil, fmt.Errorf("private network %d: prefix length %d is outside 8-30", i, r.Prefix)
		}
		n := NICPlan{
			Device: fmt.Sprintf("%s%d", DevNet, i), IfName: fmt.Sprintf("eth%d", i+1),
			MAC: mac(instance, i), AutoConfig: r.AutoConfig,
		}
		if r.IP == "" {
			base := netip.MustParseAddr(DefaultDHCPSubnet)
			n.Subnet = netip.PrefixFrom(base, r.Prefix).Masked()
		} else {
			ip, err := netip.ParseAddr(r.IP)
			if err != nil || !ip.Is4() {
				return nil, fmt.Errorf("private network %d: %q is not an IPv4 address", i, r.IP)
			}
			n.IP = ip
			n.Subnet = netip.PrefixFrom(ip, r.Prefix).Masked()
		}
		n.Bridge = BridgeName(n.Subnet)
		out = append(out, n)
	}
	return out, nil
}

// mac derives a locally administered address from the instance and card.
func mac(instance string, idx int) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d", instance, idx)))
	return fmt.Sprintf("00:16:3e:%02x:%02x:%02x", sum[0], sum[1], sum[2])
}

// GatewayFor picks the bridge's own address: the first host address of the
// subnet, or the last one when a machine wants the first.
func GatewayFor(subnet netip.Prefix, wanted []netip.Addr) (netip.Prefix, error) {
	first := subnet.Masked().Addr().Next()
	last := lastAddr(subnet).Prev()
	taken := func(a netip.Addr) bool {
		for _, w := range wanted {
			if w == a {
				return true
			}
		}
		return false
	}
	switch {
	case !taken(first):
		return netip.PrefixFrom(first, subnet.Bits()), nil
	case !taken(last):
		return netip.PrefixFrom(last, subnet.Bits()), nil
	}
	return netip.Prefix{}, fmt.Errorf("no address left for the bridge in %s", subnet)
}

func lastAddr(p netip.Prefix) netip.Addr {
	a := p.Masked().Addr().As4()
	v := binary.BigEndian.Uint32(a[:])
	v |= uint32(1)<<(32-p.Bits()) - 1
	var out [4]byte
	binary.BigEndian.PutUint32(out[:], v)
	return netip.AddrFrom4(out)
}

// HostRoute is an IPv4 route or interface address of the host.
type HostRoute struct {
	Dest netip.Prefix
	Link string
}

// CheckSubnet refuses a subnet that overlaps something already on the host,
// since a bridge there would break routing to it. Routes through links for
// which ours returns true (our own bridges) don't count: sharing a subnet
// between environments is the point of a shared bridge. The default route
// overlaps everything and is ignored.
func CheckSubnet(subnet netip.Prefix, routes []HostRoute, ours func(link string) bool) error {
	for _, r := range routes {
		if r.Dest.Bits() == 0 || !r.Dest.Addr().Is4() {
			continue
		}
		if ours != nil && ours(r.Link) {
			continue
		}
		if subnet.Overlaps(r.Dest) {
			who := r.Link
			if who == "" {
				who = "a host route"
			}
			return fmt.Errorf("private network %s overlaps %s, which the host already uses (%s); choose another subnet",
				subnet, r.Dest, who)
		}
	}
	return nil
}

// BridgeConfig is the Incus config of a managed bridge. NAT is off because
// Vagrant's private networks are host-only; DHCP stays on so DHCP machines
// and address reservations work; IPv6 is off to keep the network predictable.
func BridgeConfig(b Bridge) map[string]string {
	return map[string]string{
		KeyManaged:     "true",
		KeySubnet:      b.Subnet.String(),
		"ipv4.address": b.Gateway.String(),
		"ipv4.nat":     "false",
		"ipv4.dhcp":    "true",
		"ipv6.address": "none",
	}
}

// IsOurBridge reports whether a network is a bridge we manage.
func IsOurBridge(cfg map[string]string, name string) bool {
	sn, err := netip.ParsePrefix(cfg[KeySubnet])
	return err == nil && cfg[KeyManaged] == "true" && strings.HasPrefix(name, "prv") && BridgeName(sn) == name
}
