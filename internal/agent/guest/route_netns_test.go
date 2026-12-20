//go:build linux

package guest

import (
	"github.com/moriyoshi/wei/internal/agent/api"
	"net"
	"net/netip"
	"os"
	"runtime"
	"testing"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netns"
)

// inNewNetns runs f on a thread that is in a network namespace of its own, so that nothing of the machine's is touched; it
// skips where the namespace cannot be made (it needs CAP_SYS_ADMIN, which "unshare -rm" gives).
func inNewNetns(t *testing.T, f func()) {
	t.Helper()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	orig, err := netns.Get()
	if err != nil {
		t.Skip("no network namespace: ", err)
	}
	defer orig.Close()
	ns, err := netns.New()
	if err != nil {
		t.Skip("cannot make a network namespace: ", err)
	}
	defer ns.Close()
	defer netns.Set(orig)
	f()
}

// The real netlink table, in a namespace of its own: a route of the guest's manager with a larger metric stays, ours is made
// with metric 1, found, replaced and removed.
func TestNetlinkRoutesInANamespace(t *testing.T) {
	inNewNetns(t, func() {
		la := netlink.NewLinkAttrs()
		la.Name = "wei0"
		if err := netlink.LinkAdd(&netlink.Dummy{LinkAttrs: la}); err != nil {
			t.Skip("no dummy link: ", err)
		}
		l, err := netlink.LinkByName("wei0")
		if err != nil {
			t.Fatal(err)
		}
		if err := netlink.LinkSetUp(l); err != nil {
			t.Fatal(err)
		}
		addr, _ := netlink.ParseAddr("10.99.1.2/24")
		if err := netlink.AddrAdd(l, addr); err != nil {
			t.Fatal(err)
		}
		other := &netlink.Route{LinkIndex: l.Attrs().Index, Gw: net.ParseIP("10.99.1.254"), Priority: 100, Dst: defaultDst}
		if err := netlink.RouteAdd(other); err != nil {
			t.Fatal(err)
		}
		var tab routeTable = netlinkRoutes{}
		id := uint64(l.Attrs().Index)
		gw := netip.MustParseAddr("10.99.1.1")
		if has, err := tab.Has(id, gw); err != nil || has {
			t.Fatalf("%v %v", has, err)
		}
		made := map[string]string{}
		if changed, routed, err := reconcileRoute(tab, id, true, "m", "10.99.1.1", made); err != nil || !changed || !routed {
			t.Fatalf("%v %v %v", changed, routed, err)
		}
		if changed, routed, err := reconcileRoute(tab, id, true, "m", "10.99.1.1", made); err != nil || changed || !routed {
			t.Fatalf("again: %v %v %v", changed, routed, err)
		}
		// A gateway change replaces ours; the manager's route (metric 100) is still there.
		if _, routed, err := reconcileRoute(tab, id, true, "m", "10.99.1.3", made); err != nil || !routed {
			t.Fatalf("%v %v", routed, err)
		}
		routes, _ := netlink.RouteList(l, netlink.FAMILY_V4)
		var ours, theirs int
		for _, r := range routes {
			if isDefaultRoute(r) && r.Priority == 1 && r.Gw.Equal(net.ParseIP("10.99.1.3")) {
				ours++
			}
			if isDefaultRoute(r) && r.Priority == 100 {
				theirs++
			}
		}
		if ours != 1 || theirs != 1 || len(routes) != 3 {
			t.Fatalf("ours %d theirs %d: %v", ours, theirs, routes)
		}
		if changed, _, err := reconcileRoute(tab, id, true, "m", "", made); err != nil || !changed {
			t.Fatalf("%v %v", changed, err)
		}
		routes, _ = netlink.RouteList(l, netlink.FAMILY_V4)
		if len(routes) != 2 {
			t.Fatalf("after removing: %v", routes)
		}
	})
}

// The whole of PUT /v1/network for an isolated machine, in a namespace of its own: the address, the default route, the
// resolver (in a temporary directory) and what the status says; then the gateway is cleared and only our route goes.
func TestNetworkSetGatewayAndDNSInANamespace(t *testing.T) {
	inNewNetns(t, func() {
		la := netlink.NewLinkAttrs()
		la.Name = "wei0"
		mac, _ := net.ParseMAC("52:54:00:aa:bb:01")
		la.HardwareAddr = mac
		if err := netlink.LinkAdd(&netlink.Dummy{LinkAttrs: la}); err != nil {
			t.Skip("no dummy link: ", err)
		}
		dir := t.TempDir()
		n := newNetManager(dir, nopLog{})
		n.hostsFile = dir + "/hosts"
		n.resolvConf = dir + "/resolv.conf"
		n.resolvedDropInDir = dir + "/resolved.conf.d"
		n.hasSystemd = func() bool { return false }
		cfg := api.NetworkConfig{
			Interfaces: []api.InterfaceConfig{{MAC: "52:54:00:aa:bb:01", AutoConfig: true, Addresses: []string{"10.99.1.2/24"}, Gateway: "10.99.1.1"}},
			DNS:        []string{"10.99.1.1"},
		}
		st, err := n.set(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if len(st.Interfaces) != 1 || !st.Interfaces[0].Applied || !st.Interfaces[0].Routed || st.Interfaces[0].Error != "" || st.DNS != "resolv.conf" || len(st.Warnings) != 0 {
			t.Fatalf("%+v", st)
		}
		l, _ := netlink.LinkByName("wei0")
		if has, err := (netlinkRoutes{}).Has(uint64(l.Attrs().Index), netip.MustParseAddr("10.99.1.1")); err != nil || !has {
			t.Fatalf("no route: %v %v", has, err)
		}
		if n.state.Routes["52:54:00:aa:bb:01"] != "10.99.1.1" {
			t.Fatalf("%v", n.state.Routes)
		}
		// The state is read again by the next start: the route and the resolver are what the state says.
		n2 := newNetManager(dir, nopLog{})
		if len(n2.state.DNS) != 1 || n2.state.Interfaces[0].Gateway != "10.99.1.1" || n2.state.Routes["52:54:00:aa:bb:01"] != "10.99.1.1" {
			t.Fatalf("not persisted: %+v", n2.state)
		}
		// The manager flushes our route; the next reconcile makes it again and says it changed.
		_ = (netlinkRoutes{}).Del(uint64(l.Attrs().Index), netip.MustParseAddr("10.99.1.1"))
		if st, changed := n.reapply(); !changed || !st.Interfaces[0].Routed {
			t.Fatalf("%v %+v", changed, st)
		}
		if _, changed := n.reapply(); changed {
			t.Fatal("changed with nothing to do")
		}
		// Cleared.
		cfg.Interfaces[0].Gateway, cfg.DNS = "", nil
		st, err = n.set(cfg)
		if err != nil || st.Interfaces[0].Routed || st.DNS != "" || len(n.state.Routes) != 0 {
			t.Fatalf("%v %+v %v", err, st, n.state.Routes)
		}
		if has, _ := (netlinkRoutes{}).Has(uint64(l.Attrs().Index), netip.MustParseAddr("10.99.1.1")); has {
			t.Fatal("route stays")
		}
		if _, err := os.Stat(n.resolvConf); err == nil {
			t.Fatal("resolv.conf stays")
		}
	})
}

// Routed peers, in a namespace of its own: the address is a /32, so the kernel has no route to any peer of its own; the agent's on-link route
// to the host's address and the peers' network through it make the peers (and the host) reachable, a manager's default route is left alone,
// and only the routes the agent made go when the peer route is withdrawn.
func TestNetworkSetPeerRouteInANamespace(t *testing.T) {
	inNewNetns(t, func() {
		la := netlink.NewLinkAttrs()
		la.Name = "wei0"
		mac, _ := net.ParseMAC("52:54:00:aa:bb:01")
		la.HardwareAddr = mac
		if err := netlink.LinkAdd(&netlink.Dummy{LinkAttrs: la}); err != nil {
			t.Skip("no dummy link: ", err)
		}
		dir := t.TempDir()
		n := newNetManager(dir, nopLog{})
		n.hostsFile = dir + "/hosts"
		n.resolvConf = dir + "/resolv.conf"
		n.resolvedDropInDir = dir + "/resolved.conf.d"
		n.hasSystemd = func() bool { return false }
		cfg := api.NetworkConfig{Interfaces: []api.InterfaceConfig{{
			MAC: "52:54:00:aa:bb:01", AutoConfig: true, Addresses: []string{"10.99.1.2/32"}, Gateway: "10.99.1.1",
			PeerRoute: &api.PeerRoute{Network: "10.99.1.0/24", Via: "10.99.1.1"},
		}}}
		st, err := n.set(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if len(st.Interfaces) != 1 || !st.Interfaces[0].Applied || !st.Interfaces[0].Routed || st.Interfaces[0].Error != "" || len(st.Warnings) != 0 {
			t.Fatalf("%+v", st)
		}
		l, _ := netlink.LinkByName("wei0")
		// Where the kernel sends a packet to a peer, to the host, and to the internet.
		for dst, via := range map[string]string{"10.99.1.7": "10.99.1.1", "10.99.1.1": "", "8.8.8.8": "10.99.1.1"} {
			rs, err := netlink.RouteGet(net.ParseIP(dst))
			if err != nil || len(rs) == 0 || rs[0].LinkIndex != l.Attrs().Index {
				t.Fatalf("%s: %v %v", dst, rs, err)
			}
			if via == "" && rs[0].Gw != nil && !rs[0].Gw.IsUnspecified() || via != "" && !rs[0].Gw.Equal(net.ParseIP(via)) {
				t.Fatalf("%s goes through %v, not %q", dst, rs[0].Gw, via)
			}
		}
		if _, ok := n.state.PeerRoutes["52:54:00:aa:bb:01"]; !ok {
			t.Fatalf("%v", n.state.PeerRoutes)
		}
		// The state is read again by the next start.
		if n2 := newNetManager(dir, nopLog{}); n2.state.Interfaces[0].PeerRoute == nil || len(n2.state.PeerRoutes) != 1 {
			t.Fatalf("not persisted: %+v", n2.state)
		}
		// A manager flushes the on-link route; the next reconcile makes it again, and says it changed.
		var tab routeTable = netlinkRoutes{}
		id := uint64(l.Attrs().Index)
		if err := tab.DelStatic(id, netip.MustParsePrefix("10.99.1.1/32"), netip.Addr{}); err != nil {
			t.Fatal(err)
		}
		if st, changed := n.reapply(); !changed || !st.Interfaces[0].Routed {
			t.Fatalf("%v %+v", changed, st)
		}
		if _, changed := n.reapply(); changed {
			t.Fatal("changed with nothing to do")
		}
		// Withdrawn: the gateway and the peer route go, nothing else is left of ours.
		cfg.Interfaces[0].Gateway, cfg.Interfaces[0].PeerRoute = "", nil
		if st, err = n.set(cfg); err != nil || st.Interfaces[0].Routed || len(n.state.PeerRoutes) != 0 || len(n.state.Routes) != 0 {
			t.Fatalf("%v %+v %v", err, st, n.state)
		}
		routes, _ := netlink.RouteList(l, netlink.FAMILY_V4)
		for _, r := range routes {
			if r.Dst != nil && r.Priority == 1 || isDefaultRoute(r) && r.Priority == 1 {
				t.Fatalf("a route of ours stays: %v", r)
			}
		}
	})
}
