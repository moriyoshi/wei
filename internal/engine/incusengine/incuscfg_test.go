package incusengine

import (
	"context"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/incuscfg"
)

// gateRig is a rig whose engine asks the real service (internal/incuscfg) which keys of incus_config a machine gets.
func gateRig(t *testing.T, extra ...string) (*rig, *incuscfg.Service) {
	t.Helper()
	gate, err := incuscfg.New(incuscfg.Options{Extra: extra})
	if err != nil {
		t.Fatal(err)
	}
	r := newRig(t, func(o *Options) { o.IncusConfig = gate })
	gate.Bind(r.eng, r.eng.RefreshEnvironment)
	return r, gate
}

func cfgMachine(cfg map[string]string, mut ...func(*api.MachineSpec)) api.MachineSpec {
	return machineSpec("dev", append([]func(*api.MachineSpec){func(m *api.MachineSpec) { m.IncusConfig = cfg }}, mut...)...)
}

func decide(t *testing.T, g *incuscfg.Service, d string, kv ...string) api.IncusConfigState {
	t.Helper()
	var keys []api.IncusConfigKV
	for i := 0; i < len(kv); i += 2 {
		keys = append(keys, api.IncusConfigKV{Key: kv[i], Value: kv[i+1]})
	}
	st, err := g.Decide(context.Background(), "shop", "dev", api.IncusConfigDecision{Decision: d, Keys: keys}, "test")
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestKeysThatAreNotOnTheListAreNotAppliedUntilAPersonAllowsThem(t *testing.T) {
	r, gate := gateRig(t)
	ctx := context.Background()
	r.put("shop", cfgMachine(map[string]string{"user.note": "hello", "limits.cpu.priority": "4", "raw.lxc": "lxc.cap.drop=", "security.nesting": "true", "snapshots.schedule": "* * * * *"}))
	// Before anything is made, the machine's view already shows what waits.
	if v := r.machine("shop", "dev").IncusConfig; v == nil || v.Pending() != 3 {
		t.Fatalf("the view before up: %+v", v)
	}
	op := r.ok(r.eng.Up(ctx, "shop", upReq()))
	if !strings.Contains(r.steps(op.ID), "Not applying incus_config") || !strings.Contains(r.steps(op.ID), "raw.lxc") {
		t.Errorf("up did not say what it left out:\n%s", r.steps(op.ID))
	}
	inst := r.machine("shop", "dev").Instance
	i, _ := r.inc.Instance(inst)
	if i.Config["user.note"] != "hello" || i.Config["limits.cpu.priority"] != "4" {
		t.Errorf("the keys on the list were not applied: %v", i.Config)
	}
	for _, k := range []string{"raw.lxc", "security.nesting", "snapshots.schedule"} {
		if _, has := i.Config[k]; has {
			t.Errorf("%s was applied without being allowed", k)
		}
	}
	if m := r.machine("shop", "dev"); m.SpecPending {
		t.Error("a machine made without the held keys is out of date")
	}

	// A person allows one key: the machine is out of date until it is reloaded, and then has the key (and only that one).
	st := decide(t, gate, api.IncusDecisionAllow, "security.nesting", "true")
	if len(st.Allowed) != 1 || st.Held[0].Key == "security.nesting" {
		t.Errorf("state: %+v", st)
	}
	until(t, "the machine is out of date", func() bool { return r.machine("shop", "dev").SpecPending })
	r.ok(r.eng.Reload(ctx, "shop", upReq()))
	i, _ = r.inc.Instance(inst)
	if i.Config["security.nesting"] != "true" {
		t.Errorf("the allowed key did not arrive: %v", i.Config)
	}
	if _, has := i.Config["raw.lxc"]; has {
		t.Errorf("raw.lxc arrived with it: %v", i.Config)
	}
	if r.machine("shop", "dev").SpecPending {
		t.Error("still out of date after the reload")
	}
	if v := r.machine("shop", "dev").IncusConfig; v == nil || len(v.Allowed) != 1 || v.Pending() != 2 {
		t.Errorf("the view after allowing: %+v", v)
	}

	// Revoking takes it off at the next reload, again.
	decide(t, gate, api.IncusDecisionRevoke, "security.nesting", "true")
	until(t, "out of date again", func() bool { return r.machine("shop", "dev").SpecPending })
	r.ok(r.eng.Reload(ctx, "shop", upReq()))
	i, _ = r.inc.Instance(inst)
	if _, has := i.Config["security.nesting"]; has {
		t.Errorf("the revoked key stayed: %v", i.Config)
	}
	if i.Config["user.note"] != "hello" {
		t.Errorf("the key on the list went with it: %v", i.Config)
	}
}

func TestAChangedValueIsAskedAboutAgainAndTheOldOneLeavesTheInstance(t *testing.T) {
	r, gate := gateRig(t)
	ctx := context.Background()
	r.put("shop", cfgMachine(map[string]string{"security.nesting": "true"}))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	decide(t, gate, api.IncusDecisionAllow, "security.nesting", "true")
	r.ok(r.eng.Reload(ctx, "shop", upReq()))
	inst := r.machine("shop", "dev").Instance
	if i, _ := r.inc.Instance(inst); i.Config["security.nesting"] != "true" {
		t.Fatalf("not applied: %v", i.Config)
	}
	// The Vagrantfile now says another thing: the allowance is for the old value.
	r.put("shop", cfgMachine(map[string]string{"security.nesting": "false"}))
	gate.SyncSpec(ctx, "shop", &api.EnvironmentSpec{Machines: []api.MachineSpec{cfgMachine(map[string]string{"security.nesting": "false"})}})
	if v := r.machine("shop", "dev").IncusConfig; v == nil || v.Pending() != 1 || len(v.Allowed) != 0 {
		t.Fatalf("a changed value kept its allowance: %+v", v)
	}
	r.ok(r.eng.Reload(ctx, "shop", upReq()))
	if i, _ := r.inc.Instance(inst); i.Config["security.nesting"] != "" {
		t.Errorf("the old value stayed on the instance: %v", i.Config["security.nesting"])
	}
}

// A spec stored before the rules were what they are, or that skipped the validation of the REST layer, can't get what is never applied: the
// daemon's own labels and, on an isolated machine, the keys that could undo isolation.
func TestHostileKeysNeverReachTheInstance(t *testing.T) {
	r, _ := gateRig(t, "raw.*") // even an administrator's wish for raw.* does not reach an isolated machine
	ctx := context.Background()
	r.put("shop", cfgMachine(map[string]string{"raw.lxc": "lxc.net.1.type=phys\nlxc.net.1.link=eth0", "raw.qemu": "-netdev user,id=x", "security.privileged": "true", "user.ok": "1"},
		func(m *api.MachineSpec) { m.Egress = &api.EgressSpec{Isolation: api.IsolationAlone} }))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	i, _ := r.inc.Instance(r.machine("shop", "dev").Instance)
	for _, k := range []string{"raw.lxc", "raw.qemu", "security.privileged"} {
		if _, has := i.Config[k]; has {
			t.Errorf("%s reached an isolated machine's instance", k)
		}
	}
	if i.Config["user.ok"] != "1" {
		t.Errorf("a key on the list was lost: %v", i.Config)
	}
	// The daemon's own labels in a spec are an error of Build, as before: the instance is not made with them.
	r.put("shop", cfgMachine(map[string]string{"user.wei.managed": "false"}))
	if op, err := r.eng.Reload(ctx, "shop", upReq()); err == nil {
		r.waitID(op.ID) // it may succeed (the key is left out) or fail: what matters is the label below
	}
	if i2, _ := r.inc.Instance(r.machine("shop", "dev").Instance); i2.Config["user.wei.managed"] != "true" {
		t.Errorf("the daemon's own label was changed: %q", i2.Config["user.wei.managed"])
	}
}

// Without a gate (a test rig, or an engine that is not given one) every key is applied: the contract of the option.
func TestWithoutAGateEveryKeyIsApplied(t *testing.T) {
	r := newRig(t)
	r.put("shop", cfgMachine(map[string]string{"security.nesting": "true", "user.a": "1"}))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	i, _ := r.inc.Instance(r.machine("shop", "dev").Instance)
	if i.Config["security.nesting"] != "true" || i.Config["user.a"] != "1" {
		t.Errorf("%v", i.Config)
	}
	if r.machine("shop", "dev").IncusConfig != nil {
		t.Error("a view with no gate")
	}
}
