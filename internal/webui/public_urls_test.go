package webui

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/rest/provision"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

var publicSet = []string{"http://localhost:9000", "https://devbox.example.ts.net", "https://proxy.example:8443", "http://[::1]:9100"}

func TestHostAndOriginWithPublicURLs(t *testing.T) {
	f := newFixture(t, testUI, publicSet...)
	loop := f.host
	tests := []struct {
		name         string
		host, origin string
		want         int
	}{
		{"loopback, no origin", loop, "", 200},
		{"loopback, own origin", loop, "http://" + loop, 200},
		{"loopback name, own port", "localhost:" + f.port, "http://localhost:" + f.port, 200},
		{"loopback other port, unlisted", "127.0.0.1:9000", "", 403},
		{"localhost other port, unlisted", "localhost:9001", "", 403},
		{"listed localhost:9000", "localhost:9000", "", 200},
		{"listed localhost:9000 with its origin", "localhost:9000", "http://localhost:9000", 200},
		{"listed localhost:9000, origin of the listener", "localhost:9000", "http://" + loop, 403},
		{"listed localhost:9000, other port in origin", "localhost:9000", "http://localhost:9001", 403},
		{"listed localhost:9000, https origin", "localhost:9000", "https://localhost:9000", 403},
		{"127.0.0.1:9000 is not localhost:9000", "127.0.0.1:9000", "http://127.0.0.1:9000", 403},
		{"https host, https origin", "devbox.example.ts.net", "https://devbox.example.ts.net", 200},
		{"https host, no origin", "devbox.example.ts.net", "", 200},
		{"https host, http origin", "devbox.example.ts.net", "http://devbox.example.ts.net", 403},
		{"https host with its default port", "devbox.example.ts.net:443", "https://devbox.example.ts.net", 200},
		{"https host, port 80", "devbox.example.ts.net:80", "", 403},
		{"https host, other port", "devbox.example.ts.net:8443", "", 403},
		{"https host in capitals", "DevBox.Example.TS.net", "https://devbox.example.ts.net", 200},
		{"https host, origin with explicit default port", "devbox.example.ts.net", "https://devbox.example.ts.net:443", 403},
		{"https host, origin of the loopback", "devbox.example.ts.net", "http://" + loop, 403},
		// A tunnel that rewrites Host to the loopback address keeps the browser's Origin (proxy_test.go).
		{"loopback host, public origin", loop, "https://devbox.example.ts.net", 200},
		{"loopback host, unlisted origin", loop, "https://evil.example", 403},
		{"loopback host, origin of a loopback-named entry", loop, "http://localhost:9000", 403},
		{"loopback host, entry origin with another scheme", loop, "http://devbox.example.ts.net", 403},
		{"proxy with a port", "proxy.example:8443", "https://proxy.example:8443", 200},
		{"proxy without its port", "proxy.example", "", 403},
		{"proxy on the default port", "proxy.example:443", "", 403},
		{"ipv6 literal", "[::1]:9100", "http://[::1]:9100", 200},
		{"ipv6 literal, other port", "[::1]:9101", "", 403},
		{"unlisted host", "evil.example", "", 403},
		{"unlisted subdomain", "x.devbox.example.ts.net", "", 403},
		{"a listed host as a suffix", "evildevbox.example.ts.net", "", 403},
		{"listed host with a path-like tail", "devbox.example.ts.net:443:80", "", 403},
		{"empty port", "devbox.example.ts.net:", "", 403},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hdr := map[string]string{"Host": tt.host}
			if tt.origin != "" {
				hdr["Origin"] = tt.origin
			}
			resp, body := f.req("GET", "/", "", hdr)
			if resp.StatusCode != tt.want {
				t.Fatalf("%d, want %d: %s", resp.StatusCode, tt.want, body)
			}
		})
	}

	// Nothing a proxy adds changes which address a request is for.
	resp, _ := f.req("GET", "/", "", map[string]string{"Host": "evil.example", "X-Forwarded-Host": "devbox.example.ts.net", "Forwarded": "host=devbox.example.ts.net;proto=https"})
	if resp.StatusCode != 403 {
		t.Errorf("X-Forwarded-Host was believed: %d", resp.StatusCode)
	}
	resp, _ = f.req("GET", "/", "", map[string]string{"Host": "devbox.example.ts.net", "Origin": "https://devbox.example.ts.net", "X-Forwarded-Host": "evil.example", "X-Forwarded-Proto": "http"})
	if resp.StatusCode != 200 {
		t.Errorf("X-Forwarded-* changed the answer: %d", resp.StatusCode)
	}
	// A refused Host gets the CSP that allows nothing.
	resp, _ = f.req("GET", "/", "", map[string]string{"Host": "evil.example"})
	if got := resp.Header.Get("Content-Security-Policy"); got != "default-src 'none'" {
		t.Errorf("CSP of a refused host: %q", got)
	}
}

func TestPublicURLsOff(t *testing.T) {
	f := newFixture(t, testUI)
	for _, h := range []string{"localhost:9000", "devbox.example.ts.net", "127.0.0.1:9000"} {
		if resp, _ := f.req("GET", "/", "", map[string]string{"Host": h}); resp.StatusCode != 403 {
			t.Errorf("%s: %d", h, resp.StatusCode)
		}
	}
	link, err := f.auth.CreateLoginLink("")
	if err != nil || link.LoopbackURL != "" || !strings.HasPrefix(link.URL, "http://"+f.host+"/#login=") {
		t.Fatalf("%+v %v", link, err)
	}
}

func TestCSPForPublicURLs(t *testing.T) {
	f := newFixture(t, testUI, publicSet...)
	get := func(host string) string {
		resp, _ := f.req("GET", "/", "", map[string]string{"Host": host})
		return resp.Header.Get("Content-Security-Policy")
	}
	if got := get(f.host); !strings.Contains(got, "connect-src 'self' ws://"+f.host+";") || strings.Contains(got, "wss:") {
		t.Errorf("loopback CSP changed: %s", got)
	}
	for host, want := range map[string]string{
		"devbox.example.ts.net:443": "connect-src 'self' ws://devbox.example.ts.net wss://devbox.example.ts.net;",
		"DEVBOX.example.ts.net":     "connect-src 'self' ws://devbox.example.ts.net wss://devbox.example.ts.net;",
		"proxy.example:8443":        "connect-src 'self' ws://proxy.example:8443 wss://proxy.example:8443;",
		"localhost:9000":            "connect-src 'self' ws://localhost:9000 wss://localhost:9000;",
		"[::1]:9100":                "connect-src 'self' ws://[::1]:9100 wss://[::1]:9100;",
	} {
		got := get(host)
		if !strings.Contains(got, want) {
			t.Errorf("%s: %s", host, got)
		}
		if strings.Contains(got, "'unsafe-eval'") || strings.Contains(got, "http:") || !strings.Contains(got, "frame-ancestors 'none'") {
			t.Errorf("%s: policy weakened: %s", host, got)
		}
	}
}

// loginAt makes a link for address ("" for the daemon's choice) and redeems it
// the way a browser at host would.
func (f *fixture) loginAt(address, host string) (string, int) {
	f.t.Helper()
	link, err := f.auth.CreateLoginLink(address)
	if err != nil {
		f.t.Fatal(err)
	}
	return f.redeem(link.URL, host)
}

func (f *fixture) redeem(link, host string) (string, int) {
	tok := strings.SplitN(link, "#login=", 2)[1]
	hdr := map[string]string{"Host": host}
	if host != f.host {
		hdr["Origin"] = originOf(host)
	}
	resp, body := f.req("POST", "/wei/1.0/sessions", `{"login_token":"`+tok+`"}`, hdr)
	var out struct{ Metadata api.Secret }
	_ = json.Unmarshal(body, &out)
	return out.Metadata.Token, resp.StatusCode
}

func originOf(host string) string {
	if strings.HasSuffix(host, ".ts.net") || strings.HasPrefix(host, "proxy.") {
		return "https://" + host
	}
	return "http://" + host
}

// useAt calls the API with a session from the address host.
func (f *fixture) useAt(tok, host string) int {
	hdr := bearer(tok)
	hdr["Host"] = host
	if host != f.host {
		hdr["Origin"] = originOf(host)
	}
	resp, _ := f.req("GET", "/wei/1.0/environments", "", hdr)
	return resp.StatusCode
}

func TestLoginsAndSessionsAreBoundToTheirOrigin(t *testing.T) {
	f := newFixture(t, testUI, publicSet...)
	const a, b = "devbox.example.ts.net", "localhost:9000"

	// A link made for A works at A, and the session works at A only.
	tok, code := f.loginAt("https://"+a, a)
	if code != 200 {
		t.Fatalf("login at its own origin: %d", code)
	}
	if got := f.useAt(tok, a); got != 200 {
		t.Errorf("session at its own origin: %d", got)
	}
	for _, other := range []string{b, f.host, "localhost:" + f.port} {
		if got := f.useAt(tok, other); got != 401 {
			t.Errorf("a session of %s was accepted at %s: %d", a, other, got)
		}
	}

	// A link for A is refused at B and at the loopback, and is burned there.
	for _, other := range []string{b, f.host} {
		link, _ := f.auth.CreateLoginLink("https://" + a)
		if _, code := f.redeem(link.URL, other); code != 401 {
			t.Errorf("link for %s redeemed at %s: %d", a, other, code)
		}
		if _, code := f.redeem(link.URL, a); code != 401 {
			t.Errorf("a link used at the wrong origin still worked: %d", code)
		}
	}
	// A loopback link is refused at a public URL, and the session it makes is
	// accepted at the loopback only (as before).
	lb, _ := f.auth.CreateLoginLink(f.srv.BaseURL())
	if _, code := f.redeem(lb.URL, a); code != 401 {
		t.Errorf("loopback link at a public URL: %d", code)
	}
	tok, code = f.loginAt(f.srv.BaseURL(), f.host)
	if code != 200 || f.useAt(tok, f.host) != 200 || f.useAt(tok, a) != 401 || f.useAt(tok, b) != 401 {
		t.Errorf("loopback session: %d", code)
	}
	// Any loopback name is the loopback origin.
	if f.useAt(tok, "localhost:"+f.port) != 200 {
		t.Error("the loopback session should work at localhost too")
	}

	// Without a request, the link is at the first public URL, with a second
	// one (its own token) for the loopback.
	link, err := f.auth.CreateLoginLink("")
	if err != nil || !strings.HasPrefix(link.URL, "http://localhost:9000/#login=") || !strings.HasPrefix(link.LoopbackURL, f.srv.BaseURL()+"/#login=") {
		t.Fatalf("%+v %v", link, err)
	}
	if strings.SplitN(link.URL, "=", 2)[1] == strings.SplitN(link.LoopbackURL, "=", 2)[1] {
		t.Error("both links carry the same token")
	}
	if _, code := f.redeem(link.URL, "localhost:9000"); code != 200 {
		t.Errorf("first link: %d", code)
	}
	if _, code := f.redeem(link.LoopbackURL, f.host); code != 200 {
		t.Errorf("loopback link: %d", code)
	}

	// Only listed addresses can be asked for.
	for _, bad := range []string{"https://evil.example", "http://devbox.example.ts.net", "http://127.0.0.1:1", "devbox", "https://devbox.example.ts.net/x"} {
		_, err := f.auth.CreateLoginLink(bad)
		var ue *provision.URLError
		if !errors.As(err, &ue) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestTerminalTicketsAreBoundToTheirOrigin(t *testing.T) {
	f := newFixture(t, testUI, "https://devbox.example.ts.net")
	f.startShop()
	tok, _ := f.loginAt("https://devbox.example.ts.net", "devbox.example.ts.net")
	issue := func(host string) string {
		hdr := bearer(tok)
		hdr["Host"] = host
		hdr["Origin"] = "https://devbox.example.ts.net"
		resp, body := f.req("POST", "/wei/1.0/environments/shop/machines/web/:terminal-ticket", "", hdr)
		if resp.StatusCode != 200 {
			t.Fatalf("%d %s", resp.StatusCode, body)
		}
		var out struct{ Metadata api.Secret }
		_ = json.Unmarshal(body, &out)
		return out.Metadata.Token
	}
	tk := issue("devbox.example.ts.net")
	// The ticket from the public origin, presented at the loopback.
	if _, code := f.dialWS(f.host, "/wei/1.0/environments/shop/machines/web/terminal?ticket="+url.QueryEscape(tk), "http://"+f.host); code != 401 {
		t.Errorf("ticket at another origin: %d", code)
	}
	tk = issue("devbox.example.ts.net")
	c, code := f.dialWS("devbox.example.ts.net", "/wei/1.0/environments/shop/machines/web/terminal?ticket="+url.QueryEscape(tk), "https://devbox.example.ts.net")
	if code != 101 {
		t.Fatalf("terminal through the public URL: %d", code)
	}
	c.CloseNow()
	// A proxy that writes the default port in the Host while the browser leaves
	// it out of the Origin: the library's own comparison would refuse this.
	tk = issue("devbox.example.ts.net")
	c, code = f.dialWS("devbox.example.ts.net:443", "/wei/1.0/environments/shop/machines/web/terminal?ticket="+url.QueryEscape(tk), "https://devbox.example.ts.net")
	if code != 101 {
		t.Fatalf("terminal with the default port in the Host: %d", code)
	}
	c.CloseNow()
	// What the websocket library would itself accept (Origin host == Host)
	// is still refused when the scheme is not the listed one.
	tk = issue("devbox.example.ts.net")
	if _, code := f.dialWS("devbox.example.ts.net", "/wei/1.0/environments/shop/machines/web/terminal?ticket="+url.QueryEscape(tk), "http://devbox.example.ts.net"); code != 403 {
		t.Errorf("http origin for an https entry: %d", code)
	}
}

// dialWS opens a WebSocket whose Host is host while the connection goes to
// the test server, as through a tunnel or a proxy.
func (f *fixture) dialWS(host, path, origin string) (*websocket.Conn, int) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	f.t.Cleanup(cancel)
	hc := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, f.host)
	}}}
	h := http.Header{}
	if origin != "" {
		h.Set("Origin", origin)
	}
	c, resp, err := websocket.Dial(ctx, "ws://"+host+path, &websocket.DialOptions{HTTPClient: hc, HTTPHeader: h})
	if err != nil {
		if resp == nil {
			f.t.Fatalf("dial: %v", err)
		}
		return nil, resp.StatusCode
	}
	return c, 101
}

// startShop creates environment "shop" with running machines web and a VM.
func (f *fixture) startShop() {
	f.t.Helper()
	tok := f.login()
	spec := `{"project_path":"/p","owner":{"uid":1,"gid":1},"machines":[{"name":"web","box":"b"},{"name":"vm","type":"vm","box":"images:debian/13/cloud"}]}`
	if resp, body := f.req("PUT", "/wei/1.0/environments/shop", spec, bearer(tok)); resp.StatusCode != 200 {
		f.t.Fatalf("%d %s", resp.StatusCode, body)
	}
	if resp, body := f.req("POST", "/wei/1.0/environments/shop/:up", `{"provision":"never"}`, bearer(tok)); resp.StatusCode != 202 {
		f.t.Fatalf("%d %s", resp.StatusCode, body)
	}
	waitFor(f.t, "the machines to run", func() bool {
		_, b := f.req("GET", "/wei/1.0/environments/shop", "", bearer(tok))
		return runningMachines(b) == 2
	})
}

// runningMachines counts the machines whose own state is running in an environment response. It decodes the body, since
// other fields (a machine's ssh state) read "running" too.
func runningMachines(body []byte) int {
	var resp struct {
		Metadata api.Environment `json:"metadata"`
	}
	if json.Unmarshal(body, &resp) != nil {
		return 0
	}
	n := 0
	for _, m := range resp.Metadata.Machines {
		if m.State == api.StateRunning {
			n++
		}
	}
	return n
}

func TestMCPThroughAPublicURLStillNeedsItsToken(t *testing.T) {
	f := newFixture(t, testUI, "https://devbox.example.ts.net")
	tok, err := f.tokens.Create(api.MCPTokenRequest{Name: "t", Environments: []string{"shop"}, Allow: []api.MCPAllow{api.AllowTerminal}})
	if err != nil {
		t.Fatal(err)
	}
	session, _ := f.loginAt("https://devbox.example.ts.net", "devbox.example.ts.net")
	host := map[string]string{"Host": "devbox.example.ts.net"}
	with := func(extra map[string]string) map[string]string {
		h := mcpHeaders(extra)
		h["Host"] = "devbox.example.ts.net"
		return h
	}
	_ = host
	// A client that is not a browser sends no Origin.
	if resp, body := f.req("POST", "/mcp", initialize, with(bearer(tok.Token))); resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	for name, h := range map[string]map[string]string{
		"no credential":   with(nil),
		"a web session":   with(bearer(session)),
		"wrong origin":    with(map[string]string{"Authorization": "Bearer " + tok.Token, "Origin": "http://devbox.example.ts.net"}),
		"unlisted host":   {"Host": "evil.example", "Authorization": "Bearer " + tok.Token, "Content-Type": "application/json", "Accept": "application/json, text/event-stream"},
		"loopback origin": with(map[string]string{"Authorization": "Bearer " + tok.Token, "Origin": "http://" + f.host}),
	} {
		resp, body := f.req("POST", "/mcp", initialize, h)
		if resp.StatusCode != 401 && resp.StatusCode != 403 {
			t.Errorf("%s: %d %s", name, resp.StatusCode, body)
		}
	}
	if resp, _ := f.req("POST", "/mcp", initialize, with(map[string]string{"Authorization": "Bearer " + tok.Token, "Origin": "https://devbox.example.ts.net"})); resp.StatusCode != 200 {
		t.Errorf("own origin: %d", resp.StatusCode)
	}
}

// --- Run-time public URLs --------------------------------------------------------

func TestDynamicPublicURLExpires(t *testing.T) {
	f := newFixture(t, testUI)
	const host = "localhost:9000"
	if resp, _ := f.req("GET", "/", "", map[string]string{"Host": host}); resp.StatusCode != 403 {
		t.Fatalf("before it was added: %d", resp.StatusCode)
	}
	e, err := f.origins.Add("http://LOCALHOST:9000/", time.Hour)
	if err != nil || e.URL != "http://localhost:9000" || e.Source != api.PublicURLRuntime || !e.ExpiresAt.Equal(f.clk.now().Add(time.Hour)) {
		t.Fatalf("%+v %v", e, err)
	}
	tok, code := f.loginAt("http://localhost:9000", host)
	if code != 200 || f.useAt(tok, host) != 200 {
		t.Fatalf("login: %d", code)
	}
	// What the session opened: a screen, and an event stream.
	f2 := f
	f2.startShop()
	lsess := f.login()
	_ = lsess
	hdr := bearer(tok)
	hdr["Host"], hdr["Origin"] = host, "http://"+host
	resp, b := f.req("POST", "/wei/1.0/environments/shop/machines/vm/screens", `{"kind":"console"}`, hdr)
	if resp.StatusCode != 201 {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	var sc struct {
		Metadata struct{ ID, Ticket string }
	}
	_ = json.Unmarshal(b, &sc)
	c, code := f.dialWS(host, "/wei/1.0/environments/shop/machines/vm/screens/"+sc.Metadata.ID+"/channel?ticket="+sc.Metadata.Ticket, "http://"+host)
	if code != 101 {
		t.Fatalf("screen: %d", code)
	}
	defer c.CloseNow()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = c.Write(ctx, websocket.MessageBinary, spice.LinkMess{ChannelType: spice.ChannelMain}.Encode())
	if _, _, err := c.Read(ctx); err != nil {
		t.Fatal(err)
	}
	if f.fake.OpenScreens() != 1 {
		t.Fatalf("%d open screens", f.fake.OpenScreens())
	}

	f.clk.advance(59 * time.Minute)
	if f.useAt(tok, host) != 200 {
		t.Fatal("refused before it expired")
	}
	f.clk.advance(2 * time.Minute)
	f.origins.Sweep() // the daemon's ticker does this every few seconds
	if resp, _ := f.req("GET", "/", "", map[string]string{"Host": host}); resp.StatusCode != 403 {
		t.Errorf("after expiry: %d", resp.StatusCode)
	}
	if got := f.useAt(tok, host); got != 403 {
		t.Errorf("session after expiry: %d", got)
	}
	var rerr error
	for rerr == nil {
		_, _, rerr = c.Read(ctx)
	}
	waitFor(t, "the screen to close", func() bool { return f.fake.OpenScreens() == 0 })
	if got := f.auth.ValidSession(tok, "http://localhost:9000"); got {
		t.Error("the session survived its origin")
	}
	if !strings.Contains(f.log.String(), "public URL expired") || strings.Contains(f.log.String(), tok) {
		t.Errorf("log: %s", f.log.String())
	}
	// Added again, it is a new origin with no sessions.
	if _, err := f.origins.Add("http://localhost:9000", time.Hour); err != nil {
		t.Fatal(err)
	}
	if got := f.useAt(tok, host); got != 401 {
		t.Errorf("an old session at the re-added URL: %d", got)
	}
}

func TestExpiryIsNoticedWithoutARequest(t *testing.T) {
	f := newFixture(t, testUI)
	f.srv.opts.SweepInterval = 10 * time.Millisecond
	if _, err := f.origins.Add("http://localhost:9000", time.Minute); err != nil {
		t.Fatal(err)
	}
	tok, _ := f.loginAt("http://localhost:9000", "localhost:9000")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go f.srv.Serve(ln)
	t.Cleanup(func() { f.srv.Shutdown(context.Background()) })
	f.clk.advance(2 * time.Minute)
	waitFor(t, "the ticker to end the session", func() bool {
		f.auth.mu.Lock()
		defer f.auth.mu.Unlock()
		return len(f.auth.sessions) == 0
	})
	_ = tok
}

func TestRenewingKeepsSessions(t *testing.T) {
	f := newFixture(t, testUI)
	const host = "localhost:9000"
	f.origins.Add("http://localhost:9000", 10*time.Minute)
	tok, _ := f.loginAt("http://localhost:9000", host)
	f.clk.advance(9 * time.Minute)
	e, err := f.origins.Add("http://localhost:9000", time.Hour)
	if err != nil || !e.ExpiresAt.Equal(f.clk.now().Add(time.Hour)) {
		t.Fatalf("%+v %v", e, err)
	}
	f.clk.advance(30 * time.Minute) // past the first expiry
	if f.useAt(tok, host) != 200 {
		t.Error("renewing ended the session")
	}
	if n := len(f.origins.List()); n != 1 {
		t.Errorf("%d entries after renewing", n)
	}
	// Shortening is the same call: it sets the expiry.
	e, _ = f.origins.Add("http://localhost:9000", time.Minute)
	if !e.ExpiresAt.Equal(f.clk.now().Add(time.Minute)) {
		t.Errorf("%v", e.ExpiresAt)
	}
}

func TestRemovingEndsSessionsAndListing(t *testing.T) {
	f := newFixture(t, testUI, "https://devbox.example.ts.net")
	f.origins.Add("http://localhost:9000", time.Hour)
	f.origins.Add("http://localhost:9001", 2*time.Hour)
	tok, _ := f.loginAt("http://localhost:9000", "localhost:9000")
	other, _ := f.loginAt("http://localhost:9001", "localhost:9001")
	l := f.origins.List()
	if len(l) != 3 || l[0].Source != api.PublicURLConfig || l[0].ExpiresAt != nil || l[1].URL != "http://localhost:9000" || l[2].URL != "http://localhost:9001" {
		t.Fatalf("%+v", l)
	}
	if ok, err := f.origins.Remove("http://localhost:9000"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if f.useAt(tok, "localhost:9000") != 403 {
		t.Error("removed, still accepted")
	}
	if f.useAt(other, "localhost:9001") != 200 {
		t.Error("removing one ended another's session")
	}
	if ok, _ := f.origins.Remove("http://localhost:9000"); ok {
		t.Error("removed twice")
	}
	// The configured one can't be removed.
	if ok, _ := f.origins.Remove("https://devbox.example.ts.net"); ok {
		t.Error("removed a configured URL")
	}
	if _, err := f.origins.Remove("ftp://x"); err == nil {
		t.Error("bad URL")
	}
}

func TestDynamicPublicURLChecks(t *testing.T) {
	f := newFixture(t, testUI, "https://devbox.example.ts.net")
	for _, ttl := range []time.Duration{0, -time.Second, 24*time.Hour + time.Second, 500 * time.Millisecond} {
		if _, err := f.origins.Add("http://localhost:9000", ttl); err == nil {
			t.Errorf("ttl %s accepted", ttl)
		}
	}
	if _, err := f.origins.Add("http://localhost:9000", 24*time.Hour); err != nil {
		t.Error(err)
	}
	for _, bad := range []string{"", "ftp://x", "http://x/path", "http://*.x", "http://u@x", "http://x?y", "x:80",
		"https://devbox.example.ts.net",      // configured already
		"http://devbox.example.ts.net:443",   // same host and port as a configured one
		"http://localhost:9000"[:0] + "http", // not a URL
	} {
		_, err := f.origins.Add(bad, time.Hour)
		var ue *provision.URLError
		if !errors.As(err, &ue) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	// The cap.
	g := newFixture(t, testUI)
	for i := 0; i < api.PublicURLMax; i++ {
		if _, err := g.origins.Add("http://h"+string(rune('a'+i))+".example", time.Hour); err != nil {
			t.Fatal(i, err)
		}
	}
	if _, err := g.origins.Add("http://over.example", time.Hour); !errors.Is(err, provision.ErrTooManyURLs) {
		t.Errorf("past the cap: %v", err)
	}
	// Renewing one at the cap is fine, and an expired one makes room.
	if _, err := g.origins.Add("http://ha.example", time.Hour); err != nil {
		t.Error(err)
	}
	g.clk.advance(2 * time.Hour)
	if _, err := g.origins.Add("http://over.example", time.Hour); err != nil {
		t.Errorf("after expiry: %v", err)
	}
}

func TestPublicURLEndpointsAreForTheSocketOnly(t *testing.T) {
	f := newFixture(t, testUI)
	tok := f.login()
	for _, r := range []struct{ method, path, body string }{
		{"GET", "/wei/1.0/public-urls", ""},
		{"POST", "/wei/1.0/public-urls", `{"url":"http://localhost:9000"}`},
		{"DELETE", "/wei/1.0/public-urls?url=http://localhost:9000", ""},
		{"POST", "/wei/1.0/login-links", ""},
	} {
		if resp, _ := f.req(r.method, r.path, r.body, bearer(tok)); resp.StatusCode != 403 {
			t.Errorf("%s %s: %d", r.method, r.path, resp.StatusCode)
		}
	}
	if len(f.origins.List()) != 0 {
		t.Error("a web session added a public URL")
	}
}
