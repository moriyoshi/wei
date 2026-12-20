package incusengine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/isolate/isolatetest"
)

func viaNone(m *api.MachineSpec) { m.Egress.Via = api.EgressNone }

// A machine whose agent has a resolver is not given the peers' hosts block (the egress service pushes records instead); one whose agent has none is,
// and so is one on the transparent way out, whose names are still the host's DNS.
func TestAMachineWithAResolverIsNotGivenTheHostsBlock(t *testing.T) {
	r := newRig(t, withIsolator(isolatetest.New()))
	ctx := context.Background()
	none := isolated(api.IsolationPeers, viaNone)
	r.put("shop", none("web"), none("db"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	for _, n := range []string{"web", "db"} {
		inst, _ := r.inc.Instance(r.machine("shop", n).Instance)
		if cfg := r.world.Network(inst.Name); !cfg.Isolated || len(cfg.Hosts) != 0 {
			t.Errorf("%s: %+v", n, cfg)
		}
	}
	// An agent of an older build keeps the old way.
	r2 := newRig(t, withIsolator(isolatetest.New()))
	r2.world.OldResolver(true)
	r2.put("shop", none("web"), none("db"))
	r2.ok(r2.eng.Up(ctx, "shop", upReq()))
	inst, _ := r2.inc.Instance(r2.machine("shop", "web").Instance)
	if cfg := r2.world.Network(inst.Name); len(cfg.Hosts) != 1 {
		t.Errorf("an agent without resolver/1 was told %+v", cfg.Hosts)
	}
}

func TestResolverMachinesAndTheAgentsResolver(t *testing.T) {
	r := newRig(t, withIsolator(isolatetest.New()))
	ctx := context.Background()
	none := isolated(api.IsolationPeers, viaNone)
	r.put("shop", none("web"), isolated(api.IsolationAlone)("solo"), machineSpec("open", func(m *api.MachineSpec) { m.Hostname = "open.example" }))
	r.ok(r.eng.Up(ctx, "shop", upReq()))

	ms, err := r.eng.ResolverMachines(ctx)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]engine.ResolverMachine{}
	for _, m := range ms {
		by[m.Machine] = m
	}
	if len(by) != 3 {
		t.Fatalf("%+v", ms)
	}
	if w := by["web"]; w.Isolation != api.IsolationPeers || w.Via != api.EgressNone || !w.Running || w.Address == "" || w.Hostname != "web" || w.ID == "" {
		t.Errorf("web: %+v", w)
	}
	if s := by["solo"]; s.Isolation != api.IsolationAlone || s.Address != "" {
		t.Errorf("solo: %+v", s)
	}
	if o := by["open"]; o.Isolation != api.IsolationNone || o.Hostname != "open.example" {
		t.Errorf("open: %+v", o)
	}

	cfg := agentapi.ResolverConfig{Listen: agentapi.ResolverListenDefault, Mode: agentapi.ResolverModeAll, Zone: "shop.wei.internal", Search: true, Outward: agentapi.ResolverOutwardNone, Generation: 1}
	st, err := r.eng.ResolverSet(ctx, "shop", "web", cfg)
	if err != nil || st.State != agentapi.ResolverStateOK {
		t.Fatalf("%+v %v", st, err)
	}
	if c, sets, ok := r.world.ResolverOf(r.machine("shop", "web").Instance); !ok || sets != 1 || c.Zone != "shop.wei.internal" {
		t.Errorf("the agent was told %+v (%d times)", c, sets)
	}
	if st, err := r.eng.ResolverStatus(ctx, "shop", "web"); err != nil || st.Generation != 1 {
		t.Errorf("%+v %v", st, err)
	}
	bad := cfg
	bad.Listen = "10.0.0.1"
	if _, err := r.eng.ResolverSet(ctx, "shop", "web", bad); err == nil {
		t.Errorf("a listen address that is not loopback was taken")
	}
	if err := r.eng.ResolverRemove(ctx, "shop", "web"); err != nil {
		t.Fatal(err)
	}
	if st, _ := r.eng.ResolverStatus(ctx, "shop", "web"); st.State != agentapi.ResolverStateOff {
		t.Errorf("after the removal: %+v", st)
	}
	// A machine that does not exist, and an agent that has none.
	if _, err := r.eng.ResolverSet(ctx, "shop", "nope", cfg); err == nil {
		t.Errorf("a machine that does not exist")
	}
	r.world.OldResolver(true)
	if _, err := r.eng.ResolverSet(ctx, "shop", "web", cfg); !errors.Is(err, host.ErrAgentTooOld) {
		t.Errorf("old agent: %v", err)
	}
	if err := r.eng.ResolverRemove(ctx, "shop", "web"); err != nil {
		t.Errorf("removing from an old agent is not an error: %v", err)
	}
	r.world.OldResolver(false)
	// A stopped machine.
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	if _, err := r.eng.ResolverSet(ctx, "shop", "web", cfg); err == nil {
		t.Errorf("a machine that is not running")
	}
	if ms, _ := r.eng.ResolverMachines(ctx); len(ms) != 3 || ms[0].Running || ms[0].Address != "" && ms[0].Machine == "open" {
		t.Errorf("after the halt: %+v", ms)
	}
}

// A Windows agent has the resolver for an isolated machine (phase 5a): it is told neither the gateway as its resolver nor the hosts block (its
// resolver points the interfaces' DNS at itself and has the peers' names), and its resolver is set as any other machine's. A Windows machine that
// is not isolated is refused, naming the field: it needs NRPT (phase 5b), and the host shows it as unsupported.
func TestAWindowsMachineWithAnIsolatedNetworkHasTheResolverAndNeitherDNSNorHosts(t *testing.T) {
	r := newRig(t, withIsolator(isolatetest.New()))
	ctx := context.Background()
	windowsImage(r)
	r.put("lab", windowsSpec("win", func(m *api.MachineSpec) { m.Egress = &api.EgressSpec{Isolation: api.IsolationPeers} }),
		windowsSpec("win2", func(m *api.MachineSpec) { m.Egress = &api.EgressSpec{Isolation: api.IsolationPeers} }))
	r.ok(r.eng.Up(ctx, "lab", upReq()))
	inst, _ := r.inc.Instance(r.machine("lab", "win").Instance)
	cfg := r.world.Network(inst.Name)
	if len(cfg.Interfaces) != 1 || cfg.Interfaces[0].Gateway == "" || len(cfg.DNS) != 0 || len(cfg.Hosts) != 0 || !cfg.Isolated {
		t.Fatalf("a Windows agent with resolver/1 was told %+v", cfg)
	}
	c := agentapi.ResolverConfig{Listen: agentapi.ResolverListenDefault, Mode: agentapi.ResolverModeAll, Zone: "lab.wei.internal", Search: true, Outward: agentapi.ResolverOutwardTransparent, Generation: 1}
	st, err := r.eng.ResolverSet(ctx, "lab", "win", c)
	if err != nil || st.State != agentapi.ResolverStateOK || st.Pointed != agentapi.ResolverPointedNetsh {
		t.Fatalf("%+v %v", st, err)
	}
	// The same machine, not isolated: refused naming the field, as the real agent does; what it had is taken away.
	z := c
	z.Mode, z.Search, z.Outward = agentapi.ResolverModeZone, false, ""
	if _, err := r.eng.ResolverSet(ctx, "lab", "win", z); !errors.Is(err, host.ErrResolverUnsupported) || !strings.Contains(err.Error(), "mode") {
		t.Fatalf("%v", err)
	}
	if st, _ := r.eng.ResolverStatus(ctx, "lab", "win"); st.State != agentapi.ResolverStateOff {
		t.Errorf("the isolated machine's resolver stayed: %+v", st)
	}
}

// The resolver's loop asks for the machines every second, and the hostnames come from the specs: the file is read when it is another file (or
// is changed), not at every question (a third of what an idle daemon spent in a minute with 20 machines).
func TestResolverMachinesReadASpecOnlyWhenItChanged(t *testing.T) {
	r := newRig(t, withIsolator(isolatetest.New()))
	ctx := context.Background()
	r.put("shop", machineSpec("web", func(m *api.MachineSpec) { m.Hostname = "web.one" }))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	hostname := func() string {
		t.Helper()
		ms, err := r.eng.ResolverMachines(ctx)
		if err != nil || len(ms) != 1 {
			t.Fatalf("%v %+v", err, ms)
		}
		return ms[0].Hostname
	}
	if h := hostname(); h != "web.one" {
		t.Fatalf("%q", h)
	}
	reads := r.eng.hnReads.Load()
	for i := 0; i < 20; i++ {
		if h := hostname(); h != "web.one" {
			t.Fatalf("%q", h)
		}
	}
	if got := r.eng.hnReads.Load(); got != reads {
		t.Fatalf("20 questions read the spec %d times", got-reads)
	}
	// A spec of the same size, put again: another file, and the new name is seen.
	r.put("shop", machineSpec("web", func(m *api.MachineSpec) { m.Hostname = "web.two" }))
	if h := hostname(); h != "web.two" {
		t.Fatalf("after the change: %q", h)
	}
	if got := r.eng.hnReads.Load(); got != reads+1 {
		t.Fatalf("the change was read %d times", got-reads)
	}
}
