package machine

import (
	"net/netip"
	"strings"
	"testing"

	provapi "github.com/moriyoshi/wei/api"
)

func TestIsolatedBridgeNameIsShortStableAndPerEnvironment(t *testing.T) {
	a, b := IsolatedBridgeName("shop"), IsolatedBridgeName("blog")
	if a == b || a != IsolatedBridgeName("shop") {
		t.Fatalf("%s %s", a, b)
	}
	if len(a) != 11 || !ValidIsolatedName(a) {
		t.Errorf("%q: %d characters, valid %v (the limit of an interface name is 15)", a, len(a), ValidIsolatedName(a))
	}
	// Never the name of a private bridge, which the other cleanup deletes by its own rules.
	if strings.HasPrefix(a, "prv") {
		t.Error(a)
	}
	for _, bad := range []string{"", "iso", "isoXYZ12345", "iso1234567", "iso123456789", "prv12345678", "ISO12345678", "iso1234567g"} {
		if ValidIsolatedName(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestIsolatedNetworkIsOursOnlyWhenEverythingMatches(t *testing.T) {
	name := IsolatedBridgeName("shop")
	cfg := IsolatedBridgeConfig("shop")
	if cfg["ipv4.address"] != IsolatedGateway("shop").String()+"/24" || cfg["ipv4.dhcp"] != "false" || cfg["ipv4.nat"] != "false" || cfg["ipv4.firewall"] != "false" || cfg["ipv4.routing"] != "false" || cfg["dns.mode"] != "none" || cfg["ipv6.address"] != "none" || cfg[KeyManaged] != "true" || cfg[KeyIsolated] != "shop" {
		t.Fatalf("%v", cfg)
	}
	if !IsOurIsolated(cfg, name) || !IsOurIsolatedFor(cfg, name, "shop") || IsOurIsolatedFor(cfg, name, "blog") {
		t.Error("the network of an environment is ours, for that environment only")
	}
	mut := func(f func(m map[string]string)) map[string]string {
		m := map[string]string{}
		for k, v := range cfg {
			m[k] = v
		}
		f(m)
		return m
	}
	for desc, c := range map[string]map[string]string{
		"not marked managed":            mut(func(m map[string]string) { delete(m, KeyManaged) }),
		"no environment":                mut(func(m map[string]string) { delete(m, KeyIsolated) }),
		"another environment's name":    mut(func(m map[string]string) { m[KeyIsolated] = "blog" }),
		"has an address (a host route)": mut(func(m map[string]string) { m["ipv4.address"] = "10.0.0.1/24" }),
		"has an IPv6 address":           mut(func(m map[string]string) { m["ipv6.address"] = "auto" }),
	} {
		if IsOurIsolated(c, name) {
			t.Errorf("%s: accepted", desc)
		}
	}
	// A network of the first version has no address: ours, and not current (it is given the gateway at the next `up`).
	old := mut(func(m map[string]string) {
		m["ipv4.address"] = "none"
		for _, k := range []string{"ipv4.dhcp", "ipv4.nat", "ipv4.firewall", "ipv4.routing", "dns.mode"} {
			delete(m, k)
		}
	})
	if !IsOurIsolated(old, name) || IsolatedConfigCurrent(old, "shop") || !IsolatedConfigCurrent(cfg, "shop") {
		t.Error("a network without the gateway is ours and out of date")
	}
	if g := IsolatedGateway("shop"); g.String() != IsolatedSubnet("shop").Addr().Next().String() {
		t.Errorf("the gateway is the first address of the subnet: %v", g)
	}
	if IsOurIsolated(cfg, "prv12345678") || IsOurIsolated(cfg, "incusbr0") {
		t.Error("a name that is not ours was accepted")
	}
	// A private bridge is never an isolated network, and the reverse.
	sub := netip.MustParsePrefix("192.168.60.0/24")
	if IsOurIsolated(BridgeConfig(Bridge{Name: BridgeName(sub), Subnet: sub, Gateway: netip.MustParsePrefix("192.168.60.1/24")}), BridgeName(sub)) {
		t.Error("a private bridge is not an isolated network")
	}
	if IsOurBridge(cfg, name) {
		t.Error("an isolated network is not a private bridge")
	}
}

func TestPlanIsolatedAddresses(t *testing.T) {
	sub := IsolatedSubnet("shop")
	if sub.Bits() != 24 || sub.Addr().As4()[0] != 10 || sub.Addr().As4()[1] != 99 || sub.Addr().As4()[3] != 0 {
		t.Fatal(sub)
	}
	n, err := PlanIsolated("shop-web-1", "shop", nil, netip.Addr{}, provapi.PeerFiltered)
	if err != nil || !n.Isolated || n.Device != DevIso || n.IfName != "eth0" || n.Bridge != IsolatedBridgeName("shop") || n.IP != sub.Addr().Next().Next() {
		t.Fatalf("%+v %v", n, err)
	}
	if n.MAC != IsolatedMAC("shop-web-1") || n.MAC == IsolatedMAC("shop-db-1") || !strings.HasPrefix(n.MAC, "00:16:3e:") {
		t.Errorf("mac %q", n.MAC)
	}
	// The next free one; the one it had, while it is free; never the network's own or the broadcast address.
	m, _ := PlanIsolated("x", "shop", []netip.Addr{n.IP}, netip.Addr{}, provapi.PeerFiltered)
	if m.IP != n.IP.Next() {
		t.Errorf("second: %v", m.IP)
	}
	k, _ := PlanIsolated("x", "shop", []netip.Addr{n.IP}, m.IP.Next().Next(), provapi.PeerFiltered)
	if k.IP != m.IP.Next().Next() {
		t.Errorf("kept address: %v", k.IP)
	}
	taken := []netip.Addr{}
	for a := sub.Addr().Next().Next(); a.As4()[3] != 255; a = a.Next() {
		taken = append(taken, a)
	}
	if got, err := PlanIsolated("x", "shop", taken, netip.Addr{}, provapi.PeerFiltered); err == nil || !strings.Contains(err.Error(), "full") {
		t.Errorf("a full network: %v %v", got.IP, err)
	}
	if _, err := PlanIsolated("x", "shop", nil, netip.MustParseAddr("192.168.1.5"), provapi.PeerFiltered); err != nil {
		t.Error(err)
	}
	if got, _ := PlanIsolated("x", "shop", nil, netip.MustParseAddr("192.168.1.5"), provapi.PeerFiltered); got.IP != n.IP {
		t.Errorf("an address outside the subnet is not kept: %v", got.IP)
	}
}

func isolatedSpec(iso provapi.Isolation) provapi.MachineSpec {
	s := baseSpec()
	s.Networks = nil
	s.Egress = &provapi.EgressSpec{Isolation: iso}
	return s
}

func TestBuildMasksTheProfileCardsAndHasOneIsolatedCard(t *testing.T) {
	spec := isolatedSpec(provapi.IsolationPeers)
	nic, _ := PlanIsolated("shop-web-x", "shop", nil, netip.Addr{}, provapi.PeerFiltered)
	in := BuildInput{Env: "shop", Spec: spec, Owner: provapi.Owner{UID: 1000, GID: 1000}, RootPool: "local", NICs: []NICPlan{nic}, MaskNICs: []string{"eth0", "eth1"},
		SSH: SSHRecord{HostPort: 2222, GuestPort: 22}, SSHHostIP: "127.0.0.1"}
	b, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"eth0", "eth1"} {
		if d := b.Devices[n]; len(d) != 1 || d["type"] != "none" {
			t.Errorf("%s = %v", n, d)
		}
	}
	d := b.Devices[DevIso]
	if d["type"] != "nic" || d["network"] != nic.Bridge || d["name"] != "eth0" || d["hwaddr"] != nic.MAC || d["ipv4.address"] != "" || d["host_name"] != HostPort("shop-web-x") || len(d) != 5 {
		t.Errorf("isolated card = %v (no address: there is no DHCP, and Incus refuses one it can't reserve)", d)
	}
	var rec EgressRecord
	if !Decode(b.Config, KeyEgress, &rec) || rec.Isolation != "peers" || rec.Bridge != nic.Bridge || rec.Address != nic.IP.String() {
		t.Errorf("record %q", b.Config[KeyEgress])
	}
	var masks []string
	if !Decode(b.Config, KeyMasks, &masks) || len(masks) != 2 {
		t.Errorf("masks %q", b.Config[KeyMasks])
	}
	var bridges []string
	if !Decode(b.Config, KeyBridges, &bridges) || len(bridges) != 1 || bridges[0] != nic.Bridge {
		t.Errorf("bridges %q: the network must be known to the cleanup", b.Config[KeyBridges])
	}
	// A VM's card has no name: the guest picks one, the agent finds it by its address.
	spec.Type = provapi.MachineVM
	in.Spec = spec
	bv, _ := Build(in)
	if _, has := bv.Devices[DevIso]["name"]; has {
		t.Errorf("vm card: %v", bv.Devices[DevIso])
	}
}

func TestBuildAloneHasNoCardAtAll(t *testing.T) {
	spec := isolatedSpec(provapi.IsolationAlone)
	b, err := Build(BuildInput{Env: "shop", Spec: spec, Owner: provapi.Owner{UID: 1, GID: 1}, RootPool: "local", MaskNICs: []string{"eth0"},
		SSH: SSHRecord{HostPort: 2222, GuestPort: 22}, SSHHostIP: "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	for n, d := range b.Devices {
		if d["type"] == "nic" {
			t.Errorf("%s is a card: %v", n, d)
		}
	}
	var bridges []string
	Decode(b.Config, KeyBridges, &bridges)
	if b.Devices["eth0"]["type"] != "none" || len(bridges) != 0 {
		t.Errorf("%v %q", b.Devices["eth0"], b.Config[KeyBridges])
	}
}

func TestBuildNotIsolatedLeavesNoTrace(t *testing.T) {
	b, err := Build(BuildInput{Env: "shop", Spec: baseSpec(), Owner: provapi.Owner{UID: 1, GID: 1}, RootPool: "local", SSH: SSHRecord{HostPort: 2222, GuestPort: 22}, SSHHostIP: "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	if b.Config[KeyEgress] != "" || b.Config[KeyMasks] != "" {
		t.Errorf("%q %q", b.Config[KeyEgress], b.Config[KeyMasks])
	}
}

func TestMergeTakesAwayOurMasksAndKeepsTheOthers(t *testing.T) {
	// The machine was isolated; its spec no longer says so.
	cur := map[string]string{KeyMasks: `["eth0"]`, KeyEgress: `{"isolation":"alone"}`}
	dev := map[string]map[string]string{
		"eth0":        {"type": "none"},
		"eth9":        {"type": "none"}, // somebody's own: not ours to remove
		"root":        {"type": "disk", "path": "/", "pool": "local"},
		DevIso:        {"type": "nic", "network": "iso12345678"},
		"mynic":       {"type": "nic", "network": "somewhere"},
		DevPort + "0": {"type": "proxy"},
	}
	b, err := Build(BuildInput{Env: "shop", Spec: baseSpec(), Owner: provapi.Owner{UID: 1, GID: 1}, RootPool: "local", SSH: SSHRecord{HostPort: 2222, GuestPort: 22}, SSHHostIP: "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	cfg, got := Merge(cur, dev, b)
	if _, has := got["eth0"]; has {
		t.Error("our mask stayed: the machine would have no network")
	}
	if _, has := got[DevIso]; has {
		t.Error("the isolated card stayed")
	}
	for _, keep := range []string{"eth9", "root", "mynic"} {
		if _, has := got[keep]; !has {
			t.Errorf("%s was removed", keep)
		}
	}
	if _, has := cfg[KeyMasks]; has || cfg[KeyEgress] != "" {
		t.Errorf("records stayed: %v", cfg)
	}
}

func TestSpecHashSeesIsolationAndOnlyIsolation(t *testing.T) {
	o := provapi.Owner{UID: 1, GID: 1}
	plain := baseSpec()
	h := SpecHash(plain, o)
	// A spec that says "none" is the spec that says nothing: nothing is out of date.
	none := baseSpec()
	none.Egress = &provapi.EgressSpec{Isolation: provapi.IsolationNone}
	if SpecHash(none, o) != h {
		t.Error("isolation none changed the hash")
	}
	peers, alone := isolatedSpec(provapi.IsolationPeers), isolatedSpec(provapi.IsolationAlone)
	peers.Networks, alone.Networks, plain.Networks = nil, nil, nil
	hp, ha, h0 := SpecHash(peers, o), SpecHash(alone, o), SpecHash(plain, o)
	if hp == ha || hp == h0 || ha == h0 {
		t.Errorf("the levels are not told apart: %s %s %s", hp, ha, h0)
	}
	// The default of peers is transparent: saying it is the machine that says nothing, and via none is another machine.
	peers2 := isolatedSpec(provapi.IsolationPeers)
	peers2.Egress.Via = provapi.EgressTransparent
	if SpecHash(peers2, o) != hp {
		t.Error("via transparent and via absent are the same machine for peers")
	}
	peers2.Egress.Via = provapi.EgressNone
	if SpecHash(peers2, o) == hp {
		t.Error("via none and via absent are not the same machine for peers")
	}
	alone2 := isolatedSpec(provapi.IsolationAlone)
	alone2.Networks = nil
	alone2.Egress.Via = provapi.EgressProxy
	if SpecHash(alone2, o) != ha {
		t.Error("via proxy and via absent are the same machine for alone")
	}
	// The byte rate is the daemon's to keep, like the rules: changing it does not make the machine out of date.
	rated := isolatedSpec(provapi.IsolationPeers)
	rated.Egress.BytesPerSecond = 1 << 20
	if SpecHash(rated, o) != hp {
		t.Error("a byte rate made the machine out of date")
	}
	// The proxy and its port need a restart; the rules and `ask` do not (they are the daemon's, and change while it runs).
	px := isolatedSpec(provapi.IsolationPeers)
	px.Egress.Via = provapi.EgressProxy
	hx := SpecHash(px, o)
	if hx == hp {
		t.Error("via proxy is the same as none")
	}
	no := false
	px2 := isolatedSpec(provapi.IsolationPeers)
	px2.Egress = &provapi.EgressSpec{Isolation: provapi.IsolationPeers, Via: provapi.EgressProxy, ProxyPort: DefaultProxyPort, Ask: &no,
		Allow: []provapi.EgressRuleSpec{{Host: "pypi.org"}}}
	if SpecHash(px2, o) != hx {
		t.Error("allow rules, ask or the default port made the machine out of date")
	}
	px2.Egress.ProxyPort = 8888
	if SpecHash(px2, o) == hx {
		t.Error("another proxy port did not")
	}
}

func TestTheFilteredAndRoutedCardsHaveAHostNameAndTheOpenCardDoesNot(t *testing.T) {
	for _, lv := range []provapi.PeerNetwork{provapi.PeerFiltered, provapi.PeerRouted, provapi.PeerOpen} {
		spec := isolatedSpec(provapi.IsolationPeers)
		spec.Egress.PeerNetwork = lv
		nic, _ := PlanIsolated("shop-web-x", "shop", nil, netip.Addr{}, lv)
		b, err := Build(BuildInput{Env: "shop", Spec: spec, Owner: provapi.Owner{UID: 1, GID: 1}, RootPool: "local", NICs: []NICPlan{nic}, MaskNICs: []string{"eth0"},
			SSH: SSHRecord{HostPort: 2222, GuestPort: 22}, SSHHostIP: "127.0.0.1"})
		if err != nil {
			t.Fatal(err)
		}
		d := b.Devices[DevIso]
		var rec EgressRecord
		Decode(b.Config, KeyEgress, &rec)
		if rec.PeerNetworkOf() != lv || rec.PeerNetwork != string(lv) {
			t.Errorf("%s: record %+v", lv, rec)
		}
		switch lv {
		case provapi.PeerFiltered:
			if d["host_name"] != HostPort("shop-web-x") || !ValidPortName(d["host_name"]) || len(d) != 5 {
				t.Errorf("filtered card: %v", d)
			}
			if _, has := d["security.port_isolation"]; has {
				t.Errorf("a filtered card is on a segment, not isolated from its peers: %v", d)
			}
		case provapi.PeerRouted:
			// Everything the filtered card has, and the port is isolated from the other machines' ports: nothing else.
			if d["host_name"] != HostPort("shop-web-x") || d["security.port_isolation"] != "true" || len(d) != 6 {
				t.Errorf("routed card: %v", d)
			}
			for k := range d {
				if strings.HasPrefix(k, "security.") && k != "security.port_isolation" {
					t.Errorf("a security key that needs the bridge family of nftables (the WSL kernel has none): %s", k)
				}
			}
		default:
			if _, has := d["host_name"]; has || len(d) != 4 {
				t.Errorf("an open card is what it was before there were levels: %v", d)
			}
		}
	}
}

func TestAPortNameIsShortStableAndOfTheShapeThePrivilegedProgramTakes(t *testing.T) {
	a, b := HostPort("shop-web-1"), HostPort("shop-db-1")
	if a == b || a != HostPort("shop-web-1") || len(a) > 15 || !ValidPortName(a) {
		t.Errorf("%q %q", a, b)
	}
	for _, bad := range []string{"", "wp", "wp0123456789a", "wpABCDEF0123", "xx0123456789", "eth0", "wp01234567 9", "wp0123456789\n"} {
		if ValidPortName(bad) {
			t.Errorf("%q is taken", bad)
		}
	}
}

func TestARecordWithoutALevelIsReadAsFilteredAndTheSpecHashSaysSo(t *testing.T) {
	if got := (EgressRecord{Isolation: "peers"}).PeerNetworkOf(); got != provapi.PeerFiltered {
		t.Errorf("a record of before the levels: %q", got)
	}
	if got := (EgressRecord{Isolation: "alone"}).PeerNetworkOf(); got != "" {
		t.Errorf("alone has no peers' network: %q", got)
	}
	// A machine made before the levels is out of date at its next `up`: the hash of a spec that says nothing includes the default.
	spec := isolatedSpec(provapi.IsolationPeers)
	explicit := spec
	explicit.Egress = &provapi.EgressSpec{Isolation: provapi.IsolationPeers, PeerNetwork: provapi.PeerFiltered}
	if SpecHash(spec, provapi.Owner{}) != SpecHash(explicit, provapi.Owner{}) {
		t.Error("the default and the same said are two machines")
	}
	if e := EgressOf(spec); e == nil || e.PeerNetwork != provapi.PeerFiltered {
		t.Errorf("%+v", e)
	}
	open := spec
	open.Egress = &provapi.EgressSpec{Isolation: provapi.IsolationPeers, PeerNetwork: provapi.PeerOpen}
	if SpecHash(spec, provapi.Owner{}) == SpecHash(open, provapi.Owner{}) {
		t.Error("changing the level must make the machine out of date")
	}
	alone := isolatedSpec(provapi.IsolationAlone)
	if e := EgressOf(alone); e == nil || e.PeerNetwork != "" {
		t.Errorf("alone: %+v", e)
	}
}
