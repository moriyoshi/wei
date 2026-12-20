package guest

import (
	"errors"
	"net/netip"
	"testing"
	"unsafe"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// The layout of the rows we hand to iphlpapi.dll: sizes and offsets of the 64-bit
// MIB_UNICASTIPADDRESS_ROW and SOCKADDR_INET in netioapi.h and ws2ipdef.h.
func TestUnicastRowLayout(t *testing.T) {
	var r mibUnicastRow
	if unsafe.Sizeof(r) != 80 || unsafe.Sizeof(sockaddrInet{}) != 28 {
		t.Fatalf("sizes %d %d", unsafe.Sizeof(r), unsafe.Sizeof(sockaddrInet{}))
	}
	for name, got := range map[string][2]uintptr{
		"InterfaceLuid":      {unsafe.Offsetof(r.InterfaceLuid), 32},
		"InterfaceIndex":     {unsafe.Offsetof(r.InterfaceIndex), 40},
		"PrefixOrigin":       {unsafe.Offsetof(r.PrefixOrigin), 44},
		"SuffixOrigin":       {unsafe.Offsetof(r.SuffixOrigin), 48},
		"ValidLifetime":      {unsafe.Offsetof(r.ValidLifetime), 52},
		"PreferredLifetime":  {unsafe.Offsetof(r.PreferredLifetime), 56},
		"OnLinkPrefixLength": {unsafe.Offsetof(r.OnLinkPrefixLength), 60},
		"SkipAsSource":       {unsafe.Offsetof(r.SkipAsSource), 61},
		"DadState":           {unsafe.Offsetof(r.DadState), 64},
		"ScopeID":            {unsafe.Offsetof(r.ScopeID), 68},
		"CreationTimeStamp":  {unsafe.Offsetof(r.CreationTimeStamp), 72},
	} {
		if got[0] != got[1] {
			t.Errorf("%s at %d, want %d", name, got[0], got[1])
		}
	}
}

func TestSockaddrInet(t *testing.T) {
	v4 := newSockaddrInet(netip.MustParseAddr("192.168.56.10"))
	if v4[0] != 2 || v4[1] != 0 || v4[4] != 192 || v4[5] != 168 || v4[6] != 56 || v4[7] != 10 || v4[8] != 0 {
		t.Errorf("%v", v4)
	}
	// An IPv4-mapped IPv6 address is an IPv4 address.
	if m := newSockaddrInet(netip.MustParseAddr("::ffff:10.0.0.1")); m != newSockaddrInet(netip.MustParseAddr("10.0.0.1")) {
		t.Errorf("%v", m)
	}
	v6 := newSockaddrInet(netip.MustParseAddr("fd00::1"))
	if v6[0] != 23 || v6[8] != 0xfd || v6[23] != 1 {
		t.Errorf("%v", v6)
	}
	row := newUnicastRow(0x1234, netip.MustParsePrefix("192.168.56.10/24"))
	if row.OnLinkPrefixLength != 24 || row.InterfaceLuid != 0x1234 || row.ValidLifetime != 0xffffffff || row.PrefixOrigin != 1 {
		t.Errorf("%+v", row)
	}
}

// fakeFW is a firewall with rules of its own, to see that nothing but ours is touched.
type fakeFW struct {
	rules   map[string]bool
	removed []string
	failAdd map[string]bool
}

func (f *fakeFW) Has(n string) (bool, error) { return f.rules[n], nil }
func (f *fakeFW) Add(n string, r api.PortRule) error {
	if f.failAdd[n] {
		return errors.New("access denied")
	}
	f.rules[n] = true
	return nil
}
func (f *fakeFW) Remove(n string) error {
	delete(f.rules, n)
	f.removed = append(f.removed, n)
	return nil
}

func TestReconcileFirewallRemovesOnlyItsOwn(t *testing.T) {
	fw := &fakeFW{rules: map[string]bool{"Core Networking - DNS": true, "wei-agent-tcp-9999": true, "wei-agent-tcp-8080": true}}
	p80, p81 := api.PortRule{Port: 80, Protocol: "tcp"}, api.PortRule{Port: 81, Protocol: "udp"}
	// 8080 was opened by an earlier run; 9999 has our name but is not on our list (someone else's): both stay or go by the list.
	now, problems := reconcileFirewall(fw, []api.PortRule{p80, p81}, []api.PortRule{{Port: 8080, Protocol: "tcp"}})
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	if !fw.rules["wei-agent-tcp-80"] || !fw.rules["wei-agent-udp-81"] {
		t.Errorf("rules %v", fw.rules)
	}
	if fw.rules["wei-agent-tcp-8080"] {
		t.Error("a port that is no longer wanted keeps its rule")
	}
	if !fw.rules["Core Networking - DNS"] || !fw.rules["wei-agent-tcp-9999"] {
		t.Errorf("a rule that is not on our list was touched: %v", fw.rules)
	}
	if len(fw.removed) != 1 || len(now) != 2 {
		t.Errorf("removed %v, now %v", fw.removed, now)
	}
	// Again: nothing changes.
	fw.removed = nil
	if now2, _ := reconcileFirewall(fw, []api.PortRule{p80, p81}, now); len(now2) != 2 || len(fw.removed) != 0 {
		t.Errorf("%v %v", now2, fw.removed)
	}
}

func TestReconcileFirewallFailureIsReportedAndRemembered(t *testing.T) {
	fw := &fakeFW{rules: map[string]bool{}, failAdd: map[string]bool{"wei-agent-tcp-80": true}}
	now, problems := reconcileFirewall(fw, []api.PortRule{{Port: 80, Protocol: "tcp"}, {Port: 81, Protocol: "tcp"}}, nil)
	if len(problems) != 1 || len(now) != 1 || now[0].Port != 81 {
		t.Errorf("%v %v", problems, now)
	}
}

func TestFwRuleNames(t *testing.T) {
	for n, want := range map[string]bool{
		"wei-agent-tcp-80": true, "wei-agent-udp-65535": true,
		"wei-agent-icmp-1": false, "wei-agent-tcp-": false, "wei-agent-tcp-8x": false,
		"Core Networking": false, "": false, "wei-agent": false,
	} {
		if ownFwRule(n) != want {
			t.Errorf("%q", n)
		}
	}
	if fwRuleName(api.PortRule{Port: 8080, Protocol: "tcp"}) != "wei-agent-tcp-8080" {
		t.Error("name")
	}
}

func TestValidateOpenPorts(t *testing.T) {
	got, err := validateOpenPorts([]api.PortRule{{Port: 81, Protocol: "tcp"}, {Port: 80, Protocol: "tcp"}, {Port: 80, Protocol: "tcp"}, {Port: 53, Protocol: "udp"}})
	if err != nil || len(got) != 3 || got[0].Port != 80 || got[2].Protocol != "udp" {
		t.Errorf("%v %v", got, err)
	}
	for _, bad := range [][]api.PortRule{{{Port: 0, Protocol: "tcp"}}, {{Port: 70000, Protocol: "tcp"}}, {{Port: 80, Protocol: "sctp"}}, {{Port: 80}}} {
		if _, err := validateOpenPorts(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

// MIB_IPFORWARD_ROW2 of netioapi.h (64-bit): its size and where its members are, the way the unicast row is checked.
func TestForwardRowLayout(t *testing.T) {
	var r mibForwardRow2
	if unsafe.Sizeof(r) != 104 {
		t.Fatalf("size %d", unsafe.Sizeof(r))
	}
	for name, got := range map[string][2]uintptr{
		"InterfaceLuid":        {unsafe.Offsetof(r.InterfaceLuid), 0},
		"InterfaceIndex":       {unsafe.Offsetof(r.InterfaceIndex), 8},
		"DestinationPrefix":    {unsafe.Offsetof(r.DestinationPrefix), 12},
		"DestinationPrefixLen": {unsafe.Offsetof(r.DestinationPrefixLen), 40},
		"NextHop":              {unsafe.Offsetof(r.NextHop), 44},
		"SitePrefixLength":     {unsafe.Offsetof(r.SitePrefixLength), 72},
		"ValidLifetime":        {unsafe.Offsetof(r.ValidLifetime), 76},
		"PreferredLifetime":    {unsafe.Offsetof(r.PreferredLifetime), 80},
		"Metric":               {unsafe.Offsetof(r.Metric), 84},
		"Protocol":             {unsafe.Offsetof(r.Protocol), 88},
		"Loopback":             {unsafe.Offsetof(r.Loopback), 92},
		"Immortal":             {unsafe.Offsetof(r.Immortal), 95},
		"Age":                  {unsafe.Offsetof(r.Age), 96},
		"Origin":               {unsafe.Offsetof(r.Origin), 100},
	} {
		if got[0] != got[1] {
			t.Errorf("%s at %d, want %d", name, got[0], got[1])
		}
	}
}

func TestDefaultRouteRow(t *testing.T) {
	row := newDefaultRouteRow(0x1234, netip.MustParseAddr("10.99.1.1"))
	if row.InterfaceLuid != 0x1234 || row.Metric != 1 || row.Protocol != 3 || row.Origin != 0 || row.ValidLifetime != 0xffffffff || row.PreferredLifetime != 0xffffffff {
		t.Errorf("%+v", row)
	}
	// 0.0.0.0/0: the family and nothing else; the next hop is the gateway.
	if row.DestinationPrefix[0] != 2 || row.DestinationPrefixLen != 0 || row.DestinationPrefix[4] != 0 {
		t.Errorf("prefix %v/%d", row.DestinationPrefix, row.DestinationPrefixLen)
	}
	if row.NextHop[0] != 2 || row.NextHop[4] != 10 || row.NextHop[7] != 1 {
		t.Errorf("next hop %v", row.NextHop)
	}
}

func TestRouteRowsOfRoutedPeers(t *testing.T) {
	// The host's address on the link: a /32 with the unspecified next hop, which is how the IP Helper API says "on-link".
	row := newRouteRow(0x1234, netip.MustParsePrefix("10.99.1.1/32"), netip.Addr{})
	if row.InterfaceLuid != 0x1234 || row.Metric != 1 || row.DestinationPrefixLen != 32 || row.DestinationPrefix[0] != 2 || row.DestinationPrefix[4] != 10 || row.DestinationPrefix[7] != 1 {
		t.Errorf("%+v", row)
	}
	if row.NextHop[0] != 2 || row.NextHop[4] != 0 || row.NextHop[7] != 0 {
		t.Errorf("an on-link route has the next hop 0.0.0.0: %v", row.NextHop)
	}
	// The peers' network through the host's address.
	row = newRouteRow(0x1234, netip.MustParsePrefix("10.99.1.0/24"), netip.MustParseAddr("10.99.1.1"))
	if row.DestinationPrefixLen != 24 || row.DestinationPrefix[7] != 0 || row.NextHop[4] != 10 || row.NextHop[7] != 1 {
		t.Errorf("%+v", row)
	}
	// The layout is the one of the default route's row.
	if unsafe.Sizeof(row) != 104 {
		t.Errorf("the row is %d bytes", unsafe.Sizeof(row))
	}
}
