package bootstrap

import (
	"errors"
	"hash/fnv"
	"net/netip"
)

// ErrNoSubnet is returned when every candidate overlaps something in use.
var ErrNoSubnet = errors.New("no free 10.x.y.0/24 subnet is left")

// PickSubnet returns a /24 inside 10.0.0.0/8 that overlaps none of used.
//
// All WSL distros share one network namespace, so another distro's Incus,
// Docker or a VPN may already hold a range; incusd's own choice is random
// and doesn't look. The search starts at a point derived from seed, so the
// same host asks for the same subnet each time, and walks forward from there.
func PickSubnet(used []netip.Prefix, seed string) (netip.Prefix, error) {
	h := fnv.New32a()
	h.Write([]byte(seed))
	start := int(h.Sum32() % 65536)
	for i := 0; i < 65536; i++ {
		n := (start + i) % 65536
		// 10.0.0.0/24 is skipped: it's the first thing people pick by hand.
		if n == 0 {
			continue
		}
		p := netip.PrefixFrom(netip.AddrFrom4([4]byte{10, byte(n >> 8), byte(n), 0}), 24)
		if !overlapsAny(p, used) {
			return p, nil
		}
	}
	return netip.Prefix{}, ErrNoSubnet
}

func overlapsAny(p netip.Prefix, used []netip.Prefix) bool {
	for _, u := range used {
		if u.IsValid() && p.Overlaps(u) {
			return true
		}
	}
	return false
}

// gatewayCIDR is the address Incus assigns to the bridge: the first host in p.
func gatewayCIDR(p netip.Prefix) string {
	a := p.Masked().Addr().Next()
	return netip.PrefixFrom(a, p.Bits()).String()
}
