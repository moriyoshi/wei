package introspect

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/introspect/catalog"
	"github.com/moriyoshi/wei/internal/mcpauth"
)

// stubProvider offers every grantable tool with a schema shaped as the real ones are, and records what it was asked.
type stubProvider struct {
	mu      sync.Mutex
	calls   []stubCall
	handles map[string][2]string // handle -> env, machine
	closed  []string
	block   chan struct{} // when set, Call waits for it
	cancels int           // calls whose context ended while they waited
	result  json.RawMessage
}

type stubCall struct {
	Caller mcpauth.Caller
	Tool   string
	Args   map[string]any
}

func schemaOf(t catalog.Tool) map[string]any {
	str := func(d string) map[string]any { return map[string]any{"type": "string", "description": d} }
	props := map[string]any{}
	var req []any
	switch t.Shape {
	case catalog.Machine:
		props["environment"], props["machine"] = str("env"), str("machine")
		req = []any{"environment", "machine"}
	case catalog.OptMachine:
		props["environment"], props["machine"] = str("env"), str("machine")
	case catalog.Handle:
		props["handle"] = str("handle")
		req = []any{"handle"}
	}
	if t.Shape != catalog.None && t.Shape != catalog.Handle {
		props["text"] = str("text")
	}
	for k := range t.Pinned {
		props[k] = map[string]any{"type": "boolean"}
	}
	s := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(req) > 0 {
		s["required"] = req
	}
	return s
}

func (p *stubProvider) Tools(context.Context) ([]ProvidedTool, error) {
	var out []ProvidedTool
	for _, t := range catalog.Tools() {
		out = append(out, ProvidedTool{Tool: t, Definition: map[string]any{"name": t.Name, "description": "does " + t.Name, "inputSchema": schemaOf(t)}})
	}
	return out, nil
}

func (p *stubProvider) Call(ctx context.Context, c mcpauth.Caller, tool string, args map[string]any) (json.RawMessage, error) {
	p.mu.Lock()
	p.calls = append(p.calls, stubCall{c, tool, args})
	block, res := p.block, p.result
	p.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			p.mu.Lock()
			p.cancels++
			p.mu.Unlock()
			return nil, ctx.Err()
		}
	}
	if res != nil {
		return res, nil
	}
	return json.RawMessage(`{"content":[{"type":"text","text":"ok"}]}`), nil
}

func (p *stubProvider) HandleMachine(owner, h string) (string, string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	v, ok := p.handles[h]
	return v[0], v[1], ok
}

func (p *stubProvider) CloseOwner(owner, reason string) {
	p.mu.Lock()
	p.closed = append(p.closed, owner)
	p.mu.Unlock()
}

func (p *stubProvider) last() stubCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.calls) == 0 {
		return stubCall{}
	}
	return p.calls[len(p.calls)-1]
}

func (p *stubProvider) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.calls)
}

// wire is a connection to a gateway: lines in, lines out.
type wire struct {
	t  *testing.T
	c  net.Conn
	br *bufio.Reader
}

func connect(t *testing.T, gw *Gateway, id Ident, gate *Gate) *wire {
	t.Helper()
	a, b := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		gw.Serve(ctx, b, id, gate)
		b.Close()
	}()
	t.Cleanup(func() {
		a.Close()
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("the gateway did not stop")
		}
	})
	return &wire{t: t, c: a, br: bufio.NewReaderSize(a, 1<<20)}
}

func (w *wire) send(line string) {
	w.t.Helper()
	_ = w.c.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(w.c, line+"\n"); err != nil {
		w.t.Fatal(err)
	}
}

func (w *wire) recv() map[string]any {
	w.t.Helper()
	_ = w.c.SetReadDeadline(time.Now().Add(10 * time.Second))
	line, err := w.br.ReadString('\n')
	if err != nil {
		w.t.Fatalf("no answer: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(line), &m); err != nil {
		w.t.Fatalf("the answer is not JSON: %q", line)
	}
	return m
}

var nextID int

// rpc sends a request and returns the answer.
func (w *wire) rpc(method string, params any) map[string]any {
	w.t.Helper()
	nextID++
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": nextID, "method": method, "params": params})
	w.send(string(b))
	return w.recv()
}

// call is tools/call; it returns the whole answer.
func (w *wire) call(tool string, args map[string]any) map[string]any {
	w.t.Helper()
	return w.rpc("tools/call", map[string]any{"name": tool, "arguments": args})
}

// refused says whether an answer is a refusal (a tool error or a protocol error) and returns its words.
func refused(m map[string]any) (bool, string) {
	if e, ok := m["error"].(map[string]any); ok {
		s, _ := e["message"].(string)
		return true, s
	}
	r, _ := m["result"].(map[string]any)
	if r != nil && r["isError"] == true {
		c, _ := r["content"].([]any)
		if len(c) > 0 {
			s, _ := c[0].(map[string]any)["text"].(string)
			return true, s
		}
		return true, ""
	}
	return false, ""
}

func toolNames(m map[string]any) []string {
	r, _ := m["result"].(map[string]any)
	l, _ := r["tools"].([]any)
	var out []string
	for _, t := range l {
		out = append(out, t.(map[string]any)["name"].(string))
	}
	return out
}

func tool(m map[string]any, name string) map[string]any {
	r, _ := m["result"].(map[string]any)
	l, _ := r["tools"].([]any)
	for _, t := range l {
		if t.(map[string]any)["name"] == name {
			return t.(map[string]any)
		}
	}
	return nil
}

// gwFor makes a gateway over p whose machine has the grants given.
func gwFor(p Provider, id Ident, grants ...api.IntrospectionGrant) (*Gateway, *[]api.IntrospectionLogEntry) {
	var mu sync.Mutex
	var log []api.IntrospectionLogEntry
	eff := Resolve(id, grants, Caps{})
	gw := &Gateway{Providers: []Provider{p}, Effective: func(Ident) Effective { return eff }, Version: "test",
		Audit: func(e api.IntrospectionLogEntry) { mu.Lock(); log = append(log, e); mu.Unlock() }}
	return gw, &log
}

func grant(tool string, scope api.IntrospectionScope, machines ...string) api.IntrospectionGrant {
	g := api.IntrospectionGrant{Tool: tool, Scope: scope}
	for _, m := range machines {
		g.Machines = append(g.Machines, api.Name(m))
	}
	return g
}

var web = Ident{"shop", "web"}

func wait() { time.Sleep(5 * time.Millisecond) }

func (p *stubProvider) cancelled() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cancels
}
