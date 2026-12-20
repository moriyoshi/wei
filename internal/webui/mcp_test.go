package webui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/termsession"
)

const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`

func mcpHeaders(extra map[string]string) map[string]string {
	h := map[string]string{"Content-Type": "application/json", "Accept": "application/json, text/event-stream"}
	for k, v := range extra {
		h[k] = v
	}
	return h
}

func TestMCPEndpointExistsOnlyWithATokenAndOnlyForIt(t *testing.T) {
	f := newFixture(t, testUI)
	session := f.login()

	// No token, no endpoint: it can't be found, not even with a login.
	for name, h := range map[string]map[string]string{"nothing": mcpHeaders(nil), "a session": mcpHeaders(bearer(session))} {
		if resp, _ := f.req("POST", "/mcp", initialize, h); resp.StatusCode != 404 {
			t.Errorf("%s, with no token made: %d", name, resp.StatusCode)
		}
	}

	tok, err := f.tokens.Create(api.MCPTokenRequest{Name: "t", Environments: []string{"shop"}, Allow: []api.MCPAllow{api.AllowTerminal}})
	if err != nil {
		t.Fatal(err)
	}

	for name, h := range map[string]map[string]string{
		"nothing":               mcpHeaders(nil),
		"a web session":         mcpHeaders(bearer(session)),
		"the token as a cookie": mcpHeaders(map[string]string{"Cookie": "session=" + tok.Token}),
		"basic auth":            mcpHeaders(map[string]string{"Authorization": "Basic Zm9vOmJhcg=="}),
		"wrong token":           mcpHeaders(bearer("ipm_" + strings.Repeat("a", 59))),
	} {
		resp, body := f.req("POST", "/mcp", initialize, h)
		if resp.StatusCode != 401 || resp.Header.Get("WWW-Authenticate") == "" {
			t.Errorf("%s: %d %s", name, resp.StatusCode, body)
		}
	}
	// The token is no web session either.
	if resp, _ := f.req("GET", "/wei/1.0/environments", "", bearer(tok.Token)); resp.StatusCode != 401 {
		t.Errorf("a token opened the API: %d", resp.StatusCode)
	}
	// In particular not the route that shows a Windows machine's console password, nor the one that resets it.
	for _, rt := range [][2]string{{"GET", "/wei/1.0/environments/shop/machines/web/sign-in"}, {"POST", "/wei/1.0/environments/shop/machines/web/:reset-sign-in"}, {"POST", "/wei/1.0/environments/shop/machines/web/screens/0123456789abcdef0123456789abcdef/type-password"}} {
		if resp, _ := f.req(rt[0], rt[1], "", bearer(tok.Token)); resp.StatusCode != 401 {
			t.Errorf("a token reached %s: %d", rt[1], resp.StatusCode)
		}
	}
	// And the other way: a login doesn't make a token.
	if resp, _ := f.req("POST", "/wei/1.0/mcp/tokens", `{"environments":["*"],"allow":["terminal"]}`, bearer(session)); resp.StatusCode != 403 {
		t.Errorf("a web session made a token: %d", resp.StatusCode)
	}

	resp, body := f.req("POST", "/mcp", initialize, mcpHeaders(bearer(tok.Token)))
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"protocolVersion"`) {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}

	// The same Host and Origin rules as for the rest of the listener.
	for name, h := range map[string]map[string]string{
		"another origin": mcpHeaders(map[string]string{"Authorization": "Bearer " + tok.Token, "Origin": "http://evil.example"}),
		"another host":   mcpHeaders(map[string]string{"Authorization": "Bearer " + tok.Token, "Host": "evil.example"}),
		"a null origin":  mcpHeaders(map[string]string{"Authorization": "Bearer " + tok.Token, "Origin": "null"}),
	} {
		resp, body := f.req("POST", "/mcp", initialize, h)
		if resp.StatusCode != 403 && resp.StatusCode != 421 && resp.StatusCode != 400 {
			t.Errorf("%s: %d %s", name, resp.StatusCode, body)
		}
	}
	// The listener's own origin is fine (a browser-based client on this page).
	if resp, _ := f.req("POST", "/mcp", initialize, mcpHeaders(map[string]string{"Authorization": "Bearer " + tok.Token, "Origin": "http://" + f.host})); resp.StatusCode != 200 {
		t.Errorf("own origin: %d", resp.StatusCode)
	}
	// No CORS: a page elsewhere can't read an answer.
	resp, _ = f.req("OPTIONS", "/mcp", "", map[string]string{"Origin": "http://evil.example", "Access-Control-Request-Method": "POST"})
	if resp.Header.Get("Access-Control-Allow-Origin") != "" || resp.StatusCode == 200 {
		t.Errorf("preflight: %d %v", resp.StatusCode, resp.Header)
	}
	if resp, _ := f.req("GET", "/mcp", "", bearer(tok.Token)); resp.StatusCode != 405 && resp.StatusCode != 404 {
		t.Errorf("GET: %d", resp.StatusCode)
	}

	// Revoked, it stops at once; with the last token gone the endpoint is too.
	if ok, err := f.tokens.Revoke(tok.ID); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if resp, _ := f.req("POST", "/mcp", initialize, mcpHeaders(bearer(tok.Token))); resp.StatusCode != 404 {
		t.Errorf("revoked: %d", resp.StatusCode)
	}
}

func TestMCPTokenExpiryStopsTheEndpointRequest(t *testing.T) {
	f := newFixture(t, testUI)
	now := time.Now()
	f.tokens.SetClock(func() time.Time { return now })
	short, _ := f.tokens.Create(api.MCPTokenRequest{Environments: []string{"*"}, Allow: []api.MCPAllow{api.AllowTerminal}, ExpiresIn: 60})
	if resp, _ := f.req("POST", "/mcp", initialize, mcpHeaders(bearer(short.Token))); resp.StatusCode != 200 {
		t.Fatalf("%d", resp.StatusCode)
	}
	now = now.Add(2 * time.Minute)
	long, _ := f.tokens.Create(api.MCPTokenRequest{Environments: []string{"*"}, Allow: []api.MCPAllow{api.AllowTerminal}})
	_ = long
	if resp, _ := f.req("POST", "/mcp", initialize, mcpHeaders(bearer(short.Token))); resp.StatusCode != 401 {
		t.Fatalf("expired: %d", resp.StatusCode)
	}
}

func TestWatchingATerminalSessionTakesATicketOfItsOwn(t *testing.T) {
	f := newFixture(t, testUI)
	tok := f.login()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	spec := `{"project_path":"/p","owner":{"uid":1,"gid":1},"machines":[{"name":"web","box":"b"}]}`
	if resp, body := f.req("PUT", "/wei/1.0/environments/shop", spec, bearer(tok)); resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	resp, body := f.req("POST", "/wei/1.0/environments/shop/:up", `{"provision":"never"}`, bearer(tok))
	var op struct{ Metadata api.Operation }
	json.Unmarshal(body, &op)
	if resp.StatusCode != 202 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	for range 3000 {
		if o, _ := f.mgr.Get(op.Metadata.ID); o.Status != api.OpRunning {
			break
		}
		time.Sleep(time.Millisecond)
	}
	s, err := f.terms.Open(ctx, termsession.OpenRequest{Owner: "token:aaaa", Env: "shop", Machine: "web"})
	if err != nil {
		t.Fatal(err)
	}

	ticketFor := func(path string) string {
		resp, body := f.req("POST", path, "", bearer(tok))
		if resp.StatusCode != 200 {
			t.Fatalf("%d %s", resp.StatusCode, body)
		}
		var out struct{ Metadata api.Secret }
		json.Unmarshal(body, &out)
		return out.Metadata.Token
	}
	dial := func(id, ticket, origin string) (*websocket.Conn, int) {
		u := "ws://" + f.host + "/wei/1.0/terminal-sessions/" + id + "/watch"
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
	own := "http://" + f.host

	sessionTicket := func() string { return ticketFor("/wei/1.0/terminal-sessions/" + s.ID() + "/:watch-ticket") }
	tk := sessionTicket()
	for name, c := range map[string]struct {
		ticket, origin string
		want           int
	}{
		"no ticket":      {"", own, 401},
		"no origin":      {tk, "", 403},
		"another origin": {sessionTicket(), "http://evil.example", 403}, // spent: the origin is checked when upgrading
	} {
		if conn, code := dial(s.ID(), c.ticket, c.origin); code != c.want {
			if conn != nil {
				conn.CloseNow()
			}
			t.Errorf("%s: %d", name, code)
		}
	}
	// A ticket for a machine's terminal doesn't open a session, and a
	// session's doesn't open another.
	machineTicket := ticketFor("/wei/1.0/environments/shop/machines/web/:terminal-ticket")
	if conn, code := dial(s.ID(), machineTicket, own); code != 401 {
		if conn != nil {
			conn.CloseNow()
		}
		t.Errorf("a machine's ticket: %d", code)
	}
	if conn, code := dial("term_0000000000000000", sessionTicket(), own); code != 401 {
		if conn != nil {
			conn.CloseNow()
		}
		t.Errorf("another session's id with this ticket: %d", code)
	}
	// The right use works, once.
	c, code := dial(s.ID(), tk, own)
	if code != 101 {
		t.Fatalf("%d", code)
	}
	c.CloseNow()
	if _, code := dial(s.ID(), tk, own); code != 401 {
		t.Errorf("a ticket used twice: %d", code)
	}
}
