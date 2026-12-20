//go:build linux

package guest

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"syscall"
	"time"

	"github.com/vishvananda/netlink"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// The real sides of the resolver's link (resolver_link.go): netlink through the pure-Go library the agent already uses for its routes and its
// tun interface, and systemd-resolved over the agent's own small D-Bus client (link_dns_linux.go).

type netlinkLinks struct{}

func (netlinkLinks) byName(name string) (*linkInfo, error) {
	l, err := netlink.LinkByName(name)
	if err != nil {
		var nf netlink.LinkNotFoundError
		if errors.As(err, &nf) {
			return nil, nil
		}
		return nil, err
	}
	at := l.Attrs()
	info := &linkInfo{Index: at.Index, Type: l.Type(), Alias: at.Alias, Up: at.Flags&net.FlagUp != 0}
	addrs, err := netlink.AddrList(l, netlink.FAMILY_V4)
	if err != nil {
		return nil, err
	}
	for _, a := range addrs {
		if ip, ok := netip.AddrFromSlice(a.IP); ok {
			ones, _ := a.Mask.Size()
			info.Addrs = append(info.Addrs, netip.PrefixFrom(ip.Unmap(), ones))
		}
	}
	return info, nil
}

func (netlinkLinks) addDummy(name string) error {
	la := netlink.NewLinkAttrs()
	la.Name = name
	return netlink.LinkAdd(&netlink.Dummy{LinkAttrs: la})
}

func (netlinkLinks) setAlias(index int, alias string) error {
	l, err := netlink.LinkByIndex(index)
	if err != nil {
		return err
	}
	return netlink.LinkSetAlias(l, alias)
}

func (netlinkLinks) addAddr(index int, p netip.Prefix) error {
	l, err := netlink.LinkByIndex(index)
	if err != nil {
		return err
	}
	a, err := netlink.ParseAddr(p.String())
	if err != nil {
		return err
	}
	if err := netlink.AddrAdd(l, a); err != nil && !errors.Is(err, syscall.EEXIST) {
		return err
	}
	return nil
}

func (netlinkLinks) setUp(index int) error {
	l, err := netlink.LinkByIndex(index)
	if err != nil {
		return err
	}
	return netlink.LinkSetUp(l)
}

func (netlinkLinks) del(index int) error {
	l, err := netlink.LinkByIndex(index)
	if err != nil {
		var nf netlink.LinkNotFoundError
		if errors.As(err, &nf) {
			return nil
		}
		return err
	}
	return netlink.LinkDel(l)
}

func (netlinkLinks) holder(index int, a netip.Addr) (string, error) {
	addrs, err := netlink.AddrList(nil, netlink.FAMILY_V4)
	if err != nil {
		return "", err
	}
	for _, x := range addrs {
		if ip, ok := netip.AddrFromSlice(x.IP); ok && ip.Unmap() == a && x.LinkIndex != index {
			if l, err := netlink.LinkByIndex(x.LinkIndex); err == nil {
				return l.Attrs().Name, nil
			}
			return fmt.Sprintf("#%d", x.LinkIndex), nil
		}
	}
	return "", nil
}

// dbusResolved is systemd-resolved's side, over the system bus.
type dbusResolved struct{}

func (dbusResolved) owner() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := resolvedConn(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close() }()
	r, err := conn.Call(ctx, "org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus", "GetNameOwner", "s", resolveName)
	if err != nil {
		return "", err
	}
	s, _ := first(r).(string)
	return s, nil
}

func (dbusResolved) set(index int, c api.LinkDNS) error { return resolvedSet(index, &c) }

func (dbusResolved) revert(index int) error { return resolvedRevert(index) }

func newZoneLinker() zoneLinker { return newZoneLink(netlinkLinks{}, dbusResolved{}) }
