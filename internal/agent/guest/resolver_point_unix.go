//go:build !windows

package guest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// How the machine's resolution is pointed at the agent's resolver (.agents/docs/design/agent-resolver.md, "Pointing the machine at it", and the
// measurements of phase 0, R3 to R7). The agent decides from facts in the machine, and writes only what carries its marker:
//
//   - An isolated machine (mode "all": every name comes to the resolver):
//     systemd-resolved is the resolver (/etc/resolv.conf links into its files): a drop-in of resolved.conf.d with DNS=, Domains=<zone> ~.,
//     LLMNR=no, MulticastDNS=no, DNSSEC=no, DNSOverTLS=no, Cache=no, applied with a restart (a reload leaves the Domains= of a deleted file in
//     force, R7). A plain /etc/resolv.conf (a file, or none): a file of ours with one nameserver, `search <zone>` and `options ndots:3`; what was
//     there is kept next to it and put back when the resolver is removed. A link the agent does not know (NetworkManager's): left alone.
//   - A machine that is not isolated (mode "zone": only the zone is routed here): on systemd-resolved 258 or later a delegate file
//     (/etc/systemd/dns-delegate.d/wei.dns-delegate: DNS=, Domains=~wei.internal), which gives an exact split (R6) and is applied with a reload.
//     On resolved 255 to 257 (no delegates) a link of the agent's own, `weidns0` (resolver_link.go): a dummy interface with one /32 address, set up in
//     resolved over D-Bus with the server and ~wei.internal, no default route; an exact split (R5). Where resolved is older, is not the resolver, or
//     the link can't be made (no dummy module, no CAP_NET_ADMIN, a weidns0 that is not ours), nothing is changed in the machine's DNS: the names go to
//     the hosts file instead, and the status says why.
//
// UNPROVEN on any system but those of phase 0's images (Debian 13, Ubuntu 24.04, Fedora 43, Alpine 3.22, Rocky 9): the tests run on files in a
// temporary directory with a fake systemctl.

const (
	// resolverPointMarker is the first line of every file the pointing makes.
	resolverPointMarker = "# Written by the wei agent: this machine's names are answered by the agent's resolver. It goes when the resolver does."
	resolverDropInName  = "wei-resolver.conf"
	resolverDelegate    = "wei.dns-delegate"
	delegateMinSystemd  = 258
	// resolvConfOrigLink is kept next to resolv.conf when the agent replaced a link: where it pointed.
	resolvConfOrigLink = ".wei-orig-link"
)

type unixPointer struct {
	conf, dropInDir, delegateDir string
	hasSystemd                   func() bool
	systemctl                    func(args ...string) string
	resolvedActive               func() bool
	systemdVersion               func() int
	// routableLink says whether the machine has a link, besides the loopback, that is up and has an address (nil: yes). systemd-resolved
	// does not use the servers of its global scope without one ("network is down", SERVFAIL, found on a real machine with no card: `alone`),
	// so a machine with none has its resolv.conf taken over as a file.
	routableLink func() bool
	// link is the agent's own link for resolved 255 to 257 (nil: the system can't make one).
	link zoneLinker
	// NetworkManager and dhcpcd (resolver_netmgr_unix.go): where NetworkManager reads its drop-ins ("": not looked for), whether it runs, and how it is told
	// to read them again; where dhcpcd's file is, whether dhcpcd is on the machine, and how it is told to read it again.
	nmDir        string
	nmActive     func() bool
	nmReloadFn   func()
	dhcpcdConf   string
	dhcpcdHere   func() bool
	dhcpcdRebind func()
}

func init() { extraCapabilities = append(extraCapabilities, api.CapResolver) }

func newResolverPointer() resolverPointer {
	p := &unixPointer{conf: "/etc/resolv.conf", dropInDir: "/etc/systemd/resolved.conf.d", delegateDir: "/etc/systemd/dns-delegate.d"}
	p.hasSystemd = func() bool { return detectInit() == "systemd" }
	p.systemctl = func(args ...string) string {
		out, _ := runCmd(context.Background(), 20*time.Second, "systemctl", args...)
		return out
	}
	p.resolvedActive = func() bool {
		if !p.hasSystemd() {
			return false
		}
		if st, err := os.Stat("/run/systemd/resolve"); err != nil || !st.IsDir() {
			return false
		}
		return strings.TrimSpace(p.systemctl("is-active", resolvedService)) == "active"
	}
	p.routableLink = routableLink
	p.link = newZoneLinker()
	p.nmDir = nmConfigDir
	p.nmActive = func() bool {
		return p.hasSystemd() && strings.TrimSpace(p.systemctl("is-active", "NetworkManager")) == "active"
	}
	// A reload reads the drop-ins again (SIGHUP); a restart would also drop the machine's connections for a moment.
	p.nmReloadFn = func() { p.systemctl("reload", "NetworkManager") }
	p.dhcpcdConf = "/etc/dhcpcd.conf"
	p.dhcpcdHere = func() bool {
		for _, f := range []string{"/sbin/dhcpcd", "/usr/sbin/dhcpcd", "/usr/bin/dhcpcd", "/usr/lib/dhcpcd/dhcpcd"} {
			if st, err := os.Stat(f); err == nil && !st.IsDir() {
				return true
			}
		}
		return false
	}
	// -n makes a running dhcpcd read its configuration again and rebind; it says so and does nothing when dhcpcd is not running.
	p.dhcpcdRebind = func() { _, _ = runCmd(context.Background(), 20*time.Second, "dhcpcd", "-n") }
	p.systemdVersion = func() int {
		f := strings.Fields(p.systemctl("--version"))
		if len(f) >= 2 && f[0] == "systemd" {
			n, _ := strconv.Atoi(f[1])
			return n
		}
		return 0
	}
	return p
}

// rootedPointer is a pointer on files under root with no systemd (the fake guest of the scenarios, whose files are not the system's).
func rootedPointer(root string) resolverPointer {
	if root == "" {
		return nil
	}
	return &unixPointer{
		conf: filepath.Join(root, "etc", "resolv.conf"), dropInDir: filepath.Join(root, "etc", "systemd", "resolved.conf.d"),
		delegateDir: filepath.Join(root, "etc", "systemd", "dns-delegate.d"),
		hasSystemd:  func() bool { return false }, systemctl: func(...string) string { return "" },
		resolvedActive: func() bool { return false }, systemdVersion: func() int { return 0 },
	}
}

func (p *unixPointer) resolvConf() string { return p.conf }

// keepIn is told where the agent keeps its state: the link keeps its note of a link being made there.
func (p *unixPointer) keepIn(dir string) {
	if z, ok := p.link.(*zoneLink); ok {
		z.intent = filepath.Join(dir, "resolver-link.pending")
	}
}

func (p *unixPointer) dropInPath() string   { return filepath.Join(p.dropInDir, resolverDropInName) }
func (p *unixPointer) delegatePath() string { return filepath.Join(p.delegateDir, resolverDelegate) }

// wantedDropIn is the drop-in of an isolated machine under systemd-resolved: every name is routed to the resolver (and the zone is a search
// domain when the machine is to have `web` mean `web.<zone>`), and nothing else may answer or be asked.
func wantedPointDropIn(c api.ResolverConfig) string {
	domains := "~."
	if c.Search {
		domains = c.Zone + " ~."
	}
	return resolverPointMarker + "\n[Resolve]\nDNS=" + c.Listen + "\nDomains=" + domains + "\nLLMNR=no\nMulticastDNS=no\nDNSSEC=no\nDNSOverTLS=no\nCache=no\n"
}

// wantedDelegate is the delegate file of a machine that is not isolated: only the names of wei.internal come to the resolver.
func wantedDelegate(c api.ResolverConfig) string {
	return resolverPointMarker + "\n[Delegate]\nDNS=" + c.Listen + "\nDomains=~" + api.ResolverRoute + "\n"
}

// wantedPointResolvConf is the file of an isolated machine on a plain resolv.conf.
func wantedPointResolvConf(c api.ResolverConfig) string {
	s := resolverPointMarker + "\nnameserver " + c.Listen + "\n"
	if c.Search {
		// `web` is web.<zone>, and a name with one dot (api.web) goes through the search list before it is tried as it is: without ndots:3
		// glibc asks for the absolute name first and musl never finds it (R10).
		s += "search " + c.Zone + "\noptions ndots:3\n"
	}
	return s
}

func (p *unixPointer) point(c api.ResolverConfig) pointOutcome {
	var o pointOutcome
	warn := func(err error) {
		if err != nil {
			o.warnings = append(o.warnings, err.Error())
		}
	}
	// changed says that the agent had to write a file of the machine's resolution (for a machine that was pointed already, that is a displacement).
	changed := func(ch bool, what string) bool {
		if ch {
			o.changed = append(o.changed, what)
		}
		return ch
	}
	info, lerr := os.Lstat(p.conf)
	isLink := lerr == nil && info.Mode()&fs.ModeSymlink != 0
	viaResolved := isLink && resolvedLink(p.conf)

	if c.Mode == api.ResolverModeAll {
		// A delegate file or a link of an earlier mode goes.
		if ch, err := p.removeMarked(p.delegatePath()); err != nil {
			warn(err)
		} else if changed(ch, p.delegatePath()) {
			p.restart()
		}
		warn(p.dropLink())
		switch {
		case viaResolved && p.routableLink != nil && !p.routableLink():
			// systemd-resolved would answer every lookup of this machine with SERVFAIL ("network is down": it has no link to be online on), so the
			// link to its stub is replaced by a file of ours; the link's target is kept, to be put back.
			if ch, err := p.removeMarked(p.dropInPath()); err != nil {
				warn(err)
			} else if changed(ch, p.dropInPath()) {
				p.restart()
			}
			if err := p.takeOverLink(c); err != nil {
				warn(err)
				o.pointed = api.ResolverPointedNone
				return o
			}
			changed(true, p.conf)
			o.pointed = api.ResolverPointedFile
			o.coverage = append(o.coverage, api.EgressCACoverage{Target: "systemd-resolved", State: api.CoverageNot,
				Detail: "this machine has no network link, and resolved does not use its servers without one: the agent replaced the link " + p.conf + " with a file; programs that ask resolved's own stub (127.0.0.53) get no answer"})
		case viaResolved:
			p.dropNetworkPrograms(&o, warn)
			if ch, err := p.restoreResolvConf(); err != nil {
				warn(err)
			} else {
				changed(ch, p.conf)
			}
			ch, err := p.writeMarked(p.dropInPath(), wantedPointDropIn(c))
			warn(err)
			if err != nil {
				o.pointed = api.ResolverPointedNone
				return o
			}
			if changed(ch, p.dropInPath()) {
				p.restart()
			}
			o.pointed = api.ResolverPointedResolved
			o.coverage = append(o.coverage, api.EgressCACoverage{Target: "systemd-resolved", State: api.CoverageCovered,
				Detail: "every name is routed to the resolver by " + p.dropInPath() + "; LLMNR and multicast DNS are off"})
		case isLink:
			if ch, err := p.removeMarked(p.dropInPath()); err != nil {
				warn(err)
			} else if changed(ch, p.dropInPath()) {
				p.restart()
			}
			target, _ := os.Readlink(p.conf)
			if nmLink(target) && p.nmManaged() {
				// NetworkManager's own file (R20): it is told to leave resolv.conf alone, and the link is replaced by a file of ours, which keeps where
				// the link pointed.
				if _, err := p.takeNM(); err != nil {
					warn(err)
					o.pointed = api.ResolverPointedNone
					return o
				}
				if err := p.takeOverLink(c); err != nil {
					warn(err)
					o.pointed = api.ResolverPointedNone
					return o
				}
				changed(true, p.conf)
				o.pointed = api.ResolverPointedFile
				o.coverage = append(o.coverage, p.nmCoverage())
				break
			}
			o.pointed = api.ResolverPointedNone
			o.warnings = append(o.warnings, fmt.Sprintf("%s is a link the agent does not know (%s): the machine's DNS was not changed", p.conf, target))
			o.coverage = append(o.coverage, api.EgressCACoverage{Target: "The machine's network manager", State: api.CoverageNot,
				Detail: "resolv.conf is a link to " + target + ", which the agent does not take over; the machine has the names in /etc/hosts but no DNS for other names"})
		default:
			// What would rewrite the file is told first, so that nothing is written over the agent's file in the moment between.
			nm := p.nmManaged()
			if nm {
				if ch, err := p.takeNM(); err != nil {
					warn(err)
					nm = false
				} else {
					changed(ch, p.nmDropInPath())
				}
			} else if ch, err := p.dropNM(); err != nil {
				warn(err)
			} else {
				changed(ch, p.nmDropInPath())
			}
			dh := p.dhcpcdWanted()
			if dh {
				if ch, err := p.takeDhcpcd(); err != nil {
					warn(err)
					dh = false
				} else {
					changed(ch, p.dhcpcdConf)
				}
			} else if ch, err := p.dropDhcpcd(); err != nil {
				warn(err)
			} else {
				changed(ch, p.dhcpcdConf)
			}
			ch, err := p.writeResolvConf(c)
			if err != nil {
				warn(err)
				o.pointed = api.ResolverPointedNone
				return o
			}
			changed(ch, p.conf)
			o.pointed = api.ResolverPointedFile
			if nm {
				o.coverage = append(o.coverage, p.nmCoverage())
			}
			if dh {
				o.coverage = append(o.coverage, api.EgressCACoverage{Target: "dhcpcd", State: api.CoverageCovered,
					Detail: "dhcpcd is told `nohook resolv.conf` by a block at the start of " + p.dhcpcdConf + ", so a lease does not rewrite the file"})
			}
			if p.resolvedActive() {
				// resolved runs although the library does not use it: programs that ask it get the same answers.
				if ch, err := p.writeMarked(p.dropInPath(), wantedPointDropIn(c)); err != nil {
					warn(err)
				} else if changed(ch, p.dropInPath()) {
					p.restart()
				}
			} else if ch, err := p.removeMarked(p.dropInPath()); err != nil {
				warn(err)
			} else if changed(ch, p.dropInPath()) {
				p.restart()
			}
		}
		return o
	}

	// A machine that is not isolated: only the zone is routed, and what the machine had stays.
	p.dropNetworkPrograms(&o, warn)
	if ch, err := p.removeMarked(p.dropInPath()); err != nil {
		warn(err)
	} else if ch {
		p.restart()
	}
	if !isLink {
		if _, err := p.restoreResolvConf(); err != nil {
			warn(err)
		}
	}
	o.pointed = api.ResolverPointedNone
	switch ver := p.systemdVersion(); {
	case viaResolved && ver >= delegateMinSystemd:
		warn(p.dropLink())
		ch, err := p.writeMarked(p.delegatePath(), wantedDelegate(c))
		warn(err)
		if err != nil {
			return o
		}
		if changed(ch, p.delegatePath()) {
			p.systemctl("reload", resolvedService)
		}
		o.pointed = api.ResolverPointedResolved
		o.coverage = append(o.coverage, api.EgressCACoverage{Target: "systemd-resolved", State: api.CoverageCovered,
			Detail: "only ~" + api.ResolverRoute + " is routed to the resolver, by " + p.delegatePath() + "; every other name goes where it went"})
	case viaResolved && ver >= linkMinSystemd:
		// systemd 255 to 257: no delegates, so the agent's own link (resolver_link.go).
		if ch, err := p.removeMarked(p.delegatePath()); err != nil {
			warn(err)
		} else if ch {
			p.restart()
		}
		var lerr error
		if p.link == nil {
			lerr = errors.New("this system can't make the agent's link for resolved (it needs Linux)")
		} else {
			lerr = p.link.ensure(c)
		}
		if lerr != nil {
			// the warning is what the person's status shows as the reason, so it is short; the coverage line says what follows
			o.warnings = append(o.warnings, fmt.Sprintf("the agent's link %s could not be made: %v", resolverLinkName, lerr))
			o.coverage = append(o.coverage, api.EgressCACoverage{Target: "systemd-resolved", State: api.CoverageNot,
				Detail: fmt.Sprintf("systemd %d has no DNS delegates (258 and later have) and the agent's link %s could not be made (%v): the names of the machines are in /etc/hosts, without aliases and subdomains", ver, resolverLinkName, lerr)})
			return o
		}
		o.pointed = api.ResolverPointedResolved
		o.coverage = append(o.coverage, api.EgressCACoverage{Target: "systemd-resolved", State: api.CoverageCovered,
			Detail: "only ~" + api.ResolverRoute + " is routed to the resolver, through the interface " + resolverLinkName + " (a dummy link with the address " + resolverLinkAddr + " that the agent made; it shows in `ip link`); every other name goes where it went"})
	case viaResolved:
		warn(p.dropLink())
		if ch, err := p.removeMarked(p.delegatePath()); err != nil {
			warn(err)
		} else if ch {
			p.restart()
		}
		o.coverage = append(o.coverage, api.EgressCACoverage{Target: "systemd-resolved", State: api.CoverageNot,
			Detail: fmt.Sprintf("systemd %d is older than 255, which is the oldest the agent's link was measured on (258 and later have DNS delegates): the names of the machines are in /etc/hosts, without aliases and subdomains", ver)})
	default:
		warn(p.dropLink())
		if ch, err := p.removeMarked(p.delegatePath()); err != nil {
			warn(err)
		} else if ch {
			p.restart()
		}
		o.coverage = append(o.coverage, api.EgressCACoverage{Target: "The machine's own DNS", State: api.CoverageNot,
			Detail: "this machine does not resolve through systemd-resolved, so the agent leaves its DNS alone and writes the names of the machines in /etc/hosts, without aliases and subdomains"})
	}
	return o
}

func (p *unixPointer) unpoint() []string {
	var warns []string
	if err := p.dropLink(); err != nil {
		warns = append(warns, err.Error())
	}
	for _, f := range []string{p.dropInPath(), p.delegatePath()} {
		if ch, err := p.removeMarked(f); err != nil {
			warns = append(warns, err.Error())
		} else if ch {
			p.restart()
		}
	}
	if info, err := os.Lstat(p.conf); err != nil || info.Mode()&fs.ModeSymlink == 0 {
		if _, err := p.restoreResolvConf(); err != nil {
			warns = append(warns, err.Error())
		}
	}
	// The file is back as it was before the programs that rewrite it are let loose again (they may write it at once).
	var o pointOutcome
	p.dropNetworkPrograms(&o, func(err error) {
		if err != nil {
			warns = append(warns, err.Error())
		}
	})
	return warns
}

// dropNetworkPrograms takes away what the agent told NetworkManager and dhcpcd, when it is the agent's.
func (p *unixPointer) dropNetworkPrograms(o *pointOutcome, warn func(error)) {
	for _, f := range []struct {
		do   func() (bool, error)
		what string
	}{{p.dropNM, p.nmDropInPath()}, {p.dropDhcpcd, p.dhcpcdConf}} {
		ch, err := f.do()
		warn(err)
		if ch {
			o.changed = append(o.changed, f.what)
		}
	}
}

// nmCoverage is the coverage line of a machine whose NetworkManager was told to leave resolv.conf alone.
func (p *unixPointer) nmCoverage() api.EgressCACoverage {
	return api.EgressCACoverage{Target: "NetworkManager", State: api.CoverageCovered,
		Detail: "NetworkManager is told dns=none by " + p.nmDropInPath() + ", so it writes no resolv.conf; the agent's file stays"}
}

// dropLink takes the agent's link away when it is there and ours (a link of that name that is not ours stays).
func (p *unixPointer) dropLink() error {
	if p.link == nil {
		return nil
	}
	_, err := p.link.remove()
	return err
}

// restart has systemd-resolved read its files again (a restart, never a reload: a reload leaves the settings of a file that was deleted in force).
func (p *unixPointer) restart() {
	if p.hasSystemd == nil || !p.hasSystemd() || p.systemctl == nil {
		return
	}
	p.systemctl("restart", resolvedService)
}

// revive restarts systemd-resolved again, for a machine whose files are in place and whose resolution does not reach the resolver.
func (p *unixPointer) revive() { p.restart() }

// writeMarked writes a file that carries the marker, and says whether it changed. A file of that name that is not ours is left as it is.
func (p *unixPointer) writeMarked(path, want string) (bool, error) {
	cur, err := os.ReadFile(path)
	switch {
	case err == nil && string(cur) == want:
		return false, nil
	case err == nil && !strings.HasPrefix(string(cur), resolverPointMarker):
		return false, fmt.Errorf("%s is not the agent's: left as it is", path)
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	if err := writeFileAtomic(path, []byte(want), 0o644); err != nil {
		return false, err
	}
	return true, nil
}

// removeMarked removes a file when it is ours.
func (p *unixPointer) removeMarked(path string) (bool, error) {
	cur, err := os.ReadFile(path)
	if err != nil || !strings.HasPrefix(string(cur), resolverPointMarker) {
		return false, nil
	}
	if err := os.Remove(path); err != nil {
		return false, err
	}
	return true, nil
}

// writeResolvConf replaces a resolv.conf that is a file (or none) by ours; the first time, what was there is kept next to it. A file that the
// network configuration's own resolver code wrote (the transparent way out's, its marker is resolverMarker) is replaced without being kept: the copy
// of what the machine had is already there.
func (p *unixPointer) writeResolvConf(c api.ResolverConfig) (bool, error) {
	want := wantedPointResolvConf(c)
	cur, err := os.ReadFile(p.conf)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if exists && string(cur) == want {
		return false, nil
	}
	if exists && !strings.HasPrefix(string(cur), resolverPointMarker) && !strings.HasPrefix(string(cur), resolverMarker) {
		if err := writeFileAtomic(p.conf+resolvConfOrig, cur, 0o644); err != nil {
			return false, fmt.Errorf("keep the former %s: %w", p.conf, err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(p.conf), 0o755); err != nil {
		return false, err
	}
	if err := writeFileAtomic(p.conf, []byte(want), 0o644); err != nil {
		return false, err
	}
	return true, nil
}

// takeOverLink replaces a resolv.conf that links into systemd-resolved's files by a file of ours, keeping where the link pointed.
func (p *unixPointer) takeOverLink(c api.ResolverConfig) error {
	target, err := os.Readlink(p.conf)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(p.conf+resolvConfOrigLink, []byte(target+"\n"), 0o644); err != nil {
		return fmt.Errorf("keep where %s pointed: %w", p.conf, err)
	}
	if err := os.Remove(p.conf); err != nil {
		return err
	}
	return writeFileAtomic(p.conf, []byte(wantedPointResolvConf(c)), 0o644)
}

// routableLink is the real machine's: some interface besides the loopback is up and has an address that is not an IPv6 link-local one.
func routableLink() bool {
	ifs, err := net.Interfaces()
	if err != nil {
		return true // can't tell: leave resolved to it
	}
	for _, i := range ifs {
		if i.Flags&net.FlagLoopback != 0 || i.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && !ipn.IP.IsLinkLocalUnicast() {
				return true
			}
		}
	}
	return false
}

// restoreResolvConf puts the former resolv.conf back when the file is ours, byte for byte (or the link that was replaced), or removes it when
// there was none.
func (p *unixPointer) restoreResolvConf() (bool, error) {
	cur, err := os.ReadFile(p.conf)
	if err != nil || !strings.HasPrefix(string(cur), resolverPointMarker) {
		return false, nil
	}
	if t, lerr := os.ReadFile(p.conf + resolvConfOrigLink); lerr == nil {
		if err := os.Remove(p.conf); err != nil {
			return false, err
		}
		if err := os.Symlink(strings.TrimSpace(string(t)), p.conf); err != nil {
			return false, err
		}
		// A file that something else wrote over ours (a DHCP client) was kept next to it as the machine's: the link is what the machine had.
		if err := os.Remove(p.conf + resolvConfOrig); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return true, err
		}
		return true, os.Remove(p.conf + resolvConfOrigLink)
	}
	orig, oerr := os.ReadFile(p.conf + resolvConfOrig)
	switch {
	case oerr == nil:
		if err := writeFileAtomic(p.conf, orig, 0o644); err != nil {
			return false, err
		}
		if err := os.Remove(p.conf + resolvConfOrig); err != nil {
			return true, err
		}
	case errors.Is(oerr, fs.ErrNotExist):
		if err := os.Remove(p.conf); err != nil {
			if werr := os.WriteFile(p.conf, nil, 0o644); werr != nil {
				return false, err
			}
		}
	default:
		return false, oerr
	}
	return true, nil
}
