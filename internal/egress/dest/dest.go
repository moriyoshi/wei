// Package dest is the part of the egress feature that the daemon and the guest agent share: what a destination may look like
// (a name, an address, a pattern of either), and the ranges that are never reachable. It has no state and uses nothing but the
// standard library and IDNA, so the guest agent (which has no libc and runs in guests we know nothing about) can carry it.
//
// The agent checks what a program in the machine asks for; the host checks it again with the same functions, because the
// agent is part of the guest and is not trusted.
package dest

import (
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
)

// MaxNameLen is the longest name (DNS's own limit, without the final dot).
const MaxNameLen = 253

// Target is a validated place a program in the machine asked to connect to.
type Target struct {
	// Name is the lower-case ASCII name; empty when the target is an address.
	Name string
	// Addr is the address when the target is one (an IPv4-mapped IPv6 address is unmapped).
	Addr netip.Addr
	Port int
}

// IsAddr says whether the target is an address, not a name.
func (t Target) IsAddr() bool { return t.Addr.IsValid() }

// Host is the target's name or address as text, without brackets.
func (t Target) Host() string {
	if t.Addr.IsValid() {
		return t.Addr.String()
	}
	return t.Name
}

// String is "host:port", with brackets around an IPv6 address.
func (t Target) String() string {
	h := t.Host()
	if t.Addr.Is6() {
		h = "[" + h + "]"
	}
	return h + ":" + strconv.Itoa(t.Port)
}

// ParseTarget checks the host and port of a proxy request, and nothing else: the names it accepts are letters, digits, hyphens
// and dots (an internationalised name arrives in its ASCII form), an IPv4 address in dotted form, or an IPv6 address in
// brackets (a bare one when bare is set, as a field of its own). A port is required. Nothing in it is a path, a user, a
// zone or a control byte.
func ParseTarget(host string, port int) (Target, error) {
	if port < 1 || port > 65535 {
		return Target{}, fmt.Errorf("port %d is not between 1 and 65535", port)
	}
	if host == "" {
		return Target{}, errors.New("no host")
	}
	if len(host) > MaxNameLen+2 {
		return Target{}, errors.New("the host is too long")
	}
	for i := 0; i < len(host); i++ {
		if c := host[i]; c < 0x21 || c > 0x7e {
			return Target{}, errors.New("the host has a character that is not allowed in one")
		}
	}
	if strings.HasPrefix(host, "[") {
		if !strings.HasSuffix(host, "]") {
			return Target{}, errors.New("an address in brackets does not end with a bracket")
		}
		host = host[1 : len(host)-1]
		a, err := netip.ParseAddr(host)
		if err != nil || a.Zone() != "" || !strings.Contains(host, ":") {
			return Target{}, errors.New("the text in brackets is not an IPv6 address")
		}
		return Target{Addr: a.Unmap(), Port: port}, nil
	}
	if a, err := netip.ParseAddr(host); err == nil {
		if a.Zone() != "" || a.Is6() && !a.Is4In6() {
			return Target{}, errors.New("an IPv6 address needs brackets")
		}
		return Target{Addr: a.Unmap(), Port: port}, nil
	}
	name, err := CheckName(host)
	if err != nil {
		return Target{}, err
	}
	return Target{Name: name, Port: port}, nil
}

// SplitHostPort splits "host:port", "name:port" or "[v6]:port", as an HTTP authority or a CONNECT target is written. The port
// is required.
func SplitHostPort(s string) (host string, port int, err error) {
	i := strings.LastIndexByte(s, ':')
	if i < 0 {
		return "", 0, errors.New("no port")
	}
	h, p := s[:i], s[i+1:]
	if p == "" || len(p) > 5 {
		return "", 0, errors.New("bad port")
	}
	port, err = strconv.Atoi(p)
	if err != nil || port < 1 || port > 65535 {
		return "", 0, errors.New("bad port")
	}
	if h == "" {
		return "", 0, errors.New("no host")
	}
	if strings.HasPrefix(h, "[") != strings.HasSuffix(h, "]") {
		return "", 0, errors.New("brackets that do not close")
	}
	if strings.Contains(h, ":") && !strings.HasPrefix(h, "[") {
		return "", 0, errors.New("an IPv6 address needs brackets")
	}
	return h, port, nil
}

// CheckName validates a host name in its ASCII form and returns it in lower case without a final dot. A name whose last label is
// all digits is refused: it would be an address in some resolvers' eyes (127.1, 2130706433, 0x7f.1), and an address is only
// ever written in full.
func CheckName(name string) (string, error) {
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	if name == "" || len(name) > MaxNameLen {
		return "", errors.New("the name is empty or longer than 253 characters")
	}
	labels := strings.Split(name, ".")
	for _, l := range labels {
		if l == "" || len(l) > 63 {
			return "", errors.New("a label of the name is empty or longer than 63 characters")
		}
		if l[0] == '-' || l[len(l)-1] == '-' {
			return "", errors.New("a label of the name starts or ends with a hyphen")
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return "", errors.New("the name has a character other than letters, digits, hyphens and dots")
			}
		}
	}
	last := labels[len(labels)-1]
	if strings.Trim(last, "0123456789") == "" {
		return "", errors.New("the last label of the name is a number")
	}
	return name, nil
}

// ---- The ranges that are never reachable ----

var refusedPrefixes = func() []struct {
	p   netip.Prefix
	why string
} {
	var out []struct {
		p   netip.Prefix
		why string
	}
	for _, e := range [][2]string{
		{"0.0.0.0/8", "this network"},
		{"10.0.0.0/8", "a private (RFC 1918) address"},
		{"100.64.0.0/10", "a shared (carrier-grade NAT) address"},
		{"127.0.0.0/8", "a loopback address"},
		{"169.254.0.0/16", "a link-local address"},
		{"172.16.0.0/12", "a private (RFC 1918) address"},
		{"192.0.0.0/24", "a reserved address"},
		{"192.0.2.0/24", "a documentation address"},
		{"192.88.99.0/24", "a reserved (6to4 relay) address"},
		{"192.168.0.0/16", "a private (RFC 1918) address"},
		{"198.18.0.0/15", "a benchmarking address"},
		{"198.51.100.0/24", "a documentation address"},
		{"203.0.113.0/24", "a documentation address"},
		{"224.0.0.0/4", "a multicast address"},
		{"240.0.0.0/4", "a reserved address"},
		// IPv6 is reachable in 2000::/3 only, less what is not a host's address.
		{"2001::/23", "a reserved (IETF protocol assignment, Teredo) address"},
		{"2001:db8::/32", "a documentation address"},
		{"2002::/16", "a 6to4 address, which can hold a private IPv4 address"},
		{"3fff::/20", "a documentation address"},
	} {
		out = append(out, struct {
			p   netip.Prefix
			why string
		}{netip.MustParsePrefix(e[0]), e[1]})
	}
	return out
}()

var globalV6 = netip.MustParsePrefix("2000::/3")

// Static says why an address is never reachable by the table alone (the host's own addresses are added by the daemon), or ""
// when it may be. An IPv4-mapped IPv6 address is judged as the IPv4 address it holds.
func Static(a netip.Addr) string {
	a = a.Unmap()
	if !a.IsValid() || a.Zone() != "" {
		return "not an address"
	}
	if a.Is6() && !globalV6.Contains(a) {
		return "an IPv6 address outside the global range (loopback, link-local, unique-local, multicast, NAT64 and the like)"
	}
	for _, r := range refusedPrefixes {
		if r.p.Contains(a) {
			return r.why
		}
	}
	return ""
}

// StaticPrefix says why a whole prefix is never reachable: the first address of it is in a refused range and the last is too
// (a prefix that straddles the edge of a range holds reachable addresses, so it is not refused as a whole), or it overlaps
// no reachable address at all. Used to refuse a rule for 10.0.0.0/8 and to accept one for 8.0.0.0/8.
func StaticPrefix(p netip.Prefix) string {
	p = p.Masked()
	// A prefix is useless when every address in it is refused. The ranges are aligned prefixes, so a prefix is entirely inside
	// one of them or it holds reachable addresses (or is bigger than one).
	for _, r := range refusedPrefixes {
		if r.p.Bits() <= p.Bits() && r.p.Contains(p.Addr()) {
			return r.why
		}
	}
	if p.Addr().Is6() && !p.Addr().Is4In6() && p.Bits() >= globalV6.Bits() && !globalV6.Contains(p.Addr()) {
		return "an IPv6 range outside the global range"
	}
	if p.Addr().Is6() && p.Bits() < globalV6.Bits() && !p.Overlaps(globalV6) {
		return "an IPv6 range outside the global range"
	}
	return ""
}
