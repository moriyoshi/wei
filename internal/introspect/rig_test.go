package introspect

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/guest"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/egress/fakeguest"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/engine/enginetest"
	"github.com/moriyoshi/wei/internal/mcpscreen"
	"github.com/moriyoshi/wei/internal/mcpscript"
	"github.com/moriyoshi/wei/internal/mcpscript/worker"
	"github.com/moriyoshi/wei/internal/mcpserver"
	"github.com/moriyoshi/wei/internal/operation"
	"github.com/moriyoshi/wei/internal/state"
	"github.com/moriyoshi/wei/internal/termsession"
)

// testEngine is the fake engine's machines with a real guest agent each (internal/egress/fakeguest), so that what is under test is the
// code that runs in a machine, the daemon's service, and the host's real MCP tools.
type testEngine struct {
	*enginetest.Fake
	mu      sync.Mutex
	guests  map[string]*fakeguest.Guest
	sockets map[string]string
	dir     string
}

var _ engine.Introspecter = (*testEngine)(nil)

func (e *testEngine) IntrospectMachines(ctx context.Context) ([]engine.IntrospectMachine, error) {
	envs, err := e.ListEnvironments(ctx)
	if err != nil {
		return nil, err
	}
	var out []engine.IntrospectMachine
	for _, env := range envs {
		spec, err := e.GetEnvironmentSpec(ctx, string(env.Name))
		if err != nil {
			continue
		}
		for _, ms := range spec.Machines {
			m, err := e.GetMachine(ctx, string(env.Name), string(ms.Name))
			if err != nil || m.State == api.StateNotCreated {
				continue
			}
			id := m.Instance
			if m.CreatedAt != nil {
				id = fmt.Sprintf("%s-%d", id, m.CreatedAt.UnixNano())
			}
			u := "root"
			if cu, err := user.Current(); err == nil {
				u = cu.Username
			}
			out = append(out, engine.IntrospectMachine{Env: string(env.Name), Machine: string(ms.Name), ID: id, Running: m.State == api.StateRunning, User: u, Spec: ms.Introspection})
		}
	}
	return out, nil
}

func (e *testEngine) guest(env, name string) (*fakeguest.Guest, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	k := env + "/" + name
	if g := e.guests[k]; g != nil {
		return g, nil
	}
	dir, err := os.MkdirTemp(e.dir, "g")
	if err != nil {
		return nil, err
	}
	g, err := fakeguest.New(dir)
	if err != nil {
		return nil, err
	}
	e.guests[k] = g
	return g, nil
}

func (e *testEngine) RelayAttach(ctx context.Context, env, name, relay string, cfg agentapi.RelayConfig) (*mux.Session, error) {
	ms, _ := e.IntrospectMachines(ctx)
	for _, m := range ms {
		if m.Env == env && m.Machine == name && !m.Running {
			return nil, engine.Conflict("machine %q is not running", name)
		}
	}
	g, err := e.guest(env, name)
	if err != nil {
		return nil, err
	}
	sess, err := g.AttachRelay(ctx, relay, mux.Config{})
	if err != nil {
		return nil, err
	}
	st, err := g.PutRelay(ctx, relay, cfg)
	if err != nil {
		_ = sess.Close()
		return nil, err
	}
	e.mu.Lock()
	e.sockets[env+"/"+name] = st.Socket
	e.mu.Unlock()
	return sess, nil
}

func (e *testEngine) RelayDetach(ctx context.Context, env, name, relay string) error {
	e.mu.Lock()
	g := e.guests[env+"/"+name]
	e.mu.Unlock()
	if g != nil {
		return g.DeleteRelay(ctx, relay)
	}
	return nil
}

type rig struct {
	t     *testing.T
	eng   *testEngine
	fake  *enginetest.Fake
	srv   *mcpserver.Server
	svc   *Service
	terms *termsession.Manager
	scr   *mcpscreen.Manager
	dir   string
	cfg   Config
	log   *bytes.Buffer
}

func newRig(t *testing.T, mod func(*Config, *api.EnvironmentSpec)) *rig {
	t.Helper()
	dir := t.TempDir()
	st, err := state.Open(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	ops, err := operation.Open(operation.Options{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	fake := enginetest.New(enginetest.Options{Operations: ops})
	buf := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(&syncWriter{w: buf}, nil))
	terms := termsession.New(termsession.Options{Engine: fake, Log: logger, StartTimeout: 3 * time.Second})
	scr := mcpscreen.New(mcpscreen.Options{Engine: fake, Log: logger})
	scripts := mcpscript.New(mcpscript.Options{Command: worker.Command, Log: logger})
	srv := mcpserver.New(mcpserver.Options{Engine: fake, Terminals: terms, Screens: scr, Scripts: scripts, Log: logger, Version: "test"})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		scripts.Shutdown(ctx)
		terms.Shutdown(ctx)
		scr.Shutdown(ctx)
	})
	spec := api.EnvironmentSpec{ProjectPath: "/home/u/p", Owner: api.Owner{UID: 1000, GID: 1000},
		Machines: []api.MachineSpec{api.NewMachineSpec("web", "images:debian/13/cloud"), api.NewMachineSpec("db", "images:debian/13/cloud")}}
	cfg := Config{Enabled: true, SpecPolicy: SpecPropose}
	if mod != nil {
		mod(&cfg, &spec)
	}
	other := spec
	other.Machines = []api.MachineSpec{api.NewMachineSpec("web", "images:debian/13/cloud")}
	for env, sp := range map[string]api.EnvironmentSpec{"shop": spec, "other": other} {
		if _, err := fake.PutEnvironment(context.Background(), env, sp); err != nil {
			t.Fatal(err)
		}
		op, err := fake.Up(context.Background(), env, api.ProvisioningRequest{Provision: "never"})
		if err != nil {
			t.Fatal(err)
		}
		waitOp(t, ops, op.ID)
	}
	eng := &testEngine{Fake: fake, guests: map[string]*fakeguest.Guest{}, sockets: map[string]string{}, dir: dir}
	t.Cleanup(func() {
		eng.mu.Lock()
		defer eng.mu.Unlock()
		for _, g := range eng.guests {
			g.Close()
		}
	})
	r := &rig{t: t, eng: eng, fake: fake, srv: srv, terms: terms, scr: scr, dir: dir, cfg: cfg, log: buf}
	r.svc = r.newService()
	return r
}

type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

func (r *rig) newService() *Service {
	svc, err := New(Options{Dir: r.dir, Config: r.cfg, Engine: r.eng, Providers: []Provider{NewHostProvider(r.srv)}, Version: "test",
		Log: slog.New(slog.NewTextHandler(&syncWriter{w: r.log}, nil)), ReconcileEvery: 50 * time.Millisecond})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(svc.Close)
	return svc
}

func waitOp(t *testing.T, ops *operation.Manager, id string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if op, err := ops.Get(id); err == nil && op.Status != api.OpRunning {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the operation didn't finish")
}

// endpoint starts the service and waits until the machine's endpoint is up, and returns a client of it: `wei-agent mcp` in this process,
// on the machine's real socket.
func (r *rig) endpoint(env, machine string) *agentClient {
	r.t.Helper()
	r.svc.Start(context.Background())
	var sock string
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		v, err := r.svc.Machine(context.Background(), env, machine)
		if err == nil && v.Endpoint.State == "connected" {
			r.eng.mu.Lock()
			sock = r.eng.sockets[env+"/"+machine]
			r.eng.mu.Unlock()
			if sock != "" {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if sock == "" {
		v, _ := r.svc.Machine(context.Background(), env, machine)
		r.t.Fatalf("the endpoint of %s/%s did not come up: %+v", env, machine, v.Endpoint)
	}
	return newAgentClient(r.t, sock)
}

// agentClient runs `wei-agent mcp --socket ...` in this process and talks to it on its standard streams.
type agentClient struct {
	t    *testing.T
	in   *io.PipeWriter
	out  *bufio.Reader
	done chan int
	id   int
}

func newAgentClient(t *testing.T, sock string) *agentClient {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c := &agentClient{t: t, in: inW, out: bufio.NewReaderSize(outR, 1<<22), done: make(chan int, 1)}
	go func() {
		code := guest.MCPMain([]string{"--socket", sock}, inR, outW, os.Stderr, func(string) string { return "" })
		outW.Close()
		c.done <- code
	}()
	t.Cleanup(func() {
		inW.Close()
		select {
		case <-c.done:
		case <-time.After(15 * time.Second):
			t.Error("wei-agent mcp did not stop")
		}
	})
	return c
}

func (c *agentClient) rpc(method string, params any) map[string]any {
	c.t.Helper()
	c.id++
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": c.id, "method": method, "params": params})
	if _, err := c.in.Write(append(b, '\n')); err != nil {
		c.t.Fatal(err)
	}
	line, err := c.out.ReadString('\n')
	if err != nil {
		c.t.Fatalf("no answer to %s: %v", method, err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(line), &m); err != nil {
		c.t.Fatalf("not JSON: %.200q", line)
	}
	return m
}

func (c *agentClient) call(tool string, args map[string]any) map[string]any {
	c.t.Helper()
	return c.rpc("tools/call", map[string]any{"name": tool, "arguments": args})
}

// text is the first text of a tool's answer.
func text(m map[string]any) string {
	r, _ := m["result"].(map[string]any)
	if r == nil {
		if e, ok := m["error"].(map[string]any); ok {
			return fmt.Sprint(e["message"])
		}
		return ""
	}
	c, _ := r["content"].([]any)
	var b strings.Builder
	for _, x := range c {
		if t, ok := x.(map[string]any)["text"].(string); ok {
			b.WriteString(t)
		}
	}
	return b.String()
}

var _ = agentapi.CapRelay
