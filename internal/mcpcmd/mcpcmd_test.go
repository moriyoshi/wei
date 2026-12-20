package mcpcmd_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
	"github.com/moriyoshi/wei/internal/config"
	"github.com/moriyoshi/wei/internal/daemon"
	_ "github.com/moriyoshi/wei/internal/daemon/fakeengine"
	"github.com/moriyoshi/wei/internal/mcpcmd"
)

type rig struct {
	t      *testing.T
	opts   daemon.Options
	d      *daemon.Daemon
	socket string
}

func startDaemon(t *testing.T, o daemon.Options) *daemon.Daemon {
	t.Helper()
	d, err := daemon.Start(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		d.Shutdown(ctx)
	})
	return d
}

func newRig(t *testing.T) *rig {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Default()
	cfg.UI.Listen = "127.0.0.1:0"
	o := daemon.Options{
		SocketPath: filepath.Join(dir, "run", "api.socket"), StateDir: filepath.Join(dir, "state"),
		Config: cfg, FakeEngine: true, UIFiles: fstest.MapFS{"index.html": {Data: []byte("x")}},
	}
	r := &rig{t: t, opts: o, socket: o.SocketPath}
	r.d = startDaemon(t, o)
	spec := api.EnvironmentSpec{ProjectPath: "/p", Owner: api.Owner{UID: 1000, GID: 1000}, Machines: []api.MachineSpec{api.NewMachineSpec("web", "images:debian/13/cloud")}}
	c := client.NewUnix(r.socket)
	if _, err := c.PutEnvironment(context.Background(), "shop", spec); err != nil {
		t.Fatal(err)
	}
	op, err := c.Up(context.Background(), "shop", &api.ProvisioningRequest{Machines: []api.Name{"web"}, Provision: "never"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := op.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	return r
}

// tap records what the bridge writes, to show that nothing but protocol is in it.
type tap struct {
	mu sync.Mutex
	w  io.Writer
	b  bytes.Buffer
}

func (t *tap) Write(p []byte) (int, error) {
	t.mu.Lock()
	t.b.Write(p)
	t.mu.Unlock()
	return t.w.Write(p)
}

// connect runs `wei mcp` with pipes and returns an SDK client on
// its stdio, as an AI client would have it.
func (r *rig) connect(version string) (*mcp.ClientSession, *tap, func() int) {
	r.t.Helper()
	inR, inW := io.Pipe()   // client -> bridge
	outR, outW := io.Pipe() // bridge -> client
	tp := &tap{w: outW}
	var stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		env := mcpcmd.RealEnv()
		env.Stdin = inR
		code := mcpcmd.Run(context.Background(), []string{"--socket", r.socket}, tp, &stderr, env)
		outW.Close()
		done <- code
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c := mcp.NewClient(&mcp.Implementation{Name: "bridge-test", Version: "1"}, nil)
	cs, err := c.Connect(ctx, &mcp.IOTransport{Reader: outR, Writer: inW}, &mcp.ClientSessionOptions{ProtocolVersion: version})
	if err != nil {
		r.t.Fatalf("connect (%q): %v\n%s", version, err, stderr.String())
	}
	exit := func() int {
		inW.Close() // the client is gone
		select {
		case code := <-done:
			return code
		case <-time.After(10 * time.Second):
			r.t.Fatal("the bridge didn't end when its input did")
			return -1
		}
	}
	r.t.Cleanup(func() { inW.Close() })
	return cs, tp, exit
}

func text(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any) (string, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String(), res.IsError
}

func TestBridgeCarriesAWholeSession(t *testing.T) {
	for _, version := range []string{"", "2025-11-25"} {
		t.Run("protocol "+version, func(t *testing.T) {
			r := newRig(t)
			cs, tp, exit := r.connect(version)
			list, isErr := text(t, cs, "machines_list", nil)
			if isErr || !strings.Contains(list, "web: running") {
				t.Fatalf("%v\n%s", isErr, list)
			}
			open, _ := text(t, cs, "terminal_open", map[string]any{"environment": "shop", "machine": "web"})
			var h string
			for _, l := range strings.Split(open, "\n") {
				if v, ok := strings.CutPrefix(l, "handle: "); ok {
					h = v
				}
			}
			if h == "" {
				t.Fatal(open)
			}
			if _, isErr := text(t, cs, "terminal_send", map[string]any{"handle": h, "text": "echo bridged\n"}); isErr {
				t.Fatal("send")
			}
			read, _ := text(t, cs, "terminal_read", map[string]any{"handle": h, "pattern": "bridged\r?\n", "timeout_s": 10, "from": 0})
			if !strings.Contains(read, "wait: match") {
				t.Fatal(read)
			}
			// The terminal is the daemon's, so people see it.
			if l, err := client.NewUnix(r.socket).TerminalSessions(context.Background()); err != nil || len(l) != 1 || l[0].ID != h {
				t.Fatalf("%+v %v", l, err)
			}

			if code := exit(); code != 0 {
				t.Fatalf("exit %d", code)
			}
			// Standard output was protocol and nothing else: every line is a
			// JSON-RPC message.
			tp.mu.Lock()
			out := tp.b.String()
			tp.mu.Unlock()
			for _, l := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
				if !strings.HasPrefix(l, `{"jsonrpc":"2.0"`) || strings.ContainsAny(l, "\r") {
					t.Fatalf("a line of stdout that is not one JSON-RPC message: %q", l)
				}
			}
		})
	}
}

func TestBridgeFindsTheDaemonAgainAfterARestart(t *testing.T) {
	r := newRig(t)
	cs, _, exit := r.connect("")
	if _, isErr := text(t, cs, "machines_list", nil); isErr {
		t.Fatal("first call")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := r.d.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	// While the daemon is down a call waits for it, within reason; it comes
	// back a moment later.
	go func() {
		time.Sleep(1500 * time.Millisecond)
		startDaemon(t, r.opts)
	}()
	list, isErr := text(t, cs, "machines_list", nil)
	if isErr {
		t.Fatalf("after the restart: %s", list)
	}
	if code := exit(); code != 0 {
		t.Fatalf("exit %d", code)
	}
}

func TestBridgeAnswersWhenThereIsNoDaemon(t *testing.T) {
	inR, inW := io.Pipe()
	var out, errb bytes.Buffer
	env := mcpcmd.RealEnv()
	env.Stdin = inR
	mcpcmd.SetRetry(10*time.Millisecond, 50*time.Millisecond)
	defer mcpcmd.SetRetry(time.Second, 20*time.Second)
	done := make(chan int)
	var mu sync.Mutex
	go func() {
		done <- mcpcmd.Run(context.Background(), []string{"--socket", filepath.Join(t.TempDir(), "none.socket")}, &lockedWriter{&mu, &out}, &errb, env)
	}()
	io.WriteString(inW, `{"jsonrpc":"2.0","id":7,"method":"tools/list"}`+"\n")
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		s := out.String()
		mu.Unlock()
		if strings.Contains(s, "systemctl start weid") {
			if !strings.Contains(s, `"id":7`) || !strings.Contains(s, `"error"`) {
				t.Fatalf("%s", s)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no answer for the request: %q %q", s, errb.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	inW.Close()
	if code := <-done; code != 0 {
		t.Fatal(code)
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func TestBridgeRefusesLongAndBrokenMessagesWithoutDying(t *testing.T) {
	r := newRig(t)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	env := mcpcmd.RealEnv()
	env.Stdin = inR
	done := make(chan int)
	go func() {
		done <- mcpcmd.Run(context.Background(), []string{"--socket", r.socket}, outW, io.Discard, env)
		outW.Close()
	}()
	lines := make(chan string, 10)
	go func() {
		buf := make([]byte, 0, 4096)
		one := make([]byte, 1)
		for {
			if _, err := outR.Read(one); err != nil {
				close(lines)
				return
			}
			if one[0] == '\n' {
				lines <- string(buf)
				buf = buf[:0]
			} else {
				buf = append(buf, one[0])
			}
		}
	}()
	go func() {
		io.WriteString(inW, "not json\n")
		io.WriteString(inW, `[{"jsonrpc":"2.0","id":1,"method":"ping"}]`+"\n")
		io.WriteString(inW, `{"jsonrpc":"2.0","id":2,"method":"x","params":{"pad":"`+strings.Repeat("a", 3<<20)+`"}}`+"\n")
		io.WriteString(inW, `{"jsonrpc":"2.0","id":3,"method":"ping"}`+"\n")
	}()
	// Messages are handled at the same time, so the answers come in any order.
	want := []string{"-32700", "batches", "too long", `"id":3`}
	var got []string
	for range want {
		select {
		case l := <-lines:
			got = append(got, l)
		case <-time.After(10 * time.Second):
			t.Fatalf("answers so far: %q, wanted one with each of %q", got, want)
		}
	}
	for _, w := range want {
		found := false
		for _, l := range got {
			if strings.Contains(l, w) {
				found = true
			}
		}
		if !found {
			t.Errorf("no answer with %q in %q", w, got)
		}
	}
	inW.Close()
	<-done
}

func TestTokenCommands(t *testing.T) {
	r := newRig(t)
	run := func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := mcpcmd.Run(context.Background(), append([]string{"--socket", r.socket}, args...), &out, &errb, mcpcmd.RealEnv())
		return code, out.String(), errb.String()
	}
	code, out, _ := run("token", "list")
	if code != 0 || !strings.Contains(out, "There are no tokens") {
		t.Fatalf("%d %s", code, out)
	}
	code, out, errs := run("token", "create", "--environment", "shop", "--environment", "other", "--allow", "terminal", "--expires", "2d", "--name", "ci")
	if code != 0 {
		t.Fatalf("%d %s", code, errs)
	}
	var tok string
	for _, f := range strings.Fields(out) {
		if strings.HasPrefix(f, "ipm_") && len(f) == 63 {
			tok = f
		}
	}
	if tok == "" || !strings.Contains(out, "shown once") || !strings.Contains(out, "claude mcp add --transport http") {
		t.Fatalf("%s", out)
	}
	// The address in the hint is the one the daemon listens on (a random port here), not a fixed one.
	if want := r.d.UIBaseURL() + "/mcp"; !strings.Contains(out, "http "+"wei "+want+" --header") || strings.Contains(out, "127.0.0.1:8460") {
		t.Fatalf("the hint does not carry the daemon's own address %s:\n%s", want, out)
	}
	code, out, _ = run("token", "list")
	id := tok[4:20]
	if code != 0 || !strings.Contains(out, id) || strings.Contains(out, tok) || !strings.Contains(out, "shop,other") || !strings.Contains(out, "ci") {
		t.Fatalf("%s", out)
	}
	// The endpoint on the web address now answers the token.
	req, _ := http.NewRequest("POST", r.d.UIBaseURL()+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("%d", resp.StatusCode)
	}

	for name, args := range map[string][]string{
		"no environment": {"token", "create"},
		"unknown kind":   {"token", "create", "--environment", "shop", "--allow", "root"},
		"bad expiry":     {"token", "create", "--environment", "shop", "--expires", "soon"},
		"too long":       {"token", "create", "--environment", "shop", "--expires", "9999d"},
		"unknown":        {"token", "frob"},
		"revoke nothing": {"token", "revoke"},
		"revoke unknown": {"token", "revoke", "0000000000000000"},
	} {
		if code, _, errs := run(args...); code == 0 || errs == "" {
			t.Errorf("%s: %d %q", name, code, errs)
		}
	}
	if _, _, errs := run("token", "create", "--environment", "shop", "--allow", "root"); !strings.Contains(errs, "allow") {
		t.Errorf("the refusal doesn't name the field: %s", errs)
	}

	// Pasting the whole token revokes it and doesn't echo the secret.
	code, out, errs = run("token", "revoke", tok)
	if code != 0 || strings.Contains(out+errs, tok) || !strings.Contains(out, id) {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	if code, out, _ := run("token", "list"); code != 0 || !strings.Contains(out, "no tokens") {
		t.Fatal(out)
	}
}

// With the web UI off there is no address to give, and the hint says so instead of inventing one.
func TestTokenHintWithoutWebUI(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.UI.Listen = ""
	o := daemon.Options{
		SocketPath: filepath.Join(dir, "run", "api.socket"), StateDir: filepath.Join(dir, "state"),
		Config: cfg, FakeEngine: true, UIFiles: fstest.MapFS{"index.html": {Data: []byte("x")}},
	}
	startDaemon(t, o)
	var out, errb bytes.Buffer
	code := mcpcmd.Run(context.Background(), []string{"--socket", o.SocketPath, "token", "create", "--environment", "*"}, &out, &errb, mcpcmd.RealEnv())
	if code != 0 {
		t.Fatalf("%d %s", code, errb.String())
	}
	if strings.Contains(out.String(), "127.0.0.1") || strings.Contains(out.String(), "--transport http") || !strings.Contains(out.String(), "the web UI's address followed by /mcp") {
		t.Fatalf("%s", out.String())
	}
}

func TestParseDuration(t *testing.T) {
	for in, want := range map[string]time.Duration{"30d": 30 * 24 * time.Hour, "12h": 12 * time.Hour, "90m": 90 * time.Minute, "0.5d": 12 * time.Hour} {
		if got, err := mcpcmd.ParseDuration(in); err != nil || got != want {
			t.Errorf("%s: %v %v", in, got, err)
		}
	}
	for _, in := range []string{"", "d", "-1d", "0", "soon", "1x", "0d"} {
		if _, err := mcpcmd.ParseDuration(in); err == nil {
			t.Errorf("%q", in)
		}
	}
}
