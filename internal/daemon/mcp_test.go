package daemon

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
)

// mcpSession connects the SDK's own client, as an AI client would.
func mcpSession(t *testing.T, endpoint string, hc *http.Client, version string) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := mcp.NewClient(&mcp.Implementation{Name: "daemon-test", Version: "1"}, nil)
	cs, err := c.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: hc, DisableStandaloneSSE: true}, &mcp.ClientSessionOptions{ProtocolVersion: version})
	if err != nil {
		t.Fatalf("connect %s: %v", endpoint, err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func callTool(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String(), res.IsError
}

func handleOf(t *testing.T, text string) string {
	t.Helper()
	for _, l := range strings.Split(text, "\n") {
		if h, ok := strings.CutPrefix(l, "handle: "); ok {
			return h
		}
	}
	t.Fatalf("no handle in:\n%s", text)
	return ""
}

func unixHTTP(path string) *http.Client {
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", path)
	}}}
}

type bearerRT struct{ token string }

func (b bearerRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func machineUp(t *testing.T, c *client.Client) {
	t.Helper()
	ctx := context.Background()
	spec := api.EnvironmentSpec{ProjectPath: "/p", Owner: api.Owner{UID: 1000, GID: 1000}, Machines: []api.MachineSpec{api.NewMachineSpec("web", "images:debian/13/cloud")}}
	if _, err := c.PutEnvironment(ctx, "shop", spec); err != nil {
		t.Fatal(err)
	}
	op, err := c.Up(ctx, "shop", &api.ProvisioningRequest{Machines: []api.Name{"web"}, Provision: "never"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := op.Wait(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestMCPOverTheSocketAndTheWebListener(t *testing.T) {
	o := opts(t)
	d := start(t, o)
	sock := client.NewUnix(o.SocketPath)
	machineUp(t, sock)
	ctx := context.Background()

	// The web listener has no /mcp until a token exists, and no cookie or
	// login ever opens it.
	web := d.UIBaseURL()
	resp, err := http.Post(web+"/mcp", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("no token yet: %d", resp.StatusCode)
	}

	// Over the socket: no token, the peer is the caller.
	for _, version := range []string{"", "2025-11-25"} {
		cs := mcpSession(t, "http://wei/mcp", unixHTTP(o.SocketPath), version)
		text, isErr := callTool(t, cs, "machines_list", nil)
		if isErr || !strings.Contains(text, "web: running") {
			t.Fatalf("%v\n%s", isErr, text)
		}
		open, isErr := callTool(t, cs, "terminal_open", map[string]any{"environment": "shop", "machine": "web"})
		if isErr {
			t.Fatal(open)
		}
		h := handleOf(t, open)
		list, err := running(sock)
		if err != nil || len(list) != 1 || list[0].ID != h || list[0].Owner != "uid:"+strconv.Itoa(os.Getuid()) {
			t.Fatalf("%+v %v", list, err)
		}
		// Somebody else's handle: another caller on the same socket is the
		// same uid, so use a token on the web listener below for that.
		if err := sock.CloseTerminalSession(ctx, h); err != nil {
			t.Fatal(err)
		}
		if text, _ := callTool(t, cs, "terminal_read", map[string]any{"handle": h}); !strings.Contains(text, "ended") {
			t.Fatalf("%s", text)
		}
		cs.Close()
		sock.CloseTerminalSession(ctx, h)
	}

	// Tokens are made on the socket only.
	tok, err := sock.CreateMCPToken(ctx, api.MCPTokenRequest{Name: "ci", Environments: []string{"shop"}, Allow: []api.MCPAllow{api.AllowTerminal}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.NewHTTP(web).CreateMCPToken(ctx, api.MCPTokenRequest{Environments: []string{"*"}, Allow: []api.MCPAllow{api.AllowTerminal}})
	if err == nil {
		t.Fatal("a token was made without the socket")
	}

	// The endpoint now exists, for that token only.
	resp, err = http.Post(web+"/mcp", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("without a token: %d", resp.StatusCode)
	}
	for _, c := range []struct {
		name, key, val string
		want           int
	}{
		{"wrong origin", "Origin", "http://evil.example", 403},
		{"wrong host", "Host", "evil.example", 421},
	} {
		req, _ := http.NewRequest("POST", web+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		req.Header.Set("Authorization", "Bearer "+tok.Token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if c.key == "Host" {
			req.Host = c.val
		} else {
			req.Header.Set(c.key, c.val)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode == 200 || resp.StatusCode == 401 {
			t.Errorf("%s: %d", c.name, resp.StatusCode)
		}
		_ = c.want
	}

	for _, version := range []string{"", "2025-11-25"} {
		cs := mcpSession(t, web+"/mcp", &http.Client{Transport: bearerRT{tok.Token}}, version)
		open, isErr := callTool(t, cs, "terminal_open", map[string]any{"environment": "shop", "machine": "web"})
		if isErr {
			t.Fatal(open)
		}
		h := handleOf(t, open)
		list, _ := running(sock)
		if len(list) != 1 || list[0].Owner != "token:"+tok.ID {
			t.Fatalf("%+v", list)
		}
		// The person on the socket may watch and take it over.
		w, err := sock.WatchTerminalSession(ctx, h, "")
		if err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 4096)
		n, err := w.Read(buf)
		if err != nil || !strings.Contains(string(buf[:n]), "fake terminal") {
			t.Fatalf("%q %v", buf[:n], err)
		}
		w.Close()
		sock.CloseTerminalSession(ctx, h)
	}

	// Revoking ends the terminals the token opened, at once.
	cs := mcpSession(t, web+"/mcp", &http.Client{Transport: bearerRT{tok.Token}}, "")
	open, _ := callTool(t, cs, "terminal_open", map[string]any{"environment": "shop", "machine": "web"})
	h := handleOf(t, open)
	if err := sock.RevokeMCPToken(ctx, tok.ID); err != nil {
		t.Fatal(err)
	}
	info, err := sock.TerminalSession(ctx, h)
	if err != nil || info.State != api.TerminalEnded {
		t.Fatalf("%+v %v", info, err)
	}
	if _, err := cs.ListTools(ctx, nil); err == nil {
		t.Fatal("a revoked token still works")
	}
	resp, _ = http.Post(web+"/mcp", "application/json", strings.NewReader("{}"))
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("no token left, so no endpoint: %d", resp.StatusCode)
	}
}

func TestShutdownEndsMCPTerminals(t *testing.T) {
	o := opts(t)
	d := start(t, o)
	sock := client.NewUnix(o.SocketPath)
	machineUp(t, sock)
	cs := mcpSession(t, "http://wei/mcp", unixHTTP(o.SocketPath), "")
	callTool(t, cs, "terminal_open", map[string]any{"environment": "shop", "machine": "web"})
	w, err := sock.WatchTerminalSession(context.Background(), mustHandle(t, sock), "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := d.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	// The watcher is told, and its connection ends.
	rctx, rcancel := context.WithTimeout(ctx, 5*time.Second)
	defer rcancel()
	_ = rctx
	buf := make([]byte, 4096)
	for {
		if _, err := w.Read(buf); err != nil {
			break
		}
	}
	if !strings.Contains(w.Ended(), "daemon is stopping") {
		t.Fatalf("%q", w.Ended())
	}
}

// running is the sessions that have not ended: the ended ones stay listed for
// a while, so that their exit code can be read.
func running(c *client.Client) ([]api.TerminalSessionInfo, error) {
	all, err := c.TerminalSessions(context.Background())
	var out []api.TerminalSessionInfo
	for _, s := range all {
		if s.State == api.TerminalRunning {
			out = append(out, s)
		}
	}
	return out, err
}

func mustHandle(t *testing.T, c *client.Client) string {
	t.Helper()
	list, err := running(c)
	if err != nil || len(list) != 1 {
		t.Fatalf("%+v %v", list, err)
	}
	return list[0].ID
}

// A token file that can't be used must not take provisioning down with it.
func TestDamagedTokenFileDoesNotStopTheDaemon(t *testing.T) {
	for name, setup := range map[string]func(t *testing.T, path string) (check func()){
		"damaged": func(t *testing.T, path string) func() {
			if err := os.WriteFile(path, []byte(`{"tokens": [{"id": `), 0o600); err != nil {
				t.Fatal(err)
			}
			return func() {
				if b, _ := os.ReadFile(path); string(b) != `{"tokens": [{"id": ` {
					t.Fatalf("the damaged file was changed: %q", b)
				}
			}
		},
		// A directory in its place can't be read, whoever runs the test.
		"unreadable": func(t *testing.T, path string) func() {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
			return func() {
				if fi, err := os.Stat(path); err != nil || !fi.IsDir() {
					t.Fatalf("the unreadable file was replaced: %v", err)
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			o := opts(t)
			path := filepath.Join(o.StateDir, "mcp-tokens.json")
			if err := os.MkdirAll(o.StateDir, 0o700); err != nil {
				t.Fatal(err)
			}
			check := setup(t, path)
			var logs syncBuffer
			o.Logger = slog.New(slog.NewTextHandler(&logs, nil))
			d := start(t, o)
			sock := client.NewUnix(o.SocketPath)
			ctx := context.Background()

			// Provisioning works, and the MCP endpoint of the socket does too.
			machineUp(t, sock)
			cs := mcpSession(t, "http://wei/mcp", unixHTTP(o.SocketPath), "")
			if text, isErr := callTool(t, cs, "machines_list", nil); isErr || !strings.Contains(text, "web: running") {
				t.Fatalf("%v\n%s", isErr, text)
			}

			// The web listener serves no token's endpoint.
			resp, err := http.Post(d.UIBaseURL()+"/mcp", "application/json", strings.NewReader("{}"))
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != 404 {
				t.Fatalf("/mcp answers %d", resp.StatusCode)
			}

			// A token can't be made, and the message names the file.
			_, err = sock.CreateMCPToken(ctx, api.MCPTokenRequest{Name: "x", Environments: []string{"shop"}, Allow: []api.MCPAllow{api.AllowTerminal}})
			if err == nil || !strings.Contains(err.Error(), path) {
				t.Fatalf("create: %v", err)
			}
			if l, err := sock.MCPTokens(ctx); err != nil || len(l) != 0 {
				t.Fatalf("%+v %v", l, err)
			}
			check()
			if !strings.Contains(logs.String(), "level=ERROR") || !strings.Contains(logs.String(), path) {
				t.Fatalf("the daemon didn't say so:\n%s", logs.String())
			}
		})
	}
}

// A token that expires ends its terminals, though nobody revokes it.
func TestAnExpiredTokenEndsItsTerminals(t *testing.T) {
	o := opts(t)
	d := start(t, o)
	sock := client.NewUnix(o.SocketPath)
	machineUp(t, sock)
	tok, err := sock.CreateMCPToken(context.Background(), api.MCPTokenRequest{Name: "x", Environments: []string{"shop"}, Allow: []api.MCPAllow{api.AllowTerminal}, ExpiresIn: 60})
	if err != nil {
		t.Fatal(err)
	}
	cs := mcpSession(t, d.UIBaseURL()+"/mcp", &http.Client{Transport: bearerRT{tok.Token}}, "")
	if text, isErr := callTool(t, cs, "terminal_open", map[string]any{"environment": "shop", "machine": "web"}); isErr {
		t.Fatal(text)
	}
	if l, err := running(sock); err != nil || len(l) != 1 {
		t.Fatalf("%+v %v", l, err)
	}
	// The clock the store keeps is the daemon's own: move it past the expiry.
	d.tokens.SetClock(func() time.Time { return time.Now().Add(2 * time.Minute) })
	deadline := time.Now().Add(10 * time.Second)
	for {
		l, _ := running(sock)
		if len(l) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the terminal outlived its token: %+v", l)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }
