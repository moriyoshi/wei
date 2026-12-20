package config

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// PublicURL is one address at which the web UI is reached from outside its
// loopback listener, in the form the daemon compares requests against: the
// scheme and host are lowercase, and the port is empty when it is the scheme's
// default (80 for http, 443 for https).
type PublicURL struct {
	Scheme string
	// Host is a lowercase host name or IP literal; an IPv6 literal keeps its
	// brackets.
	Host string
	Port string
}

// ParsePublicURL parses and normalises one ui.public_urls entry. It accepts
// "http" or "https", a host (a name or an IP literal, IPv6 in brackets) and an
// optional port, and nothing else.
func ParsePublicURL(raw string) (PublicURL, error) {
	var p PublicURL
	if raw == "" {
		return p, errors.New("is empty")
	}
	if strings.ContainsAny(raw, "*") {
		return p, errors.New("wildcards are not allowed; list each address")
	}
	if strings.ContainsFunc(raw, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return p, errors.New("contains spaces or control characters")
	}
	if strings.Contains(raw, "#") {
		return p, errors.New("must not have a fragment")
	}
	if strings.Contains(raw, "?") {
		return p, errors.New("must not have a query")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return p, fmt.Errorf("is not a URL: %v", err)
	}
	switch u.Scheme {
	case "http", "https":
	case "":
		return p, errors.New("needs a scheme: http:// or https://")
	default:
		return p, fmt.Errorf("scheme %q is not allowed; use http or https", u.Scheme)
	}
	if u.Opaque != "" || u.Host == "" {
		return p, errors.New("needs a host after the scheme")
	}
	if u.User != nil {
		return p, errors.New("must not have user information")
	}
	if u.Path != "" && u.Path != "/" {
		return p, errors.New("must not have a path; give the address only")
	}
	host := strings.ToLower(u.Hostname())
	if strings.Contains(u.Host, "%") {
		return p, errors.New("must not have an IPv6 zone")
	}
	switch {
	case strings.HasPrefix(u.Host, "["):
		ip, err := netip.ParseAddr(host)
		if err != nil || !ip.Is6() {
			return p, fmt.Errorf("%q is not an IPv6 address", host)
		}
		host = "[" + ip.String() + "]"
	default:
		if ip, err := netip.ParseAddr(host); err == nil {
			if !ip.Is4() {
				return p, fmt.Errorf("%q: put an IPv6 address in brackets", host)
			}
			host = ip.String()
		} else if err := checkHostName(host); err != nil {
			return p, err
		}
	}
	port := u.Port()
	if strings.HasSuffix(u.Host, ":") {
		return p, errors.New("has an empty port")
	}
	if port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return p, fmt.Errorf("port %q is not between 1 and 65535", port)
		}
		port = strconv.FormatUint(n, 10)
		if port == defaultPort(u.Scheme) {
			port = ""
		}
	}
	return PublicURL{Scheme: u.Scheme, Host: host, Port: port}, nil
}

func defaultPort(scheme string) string {
	if scheme == "https" {
		return "443"
	}
	return "80"
}

func checkHostName(h string) error {
	if h == "" || len(h) > 253 {
		return errors.New("host is empty or too long")
	}
	labels := strings.Split(h, ".")
	for _, l := range labels {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return fmt.Errorf("%q is not a valid host name", h)
		}
		for _, c := range l {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return fmt.Errorf("%q is not a valid host name (ASCII letters, digits and hyphens; write an international name in punycode)", h)
			}
		}
	}
	// "1.2.3" or "0x7f.1" would be read as an address by some resolvers.
	if last := labels[len(labels)-1]; strings.Trim(last, "0123456789") == "" || strings.HasPrefix(last, "0x") {
		return fmt.Errorf("%q looks like an address but is not a valid IPv4 address", h)
	}
	return nil
}

// EffectivePort is the port, with the scheme's default when none is written.
func (p PublicURL) EffectivePort() string {
	if p.Port != "" {
		return p.Port
	}
	return defaultPort(p.Scheme)
}

// HostPort is the Host header a browser sends for the address: the port is
// there only when it is not the default.
func (p PublicURL) HostPort() string {
	if p.Port == "" {
		return p.Host
	}
	return p.Host + ":" + p.Port
}

// Origin is "scheme://host[:port]" as a browser writes it in an Origin header.
func (p PublicURL) Origin() string { return p.Scheme + "://" + p.HostPort() }

// String is the normalised URL.
func (p PublicURL) String() string { return p.Origin() }

// PublicURLs parses every entry. The entries are valid after Validate.
func (c Config) PublicURLs() ([]PublicURL, error) {
	out := make([]PublicURL, 0, len(c.UI.PublicURLs))
	seen := map[PublicURL]int{}
	var errs []error
	for i, raw := range c.UI.PublicURLs {
		p, err := ParsePublicURL(raw)
		if err != nil {
			errs = append(errs, fmt.Errorf("ui.public_urls[%d]: %q %w", i, raw, err))
			continue
		}
		if j, dup := seen[p]; dup {
			errs = append(errs, fmt.Errorf("ui.public_urls[%d]: %q is the same address as entry %d (%s)", i, raw, j, p))
			continue
		}
		clash := false
		for q, j := range seen {
			if q.Host == p.Host && q.EffectivePort() == p.EffectivePort() {
				errs = append(errs, fmt.Errorf("ui.public_urls[%d]: %q has the same host and port as entry %d (%s), with another scheme; a request can't tell them apart", i, raw, j, q))
				clash = true
			}
		}
		if clash {
			continue
		}
		seen[p] = i
		out = append(out, p)
	}
	return out, errors.Join(errs...)
}
