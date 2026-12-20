package introspect

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/introspect/catalog"
)

func newWire(t *testing.T, p *stubProvider, grants ...api.IntrospectionGrant) (*wire, *[]api.IntrospectionLogEntry) {
	t.Helper()
	gw, log := gwFor(p, web, grants...)
	return connect(t, gw, web, NewGate(Limits{CallsPerMinute: 100000, Concurrent: 8, PerConn: 8}, nil)), log
}

// Each argument shape of each grantable tool, with a grant for the machine itself: the machine can't name another machine, another
// environment, or hide one in a spelling that the tool's own decoder would take.
func TestAGrantForSelfCannotReachAnotherMachineByAnyArgument(t *testing.T) {
	for _, tl := range catalog.Tools() {
		if tl.Shape != catalog.Machine && tl.Shape != catalog.OptMachine {
			continue
		}
		t.Run(tl.Name, func(t *testing.T) {
			p := &stubProvider{}
			w, _ := newWire(t, p, grant(tl.Name, api.IntrospectSelf))
			bad := []map[string]any{
				{"machine": "db"},
				{"environment": "shop", "machine": "db"},
				{"environment": "other", "machine": "web"},
				{"environment": "other"},
				{"machine": ""},
				{"machine": 7},
				{"machine": []string{"web", "db"}},
				{"machine": map[string]any{"name": "db"}},
				{"machine": nil},
				{"Machine": "db"},
				{"MACHINE": "db"},
				{"machine ": "db"},
				{"environment": 5},
				{"Environment": "other", "machine": "web"},
				{"machines": []string{"db"}},
				{"machine": "web", "extra": 1},
				{"machine": "web/../db"},
				{"machine": "WEB"},
				{"machine": " web"},
			}
			for _, args := range bad {
				if tl.Shape == catalog.OptMachine && len(args) == 1 && args["machine"] == "" {
					continue // "" says every machine of the scope, which for self is the machine
				}
				before := p.count()
				m := w.call(tl.Name, args)
				if ok, _ := refused(m); !ok {
					t.Errorf("%v was not refused: %v", args, m)
				}
				if p.count() != before {
					t.Errorf("%v reached the tool: %v", args, p.last())
				}
			}
			// What is allowed: nothing, or exactly the machine itself.
			for _, args := range []map[string]any{{}, {"machine": "web"}, {"environment": "shop", "machine": "web"}, {"environment": "shop"}} {
				m := w.call(tl.Name, args)
				if ok, why := refused(m); ok {
					t.Fatalf("%v was refused: %s", args, why)
				}
				got := p.last()
				if got.Args["environment"] != "shop" || got.Args["machine"] != "web" || len(got.Args) != 2+len(tl.Pinned) {
					t.Errorf("%v reached the tool as %v", args, got.Args)
				}
				if !slices.Equal(got.Caller.Environments, []string{"shop"}) || got.Caller.AllEnvironments {
					t.Errorf("the tool's caller reaches more than the environment: %+v", got.Caller)
				}
			}
		})
	}
}

func TestAnEnvironmentGrantFixesTheEnvironmentAndLeavesTheMachine(t *testing.T) {
	p := &stubProvider{}
	w, _ := newWire(t, p, grant("observe", api.IntrospectEnvironment))
	m := w.call("logs_search", map[string]any{"machine": "db", "text": "x"})
	if ok, why := refused(m); ok {
		t.Fatal(why)
	}
	if a := p.last().Args; a["environment"] != "shop" || a["machine"] != "db" || a["text"] != "x" {
		t.Fatalf("%v", a)
	}
	if ok, _ := refused(w.call("logs_search", map[string]any{"environment": "other", "machine": "db"})); !ok {
		t.Fatal("another environment")
	}
	// Without a machine, observe_status asks about every machine of the environment.
	if ok, why := refused(w.call("observe_status", map[string]any{})); ok {
		t.Fatal(why)
	}
	if a := p.last().Args; a["environment"] != "shop" || a["machine"] != nil {
		t.Fatalf("%v", a)
	}
}

func TestNamedMachinesAreTheOnlyOnesThatCanBeChosen(t *testing.T) {
	p := &stubProvider{}
	w, _ := newWire(t, p, grant("usage_get", api.IntrospectMachines, "db"), grant("observe_status", api.IntrospectMachines, "db", "cache"))
	for _, machine := range []string{"web", "other", "DB", "db "} {
		if ok, _ := refused(w.call("usage_get", map[string]any{"machine": machine})); !ok {
			t.Errorf("machine %q", machine)
		}
	}
	if ok, why := refused(w.call("usage_get", map[string]any{"machine": "db"})); ok {
		t.Fatal(why)
	}
	// observe_status without a machine would be every machine of the environment: it must say which.
	if ok, _ := refused(w.call("observe_status", map[string]any{})); !ok {
		t.Error("observe_status with no machine reached every machine")
	}
	if ok, why := refused(w.call("observe_status", map[string]any{"machine": "cache"})); ok {
		t.Fatal(why)
	}
}

// A grant of self at one tool and of named machines at the same tool add up: the machine itself and the ones named.
func TestGrantsOfOneToolAddUp(t *testing.T) {
	p := &stubProvider{}
	w, _ := newWire(t, p, grant("logs_search", api.IntrospectSelf), grant("logs_search", api.IntrospectMachines, "db"))
	for _, m := range []string{"web", "db"} {
		if ok, why := refused(w.call("logs_search", map[string]any{"machine": m})); ok {
			t.Errorf("%s: %s", m, why)
		}
	}
	if ok, _ := refused(w.call("logs_search", map[string]any{"machine": "cache"})); !ok {
		t.Error("cache")
	}
	// With two machines to choose from, the machine must be said.
	if ok, _ := refused(w.call("logs_search", map[string]any{})); ok {
		// logs_search needs a machine: the tool says so (the stub does not), so what matters is that the gateway did not choose one.
		if a := p.last().Args; a["machine"] != nil {
			t.Errorf("the gateway chose a machine: %v", a)
		}
	}
}

// A tool whose arguments are a handle works on the machine the handle is on, and the handle must be within the tool's reach, so that a
// handle opened under a wider grant can't be used with a narrower one.
func TestAHandleMustBeWithinTheReachOfTheTool(t *testing.T) {
	p := &stubProvider{handles: map[string][2]string{
		"scr_own": {"shop", "web"}, "scr_peer": {"shop", "db"}, "scr_foreign": {"other", "web"},
	}}
	w, _ := newWire(t, p, grant("screen-control", api.IntrospectSelf), grant("screen_screenshot", api.IntrospectEnvironment))
	if ok, why := refused(w.call("screen_input", map[string]any{"handle": "scr_own"})); ok {
		t.Fatal(why)
	}
	for _, h := range []string{"scr_peer", "scr_foreign"} {
		if ok, _ := refused(w.call("screen_input", map[string]any{"handle": h})); !ok {
			t.Errorf("screen_input with %s", h)
		}
	}
	// Looking is granted for the environment: a peer's screen can be looked at, a foreign environment's cannot.
	if ok, why := refused(w.call("screen_screenshot", map[string]any{"handle": "scr_peer"})); ok {
		t.Fatal(why)
	}
	if ok, _ := refused(w.call("screen_screenshot", map[string]any{"handle": "scr_foreign"})); !ok {
		t.Error("a handle on another environment's machine")
	}
	// A handle that is not the machine's: the tool answers as it does for any handle that does not exist.
	if ok, why := refused(w.call("screen_input", map[string]any{"handle": "scr_nobody"})); ok {
		t.Fatalf("an unknown handle was refused by the gateway rather than by the tool: %s", why)
	}
	if ok, _ := refused(w.call("screen_input", map[string]any{"handle": "scr_own", "environment": "shop"})); !ok {
		t.Error("an argument that the tool does not have")
	}
}

func TestPinnedArgumentsCannotBeSet(t *testing.T) {
	p := &stubProvider{}
	w, _ := newWire(t, p, grant("screen_open", api.IntrospectSelf))
	if ok, _ := refused(w.call("screen_open", map[string]any{"take_over": true})); !ok {
		t.Fatal("take_over reached the tool")
	}
	if ok, why := refused(w.call("screen_open", map[string]any{"take_over": false})); ok {
		t.Fatal(why)
	}
	if p.last().Args["take_over"] != false {
		t.Errorf("%v", p.last().Args)
	}
	if ok, why := refused(w.call("screen_open", map[string]any{})); ok {
		t.Fatal(why)
	}
	if p.last().Args["take_over"] != false {
		t.Errorf("take_over was not pinned: %v", p.last().Args)
	}
	// And the schema does not offer it.
	l := w.rpc("tools/list", nil)
	props := tool(l, "screen_open")["inputSchema"].(map[string]any)["properties"].(map[string]any)
	if _, ok := props["take_over"]; ok {
		t.Error("take_over is offered")
	}
}

func TestToolsListShowsOnlyWhatIsGrantedAndSaysTheScope(t *testing.T) {
	p := &stubProvider{}
	w, _ := newWire(t, p)
	if l := toolNames(w.rpc("tools/list", nil)); len(l) != 0 {
		t.Fatalf("with no grant: %v", l)
	}
	if ok, why := refused(w.call("logs_search", map[string]any{})); !ok || !strings.Contains(why, "not granted") {
		t.Errorf("a call with no grant: %v %q", ok, why)
	}

	w, _ = newWire(t, p, grant("observe", api.IntrospectSelf), grant("usage_get", api.IntrospectMachines, "db", "cache"), grant("screen_screenshot", api.IntrospectEnvironment))
	l := w.rpc("tools/list", nil)
	got := toolNames(l)
	for _, want := range []string{"machines_list", "logs_search", "usage_get", "screen_screenshot"} {
		if !slices.Contains(got, want) {
			t.Errorf("%s is missing from %v", want, got)
		}
	}
	for _, not := range []string{"terminal_open", "terminal_send", "screen_input", "screen_open"} {
		if slices.Contains(got, not) {
			t.Errorf("%s is listed without a grant", not)
		}
	}
	d := func(name string) string { return tool(l, name)["description"].(string) }
	if !strings.Contains(d("logs_search"), "only this machine (shop/web)") {
		t.Error(d("logs_search"))
	}
	if !strings.Contains(d("screen_screenshot"), "every machine of environment shop") || !strings.Contains(d("screen_screenshot"), "untrusted") {
		t.Error(d("screen_screenshot"))
	}
	if !strings.Contains(d("usage_get"), "cache, db, web") {
		t.Error(d("usage_get"))
	}
	// For self, the machine's own name is not an argument; for the environment the environment is not; for named machines the machine is
	// one of them.
	props := func(name string) map[string]any {
		return tool(l, name)["inputSchema"].(map[string]any)["properties"].(map[string]any)
	}
	if _, ok := props("logs_search")["machine"]; ok {
		t.Error("self: machine is offered")
	}
	if _, ok := props("logs_search")["environment"]; ok {
		t.Error("self: environment is offered")
	}
	if enum := props("usage_get")["machine"].(map[string]any)["enum"]; !slices.Equal(toStrings(enum), []string{"cache", "db", "web"}) {
		t.Errorf("named: %v", enum)
	}
	if _, ok := props("usage_get")["environment"]; ok {
		t.Error("named: environment is offered")
	}
	req, _ := tool(l, "logs_search")["inputSchema"].(map[string]any)["required"].([]any)
	if len(req) != 0 {
		t.Errorf("self: the schema still requires %v", req)
	}
}

func toStrings(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

// A machine that sends a message the gateway does not understand gets an answer that says so, and the connection goes on.
func TestMalformedMessagesAreAnsweredAndTheConnectionGoesOn(t *testing.T) {
	p := &stubProvider{}
	w, log := newWire(t, p, grant("observe", api.IntrospectSelf))
	for _, line := range []string{`{`, `[]`, `[{"jsonrpc":"2.0","id":1,"method":"ping"}]`, `"x"`, `{"jsonrpc":"1.0","id":1,"method":"ping"}`, `{"jsonrpc":"2.0","id":{"a":1},"method":"ping"}`,
		`{"jsonrpc":"2.0","id":1,"method":""}`, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":5}`, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"logs_search","arguments":[1]}}`,
		`{"jsonrpc":"2.0","id":1,"method":"nothing/here"}`} {
		w.send(line)
		m := w.recv()
		if _, ok := m["error"]; !ok {
			t.Errorf("%s: %v", line, m)
		}
	}
	if m := w.rpc("ping", nil); m["error"] != nil || m["result"] == nil {
		t.Fatalf("the connection did not go on: %v", m)
	}
	if len(*log) == 0 {
		t.Error("nothing was audited")
	}
}

func TestAMessageOverTheLimitIsRefusedAndTheNextOneIsRead(t *testing.T) {
	p := &stubProvider{}
	gw, _ := gwFor(p, web, grant("observe", api.IntrospectSelf))
	gw.Limits.MaxRequestBytes = 1000
	w := connect(t, gw, web, NewGate(Limits{}, nil))
	w.send(`{"jsonrpc":"2.0","id":1,"method":"ping","params":{"x":"` + strings.Repeat("a", 5000) + `"}}`)
	m := w.recv()
	if e, _ := m["error"].(map[string]any); e == nil || !strings.Contains(e["message"].(string), "too large") {
		t.Fatalf("%v", m)
	}
	if m := w.rpc("ping", nil); m["result"] == nil {
		t.Fatalf("%v", m)
	}
}

func TestRateAndConcurrencyAreLimited(t *testing.T) {
	p := &stubProvider{block: make(chan struct{})}
	gw, log := gwFor(p, web, grant("observe", api.IntrospectSelf))
	gate := NewGate(Limits{CallsPerMinute: 60, Concurrent: 2, PerConn: 2}, nil) // a burst of 10
	gw.Limits = Limits{CallsPerMinute: 60, Concurrent: 2, PerConn: 2, QueueWait: 100 * time.Millisecond}
	w := connect(t, gw, web, gate)
	// Two calls hold their slots; the third waits a little, then is refused.
	for i := 0; i < 2; i++ {
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 100 + i, "method": "tools/call", "params": map[string]any{"name": "logs_search", "arguments": map[string]any{}}})
		w.send(string(b))
	}
	for p.count() < 2 {
		wait()
	}
	m := w.rpc("tools/call", map[string]any{"name": "logs_search", "arguments": map[string]any{}})
	if e, _ := m["error"].(map[string]any); e == nil || e["code"] != float64(codeLimited) {
		t.Fatalf("the third call: %v", m)
	}
	close(p.block)
	w.recv()
	w.recv()
	// The rate: the bucket holds ten, and the requests above used some; drain it.
	limited := false
	for i := 0; i < 30 && !limited; i++ {
		m := w.rpc("ping", nil)
		if e, _ := m["error"].(map[string]any); e != nil && e["code"] == float64(codeLimited) {
			limited = true
		}
	}
	if !limited {
		t.Error("the rate was not limited")
	}
	found := false
	for _, e := range *log {
		if e.Result == "limited" {
			found = true
		}
	}
	if !found {
		t.Error("the refusals were not audited")
	}
}

func TestACancelledCallIsNotAnswered(t *testing.T) {
	p := &stubProvider{block: make(chan struct{})}
	w, log := newWire(t, p, grant("observe", api.IntrospectSelf))
	w.send(`{"jsonrpc":"2.0","id":"c1","method":"tools/call","params":{"name":"logs_search","arguments":{}}}`)
	for p.count() < 1 {
		wait()
	}
	w.send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"c1"}}`)
	for p.cancelled() < 1 {
		wait()
	}
	close(p.block)
	if m := w.rpc("ping", nil); m["id"] == "c1" {
		t.Fatalf("the cancelled call was answered: %v", m)
	}
	_ = log
}

func TestEveryCallIsAudited(t *testing.T) {
	p := &stubProvider{}
	w, log := newWire(t, p, grant("logs_search", api.IntrospectSelf))
	w.rpc("initialize", map[string]any{"protocolVersion": "2025-06-18"})
	w.call("logs_search", map[string]any{})
	w.call("logs_search", map[string]any{"machine": "db"})
	w.call("terminal_open", map[string]any{})
	w.call("nothing", nil)
	var got []string
	for _, e := range *log {
		got = append(got, e.Method+"/"+e.Tool+"/"+e.Result+"/"+e.Scope)
		if e.Environment != "shop" || e.Machine != "web" {
			t.Errorf("the machine is wrong: %+v", e)
		}
	}
	want := []string{"initialize//ok/", "tools/call/logs_search/ok/self", "tools/call/logs_search/refused/self", "tools/call/terminal_open/refused/", "tools/call/nothing/refused/"}
	if !slices.Equal(got, want) {
		t.Fatalf("%v", got)
	}
}

// More calls than may run at once wait for a place and are answered, in the order the places free up; none is lost.
func TestCallsBeyondTheLimitWaitForAPlace(t *testing.T) {
	p := &stubProvider{block: make(chan struct{})}
	gw, _ := gwFor(p, web, grant("observe", api.IntrospectSelf))
	gw.Limits = Limits{CallsPerMinute: 6000, Concurrent: 2, PerConn: 2, QueueWait: 10 * time.Second}
	w := connect(t, gw, web, NewGate(gw.Limits, nil))
	for i := 0; i < 6; i++ {
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 200 + i, "method": "tools/call", "params": map[string]any{"name": "logs_search", "arguments": map[string]any{}}})
		w.send(string(b))
	}
	for p.count() < 2 {
		wait()
	}
	time.Sleep(50 * time.Millisecond)
	if n := p.count(); n != 2 {
		t.Fatalf("%d calls run at once, want 2", n)
	}
	close(p.block)
	seen := map[float64]bool{}
	for i := 0; i < 6; i++ {
		m := w.recv()
		if ok, why := refused(m); ok {
			t.Fatalf("a waiting call was refused: %s", why)
		}
		seen[m["id"].(float64)] = true
	}
	if len(seen) != 6 {
		t.Fatalf("%v", seen)
	}
}
