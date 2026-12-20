package provision

import (
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/machine"
	"github.com/moriyoshi/wei/internal/rest/response"
	"github.com/moriyoshi/wei/internal/screensession"
)

// The console sign-in routes of a Windows machine (api/signin.go).
//
// Only a signed-in web session or the Unix socket reaches this handler: an MCP token is accepted by /mcp alone,
// and the web listener refuses it everywhere else (TestMCPEndpointExistsOnlyWithATokenAndOnlyForIt). No MCP tool calls these methods.

const (
	signInShowsPerMinute = 10
	signInWindow         = time.Minute
)

// showLimit allows a number of shows in a window, for every machine together.
type showLimit struct {
	mu    sync.Mutex
	times []time.Time
}

func (l *showLimit) allow(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	kept := l.times[:0]
	for _, t := range l.times {
		if now.Sub(t) < signInWindow {
			kept = append(kept, t)
		}
	}
	l.times = kept
	if len(l.times) >= signInShowsPerMinute {
		return false
	}
	l.times = append(l.times, now)
	return true
}

func listenerName(k ListenerKind) string {
	switch k {
	case Socket:
		return "unix socket"
	case Web:
		return "web"
	}
	return "proxy"
}

func (h *Handler) consoleSignIn(w http.ResponseWriter) (engine.ConsoleSignIn, bool) {
	cs, ok := h.d.Engine.(engine.ConsoleSignIn)
	if !ok {
		response.Error(w, http.StatusNotImplemented, "this server does not set console sign-in passwords", nil)
	}
	return cs, ok
}

func (h *Handler) getSignInPassword(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	cs, ok := h.consoleSignIn(w)
	if !ok {
		return
	}
	if insecureOrigin(r) {
		response.Error(w, http.StatusForbidden, "a password is not shown over plain http: open the web UI at an https address, or at the loopback address, or use the command line or the Unix socket", &api.ErrorMetadata{Code: api.CodeInsecureOrigin})
		return
	}
	if h.d.Kind == Proxy {
		response.Forbidden(w, "a password is shown on the Unix socket and in the web UI, not through the proxy of Incus")
		return
	}
	if !h.signInShows.allow(time.Now()) {
		response.Error(w, http.StatusTooManyRequests, "too many requests for a password: wait a minute", &api.ErrorMetadata{Code: api.CodeTooManyAttempts})
		return
	}
	v, err := cs.SignInPassword(r.Context(), p["env"], p["machine"])
	if err != nil {
		h.fail(w, r, err)
		return
	}
	// The value is never in the line.
	h.log.Info("sign-in password shown", "environment", p["env"], "machine", p["machine"], "user", v.User, "listener", listenerName(h.d.Kind))
	response.Sync(w, v)
}

func (h *Handler) resetSignIn(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	cs, ok := h.consoleSignIn(w)
	if !ok {
		return
	}
	v, err := cs.ResetSignIn(r.Context(), p["env"], p["machine"])
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.log.Info("sign-in password reset", "environment", p["env"], "machine", p["machine"], "user", v.User, "listener", listenerName(h.d.Kind))
	response.Sync(w, v)
}

// typePassword types the machine's console sign-in password on the console, as keystrokes of the person's own
// viewer: the password goes from the daemon to the machine and never to the browser or its clipboard. The rules of
// the reveal route hold (no MCP token, no plain http, the same rate limit); and the screen must be one a person
// holds: not one an AI client holds or watches.
func (h *Handler) typePassword(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	cs, ok := h.consoleSignIn(w)
	if !ok {
		return
	}
	if insecureOrigin(r) {
		response.Error(w, http.StatusForbidden, "a password is not typed from a page on plain http: open the web UI at an https address, or at the loopback address", &api.ErrorMetadata{Code: api.CodeInsecureOrigin})
		return
	}
	if h.d.Kind == Proxy {
		response.Forbidden(w, "a password is typed from the web UI, not through the proxy of Incus")
		return
	}
	var sess *screensession.Session
	if screenIDRe.MatchString(p["id"]) {
		sess, _ = h.d.Screens.Get(p["id"], p["env"], p["machine"])
	}
	if sess == nil {
		response.NotFound(w, "no such screen session")
		return
	}
	if sess.ReadOnly() || sess.Kind() != api.ScreenConsole {
		response.Conflict(w, "the password is typed on a console that you hold", "")
		return
	}
	if h.d.MCPScreens != nil {
		if client, held := h.d.MCPScreens.Holder(p["env"], p["machine"], api.ScreenConsole); held {
			response.Conflict(w, "an AI client ("+client+") holds this console: take it back first", "")
			return
		}
	}
	if !h.signInShows.allow(time.Now()) {
		response.Error(w, http.StatusTooManyRequests, "too many requests for a password: wait a minute", &api.ErrorMetadata{Code: api.CodeTooManyAttempts})
		return
	}
	v, err := cs.SignInPassword(r.Context(), p["env"], p["machine"])
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if !machine.TypeableWindowsPassword(v.Password) {
		response.Conflict(w, "this password has characters that are typed differently on other keyboard layouts: run `wei password --reset` for one that can be typed", "")
		return
	}
	switch err := sess.TypeText(v.Password, 12*time.Millisecond); {
	case errors.Is(err, screensession.ErrNoViewer):
		response.Conflict(w, "the console's keyboard is not connected: open the Screen tab first", "")
		return
	case err != nil:
		response.Conflict(w, "the password could not be typed: "+err.Error(), "")
		return
	}
	// The value is never in the line, nor are the keys.
	h.log.Info("sign-in password typed", "environment", p["env"], "machine", p["machine"], "user", v.User, "listener", listenerName(h.d.Kind))
	response.Sync(w, map[string]any{"typed": true})
}
