package incusengine

import (
	"context"
	"errors"
	"testing"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/isolate/isolatetest"
	"github.com/moriyoshi/wei/internal/machine"
)

func proxyMachine(n string) api.MachineSpec {
	return isolated(api.IsolationAlone, func(m *api.MachineSpec) {
		m.Egress.Via = api.EgressProxy
		m.Egress.ProxyPort = 3200
	})(n)
}

func TestEgressMachinesAndAttach(t *testing.T) {
	r := newRig(t, withIsolator(isolatetest.New()))
	ctx := context.Background()
	r.put("lab", proxyMachine("one"), isolated(api.IsolationAlone)("two"), machineSpec("open"))
	r.ok(r.eng.Up(ctx, "lab", upReq()))

	ms, err := r.eng.EgressMachines(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Machines that are not isolated are not the feature's business.
	if len(ms) != 2 || ms[0].Machine != "one" || ms[1].Machine != "two" {
		t.Fatalf("%+v", ms)
	}
	one, two := ms[0], ms[1]
	if !one.Running || one.Via != api.EgressProxy || one.ProxyPort != 3200 || one.Isolation != api.IsolationAlone || one.ID == "" {
		t.Errorf("%+v", one)
	}
	// An isolated machine that says no way out has the default of its isolation: the proxy, for alone.
	if two.Via != api.EgressProxy || !two.ViaDefault {
		t.Errorf("%+v", two)
	}

	sess, st, err := r.eng.EgressAttach(ctx, "lab", "one", agentapi.EgressProxy{Port: 3200})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	if st.Port != 3200 {
		t.Errorf("%+v", st)
	}
	inst := r.machine("lab", "one").Instance
	if p := r.world.EgressConfig(inst); p == nil || p.Port != 3200 {
		t.Errorf("the agent was told %+v", p)
	}
	if r.world.EgressGuest(inst) == nil || r.world.EgressOpens(inst) != 1 {
		t.Error("no control session")
	}
	// Again: the newer session replaces the older.
	sess2, _, err := r.eng.EgressAttach(ctx, "lab", "one", agentapi.EgressProxy{Port: 3200})
	if err != nil {
		t.Fatal(err)
	}
	defer sess2.Close()
	if r.world.EgressOpens(inst) != 2 {
		t.Errorf("opens %d", r.world.EgressOpens(inst))
	}
	if err := r.eng.EgressDetach(ctx, "lab", "one"); err != nil {
		t.Fatal(err)
	}
	if r.world.EgressConfig(inst) != nil {
		t.Error("the proxy was left")
	}
	// Detaching what is not there, or a machine that does not exist, is nothing.
	if err := r.eng.EgressDetach(ctx, "lab", "one"); err != nil {
		t.Error(err)
	}
	if err := r.eng.EgressDetach(ctx, "lab", "nope"); err != nil {
		t.Error(err)
	}
	if _, _, err := r.eng.EgressAttach(ctx, "lab", "nope", agentapi.EgressProxy{Port: 3200}); err == nil {
		t.Error("attached to a machine that does not exist")
	}
}

func TestEgressAttachOldAgentAndStoppedMachine(t *testing.T) {
	r := newRig(t, withIsolator(isolatetest.New()))
	ctx := context.Background()
	r.put("lab", proxyMachine("one"))
	r.ok(r.eng.Up(ctx, "lab", upReq()))
	r.world.OldEgress(true)
	if _, _, err := r.eng.EgressAttach(ctx, "lab", "one", agentapi.EgressProxy{Port: 3128}); !errors.Is(err, host.ErrAgentTooOld) {
		t.Errorf("an old agent: %v", err)
	}
	r.world.OldEgress(false)
	r.ok(r.eng.Halt(ctx, "lab", api.StoppingRequest{Parallel: true}))
	if _, _, err := r.eng.EgressAttach(ctx, "lab", "one", agentapi.EgressProxy{Port: 3128}); err == nil {
		t.Error("attached to a machine that is stopped")
	}
	ms, _ := r.eng.EgressMachines(ctx)
	if len(ms) != 1 || ms[0].Running {
		t.Errorf("%+v", ms)
	}
}

func TestEgressRecordIsKeptInTheInstance(t *testing.T) {
	r := newRig(t, withIsolator(isolatetest.New()))
	ctx := context.Background()
	r.put("lab", proxyMachine("one"))
	r.ok(r.eng.Up(ctx, "lab", upReq()))
	inst, _ := r.inc.Instance(r.machine("lab", "one").Instance)
	var rec machine.EgressRecord
	if !machine.Decode(inst.Config, machine.KeyEgress, &rec) || rec.Via != "proxy" || rec.ProxyPort != 3200 {
		t.Errorf("%+v", rec)
	}
}

// A Windows machine can have the proxy: its agent says egress/1 (it sets WinHTTP, WinINet and the machine's environment) and
// the host attaches to it as to any other. The machine's record says so, and an agent without the capability is "too old",
// not "unsupported".
func TestEgressOnAWindowsMachine(t *testing.T) {
	r := newRig(t, withIsolator(isolatetest.New()))
	ctx := context.Background()
	windowsImage(r)
	r.put("lab", windowsSpec("win", func(m *api.MachineSpec) {
		m.Egress = &api.EgressSpec{Isolation: api.IsolationAlone, Via: api.EgressProxy, ProxyPort: 3200}
	}))
	r.ok(r.eng.Up(ctx, "lab", upReq()))
	inst := r.machine("lab", "win").Instance

	ms, err := r.eng.EgressMachines(ctx)
	if err != nil || len(ms) != 1 || ms[0].Via != api.EgressProxy || ms[0].Isolation != api.IsolationAlone {
		t.Fatalf("%+v %v", ms, err)
	}
	sess, st, err := r.eng.EgressAttach(ctx, "lab", "win", agentapi.EgressProxy{Port: 3200})
	if err != nil {
		t.Fatalf("a Windows machine's agent has the proxy: %v", err)
	}
	defer sess.Close()
	if st.Port != 3200 || len(st.Settings) == 0 || st.Settings[0] == "/etc/environment" {
		t.Errorf("a Windows agent reports its own settings, not files of Linux: %+v", st)
	}
	if p := r.world.EgressConfig(inst); p == nil || p.Port != 3200 {
		t.Errorf("the agent was told %+v", p)
	}
	if err := r.eng.EgressDetach(ctx, "lab", "win"); err != nil {
		t.Fatal(err)
	}
	if r.world.EgressConfig(inst) != nil {
		t.Error("the proxy was left")
	}
	r.world.OldEgress(true)
	if _, _, err := r.eng.EgressAttach(ctx, "lab", "win", agentapi.EgressProxy{Port: 3200}); !errors.Is(err, host.ErrAgentTooOld) {
		t.Errorf("a Windows agent without the capability: %v", err)
	}
}

// A plugin's container is a subject of egress under `plugin:<name>`: its agent is given the proxy in listen-only mode (it writes no settings in
// an image that is the publisher's), an agent that does not know the mode is not given the proxy at all, and the plugin is never listed with the machines.
func TestAPluginsContainerIsGivenAListenOnlyProxy(t *testing.T) {
	r := newRig(t, withIsolator(isolatetest.New()))
	ctx := context.Background()
	r.put("lab", proxyMachine("one"))
	r.ok(r.eng.Up(ctx, "lab", upReq()))
	if _, err := r.eng.PluginEnsure(ctx, pluginMake("lab", true, "h1")); err != nil {
		t.Fatal(err)
	}
	subject := api.PluginSubject("certs")
	if ms, err := r.eng.EgressMachines(ctx); err != nil || len(ms) != 1 || ms[0].Machine != "one" {
		t.Fatalf("a plugin is not one of the machines: %+v %v", ms, err)
	}
	// A plugin the environment does not have is not found; a subject of a plugin that is not running is a conflict.
	if _, _, err := r.eng.EgressAttach(ctx, "lab", api.PluginSubject("nope"), agentapi.EgressProxy{Port: 3128, ListenOnly: true}); err == nil {
		t.Error("attached to a plugin that is not there")
	}
	r.world.OldEgressListen(true)
	if _, _, err := r.eng.EgressAttach(ctx, "lab", subject, agentapi.EgressProxy{Port: 3128, ListenOnly: true}); !errors.Is(err, host.ErrAgentTooOld) {
		t.Errorf("an agent that does not know the mode: %v", err)
	}
	r.world.OldEgressListen(false)
	sess, st, err := r.eng.EgressAttach(ctx, "lab", subject, agentapi.EgressProxy{Port: 3128, ListenOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	if st.Port != 3128 {
		t.Errorf("%+v", st)
	}
	inst := machine.PluginInstanceName("lab", "certs")
	if p := r.world.EgressConfig(inst); p == nil || p.Port != 3128 || !p.ListenOnly {
		t.Errorf("the plugin's agent was told %+v", p)
	}
	if err := r.eng.EgressDetach(ctx, "lab", subject); err != nil {
		t.Fatal(err)
	}
	if r.world.EgressConfig(inst) != nil {
		t.Error("the proxy was left")
	}
}
