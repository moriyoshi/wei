package daemon

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
)

// The terminals that people keep in the web UI and those that MCP clients
// hold are two sets of one daemon. An AI client can neither see, read nor end
// a person's shell, a revoked token leaves it alone, and the AI clients page
// counts only its own.
func TestAPersonsTerminalIsOutOfAnMCPClientsReach(t *testing.T) {
	o := opts(t)
	d := start(t, o)
	sock := client.NewUnix(o.SocketPath)
	machineUp(t, sock)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	wt, err := sock.CreateWebTerminal(ctx, "shop", "web", 100, 30)
	if err != nil {
		t.Fatal(err)
	}
	term, err := sock.AttachWebTerminal(ctx, "shop", "web", wt.ID, client.TerminalOptions{Cols: 100, Rows: 30})
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	if _, err := term.Write([]byte("echo mine\r")); err != nil {
		t.Fatal(err)
	}

	tok, err := sock.CreateMCPToken(ctx, api.MCPTokenRequest{Name: "ai", Environments: []string{"shop"}, Allow: []api.MCPAllow{api.AllowTerminal}})
	if err != nil {
		t.Fatal(err)
	}
	cs := mcpSession(t, d.UIBaseURL()+"/mcp", &http.Client{Transport: bearerRT{tok.Token}}, "")
	// Another client opens its own, and sees only that.
	open, isErr := callTool(t, cs, "terminal_open", map[string]any{"environment": "shop", "machine": "web"})
	if isErr {
		t.Fatal(open)
	}
	mine := handleOf(t, open)
	if list, _ := callTool(t, cs, "terminal_list", nil); !strings.Contains(list, mine) || strings.Contains(list, wt.ID) {
		t.Fatalf("%s", list)
	}
	// By the person's handle, every tool answers as for no handle.
	for _, call := range []struct {
		tool string
		args map[string]any
	}{
		{"terminal_read", map[string]any{"handle": wt.ID}},
		{"terminal_send", map[string]any{"handle": wt.ID, "text": "echo theirs\n"}},
		{"terminal_close", map[string]any{"handle": wt.ID}},
	} {
		if text, isErr := callTool(t, cs, call.tool, call.args); !isErr {
			t.Fatalf("%s reached a person's terminal: %s", call.tool, text)
		}
	}
	// The AI clients page and its counts hold the client's terminal only.
	if l, err := running(sock); err != nil || len(l) != 1 || l[0].ID != mine {
		t.Fatalf("%+v %v", l, err)
	}
	got, err := sock.WebTerminal(ctx, "shop", "web", wt.ID)
	if err != nil || got.State != api.TerminalRunning || got.Viewers != 1 {
		t.Fatalf("%+v %v", got, err)
	}

	// Revoking the client's token ends its terminals and not the person's.
	if err := sock.RevokeMCPToken(ctx, tok.ID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if l, _ := running(sock); len(l) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the revoked token's terminal is still there")
		}
		time.Sleep(20 * time.Millisecond)
	}
	got, err = sock.WebTerminal(ctx, "shop", "web", wt.ID)
	if err != nil || got.State != api.TerminalRunning {
		t.Fatalf("a revoked token ended a person's shell: %+v %v", got, err)
	}

	// Leaving is not ending: the terminal is kept, and comes back as it was.
	term.Close()
	deadline = time.Now().Add(10 * time.Second)
	for {
		if got, _ = sock.WebTerminal(ctx, "shop", "web", wt.ID); got.Viewers == 0 && got.DetachedSince != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%+v", got)
		}
		time.Sleep(20 * time.Millisecond)
	}
	back, err := sock.AttachWebTerminal(ctx, "shop", "web", wt.ID, client.TerminalOptions{Cols: 100, Rows: 30})
	if err != nil {
		t.Fatal(err)
	}
	defer back.Close()
	var seen strings.Builder
	buf := make([]byte, 4096)
	for !strings.Contains(seen.String(), "echo mine") {
		n, err := back.Read(buf)
		if err != nil {
			t.Fatalf("%v (saw %q)", err, seen.String())
		}
		seen.Write(buf[:n])
	}

	// The daemon stopping tells the viewer why.
	sctx, scancel := context.WithTimeout(ctx, 10*time.Second)
	defer scancel()
	if err := d.Shutdown(sctx); err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := back.Read(buf); err != nil {
			if err != io.EOF {
				t.Log(err)
			}
			break
		}
	}
	if !strings.Contains(back.Ended(), "daemon is stopping") {
		t.Fatalf("%q", back.Ended())
	}
}
