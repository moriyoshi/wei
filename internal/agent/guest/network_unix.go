//go:build !windows

package guest

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func prefixOf(a *netlink.Addr) (netip.Prefix, bool) {
	if a.IPNet == nil {
		return netip.Prefix{}, false
	}
	ip, ok := netip.AddrFromSlice(a.IP)
	if !ok {
		return netip.Prefix{}, false
	}
	ones, _ := a.Mask.Size()
	return netip.PrefixFrom(ip.Unmap(), ones), true
}

func (n *netManager) applyLocked() (*api.NetworkStatus, bool) {
	st := &api.NetworkStatus{Interfaces: []api.InterfaceStatus{}}
	changed := false

	if h := n.state.Hostname; h != "" {
		st.Hostname = h
		c, err := n.applyHostname(h)
		changed = changed || c
		if err != nil {
			st.Warnings = append(st.Warnings, "hostname: "+err.Error())
		}
	}

	if err := n.applyHostsBlock(); err != nil {
		st.Warnings = append(st.Warnings, "hosts: "+err.Error())
	}
	if err := n.applyIsolated(n.state.Isolated); err != nil {
		st.Warnings = append(st.Warnings, "isolated: "+err.Error())
	}
	dnsStatus, dnsChanged, dnsWarns := n.applyResolvers(n.state.DNS)
	st.DNS = dnsStatus
	changed = changed || dnsChanged
	st.Warnings = append(st.Warnings, dnsWarns...)

	links, lerr := netlink.LinkList()
	if lerr != nil {
		st.Warnings = append(st.Warnings, "listing interfaces: "+lerr.Error())
	}
	byMAC := map[string]netlink.Link{}
	for _, l := range links {
		if hw := l.Attrs().HardwareAddr; len(hw) > 0 {
			if _, dup := byMAC[hw.String()]; !dup {
				byMAC[hw.String()] = l
			}
		}
	}

	if n.state.Applied == nil {
		n.state.Applied = map[string][]string{}
	}
	if n.state.Routes == nil {
		n.state.Routes = map[string]string{}
	}
	if n.state.PeerRoutes == nil {
		n.state.PeerRoutes = map[string]api.PeerRoute{}
	}
	var routes routeTable = netlinkRoutes{}
	if n.routes != nil {
		routes = n.routes
	}
	wantStatic := map[string]bool{}
	configured := map[string]bool{}
	for _, ic := range n.state.Interfaces {
		configured[ic.MAC] = true
		is := api.InterfaceStatus{MAC: ic.MAC, Mode: mode(ic), Addresses: []string{}}
		l, found := byMAC[ic.MAC]
		is.Found = found
		if found {
			is.Name = l.Attrs().Name
			is.Up = l.Attrs().Flags&net.FlagUp != 0
		}
		if is.Mode == api.ModeStatic {
			wantStatic[ic.MAC] = true
			if !found {
				is.Error = "no interface with this MAC address"
			} else {
				c, err := n.applyStatic(l, ic, &is)
				changed = changed || c
				if err != nil {
					is.Error = err.Error()
				}
			}
		}
		if found {
			is.Addresses = currentAddresses(l)
			switch is.Mode {
			case api.ModeStatic:
				is.Applied = is.Error == "" && containsAll(is.Addresses, ic.Addresses)
			case api.ModeDHCP:
				// No DHCP client here: report whether the guest's own network
				// manager gave the interface something routable.
				is.Applied = hasGlobal(is.Addresses)
			}
		}
		// The default route (route.go), after the addresses it needs. An interface that has no gateway (any more) has
		// the route the agent made taken away.
		var id uint64
		if found {
			id = uint64(l.Attrs().Index)
		}
		c, routed, err := reconcileRoutes(routes, id, found, ic.MAC, ic.Gateway, ic.PeerRoute, n.state.Routes, n.state.PeerRoutes)
		changed = changed || c
		is.Routed = routed
		if err != nil {
			st.Warnings = append(st.Warnings, fmt.Sprintf("%s: %v", ic.MAC, err))
			if is.Error == "" {
				is.Error = err.Error()
			}
		}
		st.Interfaces = append(st.Interfaces, is)
	}

	// Interfaces that used to be static and no longer are: take our addresses
	// back off.
	for mac, addrs := range n.state.Applied {
		if wantStatic[mac] {
			continue
		}
		if l, ok := byMAC[mac]; ok {
			for _, a := range addrs {
				if delAddr(l, a) {
					changed = true
				}
			}
		}
		delete(n.state.Applied, mac)
	}
	// Interfaces that are no longer configured at all: the route of ours goes too.
	for mac := range n.state.Routes {
		if configured[mac] {
			continue
		}
		var id uint64
		l, ok := byMAC[mac]
		if ok {
			id = uint64(l.Attrs().Index)
		}
		c, _, err := reconcileRoutes(routes, id, ok, mac, "", nil, n.state.Routes, n.state.PeerRoutes)
		changed = changed || c
		if err != nil {
			st.Warnings = append(st.Warnings, fmt.Sprintf("%s: %v", mac, err))
		}
	}
	for mac := range n.state.PeerRoutes {
		if configured[mac] {
			continue
		}
		var id uint64
		l, ok := byMAC[mac]
		if ok {
			id = uint64(l.Attrs().Index)
		}
		c, _, err := reconcilePeerRoute(routes, id, ok, mac, nil, n.state.PeerRoutes)
		changed = changed || c
		if err != nil {
			st.Warnings = append(st.Warnings, fmt.Sprintf("%s: %v", mac, err))
		}
	}
	return st, changed
}

func (n *netManager) applyStatic(l netlink.Link, ic api.InterfaceConfig, is *api.InterfaceStatus) (bool, error) {
	changed := false
	if l.Attrs().Flags&net.FlagUp == 0 {
		if err := netlink.LinkSetUp(l); err != nil {
			return changed, fmt.Errorf("bring link up: %w", err)
		}
		changed = true
		is.Up = true
	}
	have := map[netip.Prefix]bool{}
	if addrs, err := netlink.AddrList(l, netlink.FAMILY_ALL); err == nil {
		for i := range addrs {
			if p, ok := prefixOf(&addrs[i]); ok {
				have[p] = true
			}
		}
	}
	var firstErr error
	for _, s := range ic.Addresses {
		p, _ := netip.ParsePrefix(s)
		if have[p] {
			continue
		}
		a, err := netlink.ParseAddr(s)
		if err != nil {
			firstErr = err
			continue
		}
		if err := netlink.AddrAdd(l, a); err != nil && !errors.Is(err, syscall.EEXIST) {
			if firstErr == nil {
				firstErr = fmt.Errorf("add %s: %w", s, err)
			}
			continue
		}
		changed = true
	}
	for _, old := range n.state.Applied[ic.MAC] {
		if !slices.Contains(ic.Addresses, old) && delAddr(l, old) {
			changed = true
		}
	}
	if firstErr == nil {
		n.state.Applied[ic.MAC] = slices.Clone(ic.Addresses)
	} else if _, ok := n.state.Applied[ic.MAC]; !ok {
		n.state.Applied[ic.MAC] = nil
	}
	return changed, firstErr
}

func delAddr(l netlink.Link, cidr string) bool {
	a, err := netlink.ParseAddr(cidr)
	if err != nil {
		return false
	}
	return netlink.AddrDel(l, a) == nil
}

func currentAddresses(l netlink.Link) []string {
	out := []string{}
	addrs, err := netlink.AddrList(l, netlink.FAMILY_ALL)
	if err != nil {
		return out
	}
	for i := range addrs {
		if p, ok := prefixOf(&addrs[i]); ok {
			out = append(out, p.String())
		}
	}
	return out
}

// ---- hostname ----

func (n *netManager) applyHostname(h string) (bool, error) {
	changed := false
	var errs []error
	cur, _ := os.Hostname()
	if cur != h {
		// Containers without CAP_SYS_ADMIN cannot do this; the files below are
		// still worth writing, so keep going.
		if err := unix.Sethostname([]byte(h)); err != nil {
			errs = append(errs, fmt.Errorf("set kernel hostname: %w", err))
		} else {
			changed = true
		}
	}
	if b, err := os.ReadFile(n.hostnameFile); err != nil || strings.TrimSpace(string(b)) != h {
		if err := writeFileAtomic(n.hostnameFile, []byte(h+"\n"), 0o644); err != nil {
			errs = append(errs, fmt.Errorf("write %s: %w", n.hostnameFile, err))
		} else {
			changed = true
		}
	}
	hostsMu.Lock()
	defer hostsMu.Unlock()
	b, err := os.ReadFile(n.hostsFile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return changed, errors.Join(append(errs, err)...)
	}
	if out := UpdateHosts(string(b), h); out != string(b) {
		if err := writeFileAtomic(n.hostsFile, []byte(out), 0o644); err != nil {
			errs = append(errs, fmt.Errorf("write %s: %w", n.hostsFile, err))
		} else {
			changed = true
		}
	}
	return changed, errors.Join(errs...)
}

// UpdateHosts returns hosts with the agent's marked line set for hostname,
// leaving every other line as it was.
func UpdateHosts(hosts, hostname string) string {
	var lines []string
	for _, l := range strings.Split(strings.TrimRight(hosts, "\n"), "\n") {
		if t := strings.TrimSpace(l); strings.HasSuffix(t, hostsMarker) {
			continue
		}
		lines = append(lines, l)
	}
	if len(lines) == 1 && lines[0] == "" {
		lines = nil
	}
	names := hostname
	if short, _, ok := strings.Cut(hostname, "."); ok {
		names += " " + short
	}
	lines = append(lines, "127.0.1.1 "+names+" "+hostsMarker)
	return strings.Join(lines, "\n") + "\n"
}

// ---- watching ----

// run applies the persisted state, then keeps it applied until ctx ends. A
// guest network manager that flushes our addresses causes netlink events; they
// are coalesced, and a manager that keeps fighting is answered with growing
// pauses instead of a tight loop.
func (n *netManager) run(ctx context.Context) {
	n.reapply()
	backoff := time.Second
	var (
		gap        time.Duration
		lastChange time.Time
		notBefore  time.Time
	)
	for ctx.Err() == nil {
		done := make(chan struct{})
		addrs := make(chan netlink.AddrUpdate, 128)
		links := make(chan netlink.LinkUpdate, 128)
		routes := make(chan netlink.RouteUpdate, 128)
		errs := make(chan error, 4)
		onErr := func(err error) {
			select {
			case errs <- err:
			default:
			}
		}
		err := netlink.AddrSubscribeWithOptions(addrs, done, netlink.AddrSubscribeOptions{ErrorCallback: onErr})
		if err == nil {
			err = netlink.LinkSubscribeWithOptions(links, done, netlink.LinkSubscribeOptions{ErrorCallback: onErr})
		}
		if err == nil {
			// A manager that flushes the default route of ours is answered like one that flushes an address.
			err = netlink.RouteSubscribeWithOptions(routes, done, netlink.RouteSubscribeOptions{ErrorCallback: onErr})
		}
		if err != nil {
			close(done)
			n.log.Printf("netlink subscribe failed (retry in %s): %v", backoff, err)
			if !sleepCtx(ctx, backoff) {
				return
			}
			backoff = min(backoff*2, 60*time.Second)
			continue
		}
		started := time.Now()
		// Events between the last reconcile and the subscription would be lost.
		n.reapply()

		var timer *time.Timer
		var fire <-chan time.Time
		schedule := func(d time.Duration) {
			if timer == nil {
				timer = time.NewTimer(max(d, time.Until(notBefore)))
				fire = timer.C
			}
		}
	events:
		for {
			select {
			case <-ctx.Done():
				close(done)
				return
			case err := <-errs:
				n.log.Printf("netlink watch error, resubscribing: %v", err)
				break events
			case u := <-addrs:
				if n.relevantIndex(u.LinkIndex) {
					schedule(300 * time.Millisecond)
				}
			case u := <-links:
				if hw := u.Attrs().HardwareAddr; len(hw) > 0 && n.managedMACs()[hw.String()] {
					schedule(300 * time.Millisecond)
				}
			case u := <-routes:
				if u.Route.Family == netlink.FAMILY_V4 && (isDefaultRoute(u.Route) || n.isPeerRoute(u.Route)) && n.wantsGateway() {
					schedule(300 * time.Millisecond)
				}
			case <-n.wake:
				schedule(0)
			case <-fire:
				timer, fire = nil, nil
				if time.Since(lastChange) > time.Minute {
					gap = 0
				}
				_, changed := n.reapply()
				if changed {
					lastChange = time.Now()
					gap = min(max(gap*2, time.Second), 30*time.Second)
					// Events arriving within gap are coalesced into one later
					// reconcile, so a manager that keeps undoing us is not
					// answered in a tight loop.
					notBefore = time.Now().Add(gap)
				}
			}
		}
		close(done)
		if timer != nil {
			timer.Stop()
		}
		if time.Since(started) > 30*time.Second {
			backoff = time.Second
		}
		if !sleepCtx(ctx, backoff) {
			return
		}
		backoff = min(backoff*2, 60*time.Second)
	}
}

func (n *netManager) relevantIndex(idx int) bool {
	l, err := netlink.LinkByIndex(idx)
	if err != nil {
		return false
	}
	return n.managedMACs()[l.Attrs().HardwareAddr.String()]
}

// checkNetworkHere refuses what a Linux machine has no use for: a firewall to
// open is the Windows agent's (a Linux guest has none of ours).
func init() {
	extraCapabilities = append(extraCapabilities, api.CapNetHosts, api.CapNetGateway, api.CapNetPeersRouted)
}

// defaultHostsFile is the hosts file of this system.
func defaultHostsFile() string { return "/etc/hosts" }

func checkNetworkHere(cfg *api.NetworkConfig) error {
	if len(cfg.OpenPorts) > 0 {
		return badf("open_ports: the agent of this machine doesn't manage a firewall")
	}
	return nil
}
