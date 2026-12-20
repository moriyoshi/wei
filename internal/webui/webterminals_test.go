package webui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/moriyoshi/wei/api"
)

// A kept terminal opens its WebSocket with the machine's ticket, spent once,
// and with an Origin: the listener checks both before the handler runs.
func TestAttachingToAKeptTerminalTakesTheMachinesTicket(t *testing.T) {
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

	base := "/wei/1.0/environments/shop/machines/web/web-terminals"
	// Creating, listing and ending take the session, like the rest.
	if resp, _ := f.req("POST", base, "", nil); resp.StatusCode != 401 {
		t.Fatalf("created without a session: %d", resp.StatusCode)
	}
	resp, body = f.req("POST", base, "", bearer(tok))
	var created struct{ Metadata api.WebTerminal }
	json.Unmarshal(body, &created)
	if resp.StatusCode != 201 || created.Metadata.ID == "" {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	id := created.Metadata.ID

	ticket := func() string {
		resp, body := f.req("POST", "/wei/1.0/environments/shop/machines/web/:terminal-ticket", "", bearer(tok))
		if resp.StatusCode != 200 {
			t.Fatalf("%d %s", resp.StatusCode, body)
		}
		var out struct{ Metadata api.Secret }
		json.Unmarshal(body, &out)
		return out.Metadata.Token
	}
	own := "http://" + f.host
	dial := func(ticket, origin string) (*websocket.Conn, int) {
		u := "ws://" + f.host + base + "/" + id + "/attach"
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
	for name, c := range map[string]struct {
		ticket, origin string
		want           int
	}{
		"no ticket":      {"", own, 401},
		"no origin":      {ticket(), "", 403},
		"another origin": {ticket(), "http://evil.example", 403},
		"made up ticket": {"ticket-for-nothing", own, 401},
	} {
		if conn, code := dial(c.ticket, c.origin); code != c.want {
			if conn != nil {
				conn.CloseNow()
			}
			t.Errorf("%s: %d", name, code)
		}
	}
	tk := ticket()
	c, code := dial(tk, own)
	if code != 101 {
		t.Fatalf("%d", code)
	}
	c.CloseNow()
	if _, code := dial(tk, own); code != 401 {
		t.Errorf("a ticket used twice: %d", code)
	}
	// Ending it needs the session too.
	if resp, _ := f.req("DELETE", base+"/"+id, "", nil); resp.StatusCode != 401 {
		t.Fatalf("ended without a session: %d", resp.StatusCode)
	}
	if resp, body := f.req("DELETE", base+"/"+id, "", bearer(tok)); resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
}
