package fakeengine

import (
	"context"
	"fmt"
	"hash/fnv"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/engine"
)

// MCPDirEnv names a folder where the fake engine writes the path of each machine's MCP socket ("<env>.<machine>", one line). A scenario of
// the fake target reads it to act as `wei-agent mcp` in the machine; the machine's guest agent is the real one, running in the daemon's
// process (internal/egress/fakeguest), and the socket is a real Unix socket on the daemon's computer.
const MCPDirEnv = "WEI_FAKE_MCP_DIR"

// introFake is the fake engine with the introspection feature's side: a machine that has the endpoint on has a real guest agent that
// makes its socket, which the introspection service attaches to as it does to a machine of Incus.
type introFake struct {
	*sshFake
	dir string
}

var (
	_ engine.Introspecter = (*introFake)(nil)
	_ engine.Relayer      = (*introFake)(nil)
)

func newIntroFake(s *sshFake) *introFake { return &introFake{sshFake: s, dir: os.Getenv(MCPDirEnv)} }

// IntrospectMachines implements engine.Introspecter.
func (e *introFake) IntrospectMachines(ctx context.Context) ([]engine.IntrospectMachine, error) {
	ms, err := e.machines(ctx, true)
	if err != nil {
		return nil, err
	}
	specs := map[string]*api.IntrospectionSpec{}
	envs, err := e.ListEnvironments(ctx)
	if err != nil {
		return nil, err
	}
	for _, env := range envs {
		spec, err := e.GetEnvironmentSpec(ctx, string(env.Name))
		if err != nil {
			continue
		}
		for _, ms := range spec.Machines {
			if ms.Introspection != nil {
				specs[string(env.Name)+"/"+string(ms.Name)] = ms.Introspection
			}
		}
	}
	var out []engine.IntrospectMachine
	for _, m := range ms {
		out = append(out, engine.IntrospectMachine{Env: m.Env, Machine: m.Machine, ID: m.ID, Running: m.Running, User: fakeUser(), Spec: specs[m.Env+"/"+m.Machine]})
	}
	return out, nil
}

// RelayAttach implements engine.Relayer.
func (e *introFake) RelayAttach(ctx context.Context, env, name, relay string, cfg agentapi.RelayConfig) (*mux.Session, error) {
	fg, err := e.guestOf(ctx, env, name)
	if err != nil {
		return nil, err
	}
	sess, err := fg.g.AttachRelay(ctx, relay, mux.Config{})
	if err != nil {
		return nil, err
	}
	cfg.User = fakeUser()
	if cfg.Port != 0 {
		// The fake's machines share the daemon's computer, and so its loopback: two machines that ask for the same port get a free one each. The
		// one a machine gets is the same every time it asks (a hash of who asks and what for, the next free one when that is taken), as it is on a real
		// machine, so that a program that was told the port (a Git remote) finds it again after the relay or the daemon restarted.
		key := fmt.Sprintf("%s/%s/%s/%d", env, name, relay, cfg.Port)
		stableMu.Lock()
		p, ok := stablePorts[key]
		if !ok {
			p = stablePort(key, cfg.Port)
			stablePorts[key] = p
		}
		stableMu.Unlock()
		cfg.Port = p
	}
	st, err := fg.g.PutRelay(ctx, relay, cfg)
	if err != nil {
		_ = sess.Close()
		return nil, err
	}
	if e.dir != "" && relay == agentapi.MCPRelay {
		_ = os.MkdirAll(e.dir, 0o755)
		_ = os.WriteFile(filepath.Join(e.dir, env+"."+name), []byte(st.Socket+"\n"), 0o644)
	}
	if pd := os.Getenv(PluginDirEnv); pd != "" && relay != agentapi.MCPRelay {
		_ = os.MkdirAll(pd, 0o755)
		_ = os.WriteFile(filepath.Join(pd, env+"."+name+"."+relay), []byte(st.Socket+"\n"), 0o644)
	}
	return sess, nil
}

// RelayDetach implements engine.Relayer.
func (e *introFake) RelayDetach(ctx context.Context, env, name, relay string) error {
	e.egressFake.mu.Lock()
	fg := e.guests[env+"/"+name]
	e.egressFake.mu.Unlock()
	if fg == nil {
		return nil
	}
	if e.dir != "" && relay == agentapi.MCPRelay {
		_ = os.Remove(filepath.Join(e.dir, env+"."+name))
	}
	if pd := os.Getenv(PluginDirEnv); pd != "" && relay != agentapi.MCPRelay {
		_ = os.Remove(filepath.Join(pd, env+"."+name+"."+relay))
	}
	return fg.g.DeleteRelay(ctx, relay)
}

var (
	stableMu    sync.Mutex
	stablePorts = map[string]int{}
)

// stablePort is a free port of the loopback for the relay of a machine that asked for port: the same for the same asker while it is free.
func stablePort(key string, asked int) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	base := 20000 + int(h.Sum32()%20000)
	for i := 0; i < 200; i++ {
		port := 20000 + (base-20000+i)%20000
		if ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port)); err == nil {
			_ = ln.Close()
			return port
		}
	}
	if ln, err := net.Listen("tcp", "127.0.0.1:0"); err == nil {
		defer ln.Close()
		return ln.Addr().(*net.TCPAddr).Port
	}
	return asked
}
