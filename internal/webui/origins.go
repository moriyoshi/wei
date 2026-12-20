package webui

import (
	"fmt"
	"log/slog"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/config"
	"github.com/moriyoshi/wei/internal/rest/provision"
)

// LoopbackOrigin is the key of the loopback listener's own addresses
// (127.0.0.1, localhost and [::1] with its port) in what binds a login or a
// session to an origin. Public origins are keyed by their "scheme://host[:port]".
const LoopbackOrigin = "loopback"

// Origins is the set of addresses, besides the loopback listener's own, at
// which the UI is accepted: the entries of ui.public_urls, which last as long
// as the daemon does, and the ones that were added at run time, which expire.
//
// Everything a request is compared with lives here, so the Host rule, the
// Origin rule, the CSP and the binding of logins to an origin all read one
// list. Dynamic entries are in memory only.
type Origins struct {
	now func() time.Time
	log *slog.Logger

	mu     sync.Mutex
	static []config.PublicURL
	dyn    map[config.PublicURL]time.Time
	// onEnd, if set, is called (without mu) with the key of an origin that
	// stopped being accepted: it expired or was removed.
	onEnd func(origin string)
}

// NewOrigins returns the set holding the configured entries. now may be nil.
func NewOrigins(static []config.PublicURL, now func() time.Time, log *slog.Logger) *Origins {
	if now == nil {
		now = time.Now
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Origins{now: now, log: log, static: append([]config.PublicURL(nil), static...), dyn: map[config.PublicURL]time.Time{}}
}

// OnEnd sets the function called when a run-time entry expires or is removed.
func (o *Origins) OnEnd(f func(origin string)) {
	o.mu.Lock()
	o.onEnd = f
	o.mu.Unlock()
}

// Match is what a request's Host header matched.
type Match struct {
	// Origin is the exact Origin header the entry allows, and the key that
	// logins and sessions are bound to.
	Origin string
	// HostPort is the entry's canonical host[:port], for the CSP.
	HostPort string
	// Scheme is the entry's scheme.
	Scheme string
	// Dynamic says whether the entry expires.
	Dynamic bool
}

func hostMatches(p config.PublicURL, host string) bool {
	h, port := splitHost(host)
	if h != p.Host {
		return false
	}
	if port == "" {
		port = defaultPortOf(p.Scheme)
	}
	return port == p.EffectivePort()
}

func defaultPortOf(scheme string) string {
	if scheme == "https" {
		return "443"
	}
	return "80"
}

// splitHost splits a Host header into a lowercase host (IPv6 in brackets) and
// a port, which is empty when there is none. A header that isn't one of the
// two forms gives "" for the host, which matches nothing.
func splitHost(h string) (host, port string) {
	h = strings.ToLower(h)
	if strings.HasPrefix(h, "[") {
		i := strings.Index(h, "]")
		if i < 0 {
			return "", ""
		}
		host, rest := h[:i+1], h[i+1:]
		switch {
		case rest == "":
			return host, ""
		case rest[0] == ':' && len(rest) > 1 && !strings.Contains(rest[1:], ":"):
			return host, rest[1:]
		}
		return "", ""
	}
	name, p, ok := strings.Cut(h, ":")
	if !ok {
		return h, ""
	}
	if p == "" || strings.Contains(p, ":") {
		return "", ""
	}
	return name, p
}

// Resolve returns the entry that host (a Host header) names. It also notices
// entries that have expired.
func (o *Origins) Resolve(host string) (Match, bool) {
	o.Sweep()
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, p := range o.static {
		if hostMatches(p, host) {
			return Match{Origin: p.Origin(), HostPort: p.HostPort(), Scheme: p.Scheme}, true
		}
	}
	for p := range o.dyn {
		if hostMatches(p, host) {
			return Match{Origin: p.Origin(), HostPort: p.HostPort(), Scheme: p.Scheme, Dynamic: true}, true
		}
	}
	return Match{}, false
}

// Sweep drops the entries that have expired and tells OnEnd about them.
func (o *Origins) Sweep() {
	now := o.now()
	var ended []config.PublicURL
	var at []time.Time
	o.mu.Lock()
	for p, exp := range o.dyn {
		if !now.Before(exp) {
			delete(o.dyn, p)
			ended = append(ended, p)
			at = append(at, exp)
		}
	}
	f := o.onEnd
	o.mu.Unlock()
	for i, p := range ended {
		o.log.Info("public URL expired", "url", p.String(), "expired_at", at[i])
		if f != nil {
			f(p.Origin())
		}
	}
}

// Add accepts raw (checked like an entry of ui.public_urls) for ttl, or moves
// the expiry of one that was added before. ttl must be between a second and a day.
func (o *Origins) Add(raw string, ttl time.Duration) (api.PublicURL, error) {
	if ttl < time.Second || ttl > api.PublicURLMaxTTL*time.Second {
		return api.PublicURL{}, &provision.URLError{Reason: fmt.Sprintf("ttl %s is not between 1s and %s", ttl, api.PublicURLMaxTTL*time.Second)}
	}
	p, err := config.ParsePublicURL(raw)
	if err != nil {
		return api.PublicURL{}, &provision.URLError{Reason: fmt.Sprintf("%q %v", raw, err)}
	}
	o.Sweep()
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, s := range o.static {
		if s == p {
			return api.PublicURL{}, &provision.URLError{Reason: fmt.Sprintf("%s is in ui.public_urls already", p)}
		}
		if s.Host == p.Host && s.EffectivePort() == p.EffectivePort() {
			return api.PublicURL{}, &provision.URLError{Reason: fmt.Sprintf("%s has the host and port of %s, from ui.public_urls", p, s)}
		}
	}
	for d := range o.dyn {
		if d != p && d.Host == p.Host && d.EffectivePort() == p.EffectivePort() {
			return api.PublicURL{}, &provision.URLError{Reason: fmt.Sprintf("%s has the host and port of %s, which was added earlier; remove that first", p, d)}
		}
	}
	if _, had := o.dyn[p]; !had && len(o.dyn) >= api.PublicURLMax {
		return api.PublicURL{}, provision.ErrTooManyURLs
	}
	exp := o.now().Add(ttl)
	o.dyn[p] = exp
	o.log.Info("public URL added", "url", p.String(), "expires", exp)
	e := exp.UTC()
	return api.PublicURL{URL: p.String(), Source: api.PublicURLRuntime, ExpiresAt: &e}, nil
}

// Remove stops accepting a run-time entry, and reports whether there was one.
func (o *Origins) Remove(raw string) (bool, error) {
	p, err := config.ParsePublicURL(raw)
	if err != nil {
		return false, &provision.URLError{Reason: fmt.Sprintf("%q %v", raw, err)}
	}
	o.Sweep()
	o.mu.Lock()
	_, ok := o.dyn[p]
	delete(o.dyn, p)
	f := o.onEnd
	o.mu.Unlock()
	if ok {
		o.log.Info("public URL removed", "url", p.String())
		if f != nil {
			f(p.Origin())
		}
	}
	return ok, nil
}

// List returns the configured entries, then the run-time ones by expiry.
func (o *Origins) List() []api.PublicURL {
	o.Sweep()
	o.mu.Lock()
	defer o.mu.Unlock()
	out := []api.PublicURL{}
	for _, p := range o.static {
		out = append(out, api.PublicURL{URL: p.String(), Source: api.PublicURLConfig})
	}
	var dyn []api.PublicURL
	for p, exp := range o.dyn {
		e := exp.UTC()
		dyn = append(dyn, api.PublicURL{URL: p.String(), Source: api.PublicURLRuntime, ExpiresAt: &e})
	}
	sort.Slice(dyn, func(i, j int) bool {
		if !dyn[i].ExpiresAt.Equal(*dyn[j].ExpiresAt) {
			return dyn[i].ExpiresAt.Before(*dyn[j].ExpiresAt)
		}
		return dyn[i].URL < dyn[j].URL
	})
	return append(out, dyn...)
}

// first returns the origin of the first entry: the configured ones come
// first, then the earliest to expire. "" when there is none.
func (o *Origins) first() string {
	l := o.List()
	if len(l) == 0 {
		return ""
	}
	return l[0].URL
}

// Has reports whether origin ("scheme://host[:port]", normalised) is accepted.
func (o *Origins) Has(origin string) bool {
	for _, e := range o.List() {
		if e.URL == origin {
			return true
		}
	}
	return false
}

// Any reports whether there is a public URL at all.
func (o *Origins) Any() bool { return len(o.List()) > 0 }

// ResolveOrigin returns the entry whose origin is exactly origin, for a request
// that reached the loopback listener under its own Host (a tunnel that rewrites
// Host). An entry whose host is itself a loopback name is never returned: a page
// at such an address can be any program on this computer (a guest's forwarded
// port), so its Origin proves nothing.
func (o *Origins) ResolveOrigin(origin string) (Match, bool) {
	o.Sweep()
	o.mu.Lock()
	defer o.mu.Unlock()
	for p := range o.dyn {
		if p.Origin() == origin && !loopbackName(p.Host) {
			return Match{Origin: p.Origin(), HostPort: p.HostPort(), Scheme: p.Scheme, Dynamic: true}, true
		}
	}
	for _, p := range o.static {
		if p.Origin() == origin && !loopbackName(p.Host) {
			return Match{Origin: p.Origin(), HostPort: p.HostPort(), Scheme: p.Scheme}, true
		}
	}
	return Match{}, false
}

// loopbackName reports whether host (lowercase, IPv6 in brackets) names this
// computer: localhost, a name below it, or a loopback address.
func loopbackName(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip, err := netip.ParseAddr(strings.Trim(host, "[]"))
	return err == nil && ip.IsLoopback()
}
