package isolate

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"github.com/vishvananda/netlink"
)

const privateNetnsEnv = "WEI_ISOLATE_PRIVATE_NETNS"

// TestNetlinkSwitchOnTheKernel runs the real Switch against the kernel's bridge, in a network namespace of its own: the test starts itself
// again under `unshare -rn` (a user and a network namespace that no interface of the host is in), so it needs no privilege and touches nothing
// of the host's. Where unshare or user namespaces are not available it is skipped.
func TestNetlinkSwitchOnTheKernel(t *testing.T) {
	if os.Getenv(privateNetnsEnv) == "1" {
		netlinkSwitchInNamespace(t)
		return
	}
	un, err := exec.LookPath("unshare")
	if err != nil {
		t.Skip("no unshare")
	}
	cmd := exec.Command(un, "-rn", "--", os.Args[0], "-test.run=^TestNetlinkSwitchOnTheKernel$", "-test.v")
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

func mustLink(t *testing.T, l netlink.Link) {
	t.Helper()
	if err := netlink.LinkAdd(l); err != nil {
		t.Fatalf("adding %s: %v", l.Attrs().Name, err)
	}
}

func netlinkSwitchInNamespace(t *testing.T) {
	ctx := context.Background()
	const br, mac1, mac2 = "iso00000001", "02:00:00:00:00:01", "02:00:00:00:00:02"
	mustLink(t, &netlink.Bridge{LinkAttrs: netlink.LinkAttrs{Name: br}})
	bl, _ := netlink.LinkByName(br)
	_ = netlink.LinkSetUp(bl)
	veth := func(port, peer, mac string) {
		mustLink(t, &netlink.Veth{LinkAttrs: netlink.LinkAttrs{Name: port}, PeerName: peer})
		p, _ := netlink.LinkByName(peer)
		hw, _ := net.ParseMAC(mac)
		_ = netlink.LinkSetHardwareAddr(p, hw)
		_ = netlink.LinkSetUp(p)
		l, _ := netlink.LinkByName(port)
		_ = netlink.LinkSetUp(l)
	}
	veth("wp0000000001", "peer1", mac1)
	veth("wp0000000002", "peer2", mac2)
	var sw Switch = NetlinkSwitch{}

	// Not on the bridge yet: ErrNotOnBridge, and nothing done to the port or the bridge.
	if err := sw.Pin(ctx, br, "wp0000000001", mac1); !errors.Is(err, ErrNotOnBridge) {
		t.Fatalf("a port that is not on the bridge: %v", err)
	}
	if err := sw.Pin(ctx, br, "wp00000000ff", mac1); !errors.Is(err, ErrNotOnBridge) {
		t.Fatalf("an interface that does not exist: %v", err)
	}
	for _, p := range []string{"wp0000000001", "wp0000000002"} {
		l, _ := netlink.LinkByName(p)
		if err := netlink.LinkSetMaster(l, bl); err != nil {
			t.Fatal(err)
		}
	}
	// The flood that the switch is for: a frame for a MAC that the bridge has no entry for (a peer that is stopped, or silent) goes out of every
	// port, and the machine on port 1 reads it. The control comes first: until port 1 is pinned, it does.
	const stranger = "02:00:00:00:00:99"
	listen := listenOn(t, "peer1")
	sendTo(t, "peer2", stranger, mac2)
	if !listen.heard(t) {
		t.Fatal("the control: the frame for an unknown MAC was not flooded to port 1, so the test below proves nothing")
	}
	before, _ := netlink.LinkByName(br)
	mtu, txq := before.Attrs().MTU, before.Attrs().TxQLen

	// Pin: the entry, the flag, the ageing time; and only those.
	if err := sw.Pin(ctx, br, "wp0000000001", mac1); err != nil {
		t.Fatal(err)
	}
	if err := sw.Pin(ctx, br, "wp0000000001", mac1); err != nil {
		t.Fatalf("pinning again: %v", err)
	}
	if err := sw.Pinned(ctx, br, "wp0000000001", mac1); err != nil {
		t.Fatal(err)
	}
	if err := sw.Pinned(ctx, br, "wp0000000002", mac2); err == nil {
		t.Fatal("a port that was not pinned reads as pinned")
	}
	after, _ := netlink.LinkByName(br)
	if a := after.(*netlink.Bridge).AgeingTime; a == nil || *a != StaticAgeing {
		t.Fatalf("ageing time: %v", a)
	}
	if after.Attrs().MTU != mtu || after.Attrs().TxQLen != txq {
		t.Fatalf("pinning changed the bridge's MTU or queue: %d/%d -> %d/%d", mtu, txq, after.Attrs().MTU, after.Attrs().TxQLen)
	}
	if f, err := portFloods(mustIndex(t, "wp0000000002")); err != nil || !f {
		t.Fatalf("pinning one port changed the flooding of another: %v %v", f, err)
	}
	if f, err := portFloods(mustIndex(t, "wp0000000001")); err != nil || f {
		t.Fatalf("pinned and it floods: %v %v", f, err)
	}

	sendTo(t, "peer2", stranger, mac2)
	if listen.heard(t) {
		t.Fatal("the frame for an unknown MAC still reaches the pinned port")
	}
	sendTo(t, "peer1", stranger, mac1)
	other := listenOn(t, "peer2")
	sendTo(t, "peer1", stranger, mac1)
	if !other.heard(t) {
		t.Fatal("a port that is not pinned stopped getting the flood")
	}

	// The entry does not move to the port that sends a frame with its source MAC (a static entry alone does: measured).
	sendFrame(t, "peer2", mac1)
	ns, _ := netlink.NeighList(0, syscall.AF_BRIDGE)
	on := map[string]bool{}
	for _, n := range ns {
		if n.HardwareAddr.String() == mac1 {
			l, _ := netlink.LinkByIndex(n.LinkIndex)
			on[l.Attrs().Name] = true
		}
	}
	if !on["wp0000000001"] || on["wp0000000002"] {
		t.Fatalf("the entry of %s moved: it is on %v", mac1, on)
	}

	// The control: without the sticky flag the same frame does move a static entry, so the frame above did reach the bridge.
	const mac3 = "02:00:00:00:00:03"
	if err := netlink.NeighSet(&netlink.Neigh{Family: syscall.AF_BRIDGE, LinkIndex: mustIndex(t, "wp0000000001"), State: netlink.NUD_NOARP, Flags: netlink.NTF_MASTER, HardwareAddr: mustMAC(mac3)}); err != nil {
		t.Fatal(err)
	}
	sendFrame(t, "peer2", mac3)
	ns, _ = netlink.NeighList(0, syscall.AF_BRIDGE)
	moved := false
	for _, n := range ns {
		if n.HardwareAddr.String() == mac3 && n.LinkIndex == mustIndex(t, "wp0000000002") {
			moved = true
		}
	}
	if !moved {
		t.Fatal("the control did not move: the frame never reached the bridge, so the test above proves nothing")
	}

	// Pinned notices what another tool takes away, and Pin puts it back.
	// (taken away: made an ordinary entry, which is what a delete cannot be in this namespace, see Unpin)
	if err := netlink.NeighSet(&netlink.Neigh{Family: syscall.AF_BRIDGE, LinkIndex: mustIndex(t, "wp0000000001"), State: netlink.NUD_REACHABLE, Flags: netlink.NTF_MASTER, HardwareAddr: mustMAC(mac1)}); err != nil {
		t.Fatal(err)
	}
	if err := sw.Pinned(ctx, br, "wp0000000001", mac1); err == nil {
		t.Fatal("the entry was taken away and it reads as pinned")
	}
	if err := sw.Pin(ctx, br, "wp0000000001", mac1); err != nil {
		t.Fatal(err)
	}
	if err := netlink.LinkSetFlood(mustLinkByName(t, "wp0000000001"), true); err != nil {
		t.Fatal(err)
	}
	if err := sw.Pinned(ctx, br, "wp0000000001", mac1); err == nil {
		t.Fatal("the port floods and it reads as pinned")
	}
	if err := sw.Pin(ctx, br, "wp0000000001", mac1); err != nil {
		t.Fatal(err)
	}

	// Unpin gives the port back; one more is harmless; so is one for an interface that is gone.
	if err := sw.Unpin(ctx, br, "wp0000000001", mac1); err != nil {
		t.Fatal(err)
	}
	if err := sw.Unpin(ctx, br, "wp0000000001", mac1); err != nil {
		t.Fatalf("unpinning twice: %v", err)
	}
	if f, err := portFloods(mustIndex(t, "wp0000000001")); err != nil || !f {
		t.Fatalf("unpin did not give the flooding back: %v %v", f, err)
	}
	if sw.Pinned(ctx, br, "wp0000000001", mac1) == nil {
		t.Fatal("unpinned and pinned")
	}
	if err := sw.Unpin(ctx, br, "wp00000000ff", mac1); err != nil {
		t.Fatalf("unpinning an interface that is gone: %v", err)
	}

	// Never another kind of interface, and never a group address.
	mustLink(t, &netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Name: "iso00000002"}})
	if err := sw.Pin(ctx, "iso00000002", "wp0000000001", mac1); err == nil || errors.Is(err, ErrNotOnBridge) {
		t.Fatalf("a dummy as a bridge: %v", err)
	}
	if err := sw.Pin(ctx, br, "wp0000000001", "01:00:5e:00:00:01"); err == nil {
		t.Fatal("a group address was taken as a card's")
	}

	// Isolated (routed peers): the flag that Incus sets for a card with security.port_isolation is read, and only read. A broadcast from one
	// machine reaches the other before, and not after both are isolated; the bridge's own port (the host) still hears it, which is where the
	// host routes from.
	const bcast = "ff:ff:ff:ff:ff:ff"
	for _, p := range []string{"wp0000000001", "wp0000000002"} {
		if on, err := sw.Isolated(ctx, br, p); err != nil || on {
			t.Fatalf("%s before it is isolated: %v %v", p, on, err)
		}
	}
	if _, err := sw.Isolated(ctx, br, "wp00000000ff"); !errors.Is(err, ErrNotOnBridge) {
		t.Fatalf("an interface that does not exist: %v", err)
	}
	hostSide := listenOn(t, br)
	peer1 := listenOn(t, "peer1")
	sendTo(t, "peer2", bcast, mac2)
	if !peer1.heard(t) {
		t.Fatal("the control: a broadcast of one machine does not reach the other on a bridge whose ports are not isolated")
	}
	for _, p := range []string{"wp0000000001", "wp0000000002"} {
		if err := netlink.LinkSetIsolated(mustLinkByName(t, p), true); err != nil {
			t.Skipf("this kernel can't isolate a bridge port: %v", err)
		}
		if on, err := sw.Isolated(ctx, br, p); err != nil || !on {
			t.Fatalf("%s after: %v %v", p, on, err)
		}
	}
	hostSide.heard(t) // what came before
	sendTo(t, "peer2", bcast, mac2)
	if peer1.heard(t) {
		t.Fatal("a broadcast of one isolated port reached another")
	}
	if !hostSide.heard(t) {
		t.Fatal("the host's port of the bridge does not hear an isolated port's broadcast: it could not route")
	}
	if on, err := sw.Isolated(ctx, br, "wp0000000001"); err != nil || !on {
		t.Fatalf("reading the flag changed it: %v %v", on, err)
	}
}

func mustLinkByName(t *testing.T, n string) netlink.Link {
	t.Helper()
	l, err := netlink.LinkByName(n)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func mustIndex(t *testing.T, n string) int { return mustLinkByName(t, n).Attrs().Index }

func mustMAC(s string) net.HardwareAddr { hw, _ := net.ParseMAC(s); return hw }

type listener struct{ fd int }

// listenOn opens a socket that reads every frame that arrives at the interface, whoever it is for.
func listenOn(t *testing.T, ifname string) listener {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_PACKET, syscall.SOCK_RAW, int(htons(syscall.ETH_P_ALL)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Close(fd) })
	if err := syscall.Bind(fd, &syscall.SockaddrLinklayer{Protocol: htons(syscall.ETH_P_ALL), Ifindex: mustIndex(t, ifname)}); err != nil {
		t.Fatal(err)
	}
	tv := syscall.NsecToTimeval(300e6)
	if err := syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &tv); err != nil {
		t.Fatal(err)
	}
	return listener{fd}
}

// heard says whether a frame with the marker EtherType arrives within a moment (it drains what came before).
func (l listener) heard(t *testing.T) bool {
	t.Helper()
	buf := make([]byte, 2048)
	for {
		n, _, err := syscall.Recvfrom(l.fd, buf, 0)
		if err != nil {
			return false // the timeout
		}
		if n >= 14 && buf[12] == 0x88 && buf[13] == 0xb5 && buf[14] == 'W' {
			return true
		}
	}
}

// sendTo writes a unicast frame to dst with the marker EtherType.
func sendTo(t *testing.T, ifname, dst, src string) {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_PACKET, syscall.SOCK_RAW, int(htons(syscall.ETH_P_ALL)))
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	if err := syscall.Bind(fd, &syscall.SockaddrLinklayer{Protocol: htons(syscall.ETH_P_ALL), Ifindex: mustIndex(t, ifname)}); err != nil {
		t.Fatal(err)
	}
	f := append(mustMAC(dst), mustMAC(src)...)
	f = append(f, 0x88, 0xb5, 'W')
	f = append(f, make([]byte, 60)...)
	if _, err := syscall.Write(fd, f); err != nil {
		t.Fatal(err)
	}
}

// sendFrame writes one Ethernet frame with the given source MAC out of the interface (what a machine's card does).
func sendFrame(t *testing.T, ifname, srcMAC string) {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_PACKET, syscall.SOCK_RAW, int(htons(syscall.ETH_P_ALL)))
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	idx := mustIndex(t, ifname)
	if err := syscall.Bind(fd, &syscall.SockaddrLinklayer{Protocol: htons(syscall.ETH_P_ALL), Ifindex: idx}); err != nil {
		t.Fatal(err)
	}
	f := append(mustMAC("ff:ff:ff:ff:ff:ff"), mustMAC(srcMAC)...)
	f = append(f, 0x88, 0xb5) // a local experimental EtherType
	f = append(f, make([]byte, 46)...)
	if _, err := syscall.Write(fd, f); err != nil {
		t.Fatal(err)
	}
}

func htons(v uint16) uint16 {
	b := [2]byte{byte(v >> 8), byte(v)}
	return *(*uint16)(unsafe.Pointer(&b))
}
