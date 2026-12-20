//go:build !windows

package guest

import (
	"fmt"
	"net/netip"
	"os"
	"strings"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// The link of the agent's own for systemd-resolved 255 to 257 (.agents/docs/design/agent-resolver.md, "As built: phase 1b"; question 16).
//
// Those versions have no DNS delegates, and a global DNS= sends every name to the server (R4), so the only way to route one domain to the resolver
// and leave all others where they were is a link: resolved's per-link DNS servers and routing domains. `lo` is refused by resolved ("Link lo is
// loopback device", R5) and a link needs an address that is neither loopback nor link-local to have a DNS scope, so the agent makes a dummy
// interface `weidns0` with one /32 address, brings it up, and tells resolved over D-Bus (SetLinkDNS, SetLinkDomains `~wei.internal`, SetLinkDefaultRoute
// off) that its server is the resolver. It is the agent's own and nothing else's:
//
//   - THE MARK is the interface alias (`ip link show weidns0` prints "alias wei-agent resolver link"), which the kernel keeps with the link: no state
//     file to lose. (The kernel ignores an alias in the message that makes a link, found on the podman target, so it is set a moment after, by a
//     second message; the agent writes a small file, resolver-link.pending, in its state directory before it makes the link and removes it once the
//     alias is set, so that a link left half made by a crash in between is adopted at the next start, and only then.)
//     A link named weidns0 that is not a dummy, or has no such alias, is somebody else's: it is never changed, brought up, given an address or deleted,
//     and the machine gets the hosts fallback with the reason.
//   - It is removed with the resolver (and when the machine's mode or its systemd changes so that it is not needed).
//   - The 30 s re-check of the resolver heals it: a deleted link is made again, a link that was brought down or lost its address is repaired, and
//     the settings are told to resolved again when the link is a new one or resolved was restarted (its D-Bus name has a new owner), although R5
//     measured that they survive a restart: a probe that fails is worse than one more call.
//
// UNPROVEN where phase 0 did not measure: a host kernel without the dummy module (the error is turned into the reason, in a test), a machine whose
// network manager takes dummy links, a virtual machine.

const (
	// resolverLinkName is the interface's name, resolverLinkAlias the mark, resolverLinkAddr its one address (198.18.0.0/15 is the range RFC 2544 set
	// aside for benchmarking, which no network routes: the address is never reached, it is only there to give the link a DNS scope).
	resolverLinkName  = "weidns0"
	resolverLinkAlias = "wei-agent resolver link"
	resolverLinkAddr  = "198.18.57.1/32"
	// linkMinSystemd is the oldest systemd of the link (R5 measured 255 and 257); delegateMinSystemd is where delegates make it unneeded.
	linkMinSystemd = 255
)

// linkInfo is what the agent needs to know of an interface.
type linkInfo struct {
	Index int
	Type  string // "dummy", "device", "tun" ...
	Alias string
	Up    bool
	Addrs []netip.Prefix
}

// linkNet is the netlink side of the link (a seam of the tests; resolver_link_linux.go is the real one).
type linkNet interface {
	// byName returns the interface of the name, or nil when there is none.
	byName(name string) (*linkInfo, error)
	addDummy(name string) error
	setAlias(index int, alias string) error
	addAddr(index int, p netip.Prefix) error
	setUp(index int) error
	del(index int) error
	// holder is the name of an interface other than index that has the address ("" if none).
	holder(index int, a netip.Addr) (string, error)
}

// resolvedBus is the D-Bus side (a seam; the real one speaks to systemd-resolved with the agent's own small client).
type resolvedBus interface {
	// owner is the unique bus name that owns resolved's name: a new one means that resolved was restarted.
	owner() (string, error)
	set(index int, c api.LinkDNS) error
	revert(index int) error
}

// zoneLinker is what the pointer uses; nil where the system can't have it.
type zoneLinker interface {
	// ensure makes the link, with its address, up, and its DNS settings in resolved, as c says. The error's text is the reason a person reads.
	ensure(c api.ResolverConfig) error
	// remove takes the link away when it is ours, and says whether it was there.
	remove() (bool, error)
}

type zoneLink struct {
	net linkNet
	bus resolvedBus
	// applied is what resolved was last told, and for which link and which owner of its name.
	applied string
	// intent is the file that says a link is being made (empty: none, in the tests that don't need it).
	intent string
}

func newZoneLink(n linkNet, b resolvedBus) *zoneLink { return &zoneLink{net: n, bus: b} }

// ours says whether the interface is the agent's.
func (i *linkInfo) ours() bool { return i.Type == "dummy" && i.Alias == resolverLinkAlias }

func (z *zoneLink) ensure(c api.ResolverConfig) error {
	addr := netip.MustParsePrefix(resolverLinkAddr)
	info, err := z.net.byName(resolverLinkName)
	if err != nil {
		return fmt.Errorf("look for the interface %s: %w", resolverLinkName, err)
	}
	if info != nil && !info.ours() && z.pristine(info) {
		// the agent was making it when it stopped: the alias is the one thing left to do
		if err := z.net.setAlias(info.Index, resolverLinkAlias); err != nil {
			return fmt.Errorf("mark the interface %s as the agent's: %s", resolverLinkName, linkFailure(err))
		}
		info.Alias = resolverLinkAlias
		z.clearIntent()
	}
	if info != nil && !info.ours() {
		return fmt.Errorf("an interface named %s exists that the agent did not make (it is a %s with %s), so it is left alone", resolverLinkName, describeKind(info.Type), describeAlias(info.Alias))
	}
	if info == nil {
		z.clearIntent()
		if h, err := z.net.holder(0, addr.Addr()); err != nil {
			return fmt.Errorf("look for the address %s: %w", addr.Addr(), err)
		} else if h != "" {
			return fmt.Errorf("the address %s of the agent's link is already the address of the interface %s", addr.Addr(), h)
		}
		if err := z.writeIntent(); err != nil {
			return fmt.Errorf("keep a note that the interface %s is being made: %w", resolverLinkName, err)
		}
		if err := z.net.addDummy(resolverLinkName); err != nil {
			z.clearIntent()
			return fmt.Errorf("make the interface %s: %s", resolverLinkName, linkFailure(err))
		}
		if info, err = z.net.byName(resolverLinkName); err != nil || info == nil {
			return fmt.Errorf("the interface %s was made but can't be found again (%v)", resolverLinkName, err)
		}
		if err := z.net.setAlias(info.Index, resolverLinkAlias); err != nil {
			// not marked, so not ours to leave: it is the one that was just made, and goes
			_ = z.net.del(info.Index)
			z.clearIntent()
			return fmt.Errorf("mark the interface %s as the agent's: %s", resolverLinkName, linkFailure(err))
		}
		info.Alias = resolverLinkAlias
		z.clearIntent()
	}
	has := false
	for _, a := range info.Addrs {
		has = has || a == addr
	}
	if !has {
		if h, err := z.net.holder(info.Index, addr.Addr()); err != nil {
			return fmt.Errorf("look for the address %s: %w", addr.Addr(), err)
		} else if h != "" {
			return fmt.Errorf("the address %s of the agent's link is already the address of the interface %s", addr.Addr(), h)
		}
		if err := z.net.addAddr(info.Index, addr); err != nil {
			return fmt.Errorf("give %s the address %s: %s", resolverLinkName, addr, linkFailure(err))
		}
	}
	if !info.Up {
		if err := z.net.setUp(info.Index); err != nil {
			return fmt.Errorf("bring %s up: %s", resolverLinkName, linkFailure(err))
		}
	}
	want := api.LinkDNS{Server: c.Listen, Domains: []string{"~" + api.ResolverRoute}}
	owner, oerr := z.bus.owner()
	if oerr != nil {
		return fmt.Errorf("systemd-resolved is not reachable on the system bus: %w", oerr)
	}
	key := fmt.Sprintf("%d|%s|%s|%v", info.Index, owner, want.Server, want.Domains)
	if key == z.applied {
		return nil
	}
	z.applied = ""
	if err := z.bus.set(info.Index, want); err != nil {
		return fmt.Errorf("tell systemd-resolved about %s: %w", resolverLinkName, err)
	}
	z.applied = key
	return nil
}

// pristine says whether the interface looks like the one the agent was making when it stopped: a dummy with no alias, down, with no address, and
// a note that the agent was making it.
func (z *zoneLink) pristine(i *linkInfo) bool {
	if z.intent == "" || i.Type != "dummy" || i.Alias != "" || i.Up || len(i.Addrs) != 0 {
		return false
	}
	_, err := os.Stat(z.intent)
	return err == nil
}

func (z *zoneLink) writeIntent() error {
	if z.intent == "" {
		return nil
	}
	return os.WriteFile(z.intent, []byte(resolverLinkName+"\n"), 0o600)
}

func (z *zoneLink) clearIntent() {
	if z.intent != "" {
		_ = os.Remove(z.intent)
	}
}

func (z *zoneLink) remove() (bool, error) {
	z.applied = ""
	z.clearIntent()
	info, err := z.net.byName(resolverLinkName)
	if err != nil {
		return false, fmt.Errorf("look for the interface %s: %w", resolverLinkName, err)
	}
	if info == nil || !info.ours() {
		return false, nil
	}
	// Resolved forgets the settings of a link that goes away; the revert is for a resolved that has not noticed yet, and may fail.
	_ = z.bus.revert(info.Index)
	if err := z.net.del(info.Index); err != nil {
		return false, fmt.Errorf("remove the interface %s: %s", resolverLinkName, linkFailure(err))
	}
	return true, nil
}

func describeKind(t string) string {
	if t == "" {
		return "device"
	}
	return t + " interface"
}

func describeAlias(a string) string {
	if a == "" {
		return "no alias"
	}
	return fmt.Sprintf("the alias %q", clipText(a, 40))
}

func clipText(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// linkFailure turns a system error of making the link into the sentence the status carries; the errors are matched by their text because the netlink
// library and the kernel give errno values that differ in their wrapping.
func linkFailure(err error) string {
	switch {
	case err == nil:
		return ""
	case strings.Contains(err.Error(), "not supported"):
		return err.Error() + " (this machine's kernel has no dummy network interface: the dummy module is not there and can't be loaded)"
	case strings.Contains(err.Error(), "operation not permitted") || strings.Contains(err.Error(), "permission denied"):
		return err.Error() + " (the agent may not make network interfaces here: no CAP_NET_ADMIN)"
	}
	return err.Error()
}
