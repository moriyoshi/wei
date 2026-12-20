package webui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/moriyoshi/wei/api"
)

const tunnel = "https://cq98w0hc-8460.jpe1.devtunnels.ms"

func codeOf(t *testing.T, body []byte) string {
	t.Helper()
	var e api.ErrorEnvelope
	if err := json.Unmarshal(body, &e); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	if e.Metadata == nil {
		return ""
	}
	return e.Metadata.Code
}

// Another site's page can't use the API through a preflight: the answer is a
// refusal without any CORS permission, at any address.
func TestPreflightIsNeverAnswered(t *testing.T) {
	f := newFixture(t, testUI, tunnel)
	for _, host := range []string{f.host, "cq98w0hc-8460.jpe1.devtunnels.ms"} {
		resp, _ := f.req("OPTIONS", "/wei/1.0/environments", "", map[string]string{
			"Host": host, "Origin": "https://evil.example",
			"Access-Control-Request-Method": "GET", "Access-Control-Request-Headers": "authorization",
		})
		if resp.StatusCode != 403 {
			t.Errorf("%s: %d", host, resp.StatusCode)
		}
		for k := range resp.Header {
			if strings.HasPrefix(strings.ToLower(k), "access-control-") {
				t.Errorf("%s: %s sent", host, k)
			}
		}
	}
}

func TestEachRefusalHasItsCode(t *testing.T) {
	f := newFixture(t, testUI, tunnel)
	pubHost := "cq98w0hc-8460.jpe1.devtunnels.ms"
	envs := "/wei/1.0/environments"

	check := func(name, method, path string, hdr map[string]string, status int, code string) {
		t.Helper()
		resp, body := f.req(method, path, "", hdr)
		if resp.StatusCode != status || codeOf(t, body) != code {
			t.Errorf("%s: %d %s, want %d %s", name, resp.StatusCode, body, status, code)
		}
	}
	check("host", "GET", envs, map[string]string{"Host": "evil.example"}, 403, "host_not_allowed")
	check("host for a page asking for JSON", "GET", "/", map[string]string{"Host": "evil.example", "Accept": "application/json"}, 403, "host_not_allowed")
	check("origin at a public host", "GET", envs, map[string]string{"Host": pubHost, "Origin": "https://evil.example"}, 403, "origin_not_allowed")
	check("origin at the loopback", "GET", envs, map[string]string{"Host": f.host, "Origin": "https://evil.example"}, 403, "origin_not_allowed")
	check("terminal without an Origin", "GET", envs+"/shop/machines/web/terminal?ticket=x", map[string]string{"Host": pubHost}, 403, "origin_not_allowed")
	check("unknown login", "POST", "/wei/1.0/sessions", map[string]string{"Host": pubHost, "Origin": tunnel}, 400, "")

	login := func(host, origin, tok string) (int, string) {
		hdr := map[string]string{"Host": host}
		if origin != "" {
			hdr["Origin"] = origin
		}
		resp, body := f.req("POST", "/wei/1.0/sessions", `{"login_token":"`+tok+`"}`, hdr)
		return resp.StatusCode, codeOf(t, body)
	}
	if st, c := login(pubHost, tunnel, "nonsense"); st != 401 || c != "login_unknown" {
		t.Errorf("unknown token: %d %s", st, c)
	}
	link, _ := f.auth.CreateLoginLink(tunnel)
	tok := strings.SplitN(link.URL, "#login=", 2)[1]
	if st, c := login(f.host, "", tok); st != 401 || c != "token_origin_mismatch" {
		t.Errorf("link for another address: %d %s", st, c)
	}
	if st, c := login(pubHost, tunnel, tok); st != 401 || c != "login_used" {
		t.Errorf("the link was spent by the attempt: %d %s", st, c)
	}
	// Expired, and the message says how long ago.
	link, _ = f.auth.CreateLoginLink(tunnel)
	tok = strings.SplitN(link.URL, "#login=", 2)[1]
	f.clk.advance(LoginTokenTTL + 5*time.Second)
	resp0, body0 := f.req("POST", "/wei/1.0/sessions", `{"login_token":"`+tok+`"}`, map[string]string{"Host": pubHost, "Origin": tunnel})
	if resp0.StatusCode != 401 || codeOf(t, body0) != "login_expired" || !strings.Contains(string(body0), "5s ago") {
		t.Errorf("expired: %d %s", resp0.StatusCode, body0)
	}
	// A session at another address.
	link, _ = f.auth.CreateLoginLink(tunnel)
	resp, body := f.req("POST", "/wei/1.0/sessions", `{"login_token":"`+strings.SplitN(link.URL, "#login=", 2)[1]+`"}`, map[string]string{"Host": pubHost, "Origin": tunnel})
	var sec struct{ Metadata api.Secret }
	_ = json.Unmarshal(body, &sec)
	if resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	hdr := bearer(sec.Metadata.Token)
	hdr["Host"] = f.host
	check("session at another address", "GET", envs, hdr, 401, "token_origin_mismatch")
	check("no session", "GET", envs, map[string]string{"Host": f.host}, 401, "")
}

func TestRefusalsAreLoggedOncePerMinuteWithoutSecrets(t *testing.T) {
	f := newFixture(t, testUI, tunnel)
	hdr := func(origin string) map[string]string {
		return map[string]string{
			"Host": "evil.example", "Origin": origin, "X-Forwarded-Host": "cq98w0hc-8460.jpe1.devtunnels.ms",
			"X-Forwarded-Proto": "https", "Authorization": "Bearer SECRET-SESSION-TOKEN", "X-Wei-Token": "SECRET-TOKEN-HEADER",
		}
	}
	for i := 0; i < 5; i++ {
		f.req("GET", "/wei/1.0/environments?ticket=SECRET-TICKET", "", hdr("https://a.example"))
	}
	f.req("GET", "/wei/1.0/environments", "", hdr("https://b.example"))
	logs := f.log.String()
	var lines []string
	for _, l := range strings.Split(logs, "\n") {
		if strings.Contains(l, "web UI request refused") {
			lines = append(lines, l)
		}
	}
	if len(lines) != 2 {
		t.Fatalf("%d refusal lines, want 2 (one per distinct Origin):\n%s", len(lines), logs)
	}
	for _, want := range []string{"rule=host_not_allowed", "host=evil.example", "origin=https://a.example",
		"x_forwarded_host=cq98w0hc-8460.jpe1.devtunnels.ms", "x_forwarded_proto=https", "path=/wei/1.0/environments",
		tunnel, "http://127.0.0.1:", "ui --public-url"} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("log line lacks %q:\n%s", want, lines[0])
		}
	}
	for _, secret := range []string{"SECRET-SESSION-TOKEN", "SECRET-TICKET", "SECRET-TOKEN-HEADER", "Bearer"} {
		if strings.Contains(logs, secret) {
			t.Errorf("the log has %q:\n%s", secret, logs)
		}
	}
	// Later the same refusal is logged again.
	var l refusalLog
	k := refusalKey{"r", "h", "o"}
	t0 := time.Now()
	if !l.allow(k, t0) || l.allow(k, t0.Add(59*time.Second)) || !l.allow(k, t0.Add(61*time.Second)) {
		t.Error("rate limit is not once a minute")
	}
}

func TestRefusedPageForAPerson(t *testing.T) {
	f := newFixture(t, testUI, "https://listed.example")
	resp, body := f.req("GET", "/", "", map[string]string{
		"Host": "a&b'c.example", "Accept": "text/html,application/xhtml+xml",
		"X-Forwarded-Host": "tunnel.example",
	})
	page := string(body)
	if resp.StatusCode != 403 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if got := resp.Header.Get("Content-Security-Policy"); got != "default-src 'none'" {
		t.Errorf("CSP: %q", got)
	}
	for _, want := range []string{"not allowed", "a&amp;b&#39;c.example", "The proxy in front says", "tunnel.example", "ui --public-url", "journalctl"} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q:\n%s", want, page)
		}
	}
	if strings.Contains(page, "<script") || strings.Contains(strings.ToLower(page), "<style") || strings.Contains(page, "listed.example") {
		t.Errorf("page has a script or style, or lists the configuration:\n%s", page)
	}
	// Not a page: the API and a client that doesn't ask for HTML.
	resp, body = f.req("GET", "/wei/1.0/environments", "", map[string]string{"Host": "evil.example", "Accept": "text/html"})
	if codeOf(t, body) != "host_not_allowed" || strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		t.Errorf("API: %s %s", resp.Header.Get("Content-Type"), body)
	}
}

// Behind an identity-aware proxy, which owns Authorization, the page sends its
// token in X-Wei-Token; the identity headers the proxy adds are not
// credentials.
func TestTokenHeaderForIdentityAwareProxies(t *testing.T) {
	f := newFixture(t, testUI, tunnel)
	pubHost := "cq98w0hc-8460.jpe1.devtunnels.ms"
	ses, st := f.redeemAtTunnel(pubHost)
	if st != 200 {
		t.Fatalf("login: %d", st)
	}
	get := func(h map[string]string) int {
		h["Host"] = pubHost
		resp, _ := f.req("GET", "/wei/1.0/environments", "", h)
		return resp.StatusCode
	}
	if got := get(map[string]string{"X-Wei-Token": ses}); got != 200 {
		t.Errorf("token header: %d", got)
	}
	// The proxy's own credential in Authorization does not get in the way, and wins nothing.
	if got := get(map[string]string{"X-Wei-Token": ses, "Authorization": "Bearer the-proxys-own-id-token"}); got != 200 {
		t.Errorf("token header beside a proxy's Authorization: %d", got)
	}
	if got := get(map[string]string{"Authorization": "Bearer " + ses}); got != 200 {
		t.Errorf("Authorization still works for API clients: %d", got)
	}
	if got := get(map[string]string{"X-Wei-Token": "wrong", "Authorization": "Bearer " + ses}); got != 401 {
		t.Errorf("a wrong token header must not fall back: %d", got)
	}
	// What an identity-aware proxy asserts is never a login.
	for _, h := range []map[string]string{
		{"X-Goog-Authenticated-User-Email": "accounts.google.com:me@example.com", "X-Goog-Iap-Jwt-Assertion": "eyJ.x.y"},
		{"Cf-Access-Authenticated-User-Email": "me@example.com", "Cf-Access-Jwt-Assertion": "eyJ.x.y"},
		{"X-Forwarded-User": "me", "X-Forwarded-Email": "me@example.com", "Remote-User": "me", "X-Auth-Request-User": "me"},
	} {
		if got := get(h); got != 401 {
			t.Errorf("%v authenticated: %d", h, got)
		}
	}
	// The same token header carries an MCP token when the proxy owns Authorization.
	tok, err := f.tokens.Create(api.MCPTokenRequest{Name: "t", Environments: []string{"shop"}, Allow: []api.MCPAllow{api.AllowTerminal}})
	if err != nil {
		t.Fatal(err)
	}
	h := mcpHeaders(map[string]string{"X-Wei-Token": tok.Token, "Authorization": "Bearer the-proxys-own-id-token"})
	h["Host"] = pubHost
	if resp, body := f.req("POST", "/mcp", initialize, h); resp.StatusCode != 200 {
		t.Errorf("MCP with the token header: %d %s", resp.StatusCode, body)
	}
	h = mcpHeaders(map[string]string{"X-Wei-Token": ses})
	h["Host"] = pubHost
	if resp, _ := f.req("POST", "/mcp", initialize, h); resp.StatusCode != 401 {
		t.Errorf("a web session in the token header at /mcp: %d", resp.StatusCode)
	}
}

// redeemAtTunnel logs in at the tunnel's address as the page does.
func (f *fixture) redeemAtTunnel(host string) (string, int) {
	f.t.Helper()
	link, err := f.auth.CreateLoginLink(tunnel)
	if err != nil {
		f.t.Fatal(err)
	}
	resp, body := f.req("POST", "/wei/1.0/sessions", `{"login_token":"`+strings.SplitN(link.URL, "#login=", 2)[1]+`"}`, map[string]string{"Host": host, "Origin": tunnel})
	var sec struct{ Metadata api.Secret }
	_ = json.Unmarshal(body, &sec)
	return sec.Metadata.Token, resp.StatusCode
}

// proxyTo starts a reverse proxy in front of the fixture that behaves like a
// VS Code / Microsoft dev tunnel by default: it rewrites the Host to what is
// given, keeps the browser's Origin, and adds X-Forwarded-Host and
// X-Forwarded-Proto. It returns its address.
func (f *fixture) proxyTo(rewrite string) string {
	f.t.Helper()
	target, _ := url.Parse(f.ts.URL)
	p := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(target)
		r.Out.Host = rewrite
		r.Out.Header.Set("X-Forwarded-Host", r.In.Host)
		r.Out.Header.Set("X-Forwarded-Proto", "https")
	}}
	ps := httptest.NewServer(p)
	f.t.Cleanup(ps.Close)
	return ps.Listener.Addr().String()
}

// viaProxy plays the page: a POST carries the Origin a browser adds, every call
// carries the declared origin (X-Wei-Origin), as the web client does.
type viaProxy struct {
	f    *fixture
	addr string
	page string
}

func (v viaProxy) do(method, path, body, tok string, extra map[string]string) (*http.Response, []byte) {
	hdr := map[string]string{OriginHeader: v.page}
	if method == "POST" || method == "PUT" || method == "DELETE" {
		hdr["Origin"] = v.page
	}
	if tok != "" {
		hdr["Authorization"] = "Bearer " + tok
	}
	for k, val := range extra {
		if val == "" {
			delete(hdr, k)
		} else {
			hdr[k] = val
		}
	}
	req, _ := http.NewRequest(method, "http://"+v.addr+path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, val := range hdr {
		req.Header.Set(k, val)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		v.f.t.Fatal(err)
	}
	defer resp.Body.Close()
	var b strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		b.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return resp, []byte(b.String())
}

func (v viaProxy) dialWS(path, origin string) int {
	v.f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	h := http.Header{}
	if origin != "" {
		h.Set("Origin", origin)
	}
	c, resp, err := websocket.Dial(ctx, "ws://"+v.addr+path, &websocket.DialOptions{HTTPHeader: h})
	if err != nil {
		if resp == nil {
			v.f.t.Fatalf("dial: %v", err)
		}
		return resp.StatusCode
	}
	c.CloseNow()
	return 101
}

// Behind a tunnel that rewrites Host to the loopback address and keeps Origin,
// the page, its login, its API calls, its event stream and its WebSockets work
// at the public URL.
func TestTunnelThatRewritesHostToLoopback(t *testing.T) {
	for _, host := range []string{"localhost:PORT", "127.0.0.1:PORT", "localhost"} {
		t.Run("Host "+host, func(t *testing.T) {
			f := newFixture(t, testUI, tunnel, "http://localhost:9000")
			v := viaProxy{f: f, addr: f.proxyTo(strings.Replace(host, "PORT", f.port, 1)), page: tunnel}
			f.startShop()

			if resp, _ := v.do("GET", "/", "", "", map[string]string{OriginHeader: ""}); resp.StatusCode != 200 {
				t.Fatalf("page: %d", resp.StatusCode)
			}
			link, _ := f.auth.CreateLoginLink(tunnel)
			resp, body := v.do("POST", "/wei/1.0/sessions", `{"login_token":"`+strings.SplitN(link.URL, "#login=", 2)[1]+`"}`, "", nil)
			if resp.StatusCode != 200 {
				t.Fatalf("login: %d %s", resp.StatusCode, body)
			}
			var sec struct{ Metadata api.Secret }
			_ = json.Unmarshal(body, &sec)
			tok := sec.Metadata.Token

			// A same-origin GET has no Origin; the declared one says where the page is.
			if resp, body := v.do("GET", "/wei/1.0/environments", "", tok, nil); resp.StatusCode != 200 {
				t.Fatalf("GET: %d %s", resp.StatusCode, body)
			}
			// Without it the request is for the loopback origin, which the session was not made for.
			resp, body = v.do("GET", "/wei/1.0/environments", "", tok, map[string]string{OriginHeader: ""})
			if resp.StatusCode != 401 || codeOf(t, body) != "token_origin_mismatch" {
				t.Errorf("GET without the declared origin: %d %s", resp.StatusCode, body)
			}
			if got := f.useAt(tok, f.host); got != 401 {
				t.Errorf("session of the public URL at the loopback: %d", got)
			}
			// The event stream.
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			req, _ := http.NewRequestWithContext(ctx, "GET", "http://"+v.addr+"/wei/1.0/events", nil)
			req.Header.Set("Authorization", "Bearer "+tok)
			req.Header.Set(OriginHeader, tunnel)
			er, err := http.DefaultClient.Do(req)
			if err != nil || er.StatusCode != 200 || !strings.HasPrefix(er.Header.Get("Content-Type"), "text/event-stream") {
				t.Errorf("events: %v %v", err, er)
			}
			cancel()
			if er != nil {
				er.Body.Close()
			}

			// WebSockets: the browser sends the page's Origin on the upgrade.
			ticket := func() string {
				resp, body := v.do("POST", "/wei/1.0/environments/shop/machines/web/:terminal-ticket", "", tok, nil)
				if resp.StatusCode != 200 {
					t.Fatalf("ticket: %d %s", resp.StatusCode, body)
				}
				_ = json.Unmarshal(body, &sec)
				return "/wei/1.0/environments/shop/machines/web/terminal?ticket=" + url.QueryEscape(sec.Metadata.Token)
			}
			if code := v.dialWS(ticket(), tunnel); code != 101 {
				t.Fatalf("terminal through the tunnel: %d", code)
			}
			if code := v.dialWS(ticket(), "https://evil.example"); code != 403 {
				t.Errorf("terminal from another site: %d", code)
			}
			if code := v.dialWS(ticket(), ""); code != 403 {
				t.Errorf("terminal without an Origin: %d", code)
			}

			// What must still be refused.
			for name, c := range map[string]struct{ declared, origin string }{
				"another site's Origin":                {"", "https://evil.example"},
				"another site's declared origin":       {"https://evil.example", ""},
				"an Origin of a loopback-named URL":    {"", "http://localhost:9000"},
				"a declared loopback-named URL":        {"http://localhost:9000", ""},
				"declared and Origin that differ":      {tunnel, "https://evil.example"},
				"the right host with the wrong scheme": {"http://cq98w0hc-8460.jpe1.devtunnels.ms", ""},
			} {
				resp, body := v.do("GET", "/wei/1.0/environments", "", tok, map[string]string{OriginHeader: c.declared, "Origin": c.origin})
				if resp.StatusCode != 403 || codeOf(t, body) != "origin_not_allowed" {
					t.Errorf("%s: %d %s", name, resp.StatusCode, body)
				}
			}
			// X-Forwarded-* never decide.
			resp, _ = v.do("GET", "/wei/1.0/environments", "", tok, map[string]string{OriginHeader: "", "X-Forwarded-Host": "cq98w0hc-8460.jpe1.devtunnels.ms"})
			if resp.StatusCode != 401 {
				t.Errorf("X-Forwarded-Host changed the origin: %d", resp.StatusCode)
			}
		})
	}
}

// A name without a port is accepted as the loopback only while a public URL is listed.
func TestPortlessLoopbackHostNeedsAPublicURL(t *testing.T) {
	f := newFixture(t, testUI)
	if resp, _ := f.req("GET", "/", "", map[string]string{"Host": "localhost"}); resp.StatusCode != 403 {
		t.Errorf("without public URLs: %d", resp.StatusCode)
	}
	f = newFixture(t, testUI, tunnel)
	if resp, _ := f.req("GET", "/", "", map[string]string{"Host": "localhost"}); resp.StatusCode != 200 {
		t.Errorf("with a public URL: %d", resp.StatusCode)
	}
	if resp, _ := f.req("GET", "/", "", map[string]string{"Host": "localhost:1"}); resp.StatusCode != 403 {
		t.Errorf("another port: %d", resp.StatusCode)
	}
}
