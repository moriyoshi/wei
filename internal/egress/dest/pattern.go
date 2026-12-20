package dest

import (
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"

	"golang.org/x/net/idna"
)

// Kind is what a pattern is.
type Kind int

// The kinds of pattern.
const (
	// KindAny is `*`: every public destination.
	KindAny Kind = iota
	// KindName is a name: it matches that name only.
	KindName
	// KindWild is `*.name`: exactly one label under the name, as a TLS certificate's wildcard is: `*.example.org` matches
	// `a.example.org`, and neither `a.b.example.org` nor the bare `example.org`.
	KindWild
	// KindAddr is one address.
	KindAddr
	// KindCIDR is a range of addresses.
	KindCIDR
	// KindDeep is `**.name`: any name under it, at any depth (one label or more), and not the bare name.
	KindDeep
)

// Pattern is a host as a rule writes it: a name, `*.name`, `**.name`, an address, a CIDR or `*`.
type Pattern struct {
	Kind   Kind
	Name   string // KindName: the name; KindWild and KindDeep: the name after "*." or "**."
	Prefix netip.Prefix
}

// ParsePattern reads and canonicalises a host pattern. Names are lower-cased, lose a final dot, and are converted to ASCII
// (an IDN that does not convert is refused); an address or a CIDR is written the way netip writes it.
func ParsePattern(s string) (Pattern, error) {
	s = strings.TrimSpace(s)
	switch {
	case s == "":
		return Pattern{}, errors.New("empty")
	case s == "*":
		return Pattern{Kind: KindAny}, nil
	case len(s) > 4*MaxNameLen:
		return Pattern{}, errors.New("too long")
	}
	if strings.ContainsAny(s, " \t\r\n\x00@") {
		return Pattern{}, errors.New("it has a space, a control character or an @")
	}
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil || p.Addr().Zone() != "" {
			return Pattern{}, errors.New("not a CIDR range")
		}
		if p.Addr().Is4In6() {
			return Pattern{}, errors.New("an IPv4-mapped IPv6 range: write the IPv4 range")
		}
		return Pattern{Kind: KindCIDR, Prefix: p.Masked()}, nil
	}
	t := strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
	if a, err := netip.ParseAddr(t); err == nil {
		if a.Zone() != "" {
			return Pattern{}, errors.New("an address with a zone")
		}
		return Pattern{Kind: KindAddr, Prefix: netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen())}, nil
	}
	kind := KindName
	if rest, ok := strings.CutPrefix(s, "**."); ok {
		kind, s = KindDeep, rest
	} else if rest, ok := strings.CutPrefix(s, "*."); ok {
		kind, s = KindWild, rest
	}
	if strings.Contains(s, "*") {
		return Pattern{}, errors.New("`*` is only allowed as the whole host, or as the first label: `*.example.com` (one label) or `**.example.com` (any depth)")
	}
	ascii, err := idna.Lookup.ToASCII(strings.TrimSuffix(s, "."))
	if err != nil {
		return Pattern{}, fmt.Errorf("not a valid name: %v", err)
	}
	name, err := CheckName(ascii)
	if err != nil {
		return Pattern{}, err
	}
	return Pattern{Kind: kind, Name: name}, nil
}

// String is the canonical text of the pattern.
func (p Pattern) String() string {
	switch p.Kind {
	case KindAny:
		return "*"
	case KindName:
		return p.Name
	case KindWild:
		return "*." + p.Name
	case KindDeep:
		return "**." + p.Name
	case KindAddr:
		return p.Prefix.Addr().String()
	}
	return p.Prefix.String()
}

// MatchName says whether a name (lower case, ASCII) is covered.
func (p Pattern) MatchName(name string) bool {
	switch p.Kind {
	case KindAny:
		return true
	case KindName:
		return name == p.Name
	case KindWild:
		// exactly one label before ".name"
		label, ok := strings.CutSuffix(name, "."+p.Name)
		return ok && label != "" && !strings.Contains(label, ".")
	case KindDeep:
		return len(name) > len(p.Name)+1 && strings.HasSuffix(name, "."+p.Name)
	}
	return false
}

// MatchAddr says whether an address is covered. A name pattern never covers an address: an address is judged by address and
// range rules only (a name's addresses are learned from the lookups the host did, and then they are rules of their own kind).
func (p Pattern) MatchAddr(a netip.Addr) bool {
	a = a.Unmap()
	switch p.Kind {
	case KindAny:
		return true
	case KindAddr, KindCIDR:
		return p.Prefix.Contains(a)
	}
	return false
}

// IsName says whether the pattern is about names.
func (p Pattern) IsName() bool { return p.Kind == KindName || p.Kind == KindWild || p.Kind == KindDeep }

// Covers says whether every destination that q matches is also matched by p (used to keep a rule inside a cap).
func (p Pattern) Covers(q Pattern) bool {
	switch p.Kind {
	case KindAny:
		return true
	case KindName:
		return q.Kind == KindName && q.Name == p.Name
	case KindWild:
		switch q.Kind {
		case KindName:
			return p.MatchName(q.Name)
		case KindWild:
			return q.Name == p.Name // the names of `*.a.x` have two labels under x, not one
		}
		return false
	case KindDeep:
		switch q.Kind {
		case KindName:
			return p.MatchName(q.Name)
		case KindWild, KindDeep:
			return q.Name == p.Name || strings.HasSuffix(q.Name, "."+p.Name)
		}
		return false
	case KindAddr, KindCIDR:
		if q.Kind != KindAddr && q.Kind != KindCIDR {
			return false
		}
		return p.Prefix.Bits() <= q.Prefix.Bits() && p.Prefix.Contains(q.Prefix.Addr())
	}
	return false
}

// Specificity orders patterns for choosing among the rules that match: higher is narrower. An address (1000) is narrower than a
// name (900), a name than a range of addresses (500 plus its prefix length), a range than `*.name` (300 plus its labels), that
// than `**.name` (100 plus its labels), and that than `*` (0). Within `*.name` and within `**.name` a longer suffix, which
// matches fewer names, is the more specific. A name has at most 127 labels, so the bands never overlap.
func (p Pattern) Specificity() int {
	switch p.Kind {
	case KindAddr:
		return 1000
	case KindName:
		return 900
	case KindCIDR:
		return 500 + p.Prefix.Bits()
	case KindWild:
		return 300 + strings.Count(p.Name, ".") + 1
	case KindDeep:
		return 100 + strings.Count(p.Name, ".") + 1
	}
	return 0
}

// ParsePorts reads ports written as numbers or "a-b" ranges, in a list.
func ParsePorts(in []string) ([]int, error) {
	var out []int
	for _, s := range in {
		n, err := strconv.Atoi(strings.TrimSpace(s))
		if err != nil || n < 1 || n > 65535 {
			return nil, fmt.Errorf("%q is not a port between 1 and 65535", s)
		}
		out = append(out, n)
	}
	return out, nil
}

// Registrable returns the last two labels of a name that has at least three ("archive.ubuntu.com" gives "ubuntu.com"), for the
// suggestion "any name under this domain" (`**.ubuntu.com`). It does not know the public suffix list, so it stops at two
// labels; a person who wants `**.co.uk` has to write it.
func Registrable(name string) string {
	labels := strings.Split(name, ".")
	if len(labels) <= 2 {
		return ""
	}
	return strings.Join(labels[len(labels)-2:], ".")
}

// ValidPathPrefix accepts "/", "/debian/", "/a/b": no dot segments and no encoded separators, which could say the same path in
// a way a prefix test does not see.
func ValidPathPrefix(p string) bool {
	if p == "" || p[0] != '/' || len(p) > 512 {
		return false
	}
	for i := 0; i < len(p); i++ {
		if c := p[i]; c < 0x21 || c > 0x7e || c == '\\' || c == '?' || c == '#' {
			return false
		}
	}
	l := strings.ToLower(p)
	if strings.Contains(l, "%2e") || strings.Contains(l, "%2f") || strings.Contains(l, "%5c") || strings.Contains(l, "%00") || strings.Contains(p, "//") {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." || seg == "." {
			return false
		}
	}
	return true
}
