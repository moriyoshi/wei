package webui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/coder/websocket"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/config"
	"github.com/moriyoshi/wei/internal/engine/enginetest"
	"github.com/moriyoshi/wei/internal/mcpauth"
	"github.com/moriyoshi/wei/internal/mcpserver"
	"github.com/moriyoshi/wei/internal/operation"
	"github.com/moriyoshi/wei/internal/rest/provision"
	"github.com/moriyoshi/wei/internal/screensession"
	"github.com/moriyoshi/wei/internal/state"
	"github.com/moriyoshi/wei/internal/termsession"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

var testUI = fstest.MapFS{
	"index.html":              {Data: []byte("<!doctype html><title>ui</title>")},
	"assets/app-abc123.js":    {Data: []byte("console.log(1)")},
	"assets/style-abc123.css": {Data: []byte("body{}")},
	"assets/font-1.woff2":     {Data: []byte("font")},
	"favicon.svg":             {Data: []byte("<svg/>")},
	"THIRD_PARTY_NOTICES.txt": {Data: []byte("notices")},
	".gitkeep":                {Data: nil},
	"assets/.hidden":          {Data: []byte("secret")},
	// Compressible, and big enough to be sent compressed.
	"assets/viewer-abc123.wasm": {Data: bytes.Repeat([]byte("\x00asm wasm wasm wasm "), 8<<10)},
	"assets/small-abc123.wasm":  {Data: []byte("\x00asm")},
}

type fixture struct {
	t    *testing.T
	ts   *httptest.Server
	srv  *Server
	auth *Auth
	clk  *clock
	fake *enginetest.Fake
	port string
	host string
	mgr  *operation.Manager
	// screens are the screen sessions of the server; log is what the server
	// logged.
	screens *screensession.Manager
	log     *safeBuffer
	// terms and tokens are the terminal sessions and the MCP tokens.
	terms   *termsession.Manager
	tokens  *mcpauth.Store
	origins *Origins
}

type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}
func (b *safeBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.b.String() }

func newFixture(t *testing.T, files FS, public ...string) *fixture {
	t.Helper()
	return newFixtureWith(t, files, nil, public...)
}

// newFixtureWith is newFixture with a say in the API's dependencies.
func newFixtureWith(t *testing.T, files FS, mut func(*provision.Deps), public ...string) *fixture {
	t.Helper()
	st, err := state.Open(filepath.Join(t.TempDir(), "s"))
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := operation.Open(operation.Options{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	fake := enginetest.New(enginetest.Options{Operations: mgr})
	clk := &clock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	f := &fixture{t: t, clk: clk, fake: fake, mgr: mgr}
	f.log = &safeBuffer{}
	log := slog.New(slog.NewTextHandler(f.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	var pub []config.PublicURL
	for _, raw := range public {
		p, err := config.ParsePublicURL(raw)
		if err != nil {
			t.Fatal(err)
		}
		pub = append(pub, p)
	}
	f.origins = NewOrigins(pub, clk.now, log)
	auth := NewAuth(AuthOptions{Now: clk.now, Origins: f.origins, BaseURL: func() string { return f.srv.BaseURL() }})
	f.auth = auth
	f.screens = screensession.New(screensession.Options{Log: log})
	t.Cleanup(f.screens.Close)
	auth.OnSessionEnd(f.screens.CloseOwner)
	f.terms = termsession.New(termsession.Options{Engine: fake, Log: log})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		f.terms.Shutdown(ctx)
	})
	if f.tokens, err = mcpauth.Open(filepath.Join(t.TempDir(), "tokens.json")); err != nil {
		t.Fatal(err)
	}
	f.tokens.OnRevoke(func(owner string) { f.terms.CloseOwner(owner, "its token was revoked") })
	deps := provision.Deps{Engine: fake, Operations: mgr, Store: st, Auth: auth, Kind: provision.Web, Heartbeat: time.Second, Screens: f.screens, Log: log, Terminals: f.terms, MCPTokens: f.tokens}
	if mut != nil {
		mut(&deps)
	}
	api := provision.New(deps)
	mcp := mcpserver.New(mcpserver.Options{Engine: fake, Terminals: f.terms, Log: log, Version: "test"})
	f.srv = New(Options{API: api, Auth: auth, Files: files, Log: log, MCP: mcp.Handler(mcpserver.BearerAuth(f.tokens, log)), MCPEnabled: f.tokens.Any, Origins: f.origins})
	f.ts = httptest.NewServer(f.srv.Handler())
	t.Cleanup(f.ts.Close)
	f.host = f.ts.Listener.Addr().String()
	_, f.port, _ = net.SplitHostPort(f.host)
	f.srv.SetListenAddr(f.host)
	return f
}

func (f *fixture) req(method, path string, body string, hdr map[string]string) (*http.Response, []byte) {
	f.t.Helper()
	req, err := http.NewRequest(method, f.ts.URL+path, strings.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		if strings.EqualFold(k, "Host") {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

// login runs the whole flow: mint a link, swap it for a session.
func (f *fixture) login() string {
	f.t.Helper()
	link, err := f.auth.CreateLoginLink(f.srv.BaseURL())
	if err != nil {
		f.t.Fatal(err)
	}
	tok := strings.SplitN(link.URL, "#login=", 2)[1]
	resp, body := f.req("POST", "/wei/1.0/sessions", `{"login_token":"`+tok+`"}`, nil)
	if resp.StatusCode != 200 {
		f.t.Fatalf("login: %d %s", resp.StatusCode, body)
	}
	var out struct{ Metadata api.Secret }
	json.Unmarshal(body, &out)
	return out.Metadata.Token
}

func bearer(tok string) map[string]string { return map[string]string{"Authorization": "Bearer " + tok} }

// --- Login flow ---------------------------------------------------------------

func TestLoginLinkFormat(t *testing.T) {
	f := newFixture(t, testUI)
	link, err := f.auth.CreateLoginLink("")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(link.URL, "http://"+f.host+"/#login=") {
		t.Fatalf("%s", link.URL)
	}
	u, err := url.Parse(link.URL)
	if err != nil || u.Fragment == "" || u.RawQuery != "" || u.Path != "/" {
		t.Fatalf("the token must be in the fragment only: %+v %v", u, err)
	}
	tok := strings.TrimPrefix(u.Fragment, "login=")
	if len(tok) != 43 { // 256 bits, base64url without padding
		t.Errorf("token length %d", len(tok))
	}
	if !link.ExpiresAt.Equal(f.clk.now().Add(60 * time.Second)) {
		t.Errorf("expires %v", link.ExpiresAt)
	}
}

func TestLoginTokenSingleUseAndExpiry(t *testing.T) {
	f := newFixture(t, testUI)
	use := func(tok string) int {
		resp, _ := f.req("POST", "/wei/1.0/sessions", `{"login_token":"`+tok+`"}`, nil)
		return resp.StatusCode
	}
	mint := func() string {
		l, _ := f.auth.CreateLoginLink("")
		return strings.SplitN(l.URL, "#login=", 2)[1]
	}
	t1 := mint()
	if use(t1) != 200 {
		t.Fatal("first use")
	}
	if use(t1) != 401 {
		t.Fatal("a login token must work once")
	}
	t2 := mint()
	f.clk.advance(59 * time.Second)
	if use(t2) != 200 {
		t.Fatal("token should still work after 59 s")
	}
	t3 := mint()
	f.clk.advance(61 * time.Second)
	if use(t3) != 401 {
		t.Fatal("token should expire after 60 s")
	}
	for _, bad := range []string{"", "x", strings.Repeat("A", 43)} {
		if use(bad) != 401 && use(bad) != 400 {
			t.Errorf("token %q accepted", bad)
		}
	}
	// A failed attempt doesn't burn a valid token.
	t4 := mint()
	use("wrong")
	if use(t4) != 200 {
		t.Fatal("wrong guess burned the real token")
	}
}

func TestSessionLifetimeAndLogout(t *testing.T) {
	f := newFixture(t, testUI)
	tok := f.login()
	get := func(tok string) int {
		resp, _ := f.req("GET", "/wei/1.0/environments", "", bearer(tok))
		return resp.StatusCode
	}
	if get(tok) != 200 {
		t.Fatal("session rejected")
	}
	f.clk.advance(11*time.Hour + 59*time.Minute)
	if get(tok) != 200 {
		t.Fatal("session should last 12 h")
	}
	f.clk.advance(2 * time.Minute)
	if get(tok) != 401 {
		t.Fatal("session should expire after 12 h")
	}

	tok = f.login()
	resp, _ := f.req("DELETE", "/wei/1.0/sessions/current", "", bearer(tok))
	if resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode)
	}
	if get(tok) != 401 {
		t.Fatal("logout didn't end the session")
	}
	resp, _ = f.req("DELETE", "/wei/1.0/sessions/current", "", nil)
	if resp.StatusCode != 401 {
		t.Fatalf("logout without a session: %d", resp.StatusCode)
	}
}

func TestTokensAreStoredHashedAndSessionsLiveInMemoryOnly(t *testing.T) {
	f := newFixture(t, testUI)
	tok := f.login()
	f.auth.mu.Lock()
	defer f.auth.mu.Unlock()
	if len(f.auth.sessions) != 1 || f.auth.sessions[0].hash != sha256.Sum256([]byte(tok)) {
		t.Fatal("session isn't stored as a SHA-256 hash")
	}
	// A new Auth (a daemon restart) knows no sessions.
	fresh := NewAuth(AuthOptions{})
	if fresh.ValidSession(tok, LoopbackOrigin) {
		t.Fatal("a session survived a restart")
	}
	if fresh.ValidSession("", LoopbackOrigin) {
		t.Fatal("empty token accepted")
	}
}

func TestSessionCaps(t *testing.T) {
	a := NewAuth(AuthOptions{BaseURL: func() string { return "http://127.0.0.1:1" }})
	var first string
	for i := range maxSessions + 5 {
		l, _ := a.CreateLoginLink("")
		s, err := a.Login(strings.SplitN(l.URL, "#login=", 2)[1], LoopbackOrigin)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = s.Token
		}
	}
	if a.ValidSession(first, LoopbackOrigin) {
		t.Error("oldest session should have been evicted at the cap")
	}
	a2 := NewAuth(AuthOptions{})
	if _, err := a2.CreateLoginLink(""); err != provision.ErrUIDisabled {
		t.Errorf("link with the UI off: %v", err)
	}
}

// --- API gate -----------------------------------------------------------------

func TestEveryAPIPathNeedsASession(t *testing.T) {
	f := newFixture(t, testUI)
	// Includes unknown paths and wrong methods: nothing may be learnt about
	// the API without a session.
	paths := []struct{ method, path string }{
		{"GET", "/wei/1.0"}, {"GET", "/wei/1.0/"}, {"GET", "/wei/1.0/events"},
		{"GET", "/wei/1.0/environments"}, {"GET", "/wei/1.0/environments/shop"},
		{"PUT", "/wei/1.0/environments/shop"}, {"DELETE", "/wei/1.0/environments/shop"},
		{"GET", "/wei/1.0/environments/shop/spec"}, {"POST", "/wei/1.0/environments/shop/:up"},
		{"POST", "/wei/1.0/environments/shop/:destroy"},
		{"GET", "/wei/1.0/environments/shop/machines/web"},
		{"GET", "/wei/1.0/environments/shop/machines/web/ssh-config"},
		{"POST", "/wei/1.0/environments/shop/machines/web/:terminal-ticket"},
		{"POST", "/wei/1.0/environments/shop/machines/web/:upload"},
		{"GET", "/wei/1.0/environments/shop/machines/web/snapshots"},
		{"GET", "/wei/1.0/boxes"}, {"POST", "/wei/1.0/boxes"}, {"POST", "/wei/1.0/uploads"},
		{"GET", "/wei/1.0/operations"}, {"GET", "/wei/1.0/operations/x"},
		{"DELETE", "/wei/1.0/operations/x"}, {"GET", "/wei/1.0/operations/x/events"},
		{"GET", "/wei/1.0/nothing"}, {"PATCH", "/wei/1.0/environments"},
		{"OPTIONS", "/wei/1.0/environments"}, {"GET", "/wei/1.0/sessions"},
		{"DELETE", "/wei/1.0/sessions/current"},
		{"POST", "/wei/1.0/sessions/current"},
		{"GET", "/wei/1.0/terminal-sessions"}, {"GET", "/wei/1.0/terminal-sessions/term_0000000000000000"},
		{"DELETE", "/wei/1.0/terminal-sessions/term_0000000000000000"},
		{"POST", "/wei/1.0/terminal-sessions/term_0000000000000000/:watch-ticket"},
		{"GET", "/wei/1.0/terminal-sessions/term_0000000000000000/watch"},
		{"GET", "/wei/1.0/environments/shop/machines/web/web-terminals"},
		{"POST", "/wei/1.0/environments/shop/machines/web/web-terminals"},
		{"GET", "/wei/1.0/environments/shop/machines/web/web-terminals/wterm_0000000000000000"},
		{"DELETE", "/wei/1.0/environments/shop/machines/web/web-terminals/wterm_0000000000000000"},
		{"GET", "/wei/1.0/environments/shop/machines/web/web-terminals/wterm_0000000000000000/attach"},
		{"POST", "/wei/1.0/environments/shop/machines/web/screens"}, // also with watch: true
		{"GET", "/wei/1.0/mcp/tokens"}, {"POST", "/wei/1.0/mcp/tokens"}, {"DELETE", "/wei/1.0/mcp/tokens/0000000000000000"},
		{"GET", "/wei/1.0/environments/shop/machines/web/terminal"}, // ticket, not session, but still closed
	}
	for _, p := range paths {
		for name, h := range map[string]map[string]string{
			"no credentials":     nil,
			"empty bearer":       {"Authorization": "Bearer "},
			"garbage bearer":     {"Authorization": "Bearer nope"},
			"basic auth":         {"Authorization": "Basic Zm9vOmJhcg=="},
			"token in cookie":    {"Cookie": "session=nope"},
			"token as raw value": {"Authorization": "nope"},
		} {
			resp, body := f.req(p.method, p.path, "", h)
			if resp.StatusCode != 401 && resp.StatusCode != 403 {
				t.Errorf("%s %s with %s: status %d: %s", p.method, p.path, name, resp.StatusCode, body)
			}
		}
	}
	resp, _ := f.req("GET", "/wei/1.0/environments", "", nil)
	if resp.Header.Get("WWW-Authenticate") == "" {
		t.Error("401 without WWW-Authenticate")
	}
}

func TestSessionTokenOnlyViaAuthorizationHeader(t *testing.T) {
	f := newFixture(t, testUI)
	tok := f.login()
	for name, c := range map[string]struct {
		path string
		hdr  map[string]string
	}{
		"query string": {"/wei/1.0/environments?token=" + tok, nil},
		"cookie":       {"/wei/1.0/environments", map[string]string{"Cookie": "session=" + tok, "token": tok}},
		"query access": {"/wei/1.0/environments?access_token=" + tok, nil},
	} {
		if resp, _ := f.req("GET", c.path, "", c.hdr); resp.StatusCode != 401 {
			t.Errorf("%s: %d", name, resp.StatusCode)
		}
	}
	if resp, _ := f.req("GET", "/wei/1.0/environments", "", map[string]string{"Authorization": "bearer " + tok}); resp.StatusCode != 200 {
		t.Errorf("scheme is case-insensitive: %d", resp.StatusCode)
	}
	// No response ever sets a cookie.
	for _, p := range []string{"/", "/wei/1.0/environments", "/assets/app-abc123.js"} {
		resp, _ := f.req("GET", p, "", bearer(tok))
		if resp.Header.Get("Set-Cookie") != "" {
			t.Errorf("%s sets a cookie", p)
		}
	}
	resp, _ := f.req("POST", "/wei/1.0/sessions", `{"login_token":"x"}`, nil)
	if resp.Header.Get("Set-Cookie") != "" {
		t.Error("sessions endpoint sets a cookie")
	}
}

func TestAuthorisedRequestsReachTheAPI(t *testing.T) {
	f := newFixture(t, testUI)
	tok := f.login()
	resp, body := f.req("GET", "/wei/1.0/", "", bearer(tok))
	if resp.StatusCode != 200 || !bytes.Contains(body, []byte(`"api_version":"1.0"`)) {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	resp, _ = f.req("GET", "/wei/1.0/nothing", "", bearer(tok))
	if resp.StatusCode != 404 {
		t.Errorf("unknown path with a session: %d", resp.StatusCode)
	}
}

func TestLoginLinksRefusedOnTheWebListener(t *testing.T) {
	f := newFixture(t, testUI)
	tok := f.login()
	for name, h := range map[string]map[string]string{"no session": nil, "valid session": bearer(tok)} {
		for _, m := range []string{"POST", "GET", "PUT", "DELETE"} {
			resp, _ := f.req(m, "/wei/1.0/login-links", "", h)
			if resp.StatusCode != 403 {
				t.Errorf("%s %s: %d", m, name, resp.StatusCode)
			}
		}
	}
}

// --- Host and Origin ------------------------------------------------------------

func TestHostChecks(t *testing.T) {
	f := newFixture(t, testUI)
	tests := []struct {
		host string
		ok   bool
	}{
		{"127.0.0.1:" + f.port, true},
		{"localhost:" + f.port, true},
		{"LOCALHOST:" + f.port, true},
		{"[::1]:" + f.port, true},
		{"127.0.0.1", false},
		{"localhost", false},
		{"127.0.0.1:1", false},
		{"localhost:1", false},
		{"evil.example:" + f.port, false},
		{"evil.example", false},
		{"127.0.0.1.evil.example:" + f.port, false},
		{"localhost.evil.example:" + f.port, false},
		{"0.0.0.0:" + f.port, false},
		{"192.168.1.5:" + f.port, false},
		{"[::]:" + f.port, false},
		{"127.0.0.2:" + f.port, false},
		{"127.0.0.1:" + f.port + ".evil.example", false},
		{"user@127.0.0.1:" + f.port, false},
	}
	tok := f.login()
	for _, tt := range tests {
		for _, path := range []string{"/", "/wei/1.0/environments", "/assets/app-abc123.js"} {
			hdr := bearer(tok)
			hdr["Host"] = tt.host
			resp, _ := f.req("GET", path, "", hdr)
			if tt.ok && resp.StatusCode != 200 {
				t.Errorf("Host %q %s: %d, want 200", tt.host, path, resp.StatusCode)
			}
			if !tt.ok && resp.StatusCode != 403 {
				t.Errorf("Host %q %s: %d, want 403", tt.host, path, resp.StatusCode)
			}
			if !tt.ok {
				for _, h := range []string{"Access-Control-Allow-Origin"} {
					if resp.Header.Get(h) != "" {
						t.Error("CORS header on rejection")
					}
				}
				if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
					t.Error("rejections still carry the security headers")
				}
			}
		}
	}
	// A rejected Host must not be able to log in either.
	l, _ := f.auth.CreateLoginLink("")
	login := strings.SplitN(l.URL, "#login=", 2)[1]
	resp, _ := f.req("POST", "/wei/1.0/sessions", `{"login_token":"`+login+`"}`, map[string]string{"Host": "evil.example"})
	if resp.StatusCode != 403 {
		t.Fatalf("%d", resp.StatusCode)
	}
	resp, _ = f.req("POST", "/wei/1.0/sessions", `{"login_token":"`+login+`"}`, nil)
	if resp.StatusCode != 200 {
		t.Fatal("the token should be unspent after a rejected request")
	}
}

func TestOriginChecks(t *testing.T) {
	f := newFixture(t, testUI)
	tok := f.login()
	own := "http://" + f.host
	tests := []struct {
		origin string
		ok     bool
	}{
		{"", true},
		{own, true},
		{"http://evil.example", false},
		{"https://" + f.host, false},
		{"http://localhost:" + f.port, false}, // same server, but not this request's own origin (Host is 127.0.0.1)
		{"null", false},
		{own + ".evil.example", false},
		{own + "/", false},
		{"http://127.0.0.1:1", false},
		{"http://evil.example:" + f.port, false},
		{"file://", false},
	}
	for _, tt := range tests {
		for _, c := range []struct{ method, path, body string }{
			{"GET", "/", ""},
			{"GET", "/wei/1.0/environments", ""},
			{"POST", "/wei/1.0/sessions", `{"login_token":"x"}`},
			{"DELETE", "/wei/1.0/operations/00000000-0000-0000-0000-000000000000", ""},
		} {
			hdr := bearer(tok)
			if tt.origin != "" {
				hdr["Origin"] = tt.origin
			}
			resp, _ := f.req(c.method, c.path, c.body, hdr)
			if !tt.ok && resp.StatusCode != 403 {
				t.Errorf("Origin %q %s %s: %d, want 403", tt.origin, c.method, c.path, resp.StatusCode)
			}
			if tt.ok && resp.StatusCode == 403 {
				t.Errorf("Origin %q %s %s: rejected", tt.origin, c.method, c.path)
			}
		}
	}
	// Via localhost, its own Origin is fine.
	resp, _ := f.req("GET", "/wei/1.0/environments", "", map[string]string{
		"Host": "localhost:" + f.port, "Origin": "http://localhost:" + f.port, "Authorization": "Bearer " + tok})
	if resp.StatusCode != 200 {
		t.Errorf("localhost origin on localhost host: %d", resp.StatusCode)
	}
}

func TestNeverEmitsCORSHeaders(t *testing.T) {
	f := newFixture(t, testUI)
	tok := f.login()
	reqs := []struct {
		method, path string
		hdr          map[string]string
	}{
		{"GET", "/", nil},
		{"GET", "/wei/1.0/environments", bearer(tok)},
		{"GET", "/wei/1.0/environments", nil},
		{"OPTIONS", "/wei/1.0/environments", map[string]string{"Origin": "http://evil.example", "Access-Control-Request-Method": "GET"}},
		{"OPTIONS", "/", map[string]string{"Origin": "http://evil.example", "Access-Control-Request-Method": "GET"}},
		{"OPTIONS", "/wei/1.0/sessions", map[string]string{"Origin": "http://evil.example"}},
		{"GET", "/assets/missing.js", nil},
		{"GET", "/wei/1.0/environments", map[string]string{"Origin": "http://evil.example"}},
	}
	for _, r := range reqs {
		resp, _ := f.req(r.method, r.path, "", r.hdr)
		for k := range resp.Header {
			if strings.HasPrefix(strings.ToLower(k), "access-control-") {
				t.Errorf("%s %s emitted %s", r.method, r.path, k)
			}
		}
	}
}

// --- Terminal tickets -------------------------------------------------------------

func TestTerminalTickets(t *testing.T) {
	f := newFixture(t, testUI)
	tok := f.login()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// A machine to connect to.
	spec := `{"project_path":"/p","owner":{"uid":1,"gid":1},"machines":[{"name":"web","box":"b"},{"name":"db","box":"b"}]}`
	if resp, body := f.req("PUT", "/wei/1.0/environments/shop", spec, bearer(tok)); resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	resp, body := f.req("POST", "/wei/1.0/environments/shop/:up", `{"provision":"never"}`, bearer(tok))
	if resp.StatusCode != 202 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	var op struct{ Metadata api.Operation }
	json.Unmarshal(body, &op)
	for range 3000 {
		if o, _ := f.mgr.Get(op.Metadata.ID); o.Status != api.OpRunning {
			break
		}
		time.Sleep(time.Millisecond)
	}

	ticket := func(machine string) string {
		resp, body := f.req("POST", "/wei/1.0/environments/shop/machines/"+machine+"/:terminal-ticket", "", bearer(tok))
		if resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%d %s", resp.StatusCode, body)
		}
		var out struct{ Metadata api.Secret }
		json.Unmarshal(body, &out)
		if !out.Metadata.ExpiresAt.Equal(f.clk.now().Add(30 * time.Second)) {
			t.Errorf("ticket expiry %v", out.Metadata.ExpiresAt)
		}
		return out.Metadata.Token
	}
	own := "http://" + f.host
	dial := func(machine, ticket, origin string) (*websocket.Conn, int) {
		u := "ws://" + f.host + "/wei/1.0/environments/shop/machines/" + machine + "/terminal"
		if ticket != "" {
			u += "?ticket=" + url.QueryEscape(ticket)
		}
		h := http.Header{}
		if origin != "" {
			h.Set("Origin", origin)
		}
		c, resp, err := websocket.Dial(ctx, u, &websocket.DialOptions{HTTPHeader: h})
		if err != nil {
			if resp == nil {
				t.Fatalf("dial: %v", err)
			}
			return nil, resp.StatusCode
		}
		return c, 101
	}

	// Happy path, then the ticket is spent.
	tk := ticket("web")
	c, code := dial("web", tk, own)
	if code != 101 {
		t.Fatalf("%d", code)
	}
	if _, data, err := c.Read(ctx); err != nil || !strings.Contains(string(data), "fake terminal for shop/web") {
		t.Fatalf("%q %v", data, err)
	}
	c.CloseNow()
	if _, code := dial("web", tk, own); code != 401 {
		t.Errorf("ticket reuse: %d", code)
	}

	// Bound to one machine; presenting it for another burns it.
	tk = ticket("web")
	if _, code := dial("db", tk, own); code != 401 {
		t.Errorf("ticket for another machine: %d", code)
	}
	if _, code := dial("web", tk, own); code != 401 {
		t.Errorf("a misused ticket must not work afterwards: %d", code)
	}

	// Origin is mandatory and must match.
	tk = ticket("web")
	if _, code := dial("web", tk, ""); code != 403 {
		t.Errorf("no Origin: %d", code)
	}
	if _, code := dial("web", tk, "http://evil.example"); code != 403 {
		t.Errorf("foreign Origin: %d", code)
	}
	// A rejected Origin doesn't spend the ticket.
	if c, code := dial("web", tk, own); code != 101 {
		t.Errorf("ticket should survive an Origin rejection: %d", code)
	} else {
		c.CloseNow()
	}

	// Expiry.
	tk = ticket("web")
	f.clk.advance(31 * time.Second)
	if _, code := dial("web", tk, own); code != 401 {
		t.Errorf("expired ticket: %d", code)
	}
	// Missing and garbage tickets.
	for _, bad := range []string{"", "nope"} {
		if _, code := dial("web", bad, own); code != 401 {
			t.Errorf("ticket %q: %d", bad, code)
		}
	}
	// A session token is not a ticket, and vice versa.
	if _, code := dial("web", tok, own); code != 401 {
		t.Errorf("session token as ticket: %d", code)
	}
	tk = ticket("web")
	if resp, _ := f.req("GET", "/wei/1.0/environments", "", bearer(tk)); resp.StatusCode != 401 {
		t.Errorf("ticket as session: %d", resp.StatusCode)
	}
}

// --- Static files ---------------------------------------------------------------------

func TestSecurityHeaders(t *testing.T) {
	f := newFixture(t, testUI)
	tok := f.login()
	want := "default-src 'self'; script-src 'self' 'wasm-unsafe-eval'; worker-src 'self'; style-src 'self'; style-src-elem 'self' 'unsafe-inline'; style-src-attr 'none'; " +
		"connect-src 'self' ws://" + f.host + "; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; object-src 'none'; form-action 'none'"
	for _, c := range []struct {
		method, path string
		hdr          map[string]string
	}{
		{"GET", "/", nil}, {"GET", "/environments/shop", nil}, {"GET", "/assets/app-abc123.js", nil},
		{"GET", "/assets/missing.js", nil}, {"GET", "/wei/1.0/environments", bearer(tok)},
		{"GET", "/wei/1.0/environments", nil}, {"POST", "/", nil},
	} {
		resp, _ := f.req(c.method, c.path, "", c.hdr)
		if got := resp.Header.Get("Content-Security-Policy"); got != want {
			t.Errorf("%s %s CSP:\n got %s\nwant %s", c.method, c.path, got, want)
		}
		if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s %s lacks nosniff", c.method, c.path)
		}
		if resp.Header.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s %s lacks no-referrer", c.method, c.path)
		}
	}
	// The ws:// source follows the validated Host.
	resp, _ := f.req("GET", "/", "", map[string]string{"Host": "localhost:" + f.port})
	if got := resp.Header.Get("Content-Security-Policy"); !strings.Contains(got, "connect-src 'self' ws://localhost:"+f.port+";") {
		t.Errorf("%s", got)
	}
}

func TestStaticFiles(t *testing.T) {
	f := newFixture(t, testUI)
	tests := []struct {
		path   string
		status int
		ctype  string
		cache  string
		body   string
	}{
		{"/", 200, "text/html; charset=utf-8", "no-cache", "<title>ui</title>"},
		{"/index.html", 200, "text/html; charset=utf-8", "no-cache", "<title>ui</title>"},
		{"/environments/shop", 200, "text/html; charset=utf-8", "no-cache", "<title>ui</title>"},
		{"/environments/shop/machines/web", 200, "text/html; charset=utf-8", "no-cache", "<title>ui</title>"},
		{"/boxes", 200, "text/html; charset=utf-8", "no-cache", "<title>ui</title>"},
		// A reload of the AI clients (MCP) page, and of one terminal being watched, serves the app.
		{"/ai", 200, "text/html; charset=utf-8", "no-cache", "<title>ui</title>"},
		{"/ai/term_0123456789abcdef", 200, "text/html; charset=utf-8", "no-cache", "<title>ui</title>"},
		{"/assets/app-abc123.js", 200, "text/javascript; charset=utf-8", "public, max-age=31536000, immutable", "console.log(1)"},
		{"/assets/style-abc123.css", 200, "text/css; charset=utf-8", "public, max-age=31536000, immutable", "body{}"},
		{"/assets/font-1.woff2", 200, "font/woff2", "public, max-age=31536000, immutable", "font"},
		{"/favicon.svg", 200, "image/svg+xml", "no-cache", "<svg/>"},
		{"/THIRD_PARTY_NOTICES.txt", 200, "text/plain; charset=utf-8", "no-cache", "notices"},
		{"/assets/missing.js", 404, "", "", ""},
		{"/assets/", 404, "", "", ""},
		{"/assets", 404, "", "", ""},
		{"/assetsx", 200, "text/html; charset=utf-8", "no-cache", "<title>ui</title>"},
		{"/assets/.hidden", 404, "", "", ""},
		{"/.gitkeep", 200, "text/html; charset=utf-8", "no-cache", "<title>ui</title>"}, // dot-files are never served; falls back
		{"/assets/../index.html", 200, "text/html; charset=utf-8", "no-cache", "<title>ui</title>"},
		{"/assets/../../etc/passwd", 200, "text/html; charset=utf-8", "no-cache", "<title>ui</title>"},
		{"/%2e%2e/%2e%2e/etc/passwd", 200, "text/html; charset=utf-8", "no-cache", "<title>ui</title>"},
		{"/assets/%2e%2e/index.html", 200, "text/html; charset=utf-8", "no-cache", "<title>ui</title>"},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			resp, body := f.req("GET", tt.path, "", nil)
			if resp.StatusCode != tt.status {
				t.Fatalf("status %d, want %d (%s)", resp.StatusCode, tt.status, body)
			}
			if tt.status != 200 {
				return
			}
			if resp.Header.Get("Content-Type") != tt.ctype || resp.Header.Get("Cache-Control") != tt.cache || !strings.Contains(string(body), tt.body) {
				t.Fatalf("type %q cache %q body %q", resp.Header.Get("Content-Type"), resp.Header.Get("Cache-Control"), body)
			}
			if strings.Contains(string(body), "secret") || strings.Contains(string(body), "root:") {
				t.Fatal("served something it shouldn't")
			}
		})
	}
	// The API's immutable-ness is for assets only.
	resp, _ := f.req("GET", "/wei/1.0/environments", "", nil)
	if strings.Contains(resp.Header.Get("Cache-Control"), "immutable") {
		t.Error("API responses must not be cached")
	}
	resp, _ = f.req("HEAD", "/assets/app-abc123.js", "", nil)
	if resp.StatusCode != 200 || resp.ContentLength != int64(len("console.log(1)")) {
		t.Errorf("HEAD: %d %d", resp.StatusCode, resp.ContentLength)
	}
	for _, m := range []string{"POST", "PUT", "DELETE", "PATCH"} {
		resp, _ := f.req(m, "/", "", nil)
		if resp.StatusCode != 405 || resp.Header.Get("Allow") != "GET, HEAD" {
			t.Errorf("%s /: %d %q", m, resp.StatusCode, resp.Header.Get("Allow"))
		}
	}
}

func TestMissingIndexGives503WithExplanation(t *testing.T) {
	for name, files := range map[string]FS{
		"only .gitkeep":  fstest.MapFS{".gitkeep": {}},
		"empty":          fstest.MapFS{},
		"index is a dir": fstest.MapFS{"index.html/x": {Data: []byte("x")}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, files)
			for _, p := range []string{"/", "/environments/shop", "/assets/app.js"} {
				resp, body := f.req("GET", p, "", nil)
				if resp.StatusCode != 503 {
					t.Fatalf("%s: %d", p, resp.StatusCode)
				}
				if !strings.Contains(string(body), "make ui") || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain") {
					t.Fatalf("%s: %q %q", p, resp.Header.Get("Content-Type"), body)
				}
			}
			// The API is unaffected.
			tok := f.login()
			if resp, _ := f.req("GET", "/wei/1.0/environments", "", bearer(tok)); resp.StatusCode != 200 {
				t.Fatalf("API: %d", resp.StatusCode)
			}
		})
	}
}

func TestEmbeddedDistBuildsWithoutUI(t *testing.T) {
	// The committed dist directory holds only .gitkeep until `make ui`
	// runs, and the package must still work then.
	f := newFixture(t, Dist())
	resp, body := f.req("GET", "/", "", nil)
	switch resp.StatusCode {
	case 503:
		if !strings.Contains(string(body), "make ui") {
			t.Fatalf("%s", body)
		}
	case 200:
		// The UI has been built into dist; that's fine too.
	default:
		t.Fatalf("%d", resp.StatusCode)
	}
}

func TestServeAndShutdown(t *testing.T) {
	st, _ := state.Open(filepath.Join(t.TempDir(), "s"))
	mgr, _ := operation.Open(operation.Options{Store: st})
	fake := enginetest.New(enginetest.Options{Operations: mgr})
	var srv *Server
	auth := NewAuth(AuthOptions{BaseURL: func() string { return srv.BaseURL() }})
	handler := provision.New(provision.Deps{Engine: fake, Operations: mgr, Store: st, Auth: auth, Kind: provision.Web})
	base, cancel := context.WithCancel(context.Background())
	srv = New(Options{API: handler, Auth: auth, Files: testUI, BaseContext: base})
	if srv.BaseURL() != "" {
		t.Fatal("BaseURL before Serve")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	for srv.BaseURL() == "" {
		time.Sleep(time.Millisecond)
	}
	link, err := auth.CreateLoginLink("")
	if err != nil || !strings.HasPrefix(link.URL, "http://"+ln.Addr().String()+"/#login=") {
		t.Fatalf("%v %v", link, err)
	}
	// An event stream is open when shutdown starts; cancelling the base
	// context ends it so Shutdown doesn't wait for the full timeout.
	tok := func() string {
		resp, err := http.Post(srv.BaseURL()+"/wei/1.0/sessions", "application/json",
			strings.NewReader(`{"login_token":"`+strings.SplitN(link.URL, "#login=", 2)[1]+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out struct{ Metadata api.Secret }
		json.NewDecoder(resp.Body).Decode(&out)
		return out.Metadata.Token
	}()
	req, _ := http.NewRequest("GET", srv.BaseURL()+"/wei/1.0/events", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("%v %v", resp, err)
	}
	cancel()
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	start := time.Now()
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("shutdown waited for the event stream")
	}
	resp.Body.Close()
}
