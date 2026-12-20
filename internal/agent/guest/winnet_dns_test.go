package guest

import (
	"errors"
	"net"
	"slices"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/agent/api"
)

type fakeDNS struct {
	// current: the resolvers of the interfaces by name; "dhcp" is no entry.
	current map[string][]string
	calls   []string
	fail    bool
}

func (f *fakeDNS) Set(iface string, servers []string) error {
	f.calls = append(f.calls, "set "+iface+" "+strings.Join(servers, ","))
	if f.fail {
		return errors.New("access denied")
	}
	f.current[iface] = slices.Clone(servers)
	return nil
}

func (f *fakeDNS) Reset(iface string, had []string) error {
	f.calls = append(f.calls, "reset "+iface)
	delete(f.current, iface)
	return nil
}

func TestReconcileDNSSetsRecordsAndResetsOnlyItsOwn(t *testing.T) {
	// "Ethernet 3" has resolvers of the administrator; the agent does not touch them.
	f := &fakeDNS{current: map[string][]string{"Ethernet 3": {"192.168.1.1"}}}
	set := map[string][]string{}
	const mac = "52:54:00:aa:bb:01"

	changed, err := reconcileDNS(f, mac, "Ethernet 2", true, []string{"10.99.1.1"}, set)
	if err != nil || !changed || !slices.Equal(f.current["Ethernet 2"], []string{"10.99.1.1"}) || !slices.Equal(set[mac], []string{"10.99.1.1"}) {
		t.Fatalf("%v %v %v %v", changed, err, f.current, set)
	}
	// The same again: nothing is run.
	f.calls = nil
	if changed, err := reconcileDNS(f, mac, "Ethernet 2", true, []string{"10.99.1.1"}, set); err != nil || changed || len(f.calls) != 0 {
		t.Fatalf("%v %v %v", changed, err, f.calls)
	}
	// Other resolvers: set again.
	if changed, _ := reconcileDNS(f, mac, "Ethernet 2", true, []string{"10.99.1.1", "10.99.1.2"}, set); !changed || len(f.calls) != 1 {
		t.Fatalf("%v %v", changed, f.calls)
	}
	// Cleared: back to DHCP, the record goes.
	f.calls = nil
	if changed, err := reconcileDNS(f, mac, "Ethernet 2", true, nil, set); err != nil || !changed || len(set) != 0 || f.calls[0] != "reset Ethernet 2" {
		t.Fatalf("%v %v %v %v", changed, err, set, f.calls)
	}
	if _, ok := f.current["Ethernet 2"]; ok || !slices.Equal(f.current["Ethernet 3"], []string{"192.168.1.1"}) {
		t.Fatalf("%v", f.current)
	}
	// Nothing set by us, nothing reset.
	f.calls = nil
	if changed, _ := reconcileDNS(f, "52:54:00:aa:bb:02", "Ethernet 3", true, nil, set); changed || len(f.calls) != 0 {
		t.Fatalf("an interface of somebody's was reset: %v", f.calls)
	}
}

func TestReconcileDNSFailureAndAbsentInterface(t *testing.T) {
	f := &fakeDNS{current: map[string][]string{}, fail: true}
	set := map[string][]string{}
	if changed, err := reconcileDNS(f, "m", "E", true, []string{"10.99.1.1"}, set); err == nil || changed || len(set) != 0 {
		t.Fatalf("%v %v %v", changed, err, set)
	}
	// An interface that is not there yet is waited for, not recorded.
	if changed, err := reconcileDNS(f, "m", "", false, []string{"10.99.1.1"}, set); err != nil || changed || len(set) != 0 {
		t.Fatalf("%v %v", changed, err)
	}
	// One that is gone: the record is dropped, nothing is run.
	set["m"] = []string{"10.99.1.1"}
	f.calls = nil
	if changed, err := reconcileDNS(f, "m", "", false, nil, set); err != nil || !changed || len(set) != 0 || len(f.calls) != 0 {
		t.Fatalf("%v %v %v", changed, err, f.calls)
	}
}

func TestNetshDNSArgs(t *testing.T) {
	var got []string
	for _, c := range netshDNSArgs("Ethernet 2", []string{"10.99.1.1", "10.99.1.2", "fd00::1"}) {
		got = append(got, strings.Join(c, " "))
	}
	want := []string{
		"interface ip set dns name=Ethernet 2 static 10.99.1.1 primary validate=no",
		"interface ip add dns name=Ethernet 2 10.99.1.2 index=2 validate=no",
		"interface ipv6 set dnsservers name=Ethernet 2 source=static address=fd00::1 validate=no",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
	reset := netshDNSResetArgs("E", []string{"10.99.1.1"})
	if len(reset) != 1 || strings.Join(reset[0], " ") != "interface ip set dns name=E dhcp" {
		t.Fatalf("%q", reset)
	}
	if len(netshDNSResetArgs("E", []string{"10.99.1.1", "fd00::1"})) != 2 || len(netshDNSResetArgs("E", nil)) != 0 {
		t.Fatal("families")
	}
}

func TestWinDNSTargets(t *testing.T) {
	both := []string{"a", "b"}
	if got := winDNSTargets(both, map[string]string{"b": "10.99.1.1"}); len(got) != 1 || !got["b"] {
		t.Fatalf("%v", got)
	}
	if got := winDNSTargets(both, map[string]string{}); len(got) != 2 {
		t.Fatalf("%v", got)
	}
	if got := winDNSTargets(nil, nil); len(got) != 0 {
		t.Fatalf("%v", got)
	}
}

func TestTheInterfacesGetTheResolversOfTheHostOrTheAgentsOwnAndAreGivenBack(t *testing.T) {
	d := &fakeDNS{current: map[string][]string{"Ethernet 9": {"192.168.1.1"}}}
	n := &netManager{state: netState{Interfaces: []api.InterfaceConfig{
		{MAC: "52:54:00:aa:bb:01", AutoConfig: true, Addresses: []string{"10.99.1.2/24"}, Gateway: "10.99.1.1"},
		{MAC: "52:54:00:aa:bb:02", AutoConfig: true, Addresses: []string{"10.50.0.2/24"}},
	}}}
	byMAC := map[string]net.Interface{"52:54:00:aa:bb:01": {Name: "Ethernet 2"}, "52:54:00:aa:bb:02": {Name: "Ethernet 3"}, "52:54:00:aa:bb:09": {Name: "Ethernet 9"}}
	st := &api.NetworkStatus{}
	run := func() (bool, bool, int) {
		t.Helper()
		changed, failed, targets := n.reconcileWindowsDNS(d, st, byMAC)
		return changed, failed, targets
	}
	// An agent with no resolver: the host's list, on the interface that has the gateway.
	n.state.DNS = []string{"10.99.1.1"}
	if c, f, k := run(); !c || f || k != 1 || !slices.Equal(d.current["Ethernet 2"], []string{"10.99.1.1"}) || d.current["Ethernet 3"] != nil {
		t.Fatalf("%v %v %v %v", c, f, k, d.current)
	}
	// The machine is pointed at the agent's own resolver: it takes the place of the host's list on the same interface, and the list is still the host's.
	n.state.ResolverDNS = []string{"127.0.0.57"}
	if c, f, _ := run(); !c || f || !slices.Equal(d.current["Ethernet 2"], []string{"127.0.0.57"}) || !slices.Equal(n.state.DNS, []string{"10.99.1.1"}) {
		t.Fatalf("%v %v %v", c, f, d.current)
	}
	d.calls = nil
	if c, _, _ := run(); c || len(d.calls) != 0 {
		t.Fatalf("the same again ran %v", d.calls)
	}
	// The resolver goes: the host's list is back (an old record of what was set is replaced, not reset).
	n.state.ResolverDNS = nil
	if c, f, _ := run(); !c || f || !slices.Equal(d.current["Ethernet 2"], []string{"10.99.1.1"}) {
		t.Fatalf("%v %v %v", c, f, d.current)
	}
	// Nothing wanted at all: the interface goes back to DHCP, and the administrator's interface was never touched.
	n.state.DNS = nil
	n.state.ResolverDNS = []string{"127.0.0.57"}
	run()
	n.state.ResolverDNS = nil
	if c, f, _ := run(); !c || f || d.current["Ethernet 2"] != nil || !slices.Equal(d.current["Ethernet 9"], []string{"192.168.1.1"}) || len(n.state.DNSSet) != 0 {
		t.Fatalf("%v %v %v %v", c, f, d.current, n.state.DNSSet)
	}
	// A machine with no interface the agent manages (alone): there is nothing to set the resolver on, and that is a failure, not silence.
	n.state.Interfaces = nil
	n.state.ResolverDNS = []string{"127.0.0.57"}
	if c, f, k := run(); c || !f || k != 0 {
		t.Fatalf("%v %v %v", c, f, k)
	}
	// An interface that is not there yet is waited for.
	n.state.Interfaces = []api.InterfaceConfig{{MAC: "52:54:00:aa:bb:07", AutoConfig: true, Addresses: []string{"10.99.1.7/24"}}}
	if c, f, k := run(); c || !f || k != 1 || len(n.state.DNSSet) != 0 {
		t.Fatalf("%v %v %v %v", c, f, k, n.state.DNSSet)
	}
	// A netsh that fails is a failure and a warning.
	d.fail = true
	n.state.Interfaces = []api.InterfaceConfig{{MAC: "52:54:00:aa:bb:01", AutoConfig: true, Addresses: []string{"10.99.1.2/24"}}}
	st = &api.NetworkStatus{}
	if _, f, _ := run(); !f || len(st.Warnings) != 1 {
		t.Fatalf("%v %v", f, st.Warnings)
	}
}
