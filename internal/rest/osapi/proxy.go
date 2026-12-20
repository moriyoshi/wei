// apiRoot is adapted from getAPIRoot in incus-osd/internal/rest/api_root.go in
// lxc/incus-os (Apache-2.0). The validation of the header, and taking the value
// incusd appended rather than the first, are new. See NOTICE.

package osapi

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
)

// ProxyHeader is set by incusd's /os proxy; it names the path prefix incusd
// stripped, so links in replies can point back through it.
const ProxyHeader = "X-IncusOS-Proxy"

type ctxKey int

const proxyPrefixKey ctxKey = iota

// prefixRe allows a plain absolute path: "/os", "/a/b". A segment can't start
// with a dot (so no "." or ".."), none is empty, no query or scheme characters, so joining it into a URL
// can neither escape the path nor smuggle an authority ("//host").
var prefixRe = regexp.MustCompile(`^(?:/[A-Za-z0-9_~-][A-Za-z0-9._~-]*)+$`)

// ValidPrefix reports whether s may be used as a URL prefix. The empty string
// is valid and means "no proxy".
func ValidPrefix(s string) bool {
	if s == "" {
		return true
	}
	return len(s) <= 64 && prefixRe.MatchString(s)
}

// proxyPrefix extracts and validates the header. incusd appends its own value
// (r.Header.Add), so a client's copy, if any, comes first; the last value is
// the one incusd wrote, and is the one that's used. Upstream incus-osd takes
// the first, which a client can set.
func proxyPrefix(r *http.Request) (string, bool) {
	vals := r.Header.Values(ProxyHeader)
	if len(vals) == 0 {
		return "", true
	}
	p := vals[len(vals)-1]
	if !ValidPrefix(p) {
		return "", false
	}
	return p, true
}

func withPrefix(ctx context.Context, p string) context.Context {
	return context.WithValue(ctx, proxyPrefixKey, p)
}

// apiRoot is the "/1.0" URL as the client should see it, adapted from upstream
// getAPIRoot.
func apiRoot(r *http.Request) string {
	p, _ := r.Context().Value(proxyPrefixKey).(string)
	if p == "" {
		p = "/"
	}
	ret, _ := url.JoinPath(p, "1.0")
	return ret
}

// link builds "<prefix>/1.0/<elem...>", escaping each element.
func link(r *http.Request, elem ...string) string {
	esc := make([]string, len(elem))
	for i, e := range elem {
		esc[i] = url.PathEscape(e)
	}
	ret, _ := url.JoinPath(apiRoot(r), esc...)
	return ret
}
