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

// busCall is one call to resolved's Manager interface.
type busCall struct {
	method, sig string
	args        []any
}

// linkDNSCalls are the calls that give a link its server and its routing domains, in order (a function of its own so that a test can read them
// without a bus): the server, the domains (a "~" prefix is a routing-only domain), no default route (only the domains are asked here), and plain
// DNS without signatures or multicast for it.
func linkDNSCalls(ifindex int, c *api.LinkDNS) []busCall {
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
	idx := int32(ifindex)
	calls := []busCall{
		{"SetLinkDNS", "ia(iay)", []any{idx, []any{[]any{fam, addr}}}},
		{"SetLinkDomains", "ia(sb)", []any{idx, doms}},
		{"SetLinkDefaultRoute", "ib", []any{idx, false}},
	}
	// The network's resolver speaks plain DNS and signs nothing.
	for _, m := range []string{"SetLinkDNSOverTLS", "SetLinkDNSSEC", "SetLinkLLMNR", "SetLinkMulticastDNS"} {
		calls = append(calls, busCall{m, "is", []any{idx, "no"}})
	}
	return calls
}

func resolvedSet(ifindex int, c *api.LinkDNS) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	conn, err := resolvedConn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	for _, bc := range linkDNSCalls(ifindex, c) {
		var err error
		// Resolved learns of a new interface from the kernel a moment after it
		// exists.
		for try := 0; try < 20; try++ {
			if _, err = conn.Call(ctx, resolveName, resolvePath, resolveIface, bc.method, bc.sig, bc.args...); err == nil {
				break
			}
			if !strings.Contains(err.Error(), "not known") && !strings.Contains(err.Error(), "No such") {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", bc.method, err)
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
