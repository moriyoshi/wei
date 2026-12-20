package guest

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// peersMarker ends every line of the hosts block, so that the agent can replace its own lines and nobody else's.
const peersMarker = "# wei-peers"

const (
	maxHostEntries = 256
	maxHostNames   = 8
)

// validateHosts checks the names a request gives the machine's peers. They come from the host, but what is written to a
// file that every program reads is checked all the same: an address, and names that are host names (no space, no
// newline, no marker).
func validateHosts(hosts []api.HostEntry) error {
	if len(hosts) > maxHostEntries {
		return fmt.Errorf("hosts: more than %d entries", maxHostEntries)
	}
	seen := map[netip.Addr]bool{}
	for i, h := range hosts {
		ip, err := netip.ParseAddr(h.Address)
		if err != nil || ip.IsUnspecified() || ip.IsLoopback() || ip.IsMulticast() || ip.IsLinkLocalUnicast() {
			return fmt.Errorf("hosts/%d/address: %q is not a usable address", i, h.Address)
		}
		if seen[ip] {
			return fmt.Errorf("hosts/%d/address: %s is listed twice", i, ip)
		}
		seen[ip] = true
		if len(h.Names) == 0 || len(h.Names) > maxHostNames {
			return fmt.Errorf("hosts/%d/names: 1 to %d names are needed", i, maxHostNames)
		}
		for _, n := range h.Names {
			if err := api.ValidHostname(n); err != nil {
				return fmt.Errorf("hosts/%d/names: %v", i, err)
			}
		}
	}
	return nil
}

// UpdateHostsBlock returns hosts with the agent's block of peers set to entries, leaving every other line as it was. An
// empty list removes the block.
func UpdateHostsBlock(hosts string, entries []api.HostEntry) string {
	return updateMarkedHosts(hosts, peersMarker, entries)
}

// resolverHostsMarker ends the lines of the hosts file that the resolver writes when it is not covering the machine (resolver.go): its own
// marker, so that the network configuration's block (peersMarker) and this one never replace each other's lines.
const resolverHostsMarker = "# wei-resolver"

// UpdateResolverHostsBlock is UpdateHostsBlock for the resolver's fallback lines.
func UpdateResolverHostsBlock(hosts string, entries []api.HostEntry) string {
	return updateMarkedHosts(hosts, resolverHostsMarker, entries)
}

func updateMarkedHosts(hosts, marker string, entries []api.HostEntry) string {
	var lines []string
	for _, l := range strings.Split(strings.TrimRight(hosts, "\n"), "\n") {
		if strings.HasSuffix(strings.TrimSpace(l), marker) {
			continue
		}
		lines = append(lines, l)
	}
	if len(lines) == 1 && lines[0] == "" {
		lines = nil
	}
	sorted := slices.Clone(entries)
	slices.SortFunc(sorted, func(a, b api.HostEntry) int { return strings.Compare(a.Address, b.Address) })
	for _, e := range sorted {
		lines = append(lines, e.Address+" "+strings.Join(e.Names, " ")+" "+marker)
	}
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n") + "\n"
}

// UpdateHostsBlockEOL is UpdateHostsBlock for a file that may have Windows line ends: the lines the agent adds end the way the
// file's lines do (CRLF when the file has any), and every other line is kept byte for byte.
func UpdateHostsBlockEOL(hosts string, entries []api.HostEntry) string {
	return markedLinesEOL(hosts, UpdateHostsBlock(hosts, entries), peersMarker)
}

// UpdateResolverHostsBlockEOL is UpdateResolverHostsBlock for a file that may have Windows line ends (the hosts file of Windows).
func UpdateResolverHostsBlockEOL(hosts string, entries []api.HostEntry) string {
	return markedLinesEOL(hosts, UpdateResolverHostsBlock(hosts, entries), resolverHostsMarker)
}

// markedLinesEOL gives the lines of out that end in marker the line end of in, when in has Windows ones.
func markedLinesEOL(in, out, marker string) string {
	if !strings.Contains(in, "\r\n") {
		return out
	}
	lines := strings.Split(out, "\n")
	for i, l := range lines {
		if strings.HasSuffix(l, marker) {
			lines[i] = l + "\r"
		}
	}
	return strings.Join(lines, "\n")
}
