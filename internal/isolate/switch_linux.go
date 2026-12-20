package isolate

import (
	"context"
	"errors"
	"fmt"
	"net"
	"syscall"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
	"golang.org/x/sys/unix"
)

// NetlinkSwitch is the Switch of the kernel: the FDB, the port's flags and the bridge's ageing time by netlink. It needs CAP_NET_ADMIN, which
// the program has.
type NetlinkSwitch struct{}

var _ Switch = NetlinkSwitch{}

// bridgeAndPort finds the two interfaces and checks that the second is a port of the first. The bridge must be a bridge: a name of the right
// shape that is another kind of interface is refused, never changed.
func bridgeAndPort(bridge, port string) (*netlink.Bridge, netlink.Link, error) {
	bl, err := netlink.LinkByName(bridge)
	if err != nil {
		var nf netlink.LinkNotFoundError
		if errors.As(err, &nf) {
			return nil, nil, fmt.Errorf("%w: the bridge %s does not exist", ErrNotOnBridge, bridge)
		}
		return nil, nil, err
	}
	br, ok := bl.(*netlink.Bridge)
	if !ok {
		return nil, nil, fmt.Errorf("%s is a %s, not a bridge", bridge, bl.Type())
	}
	pl, err := netlink.LinkByName(port)
	if err != nil {
		var nf netlink.LinkNotFoundError
		if errors.As(err, &nf) {
			return br, nil, fmt.Errorf("%w: %s does not exist", ErrNotOnBridge, port)
		}
		return nil, nil, err
	}
	if pl.Attrs().MasterIndex != br.Attrs().Index {
		return br, pl, fmt.Errorf("%w: %s is not on %s", ErrNotOnBridge, port, bridge)
	}
	return br, pl, nil
}

func parseMAC(mac string) (net.HardwareAddr, error) {
	hw, err := net.ParseMAC(mac)
	if err != nil || len(hw) != 6 || hw[0]&1 != 0 {
		return nil, fmt.Errorf("%q is not the address of a card", mac)
	}
	return hw, nil
}

// portFlag reads one flag of a port from the bridge family's dump of links (what `bridge link show` prints): a plain link query does not carry
// them.
func portFlag(index, attr int, name string) (bool, error) {
	req := nl.NewNetlinkRequest(unix.RTM_GETLINK, unix.NLM_F_DUMP)
	req.AddData(nl.NewIfInfomsg(unix.AF_BRIDGE))
	msgs, err := req.Execute(unix.NETLINK_ROUTE, unix.RTM_NEWLINK)
	if err != nil {
		return false, err
	}
	for _, m := range msgs {
		hdr := nl.DeserializeIfInfomsg(m)
		if int(hdr.Index) != index {
			continue
		}
		attrs, err := nl.ParseRouteAttr(m[hdr.Len():])
		if err != nil {
			return false, err
		}
		for _, a := range attrs {
			if a.Attr.Type != unix.IFLA_PROTINFO|unix.NLA_F_NESTED {
				continue
			}
			inner, err := nl.ParseRouteAttr(a.Value)
			if err != nil {
				return false, err
			}
			for _, b := range inner {
				if int(b.Attr.Type) == attr && len(b.Value) > 0 {
					return b.Value[0] != 0, nil
				}
			}
		}
	}
	return false, fmt.Errorf("the kernel does not say whether the port with index %d %s", index, name)
}

// portFloods reads the port's unicast-flood flag.
func portFloods(index int) (bool, error) {
	return portFlag(index, nl.IFLA_BRPORT_UNICAST_FLOOD, "floods unicast")
}

// Isolated implements Switch.
func (NetlinkSwitch) Isolated(ctx context.Context, bridge, port string) (bool, error) {
	_, pl, err := bridgeAndPort(bridge, port)
	if err != nil {
		return false, err
	}
	return portFlag(pl.Attrs().Index, nl.IFLA_BRPORT_ISOLATED, "is isolated")
}

// Pin implements Switch.
func (NetlinkSwitch) Pin(ctx context.Context, bridge, port, mac string) error {
	hw, err := parseMAC(mac)
	if err != nil {
		return err
	}
	br, pl, err := bridgeAndPort(bridge, port)
	if err != nil {
		return err
	}
	if br.AgeingTime == nil || *br.AgeingTime != StaticAgeing {
		age := uint32(StaticAgeing)
		if err := netlink.LinkModify(&netlink.Bridge{LinkAttrs: netlink.LinkAttrs{Name: bridge}, AgeingTime: &age}); err != nil {
			return fmt.Errorf("setting the ageing time of %s: %w", bridge, err)
		}
	}
	if err := netlink.LinkSetFlood(pl, false); err != nil {
		return fmt.Errorf("turning unicast flooding off on %s: %w", port, err)
	}
	if err := netlink.NeighSet(&netlink.Neigh{
		Family: syscall.AF_BRIDGE, LinkIndex: pl.Attrs().Index, State: netlink.NUD_NOARP,
		Flags: netlink.NTF_MASTER | netlink.NTF_STICKY, HardwareAddr: hw,
	}); err != nil {
		return fmt.Errorf("making the entry of %s on %s: %w", mac, port, err)
	}
	return nil
}

// Unpin implements Switch. The entry stays, as one that is learned and ages (see below).
func (NetlinkSwitch) Unpin(ctx context.Context, bridge, port, mac string) error {
	hw, err := parseMAC(mac)
	if err != nil {
		return err
	}
	_, pl, err := bridgeAndPort(bridge, port)
	if err != nil {
		if errors.Is(err, ErrNotOnBridge) {
			return nil // the interface or its bridge is gone, and with it the entries; or it is not ours to touch any more
		}
		return err
	}
	// The entry is made an ordinary learned one rather than deleted: a delete is refused (EPERM) to a program whose CAP_NET_ADMIN is that of a
	// user namespace, as in the test environment, and the port that is left is a port that learns, as before.
	var first error
	if err := netlink.NeighSet(&netlink.Neigh{
		Family: syscall.AF_BRIDGE, LinkIndex: pl.Attrs().Index, State: netlink.NUD_REACHABLE, Flags: netlink.NTF_MASTER, HardwareAddr: hw,
	}); err != nil {
		first = fmt.Errorf("making the entry of %s on %s an ordinary one: %w", mac, port, err)
	}
	if err := netlink.LinkSetFlood(pl, true); err != nil && first == nil {
		first = fmt.Errorf("turning unicast flooding on again on %s: %w", port, err)
	}
	return first
}

// Pinned implements Switch.
func (NetlinkSwitch) Pinned(ctx context.Context, bridge, port, mac string) error {
	hw, err := parseMAC(mac)
	if err != nil {
		return err
	}
	br, pl, err := bridgeAndPort(bridge, port)
	if err != nil {
		return err
	}
	if br.AgeingTime == nil || *br.AgeingTime != StaticAgeing {
		return fmt.Errorf("the bridge %s does not have the long ageing time", bridge)
	}
	flood, err := portFloods(pl.Attrs().Index)
	if err != nil {
		return err
	}
	if flood {
		return fmt.Errorf("the port %s still floods unicast", port)
	}
	ns, err := netlink.NeighList(pl.Attrs().Index, syscall.AF_BRIDGE)
	if err != nil {
		return err
	}
	for _, n := range ns {
		if n.HardwareAddr.String() == hw.String() {
			if n.State&netlink.NUD_NOARP != 0 && n.Flags&netlink.NTF_STICKY != 0 {
				return nil
			}
		}
	}
	return fmt.Errorf("the port %s has no static, sticky entry for %s", port, mac)
}
