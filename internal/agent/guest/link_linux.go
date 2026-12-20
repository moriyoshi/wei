//go:build linux

package guest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/netframe"
)

// linkManager owns the machine's link interface. The interface is a TUN device
// that this process holds open and did not make persistent, so the kernel
// removes it, with its addresses and routes, when the process ends for any
// reason; a new agent makes it again from the saved configuration.
type linkManager struct {
	path string
	log  *log.Logger

	mu    sync.Mutex
	cfg   *api.LinkConfig
	tun   *os.File
	idx   int
	att   *linkAttach
	dns   linkDNS
	warns []string
	gen   uint64

	toHostPkts, toHostBytes, fromHostPkts, fromHostBytes, unreach, dropped atomic.Uint64
	ratemu                                                                 sync.Mutex
	rateStart                                                              time.Time
	rateN                                                                  int
}

func newLinkManager(stateDir string, lg *log.Logger) *linkManager {
	return &linkManager{path: filepath.Join(stateDir, "link.json"), log: lg}
}

// ---- the interface ----

const tunPath = "/dev/net/tun"

func openTun(name string) (*os.File, error) {
	fd, err := unix.Open(tunPath, unix.O_RDWR|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		switch {
		case errors.Is(err, unix.ENOENT):
			return nil, errLinkUnsupported{"this machine has no " + tunPath + ": the device is not there (in a container it has to be passed in by the container's configuration)"}
		case errors.Is(err, unix.EACCES), errors.Is(err, unix.EPERM):
			return nil, errLinkUnsupported{"this machine may not open " + tunPath + " (" + err.Error() + "): the container's device rules do not allow it"}
		case errors.Is(err, unix.ENODEV):
			return nil, errLinkUnsupported{"the tun driver is not in this machine's kernel"}
		}
		return nil, fmt.Errorf("open %s: %w", tunPath, err)
	}
	ifr, err := unix.NewIfreq(name)
	if err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	// IFF_TUN_EXCL: fail if an interface of this name exists, so that we never
	// attach to one we did not make.
	ifr.SetUint16(unix.IFF_TUN | unix.IFF_NO_PI | unix.IFF_TUN_EXCL)
	if err := unix.IoctlIfreq(fd, unix.TUNSETIFF, ifr); err != nil {
		_ = unix.Close(fd)
		switch {
		case errors.Is(err, unix.EBUSY):
			return nil, errLinkUnsupported{"an interface named " + name + " exists that this agent did not make; it is left alone"}
		case errors.Is(err, unix.EPERM):
			return nil, errLinkUnsupported{"this machine may not make network interfaces (no CAP_NET_ADMIN)"}
		case errors.Is(err, unix.ENODEV):
			return nil, errLinkUnsupported{"the tun driver is not in this machine's kernel"}
		}
		return nil, fmt.Errorf("make interface %s: %w", name, err)
	}
	// The interface is the agent's: its owner is root, so that a user of the machine
	// who may open /dev/net/tun (it is 0666 in a container) is refused by the kernel
	// even if our other defences (exclusive, not persistent, one queue) were not there.
	if err := unix.IoctlSetInt(fd, unix.TUNSETOWNER, 0); err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("set the owner of %s: %w", name, err)
	}
	return os.NewFile(uintptr(fd), tunPath), nil
}

// preflight refuses what would clash with something that is not ours. own is
// the index of our interface (0 if there is none yet).
func preflight(own int) error {
	for _, p := range []string{"/run/tailscale/tailscaled.sock", "/var/run/tailscale/tailscaled.sock"} {
		if _, err := os.Stat(p); err == nil {
			return errLinkUnsupported{"this machine already runs Tailscale (" + p + " exists): the two would share one range of addresses"}
		}
	}
	if procs, _ := os.ReadDir("/proc"); procs != nil {
		for _, e := range procs {
			if e.Name() == "" || e.Name()[0] < '0' || e.Name()[0] > '9' {
				continue
			}
			if b, err := os.ReadFile("/proc/" + e.Name() + "/comm"); err == nil && strings.TrimSpace(string(b)) == "tailscaled" {
				return errLinkUnsupported{"this machine already runs Tailscale (process tailscaled)"}
			}
		}
	}
	links, err := netlink.LinkList()
	if err != nil {
		return fmt.Errorf("listing interfaces: %w", err)
	}
	for _, l := range links {
		at := l.Attrs()
		if at.Index == own {
			continue
		}
		if at.Name == api.LinkInterface {
			return errLinkUnsupported{"an interface named " + api.LinkInterface + " exists that this agent did not make; it is left alone"}
		}
		if strings.HasPrefix(at.Name, "tailscale") {
			return errLinkUnsupported{"this machine already runs Tailscale (interface " + at.Name + ")"}
		}
		addrs, _ := netlink.AddrList(l, netlink.FAMILY_ALL)
		for _, a := range addrs {
			if ip, ok := netip.AddrFromSlice(a.IP); ok {
				ip = ip.Unmap()
				if netframe.TailnetV4.Contains(ip) || netframe.TailnetV6.Contains(ip) {
					return errLinkUnsupported{fmt.Sprintf("interface %s has the address %s, which is in the network's range (%s or %s)", at.Name, ip, netframe.TailnetV4, netframe.TailnetV6)}
				}
			}
		}
	}
	routes, err := netlink.RouteListFiltered(netlink.FAMILY_ALL, &netlink.Route{Table: unix.RT_TABLE_UNSPEC}, netlink.RT_FILTER_TABLE)
	if err != nil {
		return fmt.Errorf("listing routes: %w", err)
	}
	for _, r := range routes {
		if r.Dst == nil || r.LinkIndex == own && own != 0 {
			continue
		}
		dst, ok := netip.AddrFromSlice(r.Dst.IP)
		if !ok {
			continue
		}
		ones, _ := r.Dst.Mask.Size()
		pfx := netip.PrefixFrom(dst.Unmap(), ones)
		if ones == 0 || r.Table == unix.RT_TABLE_LOCAL {
			continue // the default route is what a more specific one overrides
		}
		for _, rng := range []netip.Prefix{netframe.TailnetV4, netframe.TailnetV6} {
			if pfx.Overlaps(rng) {
				return errLinkUnsupported{fmt.Sprintf("a route to %s exists (table %d) and overlaps the network's range %s", pfx, r.Table, rng)}
			}
		}
	}
	return nil
}

func ipv6Available() bool {
	b, err := os.ReadFile("/proc/sys/net/ipv6/conf/all/disable_ipv6")
	if err != nil {
		return false // no IPv6 in this kernel
	}
	return strings.TrimSpace(string(b)) != "1"
}

// ---- configuration ----

func (m *linkManager) enabled() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cfg != nil
}

// set makes the interface as asked, or changes it to be so.
func (m *linkManager) set(c api.LinkConfig) (*api.LinkStatus, error) {
	cfg, err := ValidateLinkConfig(c)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.applyLocked(cfg); err != nil {
		return nil, err
	}
	if err := writeJSONFile(m.path, &cfg, 0o600); err != nil {
		m.warns = append(m.warns, "link configuration not saved: "+err.Error())
	}
	return m.statusLocked(), nil
}

// applyLocked makes the interface and its settings match cfg.
func (m *linkManager) applyLocked(cfg api.LinkConfig) error {
	v6 := ipv6Available()
	var want []netip.Addr
	var warns []string
	for _, s := range cfg.Addrs {
		a := netip.MustParseAddr(s)
		if a.Is6() && !v6 {
			warns = append(warns, "IPv6 is not available in this machine: the IPv6 address "+s+" is not set")
			continue
		}
		want = append(want, a)
	}
	if len(want) == 0 {
		return errLinkUnsupported{"none of the addresses can be used in this machine"}
	}
	if m.tun == nil {
		if err := preflight(0); err != nil {
			return err
		}
		f, err := openTun(api.LinkInterface)
		if err != nil {
			return err
		}
		l, err := netlink.LinkByName(api.LinkInterface)
		if err != nil {
			f.Close()
			return fmt.Errorf("the new interface: %w", err)
		}
		m.tun, m.idx = f, l.Attrs().Index
		m.gen++
		go m.readTun(f, m.gen)
	}
	l, err := netlink.LinkByIndex(m.idx)
	if err != nil {
		m.dropTunLocked()
		return fmt.Errorf("our interface: %w", err)
	}
	if err := m.configureLocked(l, cfg, want); err != nil {
		m.dropTunLocked()
		return err
	}
	m.cfg = &cfg
	m.warns = warns
	m.dns.apply(m, cfg.DNS)
	return nil
}

func (m *linkManager) configureLocked(l netlink.Link, cfg api.LinkConfig, want []netip.Addr) error {
	if l.Attrs().MTU != cfg.MTU {
		if err := netlink.LinkSetMTU(l, cfg.MTU); err != nil {
			return fmt.Errorf("mtu: %w", err)
		}
	}
	_ = netlink.LinkSetTxQLen(l, 256)
	// Addresses: ours exactly; one that isn't wanted any more goes (they are
	// all ones that this process put there, on an interface that is ours).
	have, _ := netlink.AddrList(l, netlink.FAMILY_ALL)
	for _, a := range have {
		ip, _ := netip.AddrFromSlice(a.IP)
		ip = ip.Unmap()
		if ip.Is6() && ip.IsLinkLocalUnicast() {
			continue // the kernel's own
		}
		if !slices.Contains(want, ip) {
			_ = netlink.AddrDel(l, &a)
		}
	}
	for _, ip := range want {
		bits := 32
		if ip.Is6() {
			bits = 128
		}
		a := &netlink.Addr{IPNet: &net.IPNet{IP: ip.AsSlice(), Mask: net.CIDRMask(bits, bits)}, Flags: unix.IFA_F_NODAD}
		if err := netlink.AddrReplace(l, a); err != nil {
			return fmt.Errorf("address %s: %w", ip, err)
		}
	}
	if err := netlink.LinkSetUp(l); err != nil {
		return fmt.Errorf("bring the interface up: %w", err)
	}
	// Routes: the network's own ranges, one per family that has an address.
	for _, ip := range want {
		rng := netframe.TailnetV4
		if ip.Is6() {
			rng = netframe.TailnetV6
		}
		_, dst, _ := net.ParseCIDR(rng.String())
		r := &netlink.Route{LinkIndex: l.Attrs().Index, Dst: dst, Src: ip.AsSlice(), Scope: netlink.SCOPE_LINK}
		if ip.Is6() {
			r.Scope = netlink.SCOPE_UNIVERSE
		}
		if err := netlink.RouteReplace(r); err != nil {
			return fmt.Errorf("route %s: %w", rng, err)
		}
	}
	return nil
}

// dropTunLocked closes the interface: the kernel removes it with its
// addresses and routes.
func (m *linkManager) dropTunLocked() {
	m.dns.revert(m)
	if m.att != nil {
		m.att.close()
		m.att = nil
	}
	if m.tun != nil {
		m.tun.Close()
		m.tun, m.idx = nil, 0
	}
	m.gen++
	m.cfg = nil
}

// remove takes the interface away and forgets the configuration.
func (m *linkManager) remove() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dropTunLocked()
	m.warns = nil
	if err := os.Remove(m.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// restore makes the interface again after the agent started (a reboot, an
// upgrade). An interface of ours that the old agent has not yet let go of is
// waited for a moment.
func (m *linkManager) restore() {
	b, err := os.ReadFile(m.path)
	if err != nil {
		return
	}
	var cfg api.LinkConfig
	if json.Unmarshal(b, &cfg) != nil {
		m.log.Printf("link: saved configuration unreadable, ignoring it")
		return
	}
	cfg, err = ValidateLinkConfig(cfg)
	if err != nil {
		m.log.Printf("link: saved configuration refused: %v", err)
		return
	}
	for try := 0; ; try++ {
		m.mu.Lock()
		err = m.applyLocked(cfg)
		m.mu.Unlock()
		if err == nil {
			m.log.Printf("link: %s is back (%s)", api.LinkInterface, strings.Join(cfg.Addrs, ", "))
			return
		}
		if try >= 10 {
			m.log.Printf("link: could not make the interface again: %v", err)
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// close ends the interface when the agent stops; the configuration stays.
func (m *linkManager) close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dropTunLocked()
}

func (m *linkManager) status() *api.LinkStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.statusLocked()
}

func (m *linkManager) statusLocked() *api.LinkStatus {
	st := &api.LinkStatus{
		ToHostPackets: m.toHostPkts.Load(), ToHostBytes: m.toHostBytes.Load(),
		FromHostPackets: m.fromHostPkts.Load(), FromHostBytes: m.fromHostBytes.Load(),
		Unreachable: m.unreach.Load(), Dropped: m.dropped.Load(), Warnings: slices.Clone(m.warns),
	}
	if m.cfg == nil {
		return st
	}
	st.Enabled, st.Name, st.MTU = true, api.LinkInterface, m.cfg.MTU
	st.Addrs = slices.Clone(m.cfg.Addrs)
	st.Attached = m.att != nil
	for _, a := range m.cfg.Addrs {
		if netip.MustParseAddr(a).Is4() {
			st.Routes = append(st.Routes, netframe.TailnetV4.String())
		} else {
			st.Routes = append(st.Routes, netframe.TailnetV6.String())
		}
	}
	st.DNS = m.dns.state()
	return st
}

// ---- packets ----

// linkAttach is the host's end of the packets.
type linkAttach struct {
	conn net.Conn
	out  chan []byte
	done chan struct{}
	once sync.Once
}

func (a *linkAttach) close() {
	a.once.Do(func() {
		close(a.done)
		a.conn.Close()
	})
}

// attach carries the frames over conn until it ends. A newer attach replaces
// this one (the host reconnects before it has noticed that the old one died).
func (m *linkManager) attach(conn net.Conn) {
	a := &linkAttach{conn: conn, out: make(chan []byte, 128), done: make(chan struct{})}
	m.mu.Lock()
	if m.cfg == nil || m.tun == nil {
		m.mu.Unlock()
		conn.Close()
		return
	}
	old := m.att
	m.att = a
	tun, cfg, gen := m.tun, *m.cfg, m.gen
	m.mu.Unlock()
	if old != nil {
		old.close()
	}
	go m.writeFrames(a)
	m.readFrames(a, tun, cfg)
	a.close()
	m.mu.Lock()
	if m.att == a && m.gen == gen {
		m.att = nil
	}
	m.mu.Unlock()
}

// readFrames writes the host's packets to the interface. They are checked as
// the guest would check a packet from a network it does not trust: whole,
// addressed to this machine's address on the link, no longer than the MTU.
func (m *linkManager) readFrames(a *linkAttach, tun *os.File, cfg api.LinkConfig) {
	own := map[netip.Addr]bool{}
	for _, s := range cfg.Addrs {
		own[netip.MustParseAddr(s)] = true
	}
	fr := netframe.NewReader(a.conn)
	buf := make([]byte, netframe.MaxFrame)
	for {
		n, err := fr.Next(buf)
		if errors.Is(err, netframe.ErrTooLong) {
			m.dropped.Add(1)
			continue
		}
		if err != nil {
			return
		}
		p, err := netframe.Parse(buf[:n])
		if err != nil || p.Len > cfg.MTU || !own[p.Dst] {
			m.dropped.Add(1)
			continue
		}
		m.fromHostPkts.Add(1)
		m.fromHostBytes.Add(uint64(p.Len))
		if _, err := tun.Write(buf[:p.Len]); err != nil {
			if errors.Is(err, os.ErrClosed) {
				return
			}
			m.dropped.Add(1) // the interface's queue is full or it went down: a link that drops
		}
	}
}

// writeFrames sends what the interface produced to the host, in as few
// writes as it can. A write that makes no progress for long ends the attach:
// the machine then answers "unreachable" instead of waiting on a host that is
// not there.
func (m *linkManager) writeFrames(a *linkAttach) {
	defer a.close()
	out := make([]byte, 0, 32<<10)
	for {
		var pkt []byte
		select {
		case pkt = <-a.out:
		case <-a.done:
			return
		}
		out = netframe.AppendFrame(out[:0], pkt)
		n := 1
		nb := len(pkt)
	more:
		for len(out) < 24<<10 {
			select {
			case pkt = <-a.out:
				out = netframe.AppendFrame(out, pkt)
				n++
				nb += len(pkt)
			default:
				break more
			}
		}
		_ = a.conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
		if _, err := a.conn.Write(out); err != nil {
			return
		}
		m.toHostPkts.Add(uint64(n))
		m.toHostBytes.Add(uint64(nb))
	}
}

// readTun reads what the machine sends into the interface. With the host
// connected it goes to the host; without, the sender is told at once that
// nothing is there.
func (m *linkManager) readTun(f *os.File, gen uint64) {
	buf := make([]byte, 4096)
	for {
		n, err := f.Read(buf)
		if err != nil {
			if errors.Is(err, os.ErrClosed) || errors.Is(err, syscall.EBADFD) || errors.Is(err, syscall.EBADF) {
				return
			}
			if errors.Is(err, syscall.EINTR) || errors.Is(err, syscall.EAGAIN) {
				continue
			}
			m.log.Printf("link: reading the interface: %v", err)
			return
		}
		if n == 0 || n > netframe.MaxFrame {
			continue
		}
		m.mu.Lock()
		a := m.att
		cur := m.gen == gen
		m.mu.Unlock()
		if !cur {
			return
		}
		if a == nil {
			m.answerUnreachable(f, buf[:n])
			continue
		}
		pkt := make([]byte, n)
		copy(pkt, buf[:n])
		select {
		case a.out <- pkt:
		case <-a.done:
		case <-time.After(30 * time.Second):
			a.close() // the host does not take packets: stop waiting for it
		}
	}
}

func (m *linkManager) answerUnreachable(f *os.File, pkt []byte) {
	m.ratemu.Lock()
	now := time.Now()
	if now.Sub(m.rateStart) > time.Second {
		m.rateStart, m.rateN = now, 0
	}
	m.rateN++
	ok := m.rateN <= 200
	m.ratemu.Unlock()
	if !ok {
		return
	}
	if r := netframe.Unreachable(pkt, netframe.NoRoute); r != nil {
		if _, err := f.Write(r); err == nil {
			m.unreach.Add(1)
		}
	}
}

var _ = context.Background
