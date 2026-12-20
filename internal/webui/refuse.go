package webui

import (
	"fmt"
	"html"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/product"
	"github.com/moriyoshi/wei/internal/rest/provision"
	"github.com/moriyoshi/wei/internal/rest/response"
)

// OriginHeader is sent by the web page on every call it makes: its own origin
// (location.origin). A same-origin GET carries no Origin header, and behind a
// tunnel that rewrites Host the Host no longer says which public address the
// page is at; this header does. It counts only for a listed address, and only on
// a request whose Host is ours. A page of another site can't send it: a custom
// header makes the browser ask first (a preflight), which is never allowed.
const OriginHeader = "X-Wei-Origin"

// refusalLogEvery is how often one (rule, Host, Origin) is logged again.
const refusalLogEvery = time.Minute

type refusalKey struct{ rule, host, origin string }

// refusalLog lets each distinct refusal into the log once a minute: a page
// that polls must not fill the journal, and a scanner must not either.
type refusalLog struct {
	mu   sync.Mutex
	last map[refusalKey]time.Time
}

func (l *refusalLog) allow(k refusalKey, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.last == nil {
		l.last = map[refusalKey]time.Time{}
	}
	if t, ok := l.last[k]; ok && now.Sub(t) < refusalLogEvery {
		return false
	}
	if len(l.last) >= 512 {
		for k, t := range l.last {
			if now.Sub(t) >= refusalLogEvery {
				delete(l.last, k)
			}
		}
		if len(l.last) >= 512 {
			return false
		}
	}
	l.last[k] = now
	return true
}

func clip(s string) string {
	if len(s) > 200 {
		return s[:200] + "..."
	}
	return s
}

// accepted lists the origins the UI accepts, for the log (never for a client).
func (s *Server) accepted() []string {
	var out []string
	if b := s.BaseURL(); b != "" {
		out = append(out, b)
	}
	for _, e := range s.origins.List() {
		out = append(out, e.URL)
	}
	return out
}

// logRefusal says which rule refused a request, once a minute per distinct
// (rule, Host, Origin). What the client sent is logged to find out what is
// wrong, never believed; no token, query or Authorization header is.
func (s *Server) logRefusal(r *http.Request, rule, why string) {
	origin, declared := r.Header.Get("Origin"), r.Header.Get(OriginHeader)
	if !s.refusals.allow(refusalKey{rule, r.Host, origin + "|" + declared}, time.Now()) {
		return
	}
	s.log.Warn("web UI request refused", "rule", rule, "why", why,
		"host", clip(r.Host), "origin", clip(origin), "page_origin", clip(declared),
		"x_forwarded_host", clip(r.Header.Get("X-Forwarded-Host")),
		"x_forwarded_proto", clip(r.Header.Get("X-Forwarded-Proto")),
		"forwarded", clip(r.Header.Get("Forwarded")),
		"path", clip(r.URL.Path), "accepted", s.accepted(),
		"fix", "list the address the browser uses: "+product.DaemonName+" ui --public-url URL, or ui.public_urls")
}

// refuse answers 403 with the rule that failed.
func (s *Server) refuse(w http.ResponseWriter, r *http.Request, rule, msg string) {
	s.logRefusal(r, rule, msg)
	if rule == provision.CodeHostNotAllowed && wantsPage(r) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprint(w, refusedPage(r))
		return
	}
	response.Error(w, http.StatusForbidden, msg, &api.ErrorMetadata{Code: rule})
}

// wantsPage says whether a person's browser is waiting for a page: not the API
// (whose clients read JSON) and an Accept that includes HTML.
func wantsPage(r *http.Request) bool {
	if _, ok := apiPath(r); ok || r.URL.Path == "/mcp" {
		return false
	}
	return strings.Contains(r.Header.Get("Accept"), "text/html")
}

// refusedPage is what a person sees when the address they used isn't one the
// daemon accepts. Self-contained, no script, no style: the CSP allows nothing.
// It doesn't list the accepted addresses: whoever can reach the port would
// learn the configuration; the log has them. What it shows back of the request
// is escaped.
func refusedPage(r *http.Request) string {
	var b strings.Builder
	b.WriteString("<!doctype html><html lang=en><meta charset=utf-8><meta name=viewport content=\"width=device-width\">" +
		"<meta name=color-scheme content=\"light dark\"><title>Address not allowed</title><body>" +
		"<h1>This address is not allowed</h1>" +
		"<p>The web UI of " + html.EscapeString(product.DaemonName) + " only answers at its own addresses, so that a web page " +
		"on another site can't use it. The browser asked for a name that is not one of them.</p>")
	b.WriteString("<p>The address the browser used (the <code>Host</code> header): <code>" + html.EscapeString(clip(r.Host)) + "</code></p>")
	if x := r.Header.Get("X-Forwarded-Host"); x != "" {
		b.WriteString("<p>The proxy in front says the original address was <code>" + html.EscapeString(clip(x)) +
			"</code> (this is only what it claims; it is not trusted).</p>")
	}
	b.WriteString("<h2>What to do</h2><p>On the computer that runs the daemon, allow this address, as it appears in the browser's address bar:</p>" +
		"<pre>sudo " + html.EscapeString(product.DaemonName) + " ui --public-url https://ADDRESS</pre>" +
		"<p>or add it to <code>ui.public_urls</code> in the configuration for good. " +
		"The daemon's log (<code>journalctl -u " + html.EscapeString(product.DaemonName) + "</code>) says what was refused and what is accepted.</p>" +
		"</body></html>\n")
	return b.String()
}
