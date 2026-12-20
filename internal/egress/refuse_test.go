package egress

import (
	"net/netip"
	"testing"
	"time"
)

// A table of what is never reachable and what is, with the addresses of the computer itself added.
func TestRefuserTable(t *testing.T) {
	own := []netip.Prefix{netip.MustParsePrefix("203.0.114.7/32"), netip.MustParsePrefix("2a01:db8::5/128"), netip.MustParsePrefix("8.8.8.0/24") /* a network of the computer's */}
	r := NewRefuserWith(func() []netip.Prefix { return own })
	refused := []string{
		// the computer
		"203.0.114.7", "2a01:db8::5", "8.8.8.1", "8.8.8.254",
		// private, loopback, link-local, shared address space
		"10.0.0.0", "10.1.2.3", "10.255.255.255", "127.0.0.1", "127.1.2.3", "169.254.169.254", "169.254.0.1", "172.16.0.0", "172.20.1.1", "172.31.255.255",
		"192.168.0.1", "192.168.1.1", "100.64.0.0", "100.100.100.200", "100.127.255.255", "0.0.0.0", "0.1.2.3",
		// documentation, benchmarking, reserved, multicast, broadcast
		"192.0.0.9", "192.0.2.5", "198.51.100.7", "203.0.113.200", "198.18.0.1", "198.19.200.1", "192.88.99.1", "224.0.0.251", "239.1.1.1", "240.0.0.1", "255.255.255.255",
		// IPv6
		"::", "::1", "fe80::1", "fe80::dead:beef", "fc00::1", "fd00::1234", "ff02::fb", "2001:db8::1", "2001:db8:ffff::1", "2002:c0a8:0101::1", "2001::5", "3fff::9", "64:ff9b::808:808", "100::1",
		"::ffff:10.0.0.1", "::ffff:127.0.0.1", "::ffff:192.168.1.1", "::ffff:169.254.169.254", "::ffff:8.8.8.1", "::10.0.0.1", "::127.0.0.1",
		// outside the global unicast range
		"1::1", "4000::1", "8000::1", "e000::1",
	}
	for _, s := range refused {
		a := netip.MustParseAddr(s)
		if r.Check(a) == "" {
			t.Errorf("%s is reachable", s)
		}
	}
	reachable := []string{"1.1.1.1", "8.8.4.4", "8.8.9.1", "9.9.9.9", "11.0.0.1", "100.63.255.255", "100.128.0.1", "126.0.0.1", "128.1.1.1", "169.253.1.1", "172.15.1.1", "172.32.1.1",
		"192.167.1.1", "192.169.1.1", "198.17.1.1", "198.20.1.1", "223.1.1.1", "2606:4700:4700::1111", "2a00:1450:4009::65", "2620:fe::fe", "2400:cb00::1", "2800:3f0::1",
		"::ffff:1.1.1.1"}
	for _, s := range reachable {
		a := netip.MustParseAddr(s)
		if why := r.Check(a); why != "" {
			t.Errorf("%s is refused: %s", s, why)
		}
	}
	// A computer whose addresses change: the list is read again after a while.
	now := time.Unix(1000, 0)
	r2 := &Refuser{addrs: func() []netip.Prefix { return own }, now: func() time.Time { return now }}
	if r2.Check(netip.MustParseAddr("9.9.9.9")) != "" {
		t.Fatal("before")
	}
	own = append(own, netip.MustParsePrefix("9.9.9.9/32"))
	if r2.Check(netip.MustParseAddr("9.9.9.9")) != "" {
		t.Error("the list is cached for a moment")
	}
	now = now.Add(time.Minute)
	if r2.Check(netip.MustParseAddr("9.9.9.9")) == "" {
		t.Error("the list was not read again")
	}
}

func TestRefusedNames(t *testing.T) {
	for _, n := range []string{"localhost", "a.localhost", "printer.local", "x.y.local", "router.lan", "nas.home.arpa", "svc.internal", "1.0.0.127.in-addr.arpa", "x.ip6.arpa"} {
		if CheckName(n) == "" {
			t.Errorf("%s is reachable", n)
		}
	}
	for _, n := range []string{"example.org", "locally.example", "notlocalhost.example", "internal.example.org", "a.localhost.example"} {
		if why := CheckName(n); why != "" {
			t.Errorf("%s: %s", n, why)
		}
	}
}
