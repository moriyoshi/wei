package guest

import (
	"errors"
	"fmt"
	"net/netip"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// The default route through the gateway of an isolated network (the transparent way out: the host answers on that address and
// redirects what comes). The agent makes a route of its own, with the lowest metric there is so that it wins over a default
// route that the guest's network manager made (that one is left as it is), and records the gateway of the route it made: the
// record is what lets it remove its own route, and only its own, when the gateway is cleared or the interface no longer has
// one. What a system does to make and find the route is behind routeTable (netlink on Linux, the IP Helper API on Windows),
// so that the decisions are one piece of code that a test can run against a fake.

// defaultRouteMetric is the metric of the route the agent makes. On Linux it is the whole metric; on Windows it is added to
// the metric of the interface.
const defaultRouteMetric = 1

// routeTable is the part of a system's routing table the agent works with. id says the interface (the index of a link on
// Linux, the LUID of an interface on Windows).
type routeTable interface {
	// Has reports whether the default route through gw with our metric is there on the interface.
	Has(id uint64, gw netip.Addr) (bool, error)
	// Add makes the route; it replaces a default route of the same metric of the interface.
	Add(id uint64, gw netip.Addr) error
	// Del removes the route through gw, only that one.
	Del(id uint64, gw netip.Addr) error
	// HasStatic reports whether the route to dst through via with our metric is there on the interface; an invalid via is the route that has
	// no gateway, the destination being on the interface's own link (the peer route's on-link host route).
	HasStatic(id uint64, dst netip.Prefix, via netip.Addr) (bool, error)
	// AddStatic makes it; it replaces a route to the same destination through the same gateway with our metric.
	AddStatic(id uint64, dst netip.Prefix, via netip.Addr) error
	// DelStatic removes that route, only that one.
	DelStatic(id uint64, dst netip.Prefix, via netip.Addr) error
}

// peerRoutes are the two routes of a PeerRoute, in the order they are made: the host's address on the link itself, then the peers' network
// through it (the kernel, and Windows, take a route through a gateway only when the gateway is reachable already). via is invalid for the
// first, which has no gateway.
func peerRoutes(pr api.PeerRoute) (links, nets netip.Prefix, via netip.Addr, err error) {
	via, err = netip.ParseAddr(pr.Via)
	if err != nil {
		return links, nets, via, fmt.Errorf("peer_route via %q: %w", pr.Via, err)
	}
	nets, err = netip.ParsePrefix(pr.Network)
	if err != nil {
		return links, nets, via, fmt.Errorf("peer_route network %q: %w", pr.Network, err)
	}
	return netip.PrefixFrom(via, 32), nets, via, nil
}

// reconcilePeerRoute makes the peer route of one interface what want says (nil is none) and updates made, the record of the peer routes the
// agent made (MAC -> what it made). Like reconcileRoute it removes only what it recorded. It returns whether it changed the table and whether
// the wanted routes are in place at the end.
func reconcilePeerRoute(t routeTable, id uint64, found bool, mac string, want *api.PeerRoute, made map[string]api.PeerRoute) (changed, ok bool, err error) {
	del := func(pr api.PeerRoute) error {
		link, nets, via, perr := peerRoutes(pr)
		if perr != nil {
			return nil // never made: the record is of something this agent would not have made
		}
		// Through the gateway first: it needs the on-link route to be there to be taken away cleanly (Windows), and nothing needs it after.
		for _, r := range []struct {
			dst netip.Prefix
			via netip.Addr
		}{{nets, via}, {link, netip.Addr{}}} {
			if has, herr := t.HasStatic(id, r.dst, r.via); herr == nil && has {
				if derr := t.DelStatic(id, r.dst, r.via); derr != nil {
					return fmt.Errorf("remove the route to %s: %w", r.dst, derr)
				}
				changed = true
			}
		}
		return nil
	}
	old, had := made[mac]
	if want == nil {
		if !had {
			return false, false, nil
		}
		if found {
			if err := del(old); err != nil {
				return changed, false, err
			}
		}
		delete(made, mac) // an interface that is gone took its routes with it
		return changed, false, nil
	}
	if !found {
		return false, false, nil
	}
	if had && old != *want {
		if err := del(old); err != nil {
			return changed, false, err
		}
		delete(made, mac)
	}
	link, nets, via, perr := peerRoutes(*want)
	if perr != nil {
		return changed, false, perr
	}
	// Recorded before it is made, so that a route that was made and a failure after it are still removed when the wish is withdrawn.
	made[mac] = *want
	for _, r := range []struct {
		dst netip.Prefix
		via netip.Addr
	}{{link, netip.Addr{}}, {nets, via}} {
		has, herr := t.HasStatic(id, r.dst, r.via)
		if herr != nil {
			return changed, false, fmt.Errorf("look for the route to %s: %w", r.dst, herr)
		}
		if !has {
			if aerr := t.AddStatic(id, r.dst, r.via); aerr != nil {
				return changed, false, fmt.Errorf("add the route to %s: %w", r.dst, aerr)
			}
			changed = true
		}
	}
	return changed, true, nil
}

// reconcileRoutes makes the routes of one interface what its configuration says: the peer route, then the default route through the
// gateway (which may need the on-link route of the peer route to be reachable); when both are to go, the default route first.
func reconcileRoutes(t routeTable, id uint64, found bool, mac string, gw string, pr *api.PeerRoute, madeGW map[string]string, madePeer map[string]api.PeerRoute) (changed, routed bool, err error) {
	if pr == nil {
		c, r, err := reconcileRoute(t, id, found, mac, gw, madeGW)
		c2, _, err2 := reconcilePeerRoute(t, id, found, mac, nil, madePeer)
		return c || c2, r, errors.Join(err, err2)
	}
	c, pok, perr := reconcilePeerRoute(t, id, found, mac, pr, madePeer)
	// The gateway may be reachable without the peer route (an address's own subnet holds it), so it is asked for whatever became of the peer
	// route; a failure of either is reported. With no gateway, the peer route is the only route there is, and Routed says it is in place.
	c2, r, err2 := reconcileRoute(t, id, found, mac, gw, madeGW)
	if gw == "" {
		r = pok
	}
	return c || c2, r && (pok || gw == ""), errors.Join(perr, err2)
}

// reconcileRoute makes the default route of one interface what want says ("" is none) and updates made, the record of
// the routes the agent made (MAC -> gateway). found says whether the interface is there. It returns whether it changed the
// table and whether the wanted route is in place at the end.
func reconcileRoute(t routeTable, id uint64, found bool, mac, want string, made map[string]string) (changed, routed bool, err error) {
	old := made[mac]
	if want == "" {
		if old == "" {
			return false, false, nil
		}
		if found {
			if gw, perr := netip.ParseAddr(old); perr == nil {
				if has, herr := t.Has(id, gw); herr == nil && has {
					if err := t.Del(id, gw); err != nil {
						return false, false, fmt.Errorf("remove the default route through %s: %w", old, err)
					}
					changed = true
				}
			}
		}
		// An interface that is gone took its routes with it.
		delete(made, mac)
		return changed, false, nil
	}
	if !found {
		return false, false, nil
	}
	gw, perr := netip.ParseAddr(want)
	if perr != nil {
		return false, false, fmt.Errorf("gateway %q: %w", want, perr)
	}
	if old != "" && old != want {
		if ogw, perr := netip.ParseAddr(old); perr == nil {
			if has, herr := t.Has(id, ogw); herr == nil && has {
				if err := t.Del(id, ogw); err != nil {
					return false, false, fmt.Errorf("remove the default route through %s: %w", old, err)
				}
				changed = true
			}
		}
		delete(made, mac)
	}
	has, err := t.Has(id, gw)
	if err != nil {
		return changed, false, fmt.Errorf("look for the default route: %w", err)
	}
	if !has {
		if err := t.Add(id, gw); err != nil {
			return changed, false, fmt.Errorf("add the default route through %s: %w", want, err)
		}
		changed = true
	}
	made[mac] = want
	return changed, true, nil
}

// wantsGateway reports whether any interface of the state has a gateway or a peer route (the routes the agent keeps).
func (n *netManager) wantsGateway() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, ic := range n.state.Interfaces {
		if (ic.Gateway != "" || ic.PeerRoute != nil) && mode(ic) == api.ModeStatic {
			return true
		}
	}
	return false
}
