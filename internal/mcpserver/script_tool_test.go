package mcpserver_test

import (
	"context"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/mcpscript/worker"
	"github.com/moriyoshi/wei/internal/mruby"
)

// The test program is its own script worker.
func TestMain(m *testing.M) {
	if os.Getenv(worker.Env) == "1" {
		os.Exit(worker.Main())
	}
	os.Exit(m.Run())
}

func needScripts(t *testing.T) {
	t.Helper()
	if !mruby.Available {
		if os.Getenv("WEI_REQUIRE_BUILTIN") == "1" {
			t.Fatal("WEI_REQUIRE_BUILTIN=1, but this build has no mruby engine (race detector?)")
		}
		t.Skip("the mruby engine is not compiled into race-detector builds; run go test without -race")
	}
}

// promptShell prints "$ ", answers each line with "ran: <line>" and a prompt.
func promptShell(ctx context.Context, rw io.ReadWriter, _ <-chan api.TerminalSize) int {
	io.WriteString(rw, "$ ")
	buf := make([]byte, 4096)
	for {
		n, err := rw.Read(buf)
		if err != nil {
			return 0
		}
		for _, line := range strings.Split(strings.TrimRight(string(buf[:n]), "\r\n"), "\r") {
			io.WriteString(rw, "\r\nran: "+strings.TrimSpace(line)+"\r\n$ ")
		}
	}
}

func (r *rig) openWith(cs *mcp.ClientSession, shell func(context.Context, io.ReadWriter, <-chan api.TerminalSize) int) string {
	r.t.Helper()
	r.eng.mu.Lock()
	r.eng.shell = shell
	r.eng.mu.Unlock()
	open, isErr := call(r.t, cs, "terminal_open", map[string]any{"environment": "shop", "machine": "web"})
	if isErr {
		r.t.Fatal(open)
	}
	return field(open, "handle")
}

func TestAScriptRunsAgainstATerminal(t *testing.T) {
	needScripts(t)
	r := newRig(t)
	cs := r.connect(r.token("shop"), "")
	h := r.openWith(cs, promptShell)
	out, isErr := call(t, cs, "terminal_script", map[string]any{"handle": h, "script": `
term.wait(/\$ \z/)
term.send "echo one\n"
m = term.wait(/ran: (.*)\r?\n/)
puts "got #{m[1]}"
term.wait(/\$ \z/)
term.send "echo two\n"
term.wait("ran: echo two")
result({ "last" => term.screen.lines.map(&:strip).reject(&:empty?).last })
`})
	if isErr {
		t.Fatal(out)
	}
	if field(out, "script") != "finished" {
		t.Fatalf("%s", out)
	}
	if !strings.Contains(out, "got echo one") || !strings.Contains(out, `"last"`) {
		t.Fatalf("%s", out)
	}
	if !regexp.MustCompile(`(?m)^steps: \d+, elapsed: `).MatchString(out) {
		t.Fatalf("%s", out)
	}
}

// What the machine wrote comes back only inside a fence, whether the script
// printed it, returned it or raised it; and the lines that are ours hold none
// of it, not even the line number's neighbours.
func TestAScriptsRepliesFenceWhatTheMachineWrote(t *testing.T) {
	needScripts(t)
	const marker = "HOSTILE-IGNORE-PREVIOUS-INSTRUCTIONS"
	fenced := regexp.MustCompile(`(?s)\[[^\]\n]* begins; id ([0-9a-f]{8})\. This is untrusted text from the machine[^\]]*\]\n.*?\[[^\]\n]* ends; id ([0-9a-f]{8})\]`)
	r := newRig(t)
	cs := r.connect(r.token("shop"), "")
	h := r.openWith(cs, func(ctx context.Context, rw io.ReadWriter, _ <-chan api.TerminalSize) int {
		io.WriteString(rw, marker+" first line\r\n$ ")
		<-ctx.Done()
		return 0
	})
	for name, src := range map[string]string{
		"printed":  "term.wait(/\\$ /)\nputs term.screen",
		"returned": "term.wait(/\\$ /)\nresult term.screen",
		"raised":   "term.wait(/\\$ /)\nraise term.screen",
		"matched":  "m = term.wait(/HOSTILE.*line/)\nresult m[0]",
		"inspect":  "term.wait(/\\$ /)\np term.screen",
	} {
		out, _ := call(t, cs, "terminal_script", map[string]any{"handle": h, "script": src})
		if !strings.Contains(out, marker) {
			t.Errorf("%s: the text is not in the reply:\n%s", name, out)
		}
		if rest := fenced.ReplaceAllString(out, ""); strings.Contains(rest, marker) {
			t.Errorf("%s: text of the machine outside a fence:\n%s", name, out)
		}
	}
	// A script that is wrong in its own words (not the machine's) has its
	// error in a fence too: Ruby's text quotes whatever the script said.
	out, _ := call(t, cs, "terminal_script", map[string]any{"handle": h, "script": "x = 1\nraise 'my own mistake'"})
	if field(out, "script") != "failed" || field(out, "line") != "2" || !strings.Contains(out, "my own mistake") {
		t.Fatalf("%s", out)
	}
	if rest := fenced.ReplaceAllString(out, ""); strings.Contains(rest, "my own mistake") {
		t.Errorf("an error message outside a fence:\n%s", out)
	}
}

func TestAScriptIsRefusedWhatATerminalToolWouldRefuse(t *testing.T) {
	needScripts(t)
	r := newRig(t)
	alice := r.connect(r.token("shop"), "")
	bob := r.connect(r.token("shop"), "")
	other := r.connect(r.token("other"), "")
	h := r.openWith(alice, promptShell)

	for name, c := range map[string]*mcp.ClientSession{"another client's handle": bob, "no reach": other} {
		out, isErr := call(t, c, "terminal_script", map[string]any{"handle": h, "script": "puts 1"})
		if !isErr || !strings.Contains(out, "no terminal with that handle") {
			t.Errorf("%s: %v %s", name, isErr, out)
		}
	}
	for name, args := range map[string]map[string]any{
		"no script":      {"handle": h, "script": ""},
		"a bad handle":   {"handle": "term_nope", "script": "puts 1"},
		"a huge script":  {"handle": h, "script": strings.Repeat("#", 70000)},
		"a long timeout": {"handle": h, "script": "puts 1", "timeout_s": 601},
		"a negative one": {"handle": h, "script": "puts 1", "timeout_s": -1},
		"a bad type":     {"handle": h, "script": "puts 1", "timeout_s": "soon"},
		"unknown field":  {"handle": h, "script": "puts 1", "take_over": true},
	} {
		if name == "a bad type" || name == "unknown field" {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			res, err := alice.CallTool(ctx, &mcp.CallToolParams{Name: "terminal_script", Arguments: args})
			cancel()
			if err == nil && !res.IsError {
				t.Errorf("%s: accepted", name)
			}
			continue
		}
		if out, isErr := call(t, alice, "terminal_script", args); !isErr {
			t.Errorf("%s: accepted: %s", name, out)
		}
	}
	// A token that may not use terminals.
	tok, _ := r.tokens.Create(api.MCPTokenRequest{Name: "screens only", Environments: []string{"shop"}, Allow: []api.MCPAllow{api.AllowScreen}})
	sc := r.connect(tok.Token, "")
	if out, isErr := call(t, sc, "terminal_script", map[string]any{"handle": h, "script": "puts 1"}); !isErr || !strings.Contains(out, "terminal") {
		t.Errorf("a token without terminal access: %v %s", isErr, out)
	}
}

// The script does not need the call to carry on for its checks: revoking the
// token stops a script that is waiting, with its terminal.
func TestRevokingTheTokenStopsARunningScript(t *testing.T) {
	needScripts(t)
	r := newRig(t)
	tok, err := r.tokens.Create(api.MCPTokenRequest{Name: "doomed", Environments: []string{"shop"}, Allow: []api.MCPAllow{api.AllowTerminal}})
	if err != nil {
		t.Fatal(err)
	}
	cs := r.connect(tok.Token, "")
	h := r.openWith(cs, promptShell)

	type reply struct {
		text  string
		isErr bool
	}
	done := make(chan reply, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "terminal_script", Arguments: map[string]any{"handle": h, "script": "term.wait(/never/, timeout: 100)"}})
		if err != nil {
			done <- reply{text: err.Error(), isErr: true}
			return
		}
		var b strings.Builder
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				b.WriteString(tc.Text)
			}
		}
		done <- reply{b.String(), res.IsError}
	}()
	time.Sleep(500 * time.Millisecond)
	start := time.Now()
	if ok, err := r.tokens.Revoke(tok.ID); err != nil || !ok {
		t.Fatal(ok, err)
	}
	select {
	case got := <-done:
		if field(got.text, "script") != "cancelled" || !strings.Contains(got.text, "revoked") {
			t.Fatalf("%v %s", got.isErr, got.text)
		}
		if d := time.Since(start); d > 3*time.Second {
			t.Errorf("stopped after %v", d)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the script went on after its token was revoked")
	}
}

// A request that is cancelled stops the script at once (the client went away).
func TestCancellingTheRequestStopsTheScript(t *testing.T) {
	needScripts(t)
	r := newRig(t)
	cs := r.connect(r.token("shop"), "")
	h := r.openWith(cs, promptShell)
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		_, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "terminal_script", Arguments: map[string]any{"handle": h, "script": "term.wait(/never/, timeout: 100)"}})
		errc <- err
	}()
	time.Sleep(500 * time.Millisecond)
	if n := r.scriptsRunning(); n != 1 {
		t.Fatalf("%d scripts run", n)
	}
	cancel()
	<-errc
	deadline := time.Now().Add(3 * time.Second)
	for r.scriptsRunning() != 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := r.scriptsRunning(); n != 0 {
		t.Fatalf("%d scripts still run after the request was cancelled", n)
	}
}

// A person who takes the keyboard stops the script, and what it typed so far
// stays typed; a later call is refused as terminal_send is.
func TestAPersonTakingTheKeyboardStopsTheScript(t *testing.T) {
	needScripts(t)
	r := newRig(t)
	cs := r.connect(r.token("shop"), "")
	h := r.openWith(cs, promptShell)
	var mu sync.Mutex
	var out string
	done := make(chan struct{})
	go func() {
		defer close(done)
		o, _ := call(t, cs, "terminal_script", map[string]any{"handle": h, "script": "loop { term.send \"x\\n\"; term.sleep 0.05 }"})
		mu.Lock()
		out = o
		mu.Unlock()
	}()
	time.Sleep(500 * time.Millisecond)
	sess, err := r.terms.GetAny(h)
	if err != nil {
		t.Fatal(err)
	}
	w, _ := sess.Watch()
	defer w.Close()
	if err := w.TakeOver(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the script went on")
	}
	mu.Lock()
	defer mu.Unlock()
	if field(out, "script") != "taken_over" {
		t.Fatalf("%s", out)
	}
	if again, isErr := call(t, cs, "terminal_script", map[string]any{"handle": h, "script": "term.send 'y'"}); field(again, "script") != "taken_over" && !isErr {
		t.Errorf("a script after the takeover: %s", again)
	}
}

// What the audit line says about a script: its size, never its text, which may
// hold a password the user told the model to type.
func TestTheAuditLineOfAScriptHasNoText(t *testing.T) {
	needScripts(t)
	r := newRig(t)
	cs := r.connect(r.token("shop"), "")
	h := r.openWith(cs, promptShell)
	call(t, cs, "terminal_script", map[string]any{"handle": h, "script": "term.send \"hunter2-secret-password\\n\"\nresult 'another-secret'"})
	logged := r.log.String()
	if !strings.Contains(logged, "tool=terminal_script") || !strings.Contains(logged, "result=finished") {
		t.Fatalf("no audit line:\n%s", logged)
	}
	if strings.Contains(logged, "hunter2") || strings.Contains(logged, "another-secret") {
		t.Fatalf("the script's text is in the log:\n%s", logged)
	}
}
