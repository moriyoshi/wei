package fakeengine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/egress/fakeguest"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/engine/enginetest"
	"github.com/moriyoshi/wei/internal/machine"
)

// ProxiesDirEnv names a folder where the fake engine writes the address of each machine's proxy ("<env>.<machine>", one line:
// host:port on the loopback of the daemon's computer). A scenario of the fake target reads it to act as a program in the
// machine; the machine's guest agent is the real one, running in the daemon's process (internal/egress/fakeguest).
const ProxiesDirEnv = "WEI_FAKE_EGRESS_DIR"

// egressFake is the in-memory engine with the egress feature's side: every isolated machine that is running has a real guest
// agent (its proxy and its settings files), which the egress service attaches to as it does to a machine of Incus.
type egressFake struct {
	*enginetest.Fake

	mu     sync.Mutex
	guests map[string]*fakeGuest
	dir    string
	// peers is what the fake's "host firewall" was told for each environment (the rules between machines).
	peers  map[string]engine.PeerPolicy
	denied map[string]engine.PeerDenied
}

type fakeGuest struct {
	id string
	g  *fakeguest.Guest
}

var _ engine.Egresser = (*egressFake)(nil)
var _ engine.Resolverer = (*egressFake)(nil)

func newEgressFake(f *enginetest.Fake) *egressFake {
	e := &egressFake{Fake: f, guests: map[string]*fakeGuest{}, dir: os.Getenv(ProxiesDirEnv)}
	go e.watch()
	return e
}

// watch ends a machine's guest when the machine stops, as the real guest agent goes with its machine: the control session ends
// at once, however briefly the machine stays down.
func (e *egressFake) watch() {
	st, err := e.WatchState(context.Background())
	if err != nil {
		return
	}
	defer st.Close()
	for {
		ev, err := st.Next(context.Background())
		if err != nil {
			return
		}
		switch ev.Kind {
		case api.StateKindEnvironment:
			if ev.Environment == nil {
				continue
			}
			for _, m := range ev.Environment.Machines {
				if m.State != api.StateRunning {
					e.drop(string(ev.Environment.Name) + "/" + string(m.Name))
				}
			}
		case api.StateKindEnvironmentRemoved:
			e.mu.Lock()
			var keys []string
			for k := range e.guests {
				if len(k) > len(ev.Name) && k[:len(ev.Name)+1] == string(ev.Name)+"/" {
					keys = append(keys, k)
				}
			}
			e.mu.Unlock()
			for _, k := range keys {
				e.drop(k)
			}
		}
	}
}

func (e *egressFake) drop(key string) {
	e.mu.Lock()
	g := e.guests[key]
	delete(e.guests, key)
	e.mu.Unlock()
	if g != nil {
		g.g.Close()
	}
}

// EgressMachines implements engine.Egresser: the machines of the specs that have an isolation.
func (e *egressFake) EgressMachines(ctx context.Context) ([]engine.EgressMachine, error) {
	return e.machines(ctx, false)
}

// machines lists the machines that have a state; all of them, or only those with an isolation.
func (e *egressFake) machines(ctx context.Context, all bool) ([]engine.EgressMachine, error) {
	envs, err := e.ListEnvironments(ctx)
	if err != nil {
		return nil, err
	}
	var out []engine.EgressMachine
	for ei, env := range envs {
		spec, err := e.GetEnvironmentSpec(ctx, string(env.Name))
		if err != nil {
			continue
		}
		for mi, ms := range spec.Machines {
			iso := ms.Egress != nil && ms.Egress.Isolation != "" && ms.Egress.Isolation != api.IsolationNone
			if !iso && !all {
				continue
			}
			m, err := e.GetMachine(ctx, string(env.Name), string(ms.Name))
			if err != nil || m.State == api.StateNotCreated {
				continue
			}
			id := m.Instance
			if m.CreatedAt != nil {
				id = fmt.Sprintf("%s-%d", id, m.CreatedAt.UnixNano())
			}
			if !iso {
				out = append(out, engine.EgressMachine{Env: string(env.Name), Machine: string(ms.Name), ID: id, Running: m.State == api.StateRunning})
				continue
			}
			via := ms.EffectiveVia()
			port := ms.Egress.ProxyPort
			if port == 0 {
				port = agentapi.DefaultProxyPort
			}
			em := engine.EgressMachine{Env: string(env.Name), Machine: string(ms.Name), ID: id, Running: m.State == api.StateRunning,
				Isolation: ms.Egress.Isolation, Via: via, ViaDefault: ms.ViaIsDefault(), PeerNetwork: ms.EffectivePeerNetwork(), ProxyPort: port}
			if ms.Egress.Isolation == api.IsolationPeers {
				em.Address = fakeAddress(ei, mi)
			}
			out = append(out, em)
		}
	}
	return out, nil
}

func (e *egressFake) guestOf(ctx context.Context, env, name string) (*fakeGuest, error) {
	ms, err := e.machines(ctx, true)
	if err != nil {
		return nil, err
	}
	for _, m := range ms {
		if m.Env != env || m.Machine != name {
			continue
		}
		if !m.Running {
			return nil, engine.Conflict("machine %q is not running", name)
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		key := env + "/" + name
		if g := e.guests[key]; g != nil && g.id == m.ID {
			return g, nil
		}
		if old := e.guests[key]; old != nil {
			old.g.Close()
			delete(e.guests, key)
		}
		var dir string
		if vd := os.Getenv(VolumesDirEnv); vd != "" {
			dir = filepath.Join(vd, env+"."+name)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, err
			}
		} else if dir, err = os.MkdirTemp("", "wei-fake-guest-"); err != nil {
			return nil, err
		}
		g, err := fakeguest.New(dir)
		if err != nil {
			return nil, err
		}
		fg := &fakeGuest{id: m.ID, g: g}
		e.guests[key] = fg
		return fg, nil
	}
	return nil, engine.NotFound("no machine named %q in environment %q", name, env)
}

// EgressAttach implements engine.Egresser.
func (e *egressFake) EgressAttach(ctx context.Context, env, name string, p agentapi.EgressProxy) (*mux.Session, *agentapi.EgressStatus, error) {
	fg, err := e.guestOf(ctx, env, name)
	if err != nil {
		return nil, nil, err
	}
	sess, st, err := fg.g.Attach(ctx, p, mux.Config{})
	if err != nil {
		return nil, nil, err
	}
	if e.dir != "" && len(st.Listening) > 0 {
		_ = os.MkdirAll(e.dir, 0o755)
		_ = os.WriteFile(filepath.Join(e.dir, env+"."+name), []byte(st.Listening[0]+"\n"), 0o644)
	}
	return sess, st, nil
}

// EgressDetach implements engine.Egresser.
func (e *egressFake) EgressDetach(ctx context.Context, env, name string) error {
	e.mu.Lock()
	fg := e.guests[env+"/"+name]
	e.mu.Unlock()
	if fg == nil {
		return nil
	}
	if e.dir != "" {
		_ = os.Remove(filepath.Join(e.dir, env+"."+name))
	}
	return fg.g.Detach(ctx)
}

// NoCAFileSuffix: a file "<env>.<machine>.no-ca" in the folder of ProxiesDirEnv makes that machine's agent one that has no
// egress-ca/1 (an agent of an older build), so that a scenario can see what the state says of a machine that can't trust the CA.
const NoCAFileSuffix = ".no-ca"

func (e *egressFake) caAgent(env, name string, g *fakeGuest) {
	old := false
	if e.dir != "" {
		_, err := os.Stat(filepath.Join(e.dir, env+"."+name+NoCAFileSuffix))
		old = err == nil
	}
	g.g.NoCA(old)
}

// EgressInstallCA implements engine.Egresser.
func (e *egressFake) EgressInstallCA(ctx context.Context, env, name, kind string, ca agentapi.EgressCAConfig) (*agentapi.EgressCAStatus, error) {
	fg, err := e.guestOf(ctx, env, name)
	if err != nil {
		return nil, err
	}
	e.caAgent(env, name, fg)
	return fg.g.PutCA(ctx, kind, ca)
}

// EgressRemoveCA implements engine.Egresser.
func (e *egressFake) EgressRemoveCA(ctx context.Context, env, name, kind string) error {
	e.mu.Lock()
	fg := e.guests[env+"/"+name]
	e.mu.Unlock()
	if fg == nil {
		return nil
	}
	e.caAgent(env, name, fg)
	err := fg.g.DeleteCA(ctx, kind)
	if errors.Is(err, host.ErrAgentTooOld) {
		return nil
	}
	return err
}

// EgressTransparent implements engine.Egresser: the fake has no network to configure, and says that the agent did it.
func (e *egressFake) EgressTransparent(ctx context.Context, env, name string) (*agentapi.NetworkStatus, error) {
	if _, err := e.guestOf(ctx, env, name); err != nil {
		return nil, err
	}
	return &agentapi.NetworkStatus{Interfaces: []agentapi.InterfaceStatus{{Found: true, Up: true, Applied: true, Routed: true}}, DNS: "resolv.conf"}, nil
}

// TransparentUnavailable implements engine.Egresser: the fake carries it.
func (e *egressFake) TransparentUnavailable(context.Context) string { return "" }

// PeerFilterUnavailable implements engine.Egresser: the fake filters.
func (e *egressFake) PeerFilterUnavailable(context.Context) string { return "" }

// PeerRoutedUnavailable implements engine.Egresser: the fake routes.
func (e *egressFake) PeerRoutedUnavailable(context.Context) string { return "" }

// fakeAddress is the address the fake gives the mi-th machine of the ei-th environment (it has no network): the same one wherever the
// machine's address is asked for, so that what the API says of a machine is what its peers' resolvers answer.
func fakeAddress(ei, mi int) string { return fmt.Sprintf("10.200.%d.%d", ei%250+1, mi%250+2) }

// ResolverMachines implements engine.Resolverer: every machine that has a state. The fake has no network, so a machine that has an
// isolated network or an address of Incus's gets a made-up one that depends only on its place in the specs: 10.200.<environment>.<machine>.
func (e *egressFake) ResolverMachines(ctx context.Context) ([]engine.ResolverMachine, error) {
	envs, err := e.ListEnvironments(ctx)
	if err != nil {
		return nil, err
	}
	var out []engine.ResolverMachine
	for ei, env := range envs {
		spec, err := e.GetEnvironmentSpec(ctx, string(env.Name))
		if err != nil {
			continue
		}
		for mi, ms := range spec.Machines {
			m, err := e.GetMachine(ctx, string(env.Name), string(ms.Name))
			if err != nil || m.State == api.StateNotCreated {
				continue
			}
			id := m.Instance
			if m.CreatedAt != nil {
				id = fmt.Sprintf("%s-%d", id, m.CreatedAt.UnixNano())
			}
			rm := engine.ResolverMachine{Env: string(env.Name), Machine: string(ms.Name), ID: id, Running: m.State == api.StateRunning,
				Isolation: api.IsolationNone, Hostname: machine.GuestHostname(ms.Hostname, string(ms.Name))}
			if ms.Egress != nil && ms.Egress.Isolation != "" {
				rm.Isolation, rm.Via = ms.Egress.Isolation, ms.EffectiveVia()
			}
			if rm.Isolation != api.IsolationAlone {
				rm.Address = fakeAddress(ei, mi)
			}
			out = append(out, rm)
		}
	}
	return out, nil
}

// ResolverAddrSuffix: the folder of ProxiesDirEnv gets a file "<env>.<machine>.resolver" with the address (host:port on the loopback of
// the daemon's computer) of that machine's resolver, as it has one for the proxy, for a scenario to act as a program in the machine.
const ResolverAddrSuffix = ".resolver"

func (e *egressFake) resolverAgent(ctx context.Context, env, name string) (*fakeGuest, error) {
	fg, err := e.guestOf(ctx, env, name)
	if err != nil {
		return nil, err
	}
	if e.dir != "" {
		if _, err := os.Stat(filepath.Join(e.dir, env+"."+name+NoResolverFileSuffix)); err == nil {
			return nil, fmt.Errorf("%w: the agent in the machine has no resolver/1", host.ErrAgentTooOld)
		}
	}
	return fg, nil
}

// NoResolverFileSuffix: a file "<env>.<machine>.no-resolver" in the folder of ProxiesDirEnv makes that machine's agent one that has no resolver/1.
const NoResolverFileSuffix = ".no-resolver"

// ResolverSet implements engine.Resolverer.
func (e *egressFake) ResolverSet(ctx context.Context, env, name string, cfg agentapi.ResolverConfig) (*agentapi.ResolverStatus, error) {
	fg, err := e.resolverAgent(ctx, env, name)
	if err != nil {
		return nil, err
	}
	st, err := fg.g.SetResolver(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if e.dir != "" && st.Listen != "" {
		_ = os.MkdirAll(e.dir, 0o755)
		_ = os.WriteFile(filepath.Join(e.dir, env+"."+name+ResolverAddrSuffix), []byte(st.Listen+"\n"), 0o644)
	}
	return st, nil
}

// ResolverStatus implements engine.Resolverer.
func (e *egressFake) ResolverStatus(ctx context.Context, env, name string) (*agentapi.ResolverStatus, error) {
	fg, err := e.resolverAgent(ctx, env, name)
	if err != nil {
		return nil, err
	}
	return fg.g.ResolverStatus(ctx)
}

// ResolverAttach implements engine.Resolverer.
func (e *egressFake) ResolverAttach(ctx context.Context, env, name string) (*mux.Session, error) {
	fg, err := e.resolverAgent(ctx, env, name)
	if err != nil {
		return nil, err
	}
	return fg.g.AttachResolver(ctx, mux.Config{})
}

// ResolverRemove implements engine.Resolverer.
func (e *egressFake) ResolverRemove(ctx context.Context, env, name string) error {
	e.mu.Lock()
	fg := e.guests[env+"/"+name]
	e.mu.Unlock()
	if fg == nil {
		return nil
	}
	if e.dir != "" {
		_ = os.Remove(filepath.Join(e.dir, env+"."+name+ResolverAddrSuffix))
	}
	if err := fg.g.RemoveResolver(ctx); err != nil && !errors.Is(err, host.ErrResolverUnsupported) {
		return err
	}
	return nil
}

// PeerApply implements engine.Peerer: the fake has no firewall, and holds what it was told.
func (e *egressFake) PeerApply(_ context.Context, env string, p engine.PeerPolicy) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.peers == nil {
		e.peers = map[string]engine.PeerPolicy{}
	}
	e.peers[env] = p
	return nil
}

// PeerState implements engine.Peerer: what the fake was told is in force, and marked when restricted.
func (e *egressFake) PeerState(_ context.Context, env string) (engine.PeerState, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	p := e.peers[env]
	return engine.PeerState{Exists: true, Marked: p.Restricted, Enforced: true, Hits: map[string]uint64{}}, nil
}

// PeerDenied implements engine.Peerer: what a test said the host listed (SetPeerDenied), by environment.
func (e *egressFake) PeerDenied(_ context.Context, env string) (engine.PeerDenied, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.denied[env], nil
}

// SetPeerDenied says what the fake's host lists as denied for an environment.
func (e *egressFake) SetPeerDenied(env string, d engine.PeerDenied) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.denied == nil {
		e.denied = map[string]engine.PeerDenied{}
	}
	e.denied[env] = d
}

var _ engine.Peerer = (*egressFake)(nil)
