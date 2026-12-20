//go:build linux

package guest

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"strings"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/console"
)

// linkDNS is how names of the network reach the machine's resolver. The only
// resolver that can send some names to one server and leave all others where
// they were is systemd-resolved, so that is the only one this touches: it is
// told, over D-Bus, that the interface's DNS server is the network's resolver
// and which domains to ask it. Resolved forgets such settings itself when the
// interface goes away, so a machine whose link is gone, or whose agent was
// replaced, has its own resolution back with nothing to clean up. Any other
// resolver (a plain /etc/resolv.conf, NetworkManager with its own plug-in) is
// left as it is, and the status says so.
type linkDNS struct {
	set    bool
	state_ string
}

func (d *linkDNS) state() string {
	if d.state_ == "" {
		return "none"
	}
	return d.state_
}

const (
	resolveName  = "org.freedesktop.resolve1"
	resolvePath  = "/org/freedesktop/resolve1"
	resolveIface = "org.freedesktop.resolve1.Manager"
)

func (d *linkDNS) apply(m *linkManager, c *api.LinkDNS) {
	if c == nil {
		d.revert(m)
		d.state_ = "none"
		return
	}
	if err := resolvedSet(m.idx, c); err != nil {
		d.set = false
		d.state_ = "not set: " + err.Error()
		m.warns = append(m.warns, "names of the network are not set up: "+err.Error())
		return
	}
	d.set, d.state_ = true, "systemd-resolved"
}

func (d *linkDNS) revert(m *linkManager) {
	if d.set && m.idx != 0 {
		_ = resolvedRevert(m.idx)
	}
	d.set, d.state_ = false, "none"
}

const systemBus = "/run/dbus/system_bus_socket"

// busPath is the system bus: DBUS_SYSTEM_BUS_ADDRESS (unix:path=...) when it is
// set, as for every D-Bus client, and so for tests that must not reach the
// bus of the computer they run on.
func busPath() string {
	if a, ok := strings.CutPrefix(os.Getenv("DBUS_SYSTEM_BUS_ADDRESS"), "unix:path="); ok && a != "" {
		return strings.SplitN(a, ",", 2)[0]
	}
	return systemBus
}

// resolvedConn connects to the system bus (with the agent's own small D-Bus
// client: no library) and checks that resolved is there.
func resolvedConn(ctx context.Context) (*console.Conn, error) {
	conn, err := console.Dial(ctx, busPath(), os.Getuid(), true)
	if err != nil {
		return nil, fmt.Errorf("no system bus (%v)", err)
	}
	r, err := conn.Call(ctx, "org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus", "NameHasOwner", "s", resolveName)
	if has, _ := first(r).(bool); err != nil || !has {
		_ = conn.Close()
		return nil, fmt.Errorf("systemd-resolved is not running; the machine's name resolution is left as it is")
	}
	return conn, nil
}

func first(r []any) any {
	if len(r) == 0 {
		return nil
	}
	return r[0]
}

func resolvedSet(ifindex int, c *api.LinkDNS) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	conn, err := resolvedConn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	srv := netip.MustParseAddr(c.Server)
	fam := int32(2) // AF_INET
	if srv.Is6() {
		fam = 10
	}
	var addr []any
	for _, b := range srv.AsSlice() {
		addr = append(addr, b)
	}
	var doms []any
	for _, d := range c.Domains {
		doms = append(doms, []any{strings.TrimPrefix(d, "~"), strings.HasPrefix(d, "~")})
	}
	call := func(method, sig string, args ...any) error {
		var err error
		// Resolved learns of a new interface from the kernel a moment after it
		// exists.
		for try := 0; try < 20; try++ {
			if _, err = conn.Call(ctx, resolveName, resolvePath, resolveIface, method, sig, args...); err == nil {
				return nil
			}
			if !strings.Contains(err.Error(), "not known") && !strings.Contains(err.Error(), "No such") {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		return fmt.Errorf("%s: %w", method, err)
	}
	idx := int32(ifindex)
	if err := call("SetLinkDNS", "ia(iay)", idx, []any{[]any{fam, addr}}); err != nil {
		return err
	}
	if err := call("SetLinkDomains", "ia(sb)", idx, doms); err != nil {
		return err
	}
	// Only the domains above are asked here: this link is not the default route for names.
	if err := call("SetLinkDefaultRoute", "ib", idx, false); err != nil {
		return err
	}
	// The network's resolver speaks plain DNS and signs nothing.
	for _, m := range []string{"SetLinkDNSOverTLS", "SetLinkDNSSEC", "SetLinkLLMNR", "SetLinkMulticastDNS"} {
		if err := call(m, "is", idx, "no"); err != nil {
			return err
		}
	}
	return nil
}

func resolvedRevert(ifindex int) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := resolvedConn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	_, err = conn.Call(ctx, resolveName, resolvePath, resolveIface, "RevertLink", "i", int32(ifindex))
	return err
}
