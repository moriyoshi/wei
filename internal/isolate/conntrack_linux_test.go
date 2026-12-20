package isolate

import (
	"context"
	"encoding/binary"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
	"golang.org/x/sys/unix"
)

// ctMessage is a dump message of the kernel's connection tracking as it comes: the header of the netfilter message, and the original tuple.
func ctMessage(src, dst string, proto uint8, dport uint16, icmpType uint8) []byte {
	ip := nl.NewRtAttr(unix.NLA_F_NESTED|nl.CTA_TUPLE_IP, nil)
	ip.AddChild(nl.NewRtAttr(nl.CTA_IP_V4_SRC, net.ParseIP(src).To4()))
	ip.AddChild(nl.NewRtAttr(nl.CTA_IP_V4_DST, net.ParseIP(dst).To4()))
	pr := nl.NewRtAttr(unix.NLA_F_NESTED|nl.CTA_TUPLE_PROTO, nil)
	pr.AddChild(nl.NewRtAttr(nl.CTA_PROTO_NUM, []byte{proto}))
	if proto == protoICMP {
		pr.AddChild(nl.NewRtAttr(ctaICMPType, []byte{icmpType}))
	} else {
		pr.AddChild(nl.NewRtAttr(nl.CTA_PROTO_SRC_PORT, nl.BEUint16Attr(40000)))
		pr.AddChild(nl.NewRtAttr(nl.CTA_PROTO_DST_PORT, nl.BEUint16Attr(dport)))
	}
	orig := nl.NewRtAttr(unix.NLA_F_NESTED|nl.CTA_TUPLE_ORIG, nil)
	orig.AddChild(ip)
	orig.AddChild(pr)
	reply := nl.NewRtAttr(unix.NLA_F_NESTED|nl.CTA_TUPLE_REPLY, nil)
	reply.AddChild(ip)
	hdr := (&nl.Nfgenmsg{NfgenFamily: unix.AF_INET}).Serialize()
	return append(append(hdr, orig.Serialize()...), reply.Serialize()...)
}

func TestFlowOfReadsTheFirstPacketOfAConnection(t *testing.T) {
	for name, tc := range map[string]struct {
		msg  []byte
		want Flow
	}{
		"tcp":  {ctMessage("10.99.10.2", "10.99.10.3", protoTCP, 5432, 0), Flow{Src: netip.MustParseAddr("10.99.10.2"), Dst: netip.MustParseAddr("10.99.10.3"), Proto: protoTCP, DstPort: 5432}},
		"udp":  {ctMessage("10.99.10.3", "10.99.10.2", protoUDP, 53, 0), Flow{Src: netip.MustParseAddr("10.99.10.3"), Dst: netip.MustParseAddr("10.99.10.2"), Proto: protoUDP, DstPort: 53}},
		"ping": {ctMessage("10.99.10.2", "10.99.10.3", protoICMP, 0, icmpEchoReq), Flow{Src: netip.MustParseAddr("10.99.10.2"), Dst: netip.MustParseAddr("10.99.10.3"), Proto: protoICMP, ICMPType: icmpEchoReq}},
	} {
		got, tuple, ok := flowOf(tc.msg)
		if !ok || got != tc.want {
			t.Errorf("%s: %+v %v, wanted %+v", name, got, ok, tc.want)
		}
		// The tuple is the attribute as it was, whole and padded: a delete names the connection by it.
		if len(tuple)%4 != 0 || binary.NativeEndian.Uint16(tuple[2:4])&nlaTypeMask != nl.CTA_TUPLE_ORIG || int(binary.NativeEndian.Uint16(tuple[0:2])) != len(tuple) {
			t.Errorf("%s: the tuple is %v", name, tuple)
		}
	}
	// What is not a connection of IPv4 is skipped, and a short message is not read.
	for name, msg := range map[string][]byte{"nothing": nil, "a header": {2, 0, 0, 0}, "no tuple": append((&nl.Nfgenmsg{NfgenFamily: unix.AF_INET}).Serialize(), nl.NewRtAttr(nl.CTA_MARK, []byte{0, 0, 0, 1}).Serialize()...)} {
		if _, _, ok := flowOf(msg); ok {
			t.Errorf("%s: read", name)
		}
	}
}

// TestNetlinkConntrackOnTheKernel runs the real Conntrack against the kernel's table, in a network namespace of its own (as the test of the switch
// does): connections are made in it through netlink, cut by a plan, and what is left is read back.
func TestNetlinkConntrackOnTheKernel(t *testing.T) {
	if os.Getenv(privateNetnsEnv) == "1" {
		netlinkConntrackInNamespace(t)
		return
	}
	un, err := exec.LookPath("unshare")
	if err != nil {
		t.Skip("no unshare")
	}
	cmd := exec.Command(un, "-rn", "--", os.Args[0], "-test.run=^TestNetlinkConntrackOnTheKernel$", "-test.v")
	cmd.Env = append(os.Environ(), privateNetnsEnv+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		if strings.Contains(string(out), "unshare failed") || strings.Contains(string(out), "Operation not permitted") && !strings.Contains(string(out), "--- ") {
			t.Skipf("no user and network namespace here: %s", out)
		}
		t.Fatalf("in the private namespace: %v\n%s", err, out)
	}
	t.Logf("%s", out)
}

func netlinkConntrackInNamespace(t *testing.T) {
	ctx := context.Background()
	ct := NetlinkConntrack{}
	if err := ct.Available(); err != nil {
		t.Skipf("no connection tracking over netlink here: %v", err)
	}
	mk := func(src, dst string, proto uint8, sport, dport uint16) {
		t.Helper()
		f := &netlink.ConntrackFlow{FamilyType: nl.FAMILY_V4, TimeOut: 300,
			Forward: netlink.IPTuple{SrcIP: net.ParseIP(src).To4(), DstIP: net.ParseIP(dst).To4(), Protocol: proto, SrcPort: sport, DstPort: dport},
			Reverse: netlink.IPTuple{SrcIP: net.ParseIP(dst).To4(), DstIP: net.ParseIP(src).To4(), Protocol: proto, SrcPort: dport, DstPort: sport}}
		if proto == protoTCP {
			f.ProtoInfo = &netlink.ProtoInfoTCP{State: 3} // established
		}
		if err := netlink.ConntrackCreate(netlink.ConntrackTable, netlink.FAMILY_V4, f); err != nil {
			t.Skipf("the kernel will not make a connection here (%v)", err)
		}
	}
	// 10.99.10.2 is a, .3 is b, .1 the gateway; the last two are not between the machines of the bridge.
	mk("10.99.10.2", "10.99.10.3", protoTCP, 41000, 5432) // allowed
	mk("10.99.10.2", "10.99.10.3", protoTCP, 41001, 5433) // denied by a rule
	mk("10.99.10.3", "10.99.10.2", protoUDP, 41002, 53)   // not allowed: nothing lets b to a
	mk("10.99.10.2", "10.99.10.1", protoTCP, 41003, 3129) // the host's: not looked at
	mk("10.99.10.2", "8.8.8.8", protoTCP, 41004, 443)     // another network: not looked at
	plan := PlanOf(Routed{Only: true, Rules: []PeerRule{
		{ID: "pr_00000001", Action: "deny", From: "wp0123456789", To: "wpabcdef0123", Proto: "tcp", Ports: []PortRange{{From: 5433}}},
		{ID: "pr_00000002", Action: "allow", From: "wp0123456789", To: "wpabcdef0123", Proto: "tcp", Ports: []PortRange{{From: 5432}, {From: 5433}}},
	}}, []Port{{Name: "wp0123456789", MAC: "00:16:3e:aa:bb:cc", Address: "10.99.10.2"}, {Name: "wpabcdef0123", MAC: "00:16:3e:11:22:33", Address: "10.99.10.3"}})
	prefix, gw := netip.MustParsePrefix("10.99.10.0/24"), netip.MustParseAddr("10.99.10.1")
	asked := 0
	n, err := ct.Cut(ctx, prefix, func(f Flow) bool { asked++; return f.Src == gw || f.Dst == gw || plan.Allows(f) })
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 || asked != 4 {
		t.Errorf("cut %d (wanted 2) after asking about %d connections (wanted 4: the one to another network is never asked about)", n, asked)
	}
	left, err := netlink.ConntrackTableList(netlink.ConntrackTable, netlink.FAMILY_V4)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range left {
		got = append(got, f.Forward.SrcIP.String()+">"+f.Forward.DstIP.String()+":"+strconv.Itoa(int(f.Forward.DstPort)))
	}
	want := map[string]bool{"10.99.10.2>10.99.10.3:5432": true, "10.99.10.2>10.99.10.1:3129": true, "10.99.10.2>8.8.8.8:443": true}
	if len(got) != len(want) {
		t.Fatalf("left: %v", got)
	}
	for _, g := range got {
		if !want[g] {
			t.Errorf("left %s, which should have been cut", g)
		}
	}
	// Cutting again finds nothing to cut.
	if n, err := ct.Cut(ctx, prefix, func(f Flow) bool { return f.Src == gw || f.Dst == gw || plan.Allows(f) }); err != nil || n != 0 {
		t.Errorf("a second cut: %d %v", n, err)
	}
	// A table of many connections is cut in batches (more than one batch of deletes), and nothing is kept in memory but the batch.
	for i := 0; i < 3000; i++ {
		mk("10.99.10.3", "10.99.10.2", protoUDP, uint16(20000+i%40000), 9999)
	}
	if n, err := ct.Cut(ctx, prefix, func(f Flow) bool { return f.Src == gw || f.Dst == gw || plan.Allows(f) }); err != nil || n != 3000 {
		t.Errorf("a cut of 3000: %d %v", n, err)
	}
}
