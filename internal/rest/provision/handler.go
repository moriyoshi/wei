// Package provision serves the provisioning API (openapi.yaml) under
// /wei/1.0. It validates requests, maps errors to the Incus envelope
// and streams events; everything else is the engine's job.
//
// The same handler serves every listener. Authentication is not here: the
// Unix socket relies on file permissions and the web UI listener wraps this
// handler in its own session checks (internal/webui). The handler only needs
// to know which kind of listener it is on, because a few endpoints (login
// links, sessions) exist on one kind only.
package provision

import (
	"context"
	"errors"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/isoinspect"
	"github.com/moriyoshi/wei/internal/legacy"
	"github.com/moriyoshi/wei/internal/mcpauth"
	"github.com/moriyoshi/wei/internal/mcpscreen"
	"github.com/moriyoshi/wei/internal/operation"
	"github.com/moriyoshi/wei/internal/product"
	"github.com/moriyoshi/wei/internal/rest/response"
	"github.com/moriyoshi/wei/internal/screensession"
	"github.com/moriyoshi/wei/internal/state"
	"github.com/moriyoshi/wei/internal/termsession"
	"github.com/moriyoshi/wei/internal/uploadsession"
)

// ListenerKind says where a handler is mounted.
type ListenerKind int

const (
	// Socket is the Unix socket (and incusd's proxy to it): trusted by file
	// permissions or client certificates.
	Socket ListenerKind = iota
	// Web is the loopback web UI listener, which sits behind session checks.
	Web
	// Proxy is the API as reached through incusd's /os proxy, mounted in the
	// IncusOS-compatible server. incusd has already authorised the client, so
	// no session is needed, but a client that got in this way gets no
	// credentials: login links and sessions answer 403, as on the Web kind
	// for links.
	Proxy
)

// Authority issues the web UI's credentials. The web UI listener implements
// it; a nil Authority makes those endpoints answer 501.
type Authority interface {
	// CreateLoginLink returns a one-time URL for the web UI. url, if not
	// empty, names the address to make it for (a *URLError if the daemon
	// doesn't accept it).
	CreateLoginLink(url string) (api.LoginLink, error)
	// Login swaps a login token for a session token. origin says where the
	// request came from (OriginFrom); a token works only at the origin that
	// it was made for.
	Login(loginToken, origin string) (api.Secret, error)
	// Logout ends a session.
	Logout(sessionToken string)
	// IssueTicket returns a single-use ticket for one machine's terminal,
	// good only at origin.
	IssueTicket(env, machine, origin string) (api.Secret, error)
}

// PublicURLs is the set of addresses, besides loopback, at which the web UI
// is accepted. The daemon's web listener implements it; a nil one makes the
// endpoints answer 501.
type PublicURLs interface {
	// Add accepts raw for ttl, or moves the expiry of one added before.
	// Errors are a *URLError or ErrTooManyURLs.
	Add(raw string, ttl time.Duration) (api.PublicURL, error)
	// List returns the configured entries, then the run-time ones.
	List() []api.PublicURL
	// Remove stops accepting a run-time entry and reports whether it existed.
	Remove(raw string) (bool, error)
}

// URLError is a public URL that is refused.
type URLError struct{ Reason string }

func (e *URLError) Error() string { return e.Reason }

// ErrTooManyURLs is returned by PublicURLs.Add at the limit.
var ErrTooManyURLs = errors.New("too many public URLs added at run time")

type originKey struct{}

// WithOrigin records, in a request's context, the origin its Host named:
// webui.LoopbackOrigin, or "scheme://host[:port]" of a public URL. The web
// listener sets it; the Authority binds logins and sessions to it.
func WithOrigin(ctx context.Context, origin string) context.Context {
	return context.WithValue(ctx, originKey{}, origin)
}

// OriginFrom returns what WithOrigin recorded, or "".
func OriginFrom(ctx context.Context) string {
	o, _ := ctx.Value(originKey{}).(string)
	return o
}

var (
	// ErrInvalidToken is returned by Authority.Login for a wrong, used or
	// expired login token.
	ErrInvalidToken = errors.New("invalid or expired login token")
	// ErrUIDisabled is returned by Authority.CreateLoginLink when the web UI
	// listener is off.
	ErrUIDisabled = errors.New("the web UI is disabled")
)

// Deps are a Handler's collaborators.
type Deps struct {
	Engine     engine.Engine
	Operations *operation.Manager
	// Store holds uploads.
	Store *state.Store
	Auth  Authority
	Kind  ListenerKind
	Log   *slog.Logger

	// ForwardAddress and ReservedPorts feed spec validation.
	ForwardAddress string
	ReservedPorts  []api.HostPort

	// MaxJSONBytes bounds JSON request bodies (default 8 MiB).
	MaxJSONBytes int64
	// MaxUploadBytes bounds uploads (default 8 GiB, enough for a VM image).
	MaxUploadBytes int64
	// Heartbeat is the SSE keep-alive interval (default 15 s).
	Heartbeat time.Duration

	// UploadSessions holds the uploads in pieces, shared by every listener (a
	// caller's sessions are its own, see the caller key in uploadsessions.go).
	// A handler without one makes its own when it has a Store.
	UploadSessions *uploadsession.Manager
	// Inspector reads uploaded Windows installation ISOs in a process of its
	// own and keeps the answers. A handler without one makes its own.
	Inspector *isoinspect.Inspector

	// Screens holds the open screen sessions, shared by every listener so
	// that a logout or a machine stopping ends them wherever they were
	// opened. A handler without one makes its own.
	Screens *screensession.Manager

	// Terminals holds the terminal sessions that MCP clients opened, which
	// people list, watch and close here. A handler without one makes its own.
	Terminals *termsession.Manager
	// WebTerminals holds the terminals that the web UI keeps for people. It
	// is a manager of its own (termsession.Options.Shared) and never the one
	// of MCP clients, which can't reach it. A handler without one makes its
	// own.
	WebTerminals *termsession.Manager
	// MCPTokens is the store of tokens for the MCP endpoint; nil answers 501.
	MCPTokens *mcpauth.Store
	// PublicURLs holds the public URLs of the web UI; nil answers 501.
	PublicURLs PublicURLs
	// WebURL returns the web UI's base URL ("http://127.0.0.1:8460"), or "" when it is off or not known
	// yet. A new MCP token is told the address that serves /mcp from it. May be nil.
	WebURL func() string
	// MCPScreens holds the screens that MCP clients opened. A person who
	// opens a console or desktop that one of them holds is refused unless
	// they take over. A handler without one makes its own.
	MCPScreens *mcpscreen.Manager
	// Tailnet is the Tailscale feature; nil when it is off.
	Tailnet Tailnet
}

// Screens returns the handler's screen sessions.
func (h *Handler) Screens() *screensession.Manager { return h.d.Screens }

// Handler is the provisioning API.
type Handler struct {
	d      Deps
	log    *slog.Logger
	routes []route
	// windows shares the watch of a machine's windows between viewers.
	windows *windowHub
	// signInShows limits how fast passwords are shown (signin.go).
	signInShows showLimit
}

type params map[string]string

type route struct {
	method string
	segs   []string
	fn     func(w http.ResponseWriter, r *http.Request, p params)
}

// New returns a Handler.
func New(d Deps) *Handler {
	if d.MaxJSONBytes <= 0 {
		d.MaxJSONBytes = 8 << 20
	}
	if d.MaxUploadBytes <= 0 {
		d.MaxUploadBytes = 8 << 30
	}
	if d.Heartbeat <= 0 {
		d.Heartbeat = 15 * time.Second
	}
	if d.Inspector == nil {
		d.Inspector = &isoinspect.Inspector{}
	}
	if d.UploadSessions == nil && d.Store != nil {
		d.UploadSessions = uploadsession.New(uploadsession.Options{Store: d.Store, MaxSize: d.MaxUploadBytes})
	}
	h := &Handler{d: d, log: d.Log}
	if h.log == nil {
		h.log = slog.New(slog.DiscardHandler)
	}
	if h.d.Screens == nil {
		h.d.Screens = screensession.New(screensession.Options{Log: h.log})
	}
	if h.d.Terminals == nil {
		h.d.Terminals = termsession.New(termsession.Options{Engine: d.Engine, Log: h.log})
	}
	if h.d.WebTerminals == nil {
		h.d.WebTerminals = termsession.New(termsession.Options{Engine: d.Engine, Log: h.log, Shared: true, IDPrefix: "wterm"})
	}
	if h.d.MCPScreens == nil {
		h.d.MCPScreens = mcpscreen.New(mcpscreen.Options{Engine: d.Engine, People: h.d.Screens, Log: h.log})
	}
	h.windows = newWindowHub(h.d.Engine.WatchDesktopWindows)
	h.register()
	return h
}

func (h *Handler) add(method, pattern string, fn func(w http.ResponseWriter, r *http.Request, p params)) {
	var segs []string
	if pattern != "/" {
		segs = strings.Split(strings.TrimPrefix(pattern, "/"), "/")
	}
	h.routes = append(h.routes, route{method: method, segs: segs, fn: fn})
}

func (h *Handler) register() {
	const m = "/environments/{env}/machines/{machine}"
	h.add("GET", "/", h.getServer)
	h.add("GET", "/events", h.streamEvents)

	h.add("GET", "/environments", h.listEnvironments)
	h.add("GET", "/environments/{env}", h.getEnvironment)
	h.add("PUT", "/environments/{env}", h.putEnvironment)
	h.add("DELETE", "/environments/{env}", h.deleteEnvironment)
	h.add("GET", "/environments/{env}/spec", h.getSpec)
	h.add("POST", "/environments/{env}/:up", h.up)
	h.add("POST", "/environments/{env}/:reload", h.reload)
	h.add("POST", "/environments/{env}/:provision", h.provision)
	h.add("POST", "/environments/{env}/:halt", h.halt)
	h.add("POST", "/environments/{env}/:suspend", h.suspend)
	h.add("POST", "/environments/{env}/:resume", h.resume)
	h.add("POST", "/environments/{env}/:destroy", h.destroy)
	h.add("GET", "/environments/{env}/metrics", h.getEnvironmentMetrics)
	h.add("GET", "/environments/{env}/metrics/trend", h.getEnvironmentTrend)
	h.add("GET", "/environments/{env}/logs/status", h.getEnvironmentLogStatus)
	h.add("GET", "/environments/{env}/snapshots", h.listEnvironmentSnapshots)
	h.add("PUT", "/environments/{env}/snapshots/{snapshot}", h.saveEnvironmentSnapshot)
	h.add("DELETE", "/environments/{env}/snapshots/{snapshot}", h.deleteEnvironmentSnapshot)
	h.add("POST", "/environments/{env}/snapshots/{snapshot}/:restore", h.restoreEnvironmentSnapshot)

	h.add("GET", m, h.getMachine)
	h.add("GET", m+"/ssh-config", h.getSSHConfig)
	h.add("GET", m+"/sign-in", h.getSignInPassword)
	h.add("POST", m+"/:reset-sign-in", h.resetSignIn)
	h.add("POST", m+"/:update-agent", h.updateAgent)
	h.add("GET", m+"/metrics", h.getMachineMetrics)
	h.add("GET", m+"/logs", h.queryMachineLogs)
	h.add("DELETE", m+"/logs", h.deleteMachineLogs)
	h.add("GET", m+"/logs/follow", h.followMachineLogs)
	h.add("GET", m+"/logs/status", h.getMachineLogStatus)
	h.add("PUT", m+"/logs/settings", h.setMachineLogs)
	h.add("GET", m+"/telemetry/status", h.getMachineTelemetryStatus)
	h.add("PUT", m+"/telemetry/settings", h.setMachineTelemetry)
	h.add("GET", m+"/telemetry/traces", h.searchMachineTraces)
	h.add("GET", m+"/telemetry/traces/{trace}", h.getMachineTrace)
	h.add("GET", m+"/telemetry/metrics", h.listMachineAppMetrics)
	h.add("GET", m+"/telemetry/metrics/range", h.queryMachineAppMetric)
	h.add("POST", m+"/:upload", h.uploadToMachine)
	h.add("POST", m+"/:package", h.packageMachine)
	h.add("POST", m+"/:terminal-ticket", h.terminalTicket)
	h.add("GET", m+"/terminal", h.openTerminal)
	h.add("GET", m+"/web-terminals", h.listWebTerminals)
	h.add("POST", m+"/web-terminals", h.createWebTerminal)
	h.add("GET", m+"/web-terminals/{id}", h.getWebTerminal)
	h.add("DELETE", m+"/web-terminals/{id}", h.deleteWebTerminal)
	h.add("GET", m+"/web-terminals/{id}/attach", h.attachWebTerminal)
	h.add("GET", m+"/screens", h.listScreens)
	h.add("POST", m+"/screens", h.openScreen)
	h.add("DELETE", m+"/screens/{id}", h.closeScreen)
	h.add("POST", m+"/screens/{id}/type-password", h.typePassword)
	h.add("GET", m+"/screens/{id}/stats", h.screenStats)
	h.add("GET", m+"/screens/{id}/channel", h.openScreenChannel)
	h.add("GET", m+"/desktop/apps", h.listDesktopApps)
	h.add("GET", m+"/desktop/windows", h.listDesktopWindows)
	h.add("POST", m+"/desktop/:switch", h.switchDesktopWindow)
	h.add("POST", m+"/desktop/:close", h.closeDesktopWindow)
	h.add("POST", m+"/desktop/:launch", h.launchDesktopApp)
	h.add("POST", m+"/desktop/:stop", h.stopDesktop)
	h.add("POST", m+"/desktop/:install-deps", h.installDesktopDeps)
	h.add("POST", m+"/desktop/:keymap", h.setDesktopKeymap)
	h.add("GET", "/keyboard-layouts", h.listKeyboardLayouts)
	h.add("GET", "/terminal-sessions", h.listTerminalSessions)
	h.add("GET", "/terminal-sessions/{id}", h.getTerminalSession)
	h.add("DELETE", "/terminal-sessions/{id}", h.closeTerminalSession)
	h.add("POST", "/terminal-sessions/{id}/:watch-ticket", h.terminalSessionTicket)
	h.add("GET", "/terminal-sessions/{id}/watch", h.watchTerminalSession)
	h.add("GET", "/mcp/tokens", h.listMCPTokens)
	h.add("POST", "/mcp/tokens", h.createMCPToken)
	h.add("DELETE", "/mcp/tokens/{id}", h.revokeMCPToken)
	h.add("GET", "/mcp/screens", h.listMCPScreens)
	h.add("DELETE", "/mcp/screens/{id}", h.closeMCPScreen)
	h.add("GET", m+"/snapshots", h.listSnapshots)
	h.add("PUT", m+"/snapshots/{snapshot}", h.saveSnapshot)
	h.add("DELETE", m+"/snapshots/{snapshot}", h.deleteSnapshot)
	h.add("POST", m+"/snapshots/{snapshot}/:restore", h.restoreSnapshot)

	h.add("GET", "/tailnet", h.getTailnet)
	h.add("PUT", "/tailnet", h.putTailnet)
	h.add("GET", "/tailnet/auth-key", h.getTailnetAuthKey)
	h.add("PUT", "/tailnet/auth-key", h.putTailnetAuthKey)
	h.add("DELETE", "/tailnet/auth-key", h.deleteTailnetAuthKey)
	h.add("GET", "/environments/{env}/tailnet/auth-key", h.getEnvironmentTailnetKey)
	h.add("PUT", "/environments/{env}/tailnet/auth-key", h.putEnvironmentTailnetKey)
	h.add("DELETE", "/environments/{env}/tailnet/auth-key", h.deleteEnvironmentTailnetKey)
	h.add("PUT", "/environments/{env}/tailnet/members", h.enableEnvironmentTailnetMembers)
	h.add("DELETE", "/environments/{env}/tailnet/members", h.disableEnvironmentTailnetMembers)
	h.add("DELETE", "/environments/{env}/tailnet/default", h.deleteEnvironmentTailnetDefault)
	h.add("GET", m+"/tailnet", h.getMachineTailnet)
	h.add("PUT", m+"/tailnet", h.enableMachineTailnet)
	h.add("DELETE", m+"/tailnet", h.disableMachineTailnet)

	h.add("GET", "/boxes", h.listBoxes)
	h.add("POST", "/boxes", h.addBox)
	h.add("POST", "/boxes/:create", h.createWindowsBox)
	h.add("DELETE", "/boxes/{id}", h.removeBox)
	h.add("POST", "/boxes/{id}/:launch", h.launchBox)

	h.add("POST", "/uploads", h.createUpload)
	h.add("POST", "/uploads/sessions", h.createUploadSession)
	h.add("GET", "/uploads/sessions/{id}", h.getUploadSession)
	h.add("PATCH", "/uploads/sessions/{id}", h.sendUploadPiece)
	h.add("DELETE", "/uploads/sessions/{id}", h.deleteUploadSession)
	h.add("POST", "/uploads/sessions/{id}/:finish", h.finishUploadSession)
	h.add("GET", "/uploads/{id}/windows", h.inspectWindowsUpload)

	h.add("GET", "/operations", h.listOperations)
	h.add("GET", "/operations/{id}", h.getOperation)
	h.add("DELETE", "/operations/{id}", h.cancelOperation)
	h.add("GET", "/operations/{id}/events", h.streamOperation)

	h.add("POST", "/login-links", h.createLoginLink)
	h.add("GET", "/public-urls", h.listPublicURLs)
	h.add("POST", "/public-urls", h.addPublicURL)
	h.add("DELETE", "/public-urls", h.removePublicURL)
	h.add("POST", "/sessions", h.createSession)
	h.add("DELETE", "/sessions/current", h.deleteSession)
}

// match finds the route for a path. If the path matches routes but not the
// method, it returns the methods that would work.
func (h *Handler) match(method string, segs []string) (route, params, []string, bool) {
	var allowed []string
	for _, rt := range h.routes {
		p, ok := matchSegs(rt.segs, segs)
		if !ok {
			continue
		}
		if rt.method == method {
			return rt, p, nil, true
		}
		allowed = append(allowed, rt.method)
	}
	return route{}, nil, allowed, false
}

func matchSegs(pattern, segs []string) (params, bool) {
	if len(pattern) != len(segs) {
		return nil, false
	}
	var p params
	for i, ps := range pattern {
		if strings.HasPrefix(ps, "{") {
			if segs[i] == "" {
				return nil, false
			}
			if p == nil {
				p = params{}
			}
			p[ps[1:len(ps)-1]] = segs[i]
			continue
		}
		if ps != segs[i] {
			return nil, false
		}
	}
	return p, true
}

// splitPath turns the request path into unescaped segments below the API
// prefix. It works on the escaped path so that %2F stays inside one segment.
func splitPath(r *http.Request) ([]string, bool) {
	rest, ok := strings.CutPrefix(r.URL.EscapedPath(), product.APIPrefix)
	if !ok {
		return nil, false
	}
	if rest == "" || rest == "/" {
		return nil, true
	}
	if !strings.HasPrefix(rest, "/") {
		return nil, false
	}
	parts := strings.Split(rest[1:], "/")
	for i, s := range parts {
		u, err := url.PathUnescape(s)
		if err != nil || s == "" {
			return nil, false
		}
		parts[i] = u
	}
	return parts, true
}

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if rec := recover(); rec != nil && rec != http.ErrAbortHandler {
			h.log.Error("handler panic", "path", r.URL.Path, "panic", rec)
			response.Internal(w)
		} else if rec == http.ErrAbortHandler {
			panic(rec)
		}
	}()
	segs, ok := splitPath(r)
	if !ok {
		if legacy.IsLegacyAPIPath(r.URL.Path) {
			response.NotFound(w, legacy.APIMovedMessage)
			return
		}
		response.NotFound(w, "not found")
		return
	}
	rt, p, allowed, found := h.match(r.Method, segs)
	if !found {
		if len(allowed) > 0 {
			slices.Sort(allowed)
			w.Header().Set("Allow", strings.Join(allowed, ", "))
			response.Error(w, http.StatusMethodNotAllowed, "method not allowed", nil)
			return
		}
		response.NotFound(w, "not found")
		return
	}
	rt.fn(w, r, p)
}

// --- Shared helpers -------------------------------------------------------

// name validates a path parameter. Names end up in file names and Incus
// instance names, so nothing else may get that far.
func name(w http.ResponseWriter, label, value string) bool {
	if !api.ValidName(value) {
		response.InvalidField(w, "/"+label, "not a valid name")
		return false
	}
	return true
}

// body reads and strictly decodes a JSON request body into v.
func (h *Handler) body(w http.ResponseWriter, r *http.Request, v any) bool {
	data, ok := h.readBody(w, r)
	if !ok {
		return false
	}
	if errs := api.DecodeRequest(data, v); len(errs) > 0 {
		response.Invalid(w, errs)
		return false
	}
	return true
}

func (h *Handler) readBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	if ct := r.Header.Get("Content-Type"); ct != "" {
		mt, _, err := mime.ParseMediaType(ct)
		if err != nil || mt != "application/json" {
			response.Error(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json", nil)
			return nil, false
		}
	}
	r.Body = http.MaxBytesReader(w, r.Body, h.d.MaxJSONBytes)
	data, err := readAll(r.Body)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			response.Error(w, http.StatusRequestEntityTooLarge, "request body is too large", nil)
		} else {
			response.Error(w, http.StatusBadRequest, "could not read the request body", nil)
		}
		return nil, false
	}
	return data, true
}

// fail maps an error from the engine or the operation manager to a response.
func (h *Handler) fail(w http.ResponseWriter, r *http.Request, err error) {
	var busy *operation.BusyError
	var ee *engine.Error
	switch {
	case errors.As(err, &busy):
		response.Conflict(w, busy.Error(), busy.Holder)
	case errors.As(err, &ee):
		switch ee.Kind {
		case engine.KindInvalid:
			response.Error(w, http.StatusBadRequest, ee.Message, &api.ErrorMetadata{Fields: ee.Fields, Code: ee.Code})
		case engine.KindNotFound:
			var meta *api.ErrorMetadata
			if len(ee.Fields) > 0 {
				meta = &api.ErrorMetadata{Fields: ee.Fields}
			}
			response.Error(w, http.StatusNotFound, ee.Message, meta)
		case engine.KindConflict:
			if ee.Code != "" {
				response.Error(w, http.StatusConflict, ee.Message, &api.ErrorMetadata{Code: ee.Code})
				break
			}
			response.Conflict(w, ee.Message, "")
		case engine.KindUnsupported:
			response.Error(w, http.StatusNotImplemented, ee.Message, nil)
		case engine.KindUnavailable:
			var meta *api.ErrorMetadata
			if ee.Code != "" {
				meta = &api.ErrorMetadata{Code: ee.Code}
			}
			response.Error(w, http.StatusServiceUnavailable, ee.Message, meta)
		default:
			response.Internal(w)
		}
	case errors.Is(err, operation.ErrNotFound):
		response.NotFound(w, "no such operation")
	case errors.Is(err, operation.ErrNotRunning):
		response.Conflict(w, "the operation has already finished", "")
	case errors.Is(err, operation.ErrShuttingDown):
		response.Error(w, http.StatusServiceUnavailable, "the daemon is shutting down", nil)
	case r.Context().Err() != nil:
		// The client left; nobody is listening.
	default:
		h.log.Error("request failed", "method", r.Method, "path", r.URL.Path, "error", err)
		response.Internal(w)
	}
}
