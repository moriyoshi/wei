//go:build !windows

package guest

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// The resolvers of a machine on the transparent way out (PUT /v1/network `dns`): the host answers on the gateway address of the
// isolated network and every name goes there. The machine's resolvers are made the given ones and nothing else, in the way
// the guest has its names resolved:
//
//   - systemd-resolved (/etc/resolv.conf is a link into /run/systemd/resolve, or one of the system's own links that lead
//     there): a drop-in of resolved.conf.d with DNS= and Domains=~. (every name is routed to them), and a restart of the
//     service. Status "systemd-resolved".
//   - a plain /etc/resolv.conf (a file, or none): replaced by one of ours, which says so in its first line; what was there is
//     kept in a file next to it and put back when the resolvers are no longer wanted. If systemd-resolved runs
//     all the same, the drop-in is made too (the programs that ask it, and not the library, get the same answers). Status
//     "resolv.conf".
//   - /etc/resolv.conf is a link the agent does not know (NetworkManager's, a stub of something else): left alone, with a
//     warning. Status "not set".
//
// Only what carries the marker is ever taken away or overwritten again, and nothing is written when it is already as wanted.
// UNPROVEN on a real systemd-resolved and on a network manager that rewrites resolv.conf: the unit tests run on files in a
// temporary directory.

// resolverMarker is the first line of a file the agent made for the resolvers (a resolv.conf; the drop-in has it too).
const resolverMarker = "# Written by the wei agent: the resolvers of this machine are the ones the host asked for. Remove the list to get the former file back."

const (
	resolverDropIn  = "wei-egress.conf"
	resolvConfOrig  = ".wei-orig" // suffix of the file that keeps what resolv.conf was
	resolvedService = "systemd-resolved"
)

func (n *netManager) initResolver() {
	n.resolvConf = "/etc/resolv.conf"
	n.resolvedDropInDir = "/etc/systemd/resolved.conf.d"
	n.resolvedActive = func() bool {
		if n.hasSystemd == nil || !n.hasSystemd() {
			return false
		}
		if st, err := os.Stat("/run/systemd/resolve"); err != nil || !st.IsDir() {
			return false
		}
		return strings.TrimSpace(n.systemctl("is-active", resolvedService)) == "active"
	}
}

// resolvedLink reports whether the link resolv.conf is one that leads to systemd-resolved's own files.
func resolvedLink(path string) bool {
	under := func(p string) bool {
		p = filepath.Clean(p)
		return strings.HasPrefix(p, "/run/systemd/resolve/") || strings.HasPrefix(p, "/usr/lib/systemd/resolv.conf") || strings.HasPrefix(p, "/lib/systemd/resolv.conf")
	}
	target, err := os.Readlink(path)
	if err != nil {
		return false
	}
	if !filepath.IsAbs(target) {
		// ../run/systemd/resolve/stub-resolv.conf, as /etc/resolv.conf has it: from the root of the system, whatever
		// the directory it is in.
		target = filepath.Clean("/" + strings.TrimLeft(strings.ReplaceAll(target, "../", ""), "./"))
	}
	if under(target) {
		return true
	}
	// A chain of links (resolv.conf -> /usr/lib/systemd/resolv.conf -> the stub in /run).
	if full, err := filepath.EvalSymlinks(path); err == nil && under(full) {
		return true
	}
	return false
}

// applyResolvers makes servers the machine's resolvers, or takes what it made back when there are none. It returns how it
// did ("systemd-resolved", "resolv.conf" or "not set"; "" when none were wanted), whether it changed anything and what is
// worth telling.
func (n *netManager) applyResolvers(servers []string) (status string, changed bool, warnings []string) {
	if n.resolvConf == "" {
		return "", false, nil
	}
	warn := func(err error) { warnings = append(warnings, "dns: "+err.Error()) }
	info, lerr := os.Lstat(n.resolvConf)
	isLink := lerr == nil && info.Mode()&fs.ModeSymlink != 0
	viaResolved := isLink && resolvedLink(n.resolvConf)
	dropIn := filepath.Join(n.resolvedDropInDir, resolverDropIn)

	if len(servers) == 0 {
		// Nothing wanted: take away what carries our marker.
		if c, err := n.removeDropIn(dropIn); err != nil {
			warn(err)
		} else if c {
			changed = true
		}
		if !isLink {
			if c, err := n.restoreResolvConf(); err != nil {
				warn(err)
			} else if c {
				changed = true
			}
		}
		return "", changed, warnings
	}

	switch {
	case viaResolved:
		c, err := n.writeDropIn(dropIn, servers, true)
		if err != nil {
			warn(err)
			return "not set", changed, warnings
		}
		return "systemd-resolved", c, warnings
	case isLink:
		target, _ := os.Readlink(n.resolvConf)
		warnings = append(warnings, fmt.Sprintf("dns: %s is a link the agent does not know (%s): resolvers not set", n.resolvConf, target))
		return "not set", false, warnings
	}
	// A file, or none.
	c, err := n.writeResolvConf(servers)
	if err != nil {
		warn(err)
		return "not set", changed, warnings
	}
	changed = c
	if n.resolvedActive != nil && n.resolvedActive() {
		dc, err := n.writeDropIn(dropIn, servers, false)
		if err != nil {
			warn(err)
		}
		changed = changed || dc
	} else if _, err := n.removeDropIn(dropIn); err != nil {
		warn(err)
	}
	return "resolv.conf", changed, warnings
}

// wantedDropIn is the content of the drop-in: the resolvers, and a routing domain for every name.
func wantedDropIn(servers []string) string {
	return resolverMarker + "\n[Resolve]\nDNS=" + strings.Join(servers, " ") + "\nDomains=~.\n"
}

// writeDropIn makes the drop-in carry servers and has the service read it. A file of that name that is not ours is left as
// it is.
func (n *netManager) writeDropIn(path string, servers []string, force bool) (bool, error) {
	want := wantedDropIn(servers)
	cur, err := os.ReadFile(path)
	switch {
	case err == nil && string(cur) == want:
		return false, nil
	case err == nil && !strings.HasPrefix(string(cur), resolverMarker):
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
	n.restartResolved(force)
	return true, nil
}

// removeDropIn removes the drop-in when it is ours.
func (n *netManager) removeDropIn(path string) (bool, error) {
	cur, err := os.ReadFile(path)
	if err != nil || !strings.HasPrefix(string(cur), resolverMarker) {
		return false, nil
	}
	if err := os.Remove(path); err != nil {
		return false, err
	}
	n.restartResolved(false)
	return true, nil
}

// restartResolved has the service read its drop-ins. A service that is not running is not started by it unless force says the
// machine is meant to use it (resolv.conf links to it).
func (n *netManager) restartResolved(force bool) {
	if n.hasSystemd == nil || !n.hasSystemd() || n.systemctl == nil {
		return
	}
	if !force && (n.resolvedActive == nil || !n.resolvedActive()) {
		return
	}
	n.systemctl("restart", resolvedService)
}

func wantedResolvConf(servers []string) string {
	var b strings.Builder
	b.WriteString(resolverMarker + "\n")
	for _, s := range servers {
		b.WriteString("nameserver " + s + "\n")
	}
	return b.String()
}

// writeResolvConf replaces resolv.conf (a file, or none) by one of ours; the first time, what was there is kept next to it.
// The write goes in place when the file cannot be replaced (a bind mount of a container runtime), which writeFileAtomic does.
func (n *netManager) writeResolvConf(servers []string) (bool, error) {
	want := wantedResolvConf(servers)
	cur, err := os.ReadFile(n.resolvConf)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if exists && string(cur) == want {
		return false, nil
	}
	if exists && !strings.HasPrefix(string(cur), resolverMarker) && !strings.HasPrefix(string(cur), resolverPointMarker) {
		// Not ours yet (nor the resolver's: a machine that moves to the transparent way out has its file of the agent's resolver replaced, and the copy of
		// what the machine had is already there): keep it first, and do not go on without the copy.
		if err := writeFileAtomic(n.resolvConf+resolvConfOrig, cur, 0o644); err != nil {
			return false, fmt.Errorf("keep the former %s: %w", n.resolvConf, err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(n.resolvConf), 0o755); err != nil {
		return false, err
	}
	if err := writeFileAtomic(n.resolvConf, []byte(want), 0o644); err != nil {
		return false, err
	}
	return true, nil
}

// restoreResolvConf puts the former resolv.conf back when the file is ours: its content from the copy, byte for byte, or no
// file when there was none.
func (n *netManager) restoreResolvConf() (bool, error) {
	cur, err := os.ReadFile(n.resolvConf)
	if err != nil || !strings.HasPrefix(string(cur), resolverMarker) {
		return false, nil
	}
	orig, oerr := os.ReadFile(n.resolvConf + resolvConfOrig)
	switch {
	case oerr == nil:
		if err := writeFileAtomic(n.resolvConf, orig, 0o644); err != nil {
			return false, err
		}
		if err := os.Remove(n.resolvConf + resolvConfOrig); err != nil {
			return true, err
		}
	case errors.Is(oerr, fs.ErrNotExist):
		// There was none, or somebody removed the copy: with no file to put back, the file of ours has no use either.
		if err := os.Remove(n.resolvConf); err != nil {
			// A bind mount cannot be removed: empty it, so that it names nothing of ours.
			if werr := os.WriteFile(n.resolvConf, nil, 0o644); werr != nil {
				return false, err
			}
		}
	default:
		return false, oerr
	}
	return true, nil
}
