package provision

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/rest/response"
)

// Reason codes of the web listener's refusals (ErrorMetadata.Code; see the
// openapi `code` enum). The sign-in page says which rule failed from them.
const (
	CodeHostNotAllowed      = "host_not_allowed"
	CodeOriginNotAllowed    = "origin_not_allowed"
	CodeTokenOriginMismatch = "token_origin_mismatch"
	// The login link: older than its lifetime, spent already (by a first try, a
	// reload or a second tab, at any address), or never made by this run of the daemon.
	CodeLoginExpired = "login_expired"
	CodeLoginUsed    = "login_used"
	CodeLoginUnknown = "login_unknown"
)

// ErrTokenOrigin is returned by Authority.Login for a login token made for
// another origin than the request's. It is an ErrInvalidToken too.
var (
	// ErrLoginExpired and ErrLoginUsed are ErrInvalidToken too; they say why.
	ErrLoginExpired = fmt.Errorf("%w: the login link has expired", ErrInvalidToken)
	ErrLoginUsed    = fmt.Errorf("%w: the login link was already used", ErrInvalidToken)
)

var ErrTokenOrigin = fmt.Errorf("%w: the login link was made for another address than this page's", ErrInvalidToken)

func (h *Handler) createLoginLink(w http.ResponseWriter, r *http.Request, _ params) {
	// A login link is a credential; only the socket, whose permissions
	// already gate root-equivalent access, may mint one.
	if h.d.Kind != Socket {
		response.Forbidden(w, "login links can only be created on the Unix socket")
		return
	}
	if h.d.Auth == nil {
		response.Error(w, http.StatusNotImplemented, "the web UI is not available", nil)
		return
	}
	link, err := h.d.Auth.CreateLoginLink(r.URL.Query().Get("url"))
	var ue *URLError
	switch {
	case errors.As(err, &ue):
		response.InvalidField(w, "/url", ue.Reason)
	case errors.Is(err, ErrUIDisabled):
		response.Error(w, http.StatusNotImplemented, "the web UI is disabled (ui.listen is empty)", nil)
	case err != nil:
		h.fail(w, r, err)
	default:
		response.Sync(w, link)
	}
}

func (h *Handler) createSession(w http.ResponseWriter, r *http.Request, _ params) {
	if h.d.Kind != Web || h.d.Auth == nil {
		response.Forbidden(w, "sessions exist on the web UI listener only")
		return
	}
	var req api.LoginRequest
	if !h.body(w, r, &req) {
		return
	}
	s, err := h.d.Auth.Login(req.LoginToken, OriginFrom(r.Context()))
	switch {
	case errors.Is(err, ErrTokenOrigin):
		if h.d.Log != nil {
			h.d.Log.Warn("login refused", "code", CodeTokenOriginMismatch, "why", err.Error(), "origin", OriginFrom(r.Context()), "host", r.Host, "origin_header", r.Header.Get("Origin"))
		}
		response.Error(w, http.StatusUnauthorized, err.Error(), &api.ErrorMetadata{Code: CodeTokenOriginMismatch})
	case errors.Is(err, ErrInvalidToken):
		code := CodeLoginUnknown
		switch {
		case errors.Is(err, ErrLoginExpired):
			code = CodeLoginExpired
		case errors.Is(err, ErrLoginUsed):
			code = CodeLoginUsed
		}
		if h.d.Log != nil {
			h.d.Log.Warn("login refused", "code", code, "why", err.Error(), "origin", OriginFrom(r.Context()), "host", r.Host, "origin_header", r.Header.Get("Origin"))
		}
		response.Error(w, http.StatusUnauthorized, err.Error(), &api.ErrorMetadata{Code: code})
	case err != nil:
		h.fail(w, r, err)
	default:
		response.Secret(w, s)
	}
}

func (h *Handler) deleteSession(w http.ResponseWriter, r *http.Request, _ params) {
	if h.d.Kind != Web || h.d.Auth == nil {
		response.Forbidden(w, "sessions exist on the web UI listener only")
		return
	}
	if tok, ok := BearerToken(r); ok {
		h.d.Auth.Logout(tok)
		// The login's screens end with it. The authority also tells the
		// manager when a login expires; this covers an authority that
		// doesn't.
		h.d.Screens.CloseOwner(TokenOwner(tok))
	}
	response.Empty(w)
}

// TokenHeader carries a session or MCP token where the browser must not use
// `Authorization`: an identity-aware proxy reads that one as its own credential
// and refuses or strips what it doesn't know. When both are present this one
// wins, because a proxy may add an Authorization of its own.
const TokenHeader = "X-Wei-Token"

// BearerToken extracts the token from the TokenHeader, or else from an
// `Authorization: Bearer` header.
func BearerToken(r *http.Request) (string, bool) {
	if t := strings.TrimSpace(r.Header.Get(TokenHeader)); t != "" {
		return t, true
	}
	v := r.Header.Get("Authorization")
	scheme, tok, ok := strings.Cut(v, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(tok) == "" {
		return "", false
	}
	return strings.TrimSpace(tok), true
}

func (h *Handler) terminalTicket(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	if h.d.Auth == nil {
		response.Error(w, http.StatusNotImplemented, "terminal tickets are not available", nil)
		return
	}
	if _, err := h.d.Engine.GetMachine(r.Context(), p["env"], p["machine"]); err != nil {
		h.fail(w, r, err)
		return
	}
	s, err := h.d.Auth.IssueTicket(p["env"], p["machine"], OriginFrom(r.Context()))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Secret(w, s)
}

// publicURLsAllowed answers the public-URL endpoints, which are for the Unix
// socket (a public URL widens what the web listener accepts).
func (h *Handler) publicURLsAllowed(w http.ResponseWriter) bool {
	if h.d.Kind != Socket {
		response.Forbidden(w, "public URLs can only be managed on the Unix socket")
		return false
	}
	if h.d.PublicURLs == nil {
		response.Error(w, http.StatusNotImplemented, "the web UI is not available", nil)
		return false
	}
	return true
}

func (h *Handler) listPublicURLs(w http.ResponseWriter, r *http.Request, _ params) {
	if h.publicURLsAllowed(w) {
		response.Sync(w, h.d.PublicURLs.List())
	}
}

func (h *Handler) addPublicURL(w http.ResponseWriter, r *http.Request, _ params) {
	if !h.publicURLsAllowed(w) {
		return
	}
	var req api.PublicURLRequest
	if !h.body(w, r, &req) {
		return
	}
	ttl := time.Duration(req.TTLSeconds) * time.Second
	if req.TTLSeconds == 0 {
		ttl = api.PublicURLDefaultTTL * time.Second
	}
	e, err := h.d.PublicURLs.Add(req.URL, ttl)
	var ue *URLError
	switch {
	case errors.As(err, &ue):
		response.InvalidField(w, "/url", ue.Reason)
	case errors.Is(err, ErrTooManyURLs):
		response.Conflict(w, err.Error(), "")
	case err != nil:
		h.fail(w, r, err)
	default:
		response.Sync(w, e)
	}
}

func (h *Handler) removePublicURL(w http.ResponseWriter, r *http.Request, _ params) {
	if !h.publicURLsAllowed(w) {
		return
	}
	ok, err := h.d.PublicURLs.Remove(r.URL.Query().Get("url"))
	var ue *URLError
	switch {
	case errors.As(err, &ue):
		response.InvalidField(w, "/url", ue.Reason)
	case err != nil:
		h.fail(w, r, err)
	case !ok:
		response.NotFound(w, "no such public URL added at run time")
	default:
		response.Empty(w)
	}
}
