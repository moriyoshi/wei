package netframe

import "net/netip"

// The tailnet's own address ranges: Tailscale gives every node an address in
// each. Nothing else is routed to the interface, and nothing else is let
// through it.
var (
	TailnetV4 = netip.MustParsePrefix("100.64.0.0/10")
	TailnetV6 = netip.MustParsePrefix("fd7a:115c:a1e0::/48")

	// MagicDNS is where Tailscale answers names (the "quad 100" address).
	MagicDNSv4 = netip.MustParseAddr("100.100.100.100")
	MagicDNSv6 = netip.MustParseAddr("fd7a:115c:a1e0::53")
)

// InTailnet says whether a is in the tailnet's address ranges.
func InTailnet(a netip.Addr) bool {
	a = a.Unmap()
	return TailnetV4.Contains(a) || TailnetV6.Contains(a)
}
