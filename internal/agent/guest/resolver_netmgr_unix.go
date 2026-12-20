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

// The programs that rewrite /etc/resolv.conf and that an isolated machine's pointing has to keep away from it (.agents/docs/design/agent-resolver.md,
// phase 4, question 14, measured as R20): NetworkManager and dhcpcd. Both are told with a file or a block of the agent's own, and what the agent
// wrote goes with the resolver, byte for byte:
//
//   - NetworkManager gets a drop-in, /etc/NetworkManager/conf.d/wei-resolver.conf, that carries the agent's marker and `dns=none`: NetworkManager
//     then writes no resolv.conf (R20: on Rocky 9 it overwrote the agent's file at the next `connection up` and at a restart until the drop-in was
//     there). The drop-in is the whole file and is only ever written, replaced or removed when it carries the marker.
//   - dhcpcd reads /etc/dhcpcd.conf, which is the machine's and not the agent's, so the agent puts one block at the very start of it (a global
//     `nohook resolv.conf` has to come before any `interface` section): three lines between two marker lines. Taking the block away gives the
//     file back byte for byte, because the block is the only thing the agent added (a dhcpcd.conf that was not there is made with the block alone
//     and removed with it).
//
// Only for a machine that is isolated, only where the plain resolv.conf is the agent's to write (resolved is not the resolver), and never for a
// file that carries no marker of ours. UNPROVEN: dhcpcd 10 on Alpine and NetworkManager 1.54 on Rocky 9 (R20 measured the effect of the two
// settings by hand; the agent's own writing of them was run in a podman scenario, see the design's phase 4).

const (
	nmDropInName = "wei-resolver.conf"
	// nmConfigDir is where NetworkManager reads its drop-ins.
	nmConfigDir = "/etc/NetworkManager/conf.d"
	// dhcpcdBegin and dhcpcdEnd are the lines of the block in dhcpcd.conf; dhcpcdNewFile says in the first line that the file did not exist.
	dhcpcdBegin   = "# wei-agent resolver: begin (the agent's block; it goes with the resolver)"
	dhcpcdBeginNF = "# wei-agent resolver: begin, new file (the agent made this file; it goes with the resolver)"
	dhcpcdEnd     = "# wei-agent resolver: end"
	dhcpcdLine    = "nohook resolv.conf"
)

// wantedNMDropIn is NetworkManager's drop-in: it writes no resolv.conf and tells no other program the machine's servers.
func wantedNMDropIn() string {
	return resolverPointMarker + "\n[main]\ndns=none\n"
}

func (p *unixPointer) nmDropInPath() string { return filepath.Join(p.nmDir, nmDropInName) }

// nmManaged says whether NetworkManager runs here (and so may write resolv.conf): its drop-in directory is there and the service is active.
func (p *unixPointer) nmManaged() bool {
	if p.nmDir == "" || p.nmActive == nil {
		return false
	}
	if st, err := os.Stat(p.nmDir); err != nil || !st.IsDir() {
		return false
	}
	return p.nmActive()
}

// nmLink says whether a resolv.conf link is NetworkManager's own (its file under /run/NetworkManager).
func nmLink(target string) bool {
	return strings.Contains(target, "/NetworkManager/")
}

// takeNM tells NetworkManager to leave resolv.conf alone, and says whether the file changed (NetworkManager is told then).
func (p *unixPointer) takeNM() (bool, error) {
	ch, err := p.writeMarked(p.nmDropInPath(), wantedNMDropIn())
	if err != nil {
		return false, err
	}
	if ch {
		p.nmReload()
	}
	return ch, nil
}

// dropNM takes the drop-in away when it is ours.
func (p *unixPointer) dropNM() (bool, error) {
	if p.nmDir == "" {
		return false, nil
	}
	ch, err := p.removeMarked(p.nmDropInPath())
	if ch {
		p.nmReload()
	}
	return ch, err
}

func (p *unixPointer) nmReload() {
	if p.nmReloadFn != nil {
		p.nmReloadFn()
	}
}

// ---- dhcpcd ----

// dhcpcdWanted says whether dhcpcd is on this machine (its program is in the usual places) and so may write resolv.conf.
func (p *unixPointer) dhcpcdWanted() bool {
	return p.dhcpcdConf != "" && p.dhcpcdHere != nil && p.dhcpcdHere()
}

func dhcpcdBlock(newFile bool) string {
	b := dhcpcdBegin
	if newFile {
		b = dhcpcdBeginNF
	}
	return b + "\n" + dhcpcdLine + "\n" + dhcpcdEnd + "\n"
}

// splitDhcpcd says whether a dhcpcd.conf starts with the agent's block, and gives the rest of the file and whether it was a file of its own.
func splitDhcpcd(cur string) (has, newFile bool, rest string) {
	for _, first := range []struct {
		line string
		nf   bool
	}{{dhcpcdBegin, false}, {dhcpcdBeginNF, true}} {
		head := dhcpcdBlock(first.nf)
		if strings.HasPrefix(cur, head) {
			return true, first.nf, cur[len(head):]
		}
	}
	return false, false, cur
}

// takeDhcpcd puts the block at the start of dhcpcd.conf (and says whether the file changed). A file that begins with a block that is not exactly
// the agent's is not touched (somebody changed it: the block is the agent's no more).
func (p *unixPointer) takeDhcpcd() (bool, error) {
	cur, err := os.ReadFile(p.dhcpcdConf)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if has, _, _ := splitDhcpcd(string(cur)); has {
		return false, nil
	}
	if strings.Contains(string(cur), dhcpcdBegin[:len("# wei-agent resolver: begin")]) {
		return false, fmt.Errorf("%s has a block of the agent's that was changed: left as it is", p.dhcpcdConf)
	}
	want := dhcpcdBlock(!exists) + string(cur)
	if err := os.MkdirAll(filepath.Dir(p.dhcpcdConf), 0o755); err != nil {
		return false, err
	}
	mode := fs.FileMode(0o644)
	if st, serr := os.Stat(p.dhcpcdConf); serr == nil {
		mode = st.Mode().Perm()
	}
	if err := writeFileAtomic(p.dhcpcdConf, []byte(want), mode); err != nil {
		return false, err
	}
	p.dhcpcdRebindFn()
	return true, nil
}

// dropDhcpcd takes the block away: the file is what it was, byte for byte (or gone, when the agent made it).
func (p *unixPointer) dropDhcpcd() (bool, error) {
	if p.dhcpcdConf == "" {
		return false, nil
	}
	cur, err := os.ReadFile(p.dhcpcdConf)
	if err != nil {
		return false, nil
	}
	has, newFile, rest := splitDhcpcd(string(cur))
	if !has {
		return false, nil
	}
	if newFile && rest == "" {
		if err := os.Remove(p.dhcpcdConf); err != nil {
			return false, err
		}
	} else {
		mode := fs.FileMode(0o644)
		if st, serr := os.Stat(p.dhcpcdConf); serr == nil {
			mode = st.Mode().Perm()
		}
		if err := writeFileAtomic(p.dhcpcdConf, []byte(rest), mode); err != nil {
			return false, err
		}
	}
	p.dhcpcdRebindFn()
	return true, nil
}

func (p *unixPointer) dhcpcdRebindFn() {
	if p.dhcpcdRebind != nil {
		p.dhcpcdRebind()
	}
}
