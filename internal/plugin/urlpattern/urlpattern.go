// Package urlpattern is the list of addresses the daemon may fetch a plugin package from (`plugins.third_party.url_allow`): patterns such as
// `https://plugins.example.com/**`.
//
// A pattern is an https address with a host and a path. The host is a name (`plugins.example.com`), one label under a name (`*.example.com`), any
// depth under it (`**.example.com`) or an address; the port is 443 unless the pattern says another; the path is literal text where `*` stands for any
// characters inside one segment and a last segment `**` for anything below it. A pattern has no user name, query or fragment, and `*` alone, a range of
// addresses and a path that is not rooted are refused. The address is matched the way the daemon will connect to it: an address with a dot segment, an
// encoded slash or backslash, or an encoded dot in its path matches nothing, so that `/pkgs/../secret` can't be read as `/pkgs/...`.
package urlpattern

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"github.com/moriyoshi/wei/internal/egress/dest"
)

// Pattern is one entry of url_allow.
type Pattern struct {
	text string
	host dest.Pattern
	port int
	path []string // the segments; a last "**" matches the rest
	deep bool
}

// String is the pattern as it was written.
func (p Pattern) String() string { return p.text }

// Parse reads one pattern.
func Parse(s string) (Pattern, error) {
	if s == "" || len(s) > 512 {
		return Pattern{}, errors.New("is empty or longer than 512 characters")
	}
	for _, r := range s {
		if r <= 0x20 || r >= 0x7f {
			return Pattern{}, errors.New("has a space, a control character or a character that is not ASCII")
		}
	}
	rest, ok := strings.CutPrefix(s, "https://")
	if !ok {
		return Pattern{}, errors.New("must begin with https:// (a package is not fetched over any other scheme)")
	}
	if strings.ContainsAny(rest, "?#@\\") {
		return Pattern{}, errors.New("has a query, a fragment, a user name or a backslash in it")
	}
	hostport, path, found := strings.Cut(rest, "/")
	if !found {
		return Pattern{}, errors.New("has no path: end it with / (for example https://plugins.example.com/**)")
	}
	path = "/" + path
	p := Pattern{text: s, port: 443}
	host := hostport
	if strings.HasPrefix(host, "[") {
		h, port, err := dest.SplitHostPort(host)
		if err != nil {
			if !strings.HasSuffix(host, "]") {
				return Pattern{}, fmt.Errorf("has a host that is not understood: %v", err)
			}
			host = strings.Trim(host, "[]")
		} else {
			host, p.port = "["+strings.Trim(h, "[]")+"]", port
		}
	} else if i := strings.LastIndexByte(host, ':'); i >= 0 {
		n, err := strconv.Atoi(host[i+1:])
		if err != nil || n < 1 || n > 65535 {
			return Pattern{}, errors.New("has a port that is not between 1 and 65535")
		}
		host, p.port = host[:i], n
	}
	hp, err := dest.ParsePattern(host)
	if err != nil {
		return Pattern{}, fmt.Errorf("has a host that is not understood: %v", err)
	}
	switch hp.Kind {
	case dest.KindName, dest.KindWild, dest.KindDeep, dest.KindAddr:
	default:
		return Pattern{}, errors.New("must name the host or the domain it is under: `*` alone and a range of addresses are not hosts")
	}
	p.host = hp
	segs := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i, seg := range segs {
		switch {
		case seg == "**" && i == len(segs)-1:
			p.deep = true
			segs = segs[:i]
		case seg == "..", seg == ".", strings.Contains(seg, "%"):
			return Pattern{}, errors.New("has a path segment that is a dot segment or has an escape in it")
		case strings.Contains(seg, "**"):
			return Pattern{}, errors.New("uses ** in the middle of a path: it is only the last segment")
		}
	}
	if len(segs) > 0 && segs[len(segs)-1] == "" && !p.deep {
		segs = segs[:len(segs)-1] // https://host/ (the root)
		if len(segs) == 0 {
			p.path = nil
			return p, nil
		}
		p.path = append(segs, "") // https://host/dir/ names the folder itself
		return p, nil
	}
	p.path = segs
	return p, nil
}

// Match says whether the address is one the pattern lists. A URL that is not https, has a user name, or a path that is not clean matches nothing.
func (p Pattern) Match(u *url.URL) bool {
	if u == nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return false
	}
	port := 443
	if ps := u.Port(); ps != "" {
		n, err := strconv.Atoi(ps)
		if err != nil {
			return false
		}
		port = n
	}
	if port != p.port {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if a, err := netip.ParseAddr(host); err == nil {
		if !p.host.MatchAddr(a) {
			return false
		}
	} else if !p.host.MatchName(host) {
		return false
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	if strings.ContainsAny(path, "\\") || strings.Contains(strings.ToLower(path), "%2f") || strings.Contains(strings.ToLower(path), "%5c") || strings.Contains(strings.ToLower(path), "%2e") {
		return false
	}
	segs := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for _, s := range segs[:len(segs)-1] {
		if s == "" || s == "." || s == ".." {
			return false
		}
	}
	if last := segs[len(segs)-1]; last == "." || last == ".." {
		return false
	}
	if p.deep {
		if len(segs) <= len(p.path) {
			return false // `/pkgs/**` is what is below /pkgs/, not /pkgs itself
		}
		for i, s := range segs[len(p.path):] {
			if s == "" && (i == 0 || len(segs) > len(p.path)+i+1) {
				return false // nothing below the folder, or an empty segment in the middle
			}
		}
		segs = segs[:len(p.path)]
	}
	if len(segs) != len(p.path) {
		return false
	}
	for i, ps := range p.path {
		if segs[i] == "" && ps != "" || !glob(ps, segs[i]) {
			return false
		}
	}
	return true
}

// glob matches a segment where * is any run of characters (not /: a segment has none).
func glob(pat, s string) bool {
	i := strings.IndexByte(pat, '*')
	if i < 0 {
		return pat == s
	}
	if !strings.HasPrefix(s, pat[:i]) {
		return false
	}
	s, pat = s[i:], pat[i:]
	for strings.HasPrefix(pat, "*") {
		pat = pat[1:]
	}
	if pat == "" {
		return true
	}
	// The next literal run of the pattern, to be found anywhere in what is left.
	lit := pat
	if j := strings.IndexByte(pat, '*'); j >= 0 {
		lit = pat[:j]
	}
	k := strings.Index(s, lit)
	if k < 0 {
		return false
	}
	// Try each place the literal occurs.
	for ; k >= 0; k = nextIndex(s, lit, k) {
		if glob(pat, s[k:]) {
			return true
		}
	}
	return false
}

func nextIndex(s, lit string, from int) int {
	if from+1 > len(s) {
		return -1
	}
	k := strings.Index(s[from+1:], lit)
	if k < 0 {
		return -1
	}
	return from + 1 + k
}

// Set is a list of patterns.
type Set []Pattern

// ParseAll reads the patterns, saying which one is wrong.
func ParseAll(in []string) (Set, error) {
	var out Set
	for i, s := range in {
		p, err := Parse(s)
		if err != nil {
			return nil, fmt.Errorf("/%d: %q %v", i, clipText(s), err)
		}
		out = append(out, p)
	}
	return out, nil
}

func clipText(s string) string {
	if len(s) > 60 {
		s = s[:60] + "..."
	}
	return s
}

// Match says whether any pattern lists the address.
func (s Set) Match(u *url.URL) bool {
	for _, p := range s {
		if p.Match(u) {
			return true
		}
	}
	return false
}
