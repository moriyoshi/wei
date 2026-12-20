//go:build !windows

package guest

import (
	"errors"
	"net"
	"net/netip"
	"syscall"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

// netlinkRoutes is the routing table of the machine's main table, through netlink (pure Go; a container has CAP_NET_ADMIN
// even without CAP_SYS_ADMIN, and that is all this needs).
type netlinkRoutes struct{}

var defaultDst = &net.IPNet{IP: net.IPv4zero, Mask: net.CIDRMask(0, 32)}

// isDefaultRoute: the library gives a default route as a nil destination or as 0.0.0.0/0, by version.
func isDefaultRoute(r netlink.Route) bool {
	if r.Dst == nil {
		return true
	}
	ones, bits := r.Dst.Mask.Size()
	return ones == 0 && bits == 32 && r.Dst.IP.IsUnspecified()
}

func (netlinkRoutes) Has(id uint64, gw netip.Addr) (bool, error) {
	routes, err := netlink.RouteListFiltered(netlink.FAMILY_V4, &netlink.Route{LinkIndex: int(id), Table: unix.RT_TABLE_MAIN},
		netlink.RT_FILTER_OIF|netlink.RT_FILTER_TABLE)
	if err != nil {
		return false, err
	}
	for _, r := range routes {
		if !isDefaultRoute(r) || r.Priority != defaultRouteMetric {
			continue
		}
		if g, ok := netip.AddrFromSlice(r.Gw); ok && g.Unmap() == gw {
			return true, nil
		}
	}
	return false, nil
}

func (netlinkRoutes) route(id uint64, gw netip.Addr) *netlink.Route {
	return &netlink.Route{
		LinkIndex: int(id),
		Dst:       defaultDst,
		Gw:        net.IP(gw.AsSlice()),
		Priority:  defaultRouteMetric,
		Table:     unix.RT_TABLE_MAIN,
		Scope:     netlink.SCOPE_UNIVERSE,
		Protocol:  unix.RTPROT_STATIC,
	}
}

// Add replaces: a default route of metric 1 that is there (ours through another gateway, or somebody's) gives way.
func (t netlinkRoutes) Add(id uint64, gw netip.Addr) error {
	return netlink.RouteReplace(t.route(id, gw))
}

func (t netlinkRoutes) Del(id uint64, gw netip.Addr) error {
	err := netlink.RouteDel(t.route(id, gw))
	if errors.Is(err, syscall.ESRCH) || errors.Is(err, syscall.ENOENT) {
		return nil
	}
	return err
}

// isPeerRoute says whether r is one of the destinations of a peer route the state wants (the peers' network, or the host's address on the
// link), so that a guest manager that flushes it is answered like one that flushes the default route.
func (n *netManager) isPeerRoute(r netlink.Route) bool {
	if r.Dst == nil {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, ic := range n.state.Interfaces {
		if ic.PeerRoute == nil {
			continue
		}
		if r.Dst.String() == ic.PeerRoute.Network || r.Dst.String() == ic.PeerRoute.Via+"/32" {
			return true
		}
	}
	return false
}

func ipNet(p netip.Prefix) *net.IPNet {
	return &net.IPNet{IP: net.IP(p.Addr().AsSlice()), Mask: net.CIDRMask(p.Bits(), p.Addr().BitLen())}
}

// staticRoute is the route to dst on the interface with our metric: through via, or (an invalid via) on the interface's own link.
func (netlinkRoutes) staticRoute(id uint64, dst netip.Prefix, via netip.Addr) *netlink.Route {
	r := &netlink.Route{
		LinkIndex: int(id),
		Dst:       ipNet(dst.Masked()),
		Priority:  defaultRouteMetric,
		Table:     unix.RT_TABLE_MAIN,
		Scope:     netlink.SCOPE_LINK,
		Protocol:  unix.RTPROT_STATIC,
	}
	if via.IsValid() {
		r.Gw = net.IP(via.AsSlice())
		r.Scope = netlink.SCOPE_UNIVERSE
	}
	return r
}

func (netlinkRoutes) HasStatic(id uint64, dst netip.Prefix, via netip.Addr) (bool, error) {
	routes, err := netlink.RouteListFiltered(netlink.FAMILY_V4, &netlink.Route{LinkIndex: int(id), Table: unix.RT_TABLE_MAIN},
		netlink.RT_FILTER_OIF|netlink.RT_FILTER_TABLE)
	if err != nil {
		return false, err
	}
	for _, r := range routes {
		if r.Dst == nil || r.Dst.String() != ipNet(dst.Masked()).String() || r.Priority != defaultRouteMetric {
			continue
		}
		g, hasGw := netip.AddrFromSlice(r.Gw)
		if hasGw {
			g = g.Unmap()
		}
		if via.IsValid() == (hasGw && g.IsValid() && !g.IsUnspecified()) && (!via.IsValid() || g == via) {
			return true, nil
		}
	}
	return false, nil
}

// AddStatic replaces: a route to the same destination of our metric through the same gateway is made again as it should be.
func (t netlinkRoutes) AddStatic(id uint64, dst netip.Prefix, via netip.Addr) error {
	return netlink.RouteReplace(t.staticRoute(id, dst, via))
}

func (t netlinkRoutes) DelStatic(id uint64, dst netip.Prefix, via netip.Addr) error {
	err := netlink.RouteDel(t.staticRoute(id, dst, via))
	if errors.Is(err, syscall.ESRCH) || errors.Is(err, syscall.ENOENT) {
		return nil
	}
	return err
}
