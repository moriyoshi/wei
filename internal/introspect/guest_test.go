package introspect

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/guest"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/egress/fakeguest"
)

// echoHost plays the daemon's end of the control session: it accepts each stream, answers the opening line, and answers every message
// line with the same line back.
func echoHost(t *testing.T, g *fakeguest.Guest, answer func(line string) string) {
	t.Helper()
	sess, err := g.AttachRelay(context.Background(), agentapi.MCPRelay, mux.Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sess.Close() })
	go func() {
		for {
			st, _, err := sess.Accept(context.Background())
			if err != nil {
				return
			}
			go func() {
				defer st.Close()
				br := bufio.NewReader(st)
				open, err := agentapi.ReadRelayLine(br)
				if err != nil || !strings.Contains(string(open), `"protocol":"stdio"`) {
					return
				}
				_, _ = st.Write([]byte(`{"ok":true}` + "\n"))
				for {
					line, err := br.ReadString('\n')
					if err != nil {
						_ = st.CloseWrite()
						return
					}
					_, _ = st.Write([]byte(answer(strings.TrimSpace(line)) + "\n"))
				}
			}()
		}
	}()
}

func newGuest(t *testing.T) *fakeguest.Guest {
	t.Helper()
	g, err := fakeguest.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Close)
	return g
}

func TestTheGuestAgentMakesTheSocketForTheUserOnly(t *testing.T) {
	g := newGuest(t)
	cur, _ := currentUser()
	st, err := g.PutRelay(context.Background(), agentapi.MCPRelay, agentapi.RelayConfig{User: cur, Protocol: agentapi.MCPRelayProtocol})
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(st.Socket)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 || fi.Mode()&os.ModeSocket == 0 {
		t.Errorf("the socket's mode is %v", fi.Mode())
	}
	if di, err := os.Stat(filepath.Dir(st.Socket)); err != nil || di.Mode().Perm() != 0o711 {
		t.Errorf("the folder: %v %v", di, err)
	}
	// A user the machine does not have is refused, and says so.
	if _, err := g.PutRelay(context.Background(), agentapi.MCPRelay, agentapi.RelayConfig{User: "no-such-user-here", Protocol: agentapi.MCPRelayProtocol}); err == nil {
		t.Error("an unknown user")
	}
	if err := g.DeleteRelay(context.Background(), agentapi.MCPRelay); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(st.Socket); !os.IsNotExist(err) {
		t.Errorf("the socket was not removed: %v", err)
	}
}

func TestWeiAgentMcpRelaysAndRefusesWhatIsTooLarge(t *testing.T) {
	g := newGuest(t)
	cur, _ := currentUser()
	st, err := g.PutRelay(context.Background(), agentapi.MCPRelay, agentapi.RelayConfig{User: cur, Protocol: agentapi.MCPRelayProtocol})
	if err != nil {
		t.Fatal(err)
	}
	echoHost(t, g, func(l string) string { return `{"echo":` + string(mustJSON(len(l))) + `}` })
	big := `{"jsonrpc":"2.0","id":9,"method":"x","params":"` + strings.Repeat("a", agentapi.MaxMCPRequest+10) + `"}`
	in := strings.NewReader("{\"id\":1}\n\r\n\n" + big + "\n{\"id\":2}\n")
	var out, errOut bytes.Buffer
	if code := guest.MCPMain([]string{"--socket", st.Socket}, in, &out, &errOut, func(string) string { return "" }); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("%d lines: %.300q", len(lines), out.String())
	}
	if !strings.Contains(lines[0], `"echo":8`) || !strings.Contains(lines[1]+lines[2], "too large") {
		t.Errorf("%q", lines)
	}
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

func TestWeiAgentMcpSaysWhereItLookedWhenThereIsNoEndpoint(t *testing.T) {
	var out, errOut bytes.Buffer
	missing := filepath.Join(t.TempDir(), "none.sock")
	if code := guest.MCPMain([]string{"--socket", missing}, strings.NewReader(""), &out, &errOut, func(string) string { return "" }); code == 0 {
		t.Fatal("exit 0")
	}
	if !strings.Contains(errOut.String(), missing) || !strings.Contains(errOut.String(), "off until") {
		t.Errorf("%q", errOut.String())
	}
	// The socket named by the environment, and flags it does not know.
	if code := guest.MCPMain([]string{"--bogus"}, strings.NewReader(""), &out, &errOut, func(string) string { return "" }); code != 2 {
		t.Errorf("exit %d", code)
	}
	if code := guest.MCPMain([]string{"extra"}, strings.NewReader(""), &out, &errOut, func(string) string { return "" }); code != 2 {
		t.Errorf("exit %d", code)
	}
}

func TestWeiAgentMcpServesHTTPOnAUnixSocket(t *testing.T) {
	g := newGuest(t)
	cur, _ := currentUser()
	st, err := g.PutRelay(context.Background(), agentapi.MCPRelay, agentapi.RelayConfig{User: cur, Protocol: agentapi.MCPRelayProtocol})
	if err != nil {
		t.Fatal(err)
	}
	echoHost(t, g, func(l string) string { return `{"jsonrpc":"2.0","id":1,"result":{"saw":` + string(mustJSON(l)) + `}}` })
	dir, err := os.MkdirTemp("", "mcphttp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "h.sock")
	done := make(chan int, 1)
	go func() {
		done <- guest.MCPMain([]string{"--socket", st.Socket, "--http", sock}, strings.NewReader(""), io.Discard, io.Discard, func(string) string { return "" })
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no http socket")
		}
		time.Sleep(10 * time.Millisecond)
	}
	hc := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", sock)
	}}}
	post := func(body string) (int, string) {
		resp, err := hc.Post("http://mcp/", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, b := post("{\n  \"jsonrpc\": \"2.0\",\n  \"id\": 1,\n  \"method\": \"ping\"\n}"); code != 200 || !strings.Contains(b, `"saw"`) || strings.Contains(strings.TrimSpace(b), "\n") {
		t.Errorf("a request: %d %q", code, b)
	}
	if code, _ := post("not json\n"); code != 400 {
		t.Errorf("not JSON: %d", code)
	}
	if resp, err := hc.Get("http://mcp/"); err != nil || resp.StatusCode != 405 {
		t.Errorf("GET: %v %v", resp, err)
	}
}
