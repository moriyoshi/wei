// Package webui serves the web UI and the provisioning API on a loopback
// listener.
//
// Any local process can reach a loopback port, including other WSL distros and
// guest apps on forwarded ports, and the API is root-equivalent. So every
// request is checked: the Host must be a loopback name with the listener's
// port, or the host of a public URL (ui.public_urls, or one added at run
// time) -- that allowlist is what keeps DNS-rebinding protection when the
// page is reached through a tunnel or a proxy; a present Origin must be
// exactly the origin that Host belongs to (against cross-site requests); and
// API calls need a session token sent in the Authorization header. Logins,
// sessions and terminal tickets work only at the origin they were made for.
// Cookies are never used, because browsers share them between ports on
// localhost and a guest app on a forwarded port would receive them, and
// X-Forwarded-* headers are never believed.
package webui

import (
	"context"
	"errors"
	"github.com/moriyoshi/wei/internal/httpx"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/product"
	"github.com/moriyoshi/wei/internal/rest/provision"
	"github.com/moriyoshi/wei/internal/rest/response"
)

// Options configures a Server.
type Options struct {
	// API serves /wei/1.0 behind the session checks. It should be a
	// provision.Handler of kind Web.
	API http.Handler
	// Auth issues and checks credentials. Required.
	Auth *Auth
	// Files holds the built UI (index.html at its root). Defaults to the
	// embedded one.
	Files FS
	// BaseContext, if set, is the parent of every request context, so a
	// daemon shutdown can end event streams and terminals.
	BaseContext context.Context
	Log         *slog.Logger
	// MCP serves /mcp, which is not under the API prefix and has its own
	// authentication (bearer tokens made on the Unix socket; never a login of
	// this UI, and never a cookie). MCPEnabled says whether it exists at all:
	// until a token has been made, /mcp answers 404.
	MCP        http.Handler
	MCPEnabled func() bool
	// Origins holds the public URLs (ui.public_urls and the ones added at
	// run time). Nil means there are none. The server ends what an entry
	// made when it stops being accepted.
	Origins *Origins
	// SweepInterval is how often expired run-time entries are noticed even
	// when no request arrives (default 5s). A request notices them at once.
	SweepInterval time.Duration
}

// Server is the loopback web listener.
type Server struct {
	opts     Options
	log      *slog.Logger
	addr     atomic.Value // string: "IP:port" of the listener
	http     *http.Server
	newConns httpx.NewConns
	gz       gzipCache

	origins  *Origins
	refusals refusalLog
	stop     chan struct{}
	stopOnce sync.Once

	// live holds the requests in flight that were made to a run-time public
	// URL, by origin, so that expiry can end them (event streams, terminals,
	// screens).
	liveMu sync.Mutex
	live   map[string]map[*liveReq]struct{}
}

type liveReq struct{ cancel context.CancelFunc }

// New returns a Server. It doesn't listen until Serve.
func New(opts Options) *Server {
	if opts.Auth == nil {
		panic("webui: Options.Auth is required")
	}
	if opts.Files == nil {
		opts.Files = Dist()
	}
	s := &Server{opts: opts, log: opts.Log, stop: make(chan struct{}), live: map[string]map[*liveReq]struct{}{}}
	if s.log == nil {
		s.log = slog.New(slog.DiscardHandler)
	}
	if s.origins = opts.Origins; s.origins == nil {
		s.origins = NewOrigins(nil, nil, s.log)
	}
	s.origins.OnEnd(func(origin string) {
		opts.Auth.EndOrigin(origin)
		s.endRequests(origin)
	})
	// Built here, not in Serve, so Shutdown is safe whenever it is called.
	s.http = &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		MaxHeaderBytes:    64 << 10,
		IdleTimeout:       2 * time.Minute,
		// No Read/WriteTimeout: event streams and terminals are long-lived.
		ErrorLog:  slog.NewLogLogger(s.log.Handler(), slog.LevelWarn),
		ConnState: s.newConns.ConnState,
	}
	if opts.BaseContext != nil {
		s.http.BaseContext = func(net.Listener) context.Context { return opts.BaseContext }
	}
	return s
}

// BaseURL returns "http://IP:port" once the listener address is known, else "".
func (s *Server) BaseURL() string {
	a, _ := s.addr.Load().(string)
	if a == "" {
		return ""
	}
	return "http://" + a
}

// SetListenAddr tells the server which address it is reachable at. Serve does
// this itself; tests that front Handler with their own listener call it.
func (s *Server) SetListenAddr(addr string) { s.addr.Store(addr) }

// Serve serves on ln until Shutdown. It returns nil after a clean shutdown.
func (s *Server) Serve(ln net.Listener) error {
	s.SetListenAddr(ln.Addr().String())
	go s.sweep()
	err := s.http.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Shutdown stops the server, waiting for requests until ctx ends.
func (s *Server) Shutdown(ctx context.Context) error {
	s.stopOnce.Do(func() { close(s.stop) })
	s.newConns.CloseNew()
	err := s.http.Shutdown(ctx)
	if err != nil {
		_ = s.http.Close()
	}
	return err
}

// Handler returns the request handler.
func (s *Server) Handler() http.Handler { return http.HandlerFunc(s.serve) }

// csp builds the content security policy for a request that was accepted for
// host (the Host of a loopback request) or, when pub is set, for that public
// URL.
//
// Style policy: xterm.js creates <style> elements at runtime to lay out the
// terminal, so style-src-elem allows 'unsafe-inline'. Nothing else needs
// inline styles, so style sheets stay 'self' and style attributes are banned
// outright. One policy covers every page: client-side navigation keeps the
// policy of the first document, so a stricter one for non-terminal pages
// couldn't be told apart from the terminal's.
//
// Script policy: the screen viewer is WebAssembly built from Go, which
// the browser compiles only if the policy says 'wasm-unsafe-eval'; it runs in
// a Web Worker from our own origin (worker-src 'self'). Neither lets a page
// run a string as script ('unsafe-eval' stays off), load code from another
// origin, or start a worker from a blob: or data: URL.
//
// Connections: 'self' covers fetches to the page's own origin, and WebSockets
// to it in browsers that follow CSP 3. The WebSocket sources are named as
// well for the browsers that don't. A page at a public URL may open ws: and
// wss: to that host only (its scheme decides which the browser lets through);
// the host written there is the entry's canonical one, never the request's.
func csp(host string, pub *Match) string {
	ws := "ws://" + host
	if pub != nil {
		ws = "ws://" + pub.HostPort + " wss://" + pub.HostPort
	}
	return "default-src 'self'; " +
		"script-src 'self' 'wasm-unsafe-eval'; worker-src 'self'; " +
		"style-src 'self'; style-src-elem 'self' 'unsafe-inline'; style-src-attr 'none'; " +
		"connect-src 'self' " + ws + "; " +
		"img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; object-src 'none'; form-action 'none'"
}

func (s *Server) allowedHost(host string) bool {
	addr, _ := s.addr.Load().(string)
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	h := strings.ToLower(host)
	// A name without a port only while a public URL is listed: a tunnel that
	// rewrites Host says "localhost" (see effectiveOrigin).
	portless := s.origins.Any()
	for _, name := range []string{"127.0.0.1", "localhost", "[::1]"} {
		if h == name+":"+port || ((port == "80" || portless) && h == name) {
			return true
		}
	}
	return false
}

// resolve says which origin a request's Host names: the loopback listener's
// own (pub is nil, key is LoopbackOrigin) or a public URL. X-Forwarded-* and
// Forwarded headers are never read: the Host the client sent is all there is,
// so a proxy has to pass it on (and a client can't claim another by a header).
func (s *Server) resolve(host string) (key string, pub *Match, ok bool) {
	if s.allowedHost(host) {
		return LoopbackOrigin, nil, true
	}
	if m, found := s.origins.Resolve(host); found {
		return m.Origin, &m, true
	}
	return "", nil, false
}

func (s *Server) sweep() {
	iv := s.opts.SweepInterval
	if iv <= 0 {
		iv = 5 * time.Second
	}
	t := time.NewTicker(iv)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			s.origins.Sweep()
		case <-s.stop:
			return
		}
	}
}

// track makes ctx end when origin stops being accepted. The returned function
// forgets the request.
func (s *Server) track(ctx context.Context, origin string) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	l := &liveReq{cancel: cancel}
	s.liveMu.Lock()
	if s.live[origin] == nil {
		s.live[origin] = map[*liveReq]struct{}{}
	}
	s.live[origin][l] = struct{}{}
	s.liveMu.Unlock()
	return ctx, func() {
		s.liveMu.Lock()
		delete(s.live[origin], l)
		if len(s.live[origin]) == 0 {
			delete(s.live, origin)
		}
		s.liveMu.Unlock()
		cancel()
	}
}

func (s *Server) endRequests(origin string) {
	s.liveMu.Lock()
	var all []*liveReq
	for l := range s.live[origin] {
		all = append(all, l)
	}
	s.liveMu.Unlock()
	for _, l := range all {
		l.cancel()
	}
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	hdr := w.Header()
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Referrer-Policy", "no-referrer")

	key, pub, ok := s.resolve(r.Host)
	if !ok {
		hdr.Set("Content-Security-Policy", "default-src 'none'")
		s.refuse(w, r, provision.CodeHostNotAllowed, "unexpected Host header: "+clip(r.Host)+" is not an address this web UI accepts")
		return
	}
	// Browsers add Origin to cross-origin requests and to every POST. Only
	// our own page may talk to us: for the loopback listener that is
	// "http://" and the Host as sent, for a public URL exactly its origin
	// (scheme included, so an http page can't use an https URL's entry).
	// Behind a proxy that rewrites Host to a loopback name, the page's
	// Origin (or, on a GET that carries none, the header the page sends)
	// says which public URL it is at.
	rule, why := "", ""
	key, pub, rule, why = s.effectiveOrigin(r, key, pub)
	hdr.Set("Content-Security-Policy", csp(r.Host, pub))
	if rule != "" {
		s.refuse(w, r, rule, why)
		return
	}
	ctx := provision.WithOrigin(r.Context(), key)
	if pub != nil && pub.Dynamic {
		var done func()
		ctx, done = s.track(ctx, key)
		defer done()
	}
	r = r.WithContext(ctx)

	if r.URL.Path == "/mcp" {
		// Host and Origin were checked above, as for everything here.
		if s.opts.MCP == nil || s.opts.MCPEnabled == nil || !s.opts.MCPEnabled() {
			response.NotFound(w, "not found")
			return
		}
		// A client behind a proxy that owns Authorization may send the token in
		// TokenHeader; the MCP layer reads Authorization only.
		if t := strings.TrimSpace(r.Header.Get(provision.TokenHeader)); t != "" {
			r.Header.Set("Authorization", "Bearer "+t)
		}
		s.opts.MCP.ServeHTTP(w, r)
		return
	}
	if rest, ok := apiPath(r); ok {
		s.serveAPI(w, r, rest)
		return
	}
	s.serveStatic(w, r)
}

// apiPath reports whether r is under the API prefix and returns the unescaped
// segments below it.
func apiPath(r *http.Request) ([]string, bool) {
	p := r.URL.EscapedPath()
	rest, ok := strings.CutPrefix(p, product.APIPrefix)
	if !ok || (rest != "" && rest[0] != '/') {
		return nil, false
	}
	var segs []string
	if t := strings.Trim(rest, "/"); t != "" {
		for _, s := range strings.Split(t, "/") {
			u, err := url.PathUnescape(s)
			if err != nil {
				u = s
			}
			segs = append(segs, u)
		}
	}
	return segs, true
}

func (s *Server) serveAPI(w http.ResponseWriter, r *http.Request, segs []string) {
	if s.opts.API == nil {
		response.NotFound(w, "not found")
		return
	}
	switch {
	case len(segs) == 1 && (segs[0] == "login-links" || segs[0] == "public-urls"):
		// Answered here as well as in the handler: a login link is the key
		// to the whole UI, and no credential on this listener may mint one.
		response.Forbidden(w, segs[0]+" can only be used on the Unix socket")
		return
	case r.Method == http.MethodPost && len(segs) == 1 && segs[0] == "sessions":
		// This is how a session starts; the login token is the credential.
	case r.Method == http.MethodGet && len(segs) == 5 && segs[0] == "environments" && segs[2] == "machines" && segs[4] == "terminal":
		if !s.checkTicket(w, r, segs[1], segs[3]) {
			return
		}
	case r.Method == http.MethodGet && len(segs) == 7 && segs[0] == "environments" && segs[2] == "machines" && segs[4] == "web-terminals" && segs[6] == "attach":
		// Attaching to a kept terminal takes the machine's terminal ticket.
		if !s.checkTicket(w, r, segs[1], segs[3]) {
			return
		}
	case r.Method == http.MethodGet && len(segs) == 3 && segs[0] == "terminal-sessions" && segs[2] == "watch":
		// Watching a terminal session takes a single-use ticket, bound to the
		// session in place of an environment and a machine.
		if !s.checkTicket(w, r, provision.TerminalTicketScope, segs[1]) {
			return
		}
	case r.Method == http.MethodGet && len(segs) == 7 && segs[0] == "environments" && segs[2] == "machines" && segs[4] == "screens" && segs[6] == "channel":
		// A screen's channels open with the session's own ticket, which the
		// handler checks: the ticket works for every channel of the session,
		// so this layer can't spend it as it does a terminal's. What it can
		// do is to refuse a request that couldn't be a browser's own.
		if r.Header.Get("Origin") == "" {
			s.refuse(w, r, provision.CodeOriginNotAllowed, "the screen requires an Origin header")
			return
		}
		if r.URL.Query().Get("ticket") == "" {
			response.Error(w, http.StatusUnauthorized, "missing ticket", nil)
			return
		}
	case r.Method == http.MethodGet && len(segs) == 5 && segs[0] == "environments" && segs[2] == "volumes" && segs[4] == "export" && r.URL.Query().Has("token"):
		// A volume's export, followed as a link: a link can't carry the session header, so a token that the page asked for
		// (with its session) stands in, for this volume and once.
		if !s.checkExportToken(w, r, segs[1], segs[3]) {
			return
		}
	default:
		tok, ok := provision.BearerToken(r)
		valid, other := false, false
		if ok {
			valid, other = s.opts.Auth.CheckSession(tok, provision.OriginFrom(r.Context()))
		}
		if !valid {
			w.Header().Set("WWW-Authenticate", `Bearer realm="wei"`)
			if other {
				s.logRefusal(r, provision.CodeTokenOriginMismatch, "the session was started at another address than this request's")
				response.Error(w, http.StatusUnauthorized, "the session was started at another address than this page's", &api.ErrorMetadata{Code: provision.CodeTokenOriginMismatch})
				return
			}
			response.Error(w, http.StatusUnauthorized, "missing or expired session", nil)
			return
		}
	}
	s.opts.API.ServeHTTP(w, r)
}

// checkTicket authorises a terminal WebSocket. Browsers can't set headers on
// a WebSocket, so a short-lived single-use ticket stands in for the session.
// The Origin check is mandatory here (not just "if present"): it is what stops
// another site's page from opening a socket with a ticket it got hold of.
func (s *Server) checkTicket(w http.ResponseWriter, r *http.Request, env, machine string) bool {
	if r.Header.Get("Origin") == "" {
		s.refuse(w, r, provision.CodeOriginNotAllowed, "the terminal requires an Origin header")
		return false
	}
	q := r.URL.Query()
	ticket := q.Get("ticket")
	if ticket == "" || !s.opts.Auth.ConsumeTicket(ticket, env, machine, provision.OriginFrom(r.Context())) {
		response.Error(w, http.StatusUnauthorized, "missing, used or expired ticket", nil)
		return false
	}
	// The ticket is spent; don't pass it on to handlers or their logs.
	q.Del("ticket")
	r.URL.RawQuery = q.Encode()
	return true
}

// checkExportToken authorises the download of one volume's export that a link starts. The token is spent before anything is streamed,
// and whether or not it is good for this volume. A request that another site started (Sec-Fetch-Site, which a browser sets and a page
// can't change) is refused without spending it. The Host and Origin rules were applied already, as for everything else.
func (s *Server) checkExportToken(w http.ResponseWriter, r *http.Request, env, volume string) bool {
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		s.refuse(w, r, provision.CodeOriginNotAllowed, "the export was asked for by a page of another site")
		return false
	}
	q := r.URL.Query()
	if !s.opts.Auth.ConsumeExportToken(q.Get("token"), env, volume) {
		response.Error(w, http.StatusUnauthorized, "the export token is missing, was used already, has expired or is for another volume (ask for a new one: POST /environments/ENV/volumes/VOLUME/:export-token)", &api.ErrorMetadata{Code: api.CodeExportTokenInvalid})
		return false
	}
	// The token is spent; don't pass it on to the handler or to what logs it.
	q.Del("token")
	r.URL.RawQuery = q.Encode()
	return true
}

// effectiveOrigin applies the Origin rule and says which origin the request is
// for. key and pub come from the Host (resolve).
//
//   - Host of a public URL: the Origin, and the page's declared origin
//     (OriginHeader) if present, must be exactly that URL's origin.
//   - Host of the loopback listener: a tunnel that rewrites Host to the
//     loopback address (a VS Code or Microsoft dev tunnel does by default)
//     leaves the browser's Origin alone, but a same-origin GET has none, so the
//     page declares where it is. The request is for the public URL whose origin
//     is the Origin (when there is one), or else the declared origin (when
//     there is no Origin, or it is the same); the URL must be listed and its
//     host must not be a loopback name. Otherwise it is for the loopback
//     origin, which needs no Origin, or "http://"+Host, and a declared origin
//     equal to it.
//
// Anything else is refused as origin_not_allowed. The returned rule is "" when
// the request is accepted. See .agents/docs/web-ui-security.md for the argument.
func (s *Server) effectiveOrigin(r *http.Request, key string, pub *Match) (string, *Match, string, string) {
	origin, declared := r.Header.Get("Origin"), r.Header.Get(OriginHeader)
	if pub != nil {
		if origin != "" && origin != pub.Origin {
			return key, pub, provision.CodeOriginNotAllowed, "unexpected Origin header: " + clip(origin) + " is not " + pub.Origin + ", the address of the Host " + clip(r.Host)
		}
		if declared != "" && declared != pub.Origin {
			return key, pub, provision.CodeOriginNotAllowed, "the page says it is at " + clip(declared) + ", not " + pub.Origin + ", the address of the Host " + clip(r.Host)
		}
		return key, pub, "", ""
	}
	own := "http://" + r.Host
	if origin != "" && declared != "" && origin != declared {
		return key, pub, provision.CodeOriginNotAllowed, "the Origin header " + clip(origin) + " and the page's own address " + clip(declared) + " differ"
	}
	claim := origin
	if claim == "" {
		claim = declared
	}
	if claim == "" || claim == own {
		return key, pub, "", ""
	}
	if m, ok := s.origins.ResolveOrigin(claim); ok {
		return m.Origin, &m, "", ""
	}
	return key, pub, provision.CodeOriginNotAllowed, "unexpected Origin: " + clip(claim) + " is not an accepted address; the request reached the loopback address " + clip(r.Host)
}
