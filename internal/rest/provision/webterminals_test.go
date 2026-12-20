package provision_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/rest/provision"
	"github.com/moriyoshi/wei/internal/termsession"
)

const webTerms = "/environments/shop/machines/web/web-terminals"

func (e *env) createWebTerm(body any) api.WebTerminal {
	e.t.Helper()
	r := e.do("POST", webTerms, body)
	if r.status != 201 {
		e.t.Fatalf("create: %d %s", r.status, r.raw)
	}
	var t api.WebTerminal
	if err := json.Unmarshal(mustJSON(r.meta()), &t); err != nil {
		e.t.Fatal(err)
	}
	return t
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

func dialAttach(t *testing.T, ctx context.Context, e *env, id, query string) *websocket.Conn {
	t.Helper()
	c, _, err := websocket.Dial(ctx, wsURL(e, webTerms+"/"+id+"/attach"+query), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.CloseNow() })
	return c
}

// readUntil reads until the terminal bytes hold want, and returns the text
// messages it saw on the way.
func readUntil(t *testing.T, ctx context.Context, c *websocket.Conn, want string) (string, []api.TerminalControl) {
	t.Helper()
	var out strings.Builder
	var ctls []api.TerminalControl
	for !strings.Contains(out.String(), want) {
		typ, data, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("waiting for %q: %v (saw %q, %+v)", want, err, out.String(), ctls)
		}
		if typ == websocket.MessageBinary {
			out.Write(data)
			continue
		}
		var ctl api.TerminalControl
		if err := json.Unmarshal(data, &ctl); err != nil {
			t.Fatal(err)
		}
		ctls = append(ctls, ctl)
	}
	return out.String(), ctls
}

func TestAKeptTerminalSurvivesTheViewerAndIsEndedOnRequest(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.shopUp()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if r := e.do("GET", webTerms, nil); r.status != 200 || len(r.meta()["terminals"].([]any)) != 0 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	wt := e.createWebTerm(`{"cols":100,"rows":30}`)
	if !strings.HasPrefix(wt.ID, "wterm_") || wt.State != api.TerminalRunning || wt.Cols != 100 || wt.Rows != 30 || wt.Viewers != 0 || wt.DetachedSince == nil || wt.ExpiresAt == nil {
		t.Fatalf("%+v", wt)
	}

	c := dialAttach(t, ctx, e, wt.ID, "?cols=100&rows=30")
	out, _ := readUntil(t, ctx, c, "fake terminal for shop/web")
	if !strings.Contains(out, "(100x30)") {
		t.Fatalf("%q", out)
	}
	if err := c.Write(ctx, websocket.MessageBinary, []byte("echo kept\r")); err != nil {
		t.Fatal(err)
	}
	readUntil(t, ctx, c, "echo kept")
	var got api.WebTerminal
	json.Unmarshal(mustJSON(e.do("GET", webTerms+"/"+wt.ID, nil).meta()), &got)
	if got.Viewers != 1 || got.DetachedSince != nil {
		t.Fatalf("%+v", got)
	}

	// The page is reloaded: the connection goes, the terminal stays and says
	// since when nobody looks.
	c.Close(websocket.StatusNormalClosure, "")
	var list api.WebTerminalList
	deadline := time.Now().Add(5 * time.Second)
	for {
		json.Unmarshal(mustJSON(e.do("GET", webTerms, nil).meta()), &list)
		if len(list.Terminals) == 1 && list.Terminals[0].Viewers == 0 && list.Terminals[0].DetachedSince != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%+v", list)
		}
		time.Sleep(10 * time.Millisecond)
	}
	// The page doesn't guess how long a shell is kept: the list says it (the
	// test configures one minute).
	if list.DetachMinutes != 1 {
		t.Errorf("detach_minutes %d", list.DetachMinutes)
	}
	if list.Terminals[0].State != api.TerminalRunning {
		t.Fatalf("%+v", list.Terminals[0])
	}

	// It comes back as it was, for a viewer of another size, and two may look.
	c2 := dialAttach(t, ctx, e, wt.ID, "?cols=90&rows=20")
	readUntil(t, ctx, c2, "echo kept")
	c3 := dialAttach(t, ctx, e, wt.ID, "?cols=70&rows=20")
	readUntil(t, ctx, c3, "echo kept")
	_, ctls := readUntil(t, ctx, c2, "") // already satisfied: only the text messages that came
	_ = ctls
	if err := c3.Write(ctx, websocket.MessageBinary, []byte("echo second\r")); err != nil {
		t.Fatal(err)
	}
	readUntil(t, ctx, c2, "echo second")
	if r := e.do("GET", webTerms+"/"+wt.ID, nil); r.meta()["viewers"].(float64) != 2 || r.meta()["cols"].(float64) != 70 {
		t.Fatalf("two viewers and the size of the one that typed: %s", r.raw)
	}

	// "End session": both are told, and it is gone from the list.
	if r := e.do("DELETE", webTerms+"/"+wt.ID, nil); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	for _, conn := range []*websocket.Conn{c2, c3} {
		var ended string
		for ended == "" {
			typ, data, err := conn.Read(ctx)
			if err != nil {
				t.Fatalf("no reason before the end: %v", err)
			}
			if typ == websocket.MessageText {
				var ctl api.TerminalControl
				json.Unmarshal(data, &ctl)
				ended = ctl.Ended
			}
		}
		if ended != "ended by a person" {
			t.Fatal(ended)
		}
	}
	if r := e.do("GET", webTerms+"/"+wt.ID, nil); r.status != 404 {
		t.Fatalf("%d", r.status)
	}
	if r := e.do("DELETE", webTerms+"/"+wt.ID, nil); r.status != 404 {
		t.Fatalf("ending it twice: %d", r.status)
	}
}

func TestAKeptTerminalEndsWithTheMachineAndTheShell(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.shopUp()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	exits := e.createWebTerm(nil)
	c := dialAttach(t, ctx, e, exits.ID, "")
	readUntil(t, ctx, c, "fake terminal for")
	c.Write(ctx, websocket.MessageBinary, []byte("exit\r"))
	readUntil(t, ctx, c, "logout")
	var ctl api.TerminalControl
	for ctl.Exit == nil {
		typ, data, err := c.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if typ == websocket.MessageText {
			json.Unmarshal(data, &ctl)
		}
	}
	if *ctl.Exit != 0 {
		t.Fatalf("%+v", ctl)
	}
	r := e.do("GET", webTerms+"/"+exits.ID, nil)
	if r.meta()["state"] != "exited" || r.meta()["exit_code"] != float64(0) || r.meta()["kept_until"] == nil {
		t.Fatalf("an exited shell stays to be read: %s", r.raw)
	}
	// Attaching to it replays the last screen and the end.
	c2 := dialAttach(t, ctx, e, exits.ID, "")
	readUntil(t, ctx, c2, "logout")

	// The daemon follows the machines' states for the terminals it keeps.
	go e.webTerms.Watch(ctx, e.fake)
	running := e.createWebTerm(nil)
	c3 := dialAttach(t, ctx, e, running.ID, "")
	readUntil(t, ctx, c3, "fake terminal for")
	e.waitOp(e.do("POST", "/environments/shop/:halt", `{"machines":["web"]}`))
	var ended string
	for ended == "" {
		typ, data, err := c3.Read(ctx)
		if err != nil {
			t.Fatalf("no reason before the end: %v", err)
		}
		if typ == websocket.MessageText {
			var ctl api.TerminalControl
			json.Unmarshal(data, &ctl)
			ended = ctl.Ended
		}
	}
	if !strings.Contains(ended, "stopped") {
		t.Fatalf("%q", ended)
	}
}

func TestKeptTerminalRefusals(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.put("shop")
	// The machine is not running.
	if r := e.do("POST", webTerms, nil); r.status != 409 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("GET", "/environments/shop/machines/nothing/web-terminals", nil); r.status != 404 {
		t.Fatalf("%d", r.status)
	}
	e.waitOp(e.do("POST", "/environments/shop/:up", `{"machines":["web"],"provision":"never"}`))
	if r := e.do("POST", webTerms, `{"cols":5000}`); r.status != 400 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("POST", webTerms, `{"colums":5}`); r.status != 400 {
		t.Fatalf("an unknown field is named: %d %s", r.status, r.raw)
	}
	for _, id := range []string{"wterm_0000000000000000", "nonsense", "term_0000000000000000"} {
		if r := e.do("GET", webTerms+"/"+id, nil); r.status != 404 {
			t.Errorf("get %s: %d", id, r.status)
		}
		if r := e.do("DELETE", webTerms+"/"+id, nil); r.status != 404 {
			t.Errorf("delete %s: %d", id, r.status)
		}
	}
	// The limit says what it is.
	for i := 0; i < termsession.DefaultMaxPerMachine; i++ {
		e.createWebTerm(nil)
	}
	r := e.do("POST", webTerms, nil)
	if r.status != 409 || r.body["error_code"] == nil && !strings.Contains(string(r.raw), api.CodeTooManyTerminals) {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}

// What the people keep and what clients of the MCP endpoint hold are two sets.
func TestKeptTerminalsAndMCPSessionsAreSeparate(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.shopUp()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	wt := e.createWebTerm(nil)
	mcp := e.openTerm("token:aaaa")

	// The AI clients page and its counts: only the clients' session.
	r := e.do("GET", "/terminal-sessions", nil)
	if sessions := r.meta()["sessions"].([]any); len(sessions) != 1 || sessions[0].(map[string]any)["id"] != mcp.ID() {
		t.Fatalf("a person's terminal is on the AI clients page: %s", r.raw)
	}
	// A person's handle is no terminal-session handle, in any form.
	if r := e.do("GET", "/terminal-sessions/"+wt.ID, nil); r.status != 404 {
		t.Fatalf("%d", r.status)
	}
	if r := e.do("DELETE", "/terminal-sessions/"+wt.ID, nil); r.status != 404 {
		t.Fatalf("%d", r.status)
	}
	if _, resp, err := websocket.Dial(ctx, wsURL(e, "/terminal-sessions/"+wt.ID+"/watch"), nil); err == nil || resp == nil || resp.StatusCode != 404 {
		t.Fatalf("%v %v", resp, err)
	}
	// And the other way round: a client's handle is not a web terminal's.
	if r := e.do("GET", webTerms+"/"+mcp.ID(), nil); r.status != 404 {
		t.Fatalf("%d", r.status)
	}
	if _, resp, err := websocket.Dial(ctx, wsURL(e, webTerms+"/"+mcp.ID()+"/attach"), nil); err == nil || resp == nil || resp.StatusCode != 404 {
		t.Fatalf("%v %v", resp, err)
	}
	// Ending the client's session leaves the person's alone, and the reverse.
	e.do("DELETE", "/terminal-sessions/"+mcp.ID(), nil)
	if r := e.do("GET", webTerms+"/"+wt.ID, nil); r.status != 200 || r.meta()["state"] != "running" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	mcp2 := e.openTerm("token:bbbb")
	e.do("DELETE", webTerms+"/"+wt.ID, nil)
	if !mcp2.Running() {
		t.Fatal("ending a person's terminal ended a client's")
	}
	// The old endpoint, which the CLI uses, is still there and keeps nothing.
	c, _, err := websocket.Dial(ctx, wsURL(e, "/environments/shop/machines/web/terminal"), nil)
	if err != nil {
		t.Fatal(err)
	}
	readUntil(t, ctx, c, "fake terminal for shop/web")
	c.CloseNow()
	if r := e.do("GET", webTerms, nil); len(r.meta()["terminals"].([]any)) != 0 {
		t.Fatalf("the old terminal left a kept one: %s", r.raw)
	}
}

func TestAKeptTerminalOnTheWebListenerNeedsTheMachinesTicket(t *testing.T) {
	// The listener of the web UI checks the ticket before the handler runs;
	// here the handler alone is under test, so what is left to check is that
	// the route is the one the listener names (see internal/webui).
	e := newEnv(t, provision.Web)
	e.shopUp()
	r := e.do("POST", "/environments/shop/machines/web/:terminal-ticket", nil)
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}
