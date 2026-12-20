package guest

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func static(addrs string, gw string) api.InterfaceConfig {
	return api.InterfaceConfig{MAC: "52:54:00:aa:bb:01", AutoConfig: true, Addresses: strings.Fields(addrs), Gateway: gw}
}

func TestValidateGatewayAndDNS(t *testing.T) {
	ok := api.NetworkConfig{
		Interfaces: []api.InterfaceConfig{static("10.99.1.2/24", "10.99.1.1")},
		DNS:        []string{"10.99.1.1", "fd00::1"},
	}
	if err := ValidateNetworkConfig(&ok); err != nil {
		t.Fatal(err)
	}
	if ok.Interfaces[0].Gateway != "10.99.1.1" || !slices.Equal(ok.DNS, []string{"10.99.1.1", "fd00::1"}) {
		t.Fatalf("%+v", ok)
	}
	// The second address of the interface is the one that holds the gateway.
	two := api.NetworkConfig{Interfaces: []api.InterfaceConfig{static("192.168.5.7/24 10.99.1.2/24", "10.99.1.1")}}
	if err := ValidateNetworkConfig(&two); err != nil {
		t.Fatal(err)
	}

	for desc, c := range map[string]struct {
		cfg   api.NetworkConfig
		field string
	}{
		"not an address":         {api.NetworkConfig{Interfaces: []api.InterfaceConfig{static("10.99.1.2/24", "gw")}}, "interfaces/0/gateway"},
		"IPv6":                   {api.NetworkConfig{Interfaces: []api.InterfaceConfig{static("10.99.1.2/24 fd00::2/64", "fd00::1")}}, "interfaces/0/gateway"},
		"mapped":                 {api.NetworkConfig{Interfaces: []api.InterfaceConfig{static("10.99.1.2/24", "::ffff:10.99.1.1")}}, "interfaces/0/gateway"},
		"loopback":               {api.NetworkConfig{Interfaces: []api.InterfaceConfig{static("10.99.1.2/24", "127.0.0.1")}}, "interfaces/0/gateway"},
		"unspecified":            {api.NetworkConfig{Interfaces: []api.InterfaceConfig{static("10.99.1.2/24", "0.0.0.0")}}, "interfaces/0/gateway"},
		"multicast":              {api.NetworkConfig{Interfaces: []api.InterfaceConfig{static("10.99.1.2/24", "224.0.0.1")}}, "interfaces/0/gateway"},
		"link-local":             {api.NetworkConfig{Interfaces: []api.InterfaceConfig{static("10.99.1.2/24", "169.254.1.1")}}, "interfaces/0/gateway"},
		"outside the subnet":     {api.NetworkConfig{Interfaces: []api.InterfaceConfig{static("10.99.1.2/24", "10.99.2.1")}}, "interfaces/0/gateway"},
		"its own address":        {api.NetworkConfig{Interfaces: []api.InterfaceConfig{static("10.99.1.2/24", "10.99.1.2")}}, "interfaces/0/gateway"},
		"network address":        {api.NetworkConfig{Interfaces: []api.InterfaceConfig{static("10.99.1.2/24", "10.99.1.0")}}, "interfaces/0/gateway"},
		"broadcast address":      {api.NetworkConfig{Interfaces: []api.InterfaceConfig{static("10.99.1.2/24", "10.99.1.255")}}, "interfaces/0/gateway"},
		"no addresses (DHCP)":    {api.NetworkConfig{Interfaces: []api.InterfaceConfig{static("", "10.99.1.1")}}, "interfaces/0/gateway"},
		"unmanaged":              {api.NetworkConfig{Interfaces: []api.InterfaceConfig{{MAC: "52:54:00:aa:bb:01", Addresses: []string{"10.99.1.2/24"}, Gateway: "10.99.1.1"}}}, "interfaces/0/gateway"},
		"second interface bad":   {api.NetworkConfig{Interfaces: []api.InterfaceConfig{static("10.99.1.2/24", "10.99.1.1"), {MAC: "52:54:00:aa:bb:02", AutoConfig: true, Addresses: []string{"10.1.0.2/24"}, Gateway: "10.2.0.1"}}}, "interfaces/1/gateway"},
		"four resolvers":         {api.NetworkConfig{DNS: []string{"10.0.0.1", "10.0.0.2", "10.0.0.3", "10.0.0.4"}}, "dns"},
		"a resolver not address": {api.NetworkConfig{DNS: []string{"10.0.0.1", "dns.example"}}, "dns/1"},
		"resolver loopback":      {api.NetworkConfig{DNS: []string{"127.0.0.53"}}, "dns/0"},
		"resolver unspecified":   {api.NetworkConfig{DNS: []string{"::"}}, "dns/0"},
		"resolver multicast":     {api.NetworkConfig{DNS: []string{"ff02::1"}}, "dns/0"},
		"resolver link-local":    {api.NetworkConfig{DNS: []string{"fe80::1"}}, "dns/0"},
		"resolver with a zone":   {api.NetworkConfig{DNS: []string{"fd00::1%eth0"}}, "dns/0"},
		"resolver twice":         {api.NetworkConfig{DNS: []string{"10.0.0.1", "10.0.0.1"}}, "dns/1"},
		"resolver twice (forms)": {api.NetworkConfig{DNS: []string{"fd00::1", "FD00:0::1"}}, "dns/1"},
	} {
		err := ValidateNetworkConfig(&c.cfg)
		if err == nil {
			t.Errorf("%s: accepted", desc)
			continue
		}
		if !strings.HasPrefix(err.Error(), c.field+":") {
			t.Errorf("%s: %q does not name %s", desc, err, c.field)
		}
	}
	// A /31 and a /32 have no network and broadcast address to avoid.
	p2p := api.NetworkConfig{Interfaces: []api.InterfaceConfig{static("10.99.1.1/31", "10.99.1.0")}}
	if err := ValidateNetworkConfig(&p2p); err != nil {
		t.Errorf("/31: %v", err)
	}
}

func TestBothAgentsSayTheyHaveGateways(t *testing.T) {
	if !slices.Contains(Capabilities(), api.CapNetGateway) {
		t.Fatal("net-gateway/1 is not in the capabilities")
	}
}

func TestUpdateHostsBlockEOLKeepsTheLineEnds(t *testing.T) {
	entries := []api.HostEntry{{Address: "10.99.1.2", Names: []string{"web"}}}
	crlf := "127.0.0.1 localhost\r\n::1 localhost\r\n"
	got := UpdateHostsBlockEOL(crlf, entries)
	want := crlf + "10.99.1.2 web # wei-peers\r\n"
	if got != want {
		t.Fatalf("%q", got)
	}
	if UpdateHostsBlockEOL(got, entries) != got {
		t.Error("not idempotent")
	}
	if back := UpdateHostsBlockEOL(got, nil); back != crlf {
		t.Errorf("removed: %q", back)
	}
	// A file with LF only stays that way.
	if got := UpdateHostsBlockEOL("127.0.0.1 localhost\n", entries); got != "127.0.0.1 localhost\n10.99.1.2 web # wei-peers\n" {
		t.Errorf("%q", got)
	}
}

// fakeRoutes is a routing table with a default route that is not ours in it.
type fakeRoutes struct {
	routes  map[string]bool // "id/gw"
	ops     []string
	failAdd bool
}

func newFakeRoutes() *fakeRoutes { return &fakeRoutes{routes: map[string]bool{"1/192.168.0.1": true}} }

func key(id uint64, gw netip.Addr) string { return fmt.Sprintf("%d/%s", id, gw) }

func (f *fakeRoutes) Has(id uint64, gw netip.Addr) (bool, error) { return f.routes[key(id, gw)], nil }
func (f *fakeRoutes) Add(id uint64, gw netip.Addr) error {
	if f.failAdd {
		return errors.New("network is unreachable")
	}
	f.ops = append(f.ops, "add "+key(id, gw))
	f.routes[key(id, gw)] = true
	return nil
}
func (f *fakeRoutes) Del(id uint64, gw netip.Addr) error {
	f.ops = append(f.ops, "del "+key(id, gw))
	delete(f.routes, key(id, gw))
	return nil
}

func (f *fakeRoutes) HasStatic(id uint64, dst netip.Prefix, via netip.Addr) (bool, error) {
	return f.routes[skey(id, dst, via)], nil
}
func (f *fakeRoutes) AddStatic(id uint64, dst netip.Prefix, via netip.Addr) error {
	if f.failAdd {
		return errors.New("network is unreachable")
	}
	f.ops = append(f.ops, "add "+skey(id, dst, via))
	f.routes[skey(id, dst, via)] = true
	return nil
}
func (f *fakeRoutes) DelStatic(id uint64, dst netip.Prefix, via netip.Addr) error {
	f.ops = append(f.ops, "del "+skey(id, dst, via))
	delete(f.routes, skey(id, dst, via))
	return nil
}

func skey(id uint64, dst netip.Prefix, via netip.Addr) string {
	if !via.IsValid() {
		return fmt.Sprintf("%d/%s/link", id, dst)
	}
	return fmt.Sprintf("%d/%s/%s", id, dst, via)
}

func TestReconcileRouteMakesAndRemovesOnlyItsOwn(t *testing.T) {
	f := newFakeRoutes()
	made := map[string]string{}
	const mac = "52:54:00:aa:bb:01"

	changed, routed, err := reconcileRoute(f, 2, true, mac, "10.99.1.1", made)
	if err != nil || !changed || !routed || made[mac] != "10.99.1.1" || !f.routes["2/10.99.1.1"] {
		t.Fatalf("%v %v %v %v %v", changed, routed, err, made, f.routes)
	}
	// Again: nothing to do.
	f.ops = nil
	if changed, routed, err := reconcileRoute(f, 2, true, mac, "10.99.1.1", made); err != nil || changed || !routed || len(f.ops) != 0 {
		t.Fatalf("not idempotent: %v %v %v %v", changed, routed, err, f.ops)
	}
	// A manager flushed our route: it is made again.
	delete(f.routes, "2/10.99.1.1")
	if changed, routed, err := reconcileRoute(f, 2, true, mac, "10.99.1.1", made); err != nil || !changed || !routed || !f.routes["2/10.99.1.1"] {
		t.Fatalf("not made again: %v %v %v", changed, routed, err)
	}
	// The gateway changes: the old route of ours goes, the new one comes.
	if _, routed, err := reconcileRoute(f, 2, true, mac, "10.99.1.254", made); err != nil || !routed || f.routes["2/10.99.1.1"] || !f.routes["2/10.99.1.254"] || made[mac] != "10.99.1.254" {
		t.Fatalf("%v %v %v", routed, err, f.routes)
	}
	// Cleared: ours goes, the other one stays.
	if changed, routed, err := reconcileRoute(f, 2, true, mac, "", made); err != nil || !changed || routed || len(made) != 0 {
		t.Fatalf("%v %v %v %v", changed, routed, err, made)
	}
	if len(f.routes) != 1 || !f.routes["1/192.168.0.1"] {
		t.Fatalf("a route that is not ours was touched: %v", f.routes)
	}
	// Nothing recorded, nothing removed (a route of somebody else through the same gateway stays).
	f.routes["2/10.99.1.1"] = true
	f.ops = nil
	if changed, _, err := reconcileRoute(f, 2, true, mac, "", made); err != nil || changed || len(f.ops) != 0 || !f.routes["2/10.99.1.1"] {
		t.Fatalf("removed what the agent did not make: %v %v %v", changed, err, f.ops)
	}
}

func TestReconcileRouteInterfaceAbsentAndFailing(t *testing.T) {
	f := newFakeRoutes()
	const mac = "52:54:00:aa:bb:01"
	made := map[string]string{mac: "10.99.1.1"}
	// The interface is gone: the record goes, no call is made.
	if _, _, err := reconcileRoute(f, 0, false, mac, "", made); err != nil || len(made) != 0 || len(f.ops) != 0 {
		t.Fatalf("%v %v %v", err, made, f.ops)
	}
	// Wanted but the interface is not there yet: nothing is made, nothing is recorded.
	if changed, routed, err := reconcileRoute(f, 0, false, mac, "10.99.1.1", made); err != nil || changed || routed || len(made) != 0 {
		t.Fatalf("%v %v %v", changed, routed, err)
	}
	// The kernel refuses (the address is not there yet): reported, not recorded.
	f.failAdd = true
	if _, routed, err := reconcileRoute(f, 2, true, mac, "10.99.1.1", made); err == nil || routed || len(made) != 0 {
		t.Fatalf("%v %v %v", routed, err, made)
	}
}

func peerCfg(addrs, gw, via string) api.InterfaceConfig {
	ic := static(addrs, gw)
	ic.PeerRoute = &api.PeerRoute{Network: "10.99.1.0/24", Via: via}
	return ic
}

func TestValidatePeerRoute(t *testing.T) {
	// Routed peers: a /32 address, the host's address outside any subnet of the interface, held by the peer route (also as the gateway).
	ok := api.NetworkConfig{Interfaces: []api.InterfaceConfig{peerCfg("10.99.1.2/32", "10.99.1.1", "10.99.1.1")}}
	if err := ValidateNetworkConfig(&ok); err != nil {
		t.Fatal(err)
	}
	if pr := ok.Interfaces[0].PeerRoute; pr == nil || pr.Via != "10.99.1.1" || pr.Network != "10.99.1.0/24" || ok.Interfaces[0].Gateway != "10.99.1.1" {
		t.Fatalf("%+v", ok.Interfaces[0])
	}
	// No gateway at all (via none): only the peer route.
	if err := ValidateNetworkConfig(&api.NetworkConfig{Interfaces: []api.InterfaceConfig{peerCfg("10.99.1.2/32", "", "10.99.1.1")}}); err != nil {
		t.Fatal(err)
	}
	// The network is written in its masked form.
	m := api.NetworkConfig{Interfaces: []api.InterfaceConfig{peerCfg("10.99.1.2/32", "", "10.99.1.1")}}
	m.Interfaces[0].PeerRoute.Network = "10.99.1.7/24"
	if err := ValidateNetworkConfig(&m); err != nil || m.Interfaces[0].PeerRoute.Network != "10.99.1.0/24" {
		t.Fatalf("%v %+v", err, m.Interfaces[0].PeerRoute)
	}
	// A gateway that is not the host's address on the link has no on-link route: a /32 does not hold it.
	if err := ValidateNetworkConfig(&api.NetworkConfig{Interfaces: []api.InterfaceConfig{peerCfg("10.99.1.2/32", "10.99.1.254", "10.99.1.1")}}); err == nil || !strings.Contains(err.Error(), "interfaces/0/gateway") {
		t.Fatalf("%v", err)
	}
	for desc, c := range map[string]api.InterfaceConfig{
		"a /24 already has the host on its link": peerCfg("10.99.1.2/24", "", "10.99.1.1"),
		"the interface's own address":            peerCfg("10.99.1.2/32", "", "10.99.1.2"),
		"via outside the network":                peerCfg("10.99.1.2/32", "", "10.99.2.1"),
		"via not an address":                     peerCfg("10.99.1.2/32", "", "gw"),
		"via IPv6":                               peerCfg("10.99.1.2/32", "", "fd00::1"),
		"via multicast":                          peerCfg("10.99.1.2/32", "", "224.0.0.1"),
		"no addresses (DHCP)":                    peerCfg("", "", "10.99.1.1"),
		"unmanaged":                              {MAC: "52:54:00:aa:bb:01", Addresses: []string{"10.99.1.2/32"}, PeerRoute: &api.PeerRoute{Network: "10.99.1.0/24", Via: "10.99.1.1"}},
	} {
		if err := ValidateNetworkConfig(&api.NetworkConfig{Interfaces: []api.InterfaceConfig{c}}); err == nil || !strings.Contains(err.Error(), "interfaces/0/peer_route") {
			t.Errorf("%s: %v", desc, err)
		}
	}
	for desc, nw := range map[string]string{"not a network": "peers", "IPv6": "fd00::/64", "the whole internet": "0.0.0.0/0", "a host": "10.99.1.1/32", "wider than a /8": "10.0.0.0/7"} {
		c := peerCfg("10.99.1.2/32", "", "10.99.1.1")
		c.PeerRoute.Network = nw
		if err := ValidateNetworkConfig(&api.NetworkConfig{Interfaces: []api.InterfaceConfig{c}}); err == nil || !strings.Contains(err.Error(), "interfaces/0/peer_route") {
			t.Errorf("%s: %v", desc, err)
		}
	}
	if !slices.Contains(Capabilities(), api.CapNetPeersRouted) {
		t.Fatal("net-peers-routed/1 is not in the capabilities")
	}
}

func TestReconcilePeerRouteMakesAndRemovesOnlyItsOwn(t *testing.T) {
	f := newFakeRoutes()
	made := map[string]api.PeerRoute{}
	const mac = "52:54:00:aa:bb:01"
	want := &api.PeerRoute{Network: "10.99.1.0/24", Via: "10.99.1.1"}
	link := "2/10.99.1.1/32/link"
	via := "2/10.99.1.0/24/10.99.1.1"

	changed, ok, err := reconcilePeerRoute(f, 2, true, mac, want, made)
	if err != nil || !changed || !ok || !f.routes[link] || !f.routes[via] || made[mac] != *want {
		t.Fatalf("%v %v %v %v %v", changed, ok, err, made, f.routes)
	}
	if !slices.Equal(f.ops, []string{"add " + link, "add " + via}) {
		t.Fatalf("the host's address on the link comes first: %v", f.ops)
	}
	f.ops = nil
	if changed, ok, err := reconcilePeerRoute(f, 2, true, mac, want, made); err != nil || changed || !ok || len(f.ops) != 0 {
		t.Fatalf("not idempotent: %v %v %v %v", changed, ok, err, f.ops)
	}
	// A guest manager flushed one: it is made again, the other left.
	delete(f.routes, via)
	f.ops = nil
	if changed, ok, err := reconcilePeerRoute(f, 2, true, mac, want, made); err != nil || !changed || !ok || !slices.Equal(f.ops, []string{"add " + via}) {
		t.Fatalf("%v %v %v %v", changed, ok, err, f.ops)
	}
	// The host's address changes: the old routes of ours go (through the gateway first), the new ones come.
	f.ops = nil
	other := &api.PeerRoute{Network: "10.99.1.0/24", Via: "10.99.1.254"}
	if _, ok, err := reconcilePeerRoute(f, 2, true, mac, other, made); err != nil || !ok || f.routes[link] || f.routes[via] || !f.routes["2/10.99.1.254/32/link"] || !f.routes["2/10.99.1.0/24/10.99.1.254"] {
		t.Fatalf("%v %v %v", ok, err, f.routes)
	}
	if !strings.HasPrefix(f.ops[0], "del "+via) || !strings.HasPrefix(f.ops[1], "del "+link) {
		t.Fatalf("the route through the gateway goes before the one that holds the gateway: %v", f.ops)
	}
	// Withdrawn: ours go, the route that is not ours stays.
	if changed, ok, err := reconcilePeerRoute(f, 2, true, mac, nil, made); err != nil || !changed || ok || len(made) != 0 {
		t.Fatalf("%v %v %v %v", changed, ok, err, made)
	}
	if len(f.routes) != 1 || !f.routes["1/192.168.0.1"] {
		t.Fatalf("a route that is not ours was touched: %v", f.routes)
	}
	// Nothing recorded, nothing removed.
	f.routes[link] = true
	f.ops = nil
	if changed, _, err := reconcilePeerRoute(f, 2, true, mac, nil, made); err != nil || changed || len(f.ops) != 0 || !f.routes[link] {
		t.Fatalf("removed what the agent did not make: %v %v %v", changed, err, f.ops)
	}
	// The interface is not there yet: nothing is made or recorded; the kernel refuses: reported, and what was recorded can still be removed.
	if changed, ok, err := reconcilePeerRoute(f, 0, false, mac, want, made); err != nil || changed || ok || len(made) != 0 {
		t.Fatalf("%v %v %v", changed, ok, err)
	}
	f.routes = map[string]bool{}
	f.failAdd = true
	if _, ok, err := reconcilePeerRoute(f, 2, true, mac, want, made); err == nil || ok {
		t.Fatalf("%v %v", ok, err)
	}
}

func TestReconcileRoutesOrder(t *testing.T) {
	// With the peer route the default route through the host's address comes after it, and goes before it.
	f := &fakeRoutes{routes: map[string]bool{}}
	gw, pr := map[string]string{}, map[string]api.PeerRoute{}
	const mac = "52:54:00:aa:bb:01"
	want := &api.PeerRoute{Network: "10.99.1.0/24", Via: "10.99.1.1"}
	if changed, routed, err := reconcileRoutes(f, 2, true, mac, "10.99.1.1", want, gw, pr); err != nil || !changed || !routed {
		t.Fatalf("%v %v %v", changed, routed, err)
	}
	if !slices.Equal(f.ops, []string{"add 2/10.99.1.1/32/link", "add 2/10.99.1.0/24/10.99.1.1", "add 2/10.99.1.1"}) {
		t.Fatalf("%v", f.ops)
	}
	f.ops = nil
	if changed, routed, err := reconcileRoutes(f, 2, true, mac, "", nil, gw, pr); err != nil || !changed || routed {
		t.Fatalf("%v %v %v", changed, routed, err)
	}
	if !slices.Equal(f.ops, []string{"del 2/10.99.1.1", "del 2/10.99.1.0/24/10.99.1.1", "del 2/10.99.1.1/32/link"}) || len(f.routes) != 0 || len(gw) != 0 || len(pr) != 0 {
		t.Fatalf("%v %v %v %v", f.ops, f.routes, gw, pr)
	}
	// Via none: no default route, and Routed says the peer route is in place.
	if _, routed, err := reconcileRoutes(f, 2, true, mac, "", want, gw, pr); err != nil || !routed || len(gw) != 0 {
		t.Fatalf("%v %v %v", routed, err, gw)
	}
}
