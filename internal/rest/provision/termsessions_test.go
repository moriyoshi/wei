package provision_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/mcpauth"
	"github.com/moriyoshi/wei/internal/rest/provision"
	"github.com/moriyoshi/wei/internal/termsession"
)

func (e *env) openTerm(owner string) *termsession.Session {
	e.t.Helper()
	if e.fake == nil {
		e.t.Fatal("no fake")
	}
	s, err := e.terms.Open(context.Background(), termsession.OpenRequest{Owner: owner, Client: "test", Env: "shop", Machine: "web"})
	if err != nil {
		e.t.Fatal(err)
	}
	return s
}

func (e *env) shopUp() {
	e.t.Helper()
	e.put("shop")
	e.waitOp(e.do("POST", "/environments/shop/:up", `{"machines":["web"],"provision":"never"}`))
}

func TestTerminalSessionsListGetClose(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.shopUp()
	if r := e.do("GET", "/terminal-sessions", nil); r.status != 200 || len(r.meta()["sessions"].([]any)) != 0 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	s := e.openTerm("token:aaaa")
	other := e.openTerm("uid:1000")

	r := e.do("GET", "/terminal-sessions", nil)
	if r.status != 200 || len(r.meta()["sessions"].([]any)) != 2 {
		t.Fatalf("a person sees every owner's sessions: %d %s", r.status, r.raw)
	}
	r = e.do("GET", "/terminal-sessions/"+s.ID(), nil)
	m := r.meta()
	if r.status != 200 || m["owner"] != "token:aaaa" || m["environment"] != "shop" || m["state"] != "running" || m["controller"] != "client" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	for _, id := range []string{"term_0000000000000000", "nonsense", "..%2F..", "term_ZZ"} {
		if r := e.do("GET", "/terminal-sessions/"+id, nil); r.status != 404 {
			t.Errorf("%s: %d", id, r.status)
		}
		if r := e.do("DELETE", "/terminal-sessions/"+id, nil); r.status != 404 {
			t.Errorf("delete %s: %d", id, r.status)
		}
	}
	if r := e.do("DELETE", "/terminal-sessions/"+s.ID(), nil); r.status != 204 && r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	select {
	case <-s.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("closing didn't end the session")
	}
	if !other.Running() {
		t.Fatal("another session ended")
	}
	r = e.do("GET", "/terminal-sessions/"+s.ID(), nil)
	if r.status != 200 || r.meta()["state"] != "ended" || r.meta()["reason"] == "" {
		t.Fatalf("an ended session stays readable: %d %s", r.status, r.raw)
	}
	// Closing it again is harmless.
	if r := e.do("DELETE", "/terminal-sessions/"+s.ID(), nil); r.status >= 300 {
		t.Fatalf("%d", r.status)
	}
}

func TestTerminalSessionTicket(t *testing.T) {
	e := newEnv(t, provision.Web)
	e.shopUp()
	s := e.openTerm("token:aaaa")
	r := e.do("POST", "/terminal-sessions/"+s.ID()+"/:watch-ticket", nil)
	if r.status != 200 || r.meta()["token"] != "ticket-terminal-session-"+s.ID() || r.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("POST", "/terminal-sessions/term_0000000000000000/:watch-ticket", nil); r.status != 404 {
		t.Fatalf("a ticket for no session: %d", r.status)
	}
}

func readCtl(t *testing.T, c *websocket.Conn, ctx context.Context) (api.TerminalControl, []byte) {
	t.Helper()
	typ, data, err := c.Read(ctx)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if typ == websocket.MessageText {
		var ctl api.TerminalControl
		if err := json.Unmarshal(data, &ctl); err != nil {
			t.Fatal(err)
		}
		return ctl, nil
	}
	return api.TerminalControl{}, data
}

func TestWatchTerminalSessionAndTakeOver(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.shopUp()
	s := e.openTerm("token:aaaa")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if _, resp, err := websocket.Dial(ctx, wsURL(e, "/terminal-sessions/term_0000000000000000/watch"), nil); err == nil || resp == nil || resp.StatusCode != 404 {
		t.Fatalf("%v %v", resp, err)
	}
	c, _, err := websocket.Dial(ctx, wsURL(e, "/terminal-sessions/"+s.ID()+"/watch"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()

	// First the screen as it is, then who types.
	_, snap := readCtl(t, c, ctx)
	if !strings.Contains(string(snap), "fake terminal for shop/web") {
		t.Fatalf("the snapshot: %q", snap)
	}
	if ctl, _ := readCtl(t, c, ctx); ctl.Controller != api.ControllerClient {
		t.Fatalf("%+v", ctl)
	}

	// Typing without the keyboard is dropped and doesn't reach the shell.
	c.Write(ctx, websocket.MessageBinary, []byte("echo dropped\n"))
	time.Sleep(100 * time.Millisecond)
	if strings.Contains(string(s.Read(0, 1<<20).Data), "dropped") {
		t.Fatal("a watcher without the keyboard typed")
	}

	// Taking over: the keyboard moves, and the client's own input is refused.
	c.Write(ctx, websocket.MessageText, []byte(`{"take_over":true}`))
	if ctl, _ := readCtl(t, c, ctx); ctl.Controller != api.ControllerPerson {
		t.Fatalf("%+v", ctl)
	}
	if err := s.Send(ctx, []byte("echo from-client\n")); err == nil {
		t.Fatal("the client typed while a person has the keyboard")
	}
	c.Write(ctx, websocket.MessageBinary, []byte("echo from-person\n"))
	var out strings.Builder
	for !strings.Contains(out.String(), "from-person\r\n$") && ctx.Err() == nil {
		_, b := readCtl(t, c, ctx)
		out.Write(b)
	}
	c.Write(ctx, websocket.MessageText, []byte(`{"release":true}`))
	if ctl, _ := readCtl(t, c, ctx); ctl.Controller != api.ControllerClient {
		t.Fatalf("%+v", ctl)
	}
	if err := s.Send(ctx, []byte("echo again\n")); err != nil {
		t.Fatalf("the client has the keyboard back: %v", err)
	}

	// Closing the session tells the watcher why, then ends the connection.
	e.do("DELETE", "/terminal-sessions/"+s.ID(), nil)
	var ended string
	for ended == "" {
		typ, data, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("no reason before the end: %v", err)
		}
		if typ == websocket.MessageText {
			var ctl api.TerminalControl
			json.Unmarshal(data, &ctl)
			ended = ctl.Ended
		}
	}
	if !strings.Contains(ended, "closed") {
		t.Fatal(ended)
	}
}

func TestMCPTokenEndpoints(t *testing.T) {
	// Without a store there is nothing to manage.
	if r := newEnv(t, provision.Socket).do("GET", "/mcp/tokens", nil); r.status != 501 {
		t.Fatalf("%d", r.status)
	}
	withStore := func(d *provision.Deps) {
		st, err := mcpauth.Open(filepath.Join(t.TempDir(), "tokens.json"))
		if err != nil {
			t.Fatal(err)
		}
		d.MCPTokens = st
	}
	body := `{"name":"ci","environments":["shop"],"allow":["terminal"]}`

	sock := newEnv(t, provision.Socket, withStore)
	r := sock.do("POST", "/mcp/tokens", body)
	if r.status != 201 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	m := r.meta()
	tok, _ := m["token"].(string)
	id, _ := m["id"].(string)
	if !strings.HasPrefix(tok, "ipm_"+id) || len(tok) != 63 || m["expires_at"] == nil {
		t.Fatalf("%s", r.raw)
	}
	if r.header.Get("Cache-Control") != "no-store" {
		t.Error("a response with a secret may be cached")
	}
	// The list never has the secret.
	r = sock.do("GET", "/mcp/tokens", nil)
	if r.status != 200 || strings.Contains(string(r.raw), tok) || strings.Contains(string(r.raw), tok[len(tok)-20:]) || !strings.Contains(string(r.raw), id) {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	for name, b := range map[string]string{
		"no environment":  `{"environments":[],"allow":["terminal"]}`,
		"unknown kind":    `{"environments":["shop"],"allow":["root"]}`,
		"star and a name": `{"environments":["*","shop"],"allow":["terminal"]}`,
		"too long a life": `{"environments":["shop"],"allow":["terminal"],"expires_in":99999999}`,
		"unknown field":   `{"environments":["shop"],"allow":["terminal"],"admin":true}`,
		"bad environment": `{"environments":["../x"],"allow":["terminal"]}`,
	} {
		if r := sock.do("POST", "/mcp/tokens", b); r.status != 400 {
			t.Errorf("%s: %d %s", name, r.status, r.raw)
		} else if name == "unknown kind" && !strings.Contains(string(r.raw), "/allow/0") {
			t.Errorf("the refusal doesn't name the field: %s", r.raw)
		}
	}
	if r := sock.do("DELETE", "/mcp/tokens/0000000000000000", nil); r.status != 404 {
		t.Fatalf("%d", r.status)
	}
	if r := sock.do("DELETE", "/mcp/tokens/"+id, nil); r.status >= 300 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := sock.do("DELETE", "/mcp/tokens/"+id, nil); r.status != 404 {
		t.Fatalf("revoked twice: %d", r.status)
	}

	// The web UI may list but not make or revoke: whoever has a login must
	// not be able to hand out a way in that outlives it.
	web := newEnv(t, provision.Web, withStore)
	if r := web.do("GET", "/mcp/tokens", nil); r.status != 200 {
		t.Fatalf("%d", r.status)
	}
	if r := web.do("POST", "/mcp/tokens", body); r.status != 403 {
		t.Fatalf("%d", r.status)
	}
	if r := web.do("DELETE", "/mcp/tokens/"+id, nil); r.status != 403 {
		t.Fatalf("%d", r.status)
	}
	proxy := newEnv(t, provision.Proxy, withStore)
	for _, c := range [][2]string{{"GET", "/mcp/tokens"}, {"POST", "/mcp/tokens"}} {
		if r := proxy.do(c[0], c[1], body); r.status != 403 {
			t.Fatalf("%v: %d", c, r.status)
		}
	}
}
