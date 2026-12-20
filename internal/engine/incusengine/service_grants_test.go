package incusengine

import (
	"context"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/catalog"
	"github.com/moriyoshi/wei/internal/machine"
)

// kubeYAML is the demo service with the two things that k3s needs of the daemon: nesting, granted by name, and a file that the
// first boot publishes into the credentials volume.
var kubeYAML = strings.NewReplacer(
	"name: demo", "name: kube",
	"    tcp: 5432\n", "    tcp: 5432\n",
	"  connection: \"demo://", "    published: [kubeconfig]\n  connection: \"demo://",
).Replace(demoServiceYAML)

func kubeRig(t *testing.T) (*rig, *fakeCreds) {
	t.Helper()
	text := strings.Replace(kubeYAML, "type: container\n", "type: container\ngrants: [nesting]\n", 1)
	fc := &fakeCreds{}
	r, _ := catRig(t, catalog.NewSet(loadServiceEntry(t, "kube", text)), func(o *Options) { o.Credentials = fc })
	fc.r = r
	return r, fc
}

func kubeMachine(name string, mut ...func(*api.MachineSpec)) api.MachineSpec {
	return machineSpec(name, append([]func(*api.MachineSpec){func(m *api.MachineSpec) { m.Box = "wei/kube" }}, mut...)...)
}

func TestAGrantedSettingIsMadeOnTheMachineAndNothingPrivilegedIs(t *testing.T) {
	r, _ := kubeRig(t)
	r.world.PublishFile(machine.InstanceName("shop", "k"), "kubeconfig", "apiVersion: v1\nserver: https://k.incus:6443\n")
	_, inst := upService(t, r, "shop", kubeMachine("k"))
	i, ok := r.inc.Instance(inst)
	if !ok {
		t.Fatal("no instance")
	}
	if i.Config["security.nesting"] != "true" {
		t.Errorf("the entry asked for nesting and the machine hasn't got it: %v", i.Config)
	}
	for k, v := range i.Config {
		if strings.HasPrefix(k, "security.") && k != "security.nesting" {
			t.Errorf("a security setting that nobody asked for: %s=%s", k, v)
		}
		if k == "security.privileged" && v == "true" {
			t.Error("privileged")
		}
	}
	// A machine of an entry that asks for nothing gets none of it.
	r2, _ := svcRig(t)
	_, inst2 := upService(t, r2, "shop", svcMachine("db"))
	i2, _ := r2.inc.Instance(inst2)
	if _, has := i2.Config["security.nesting"]; has {
		t.Errorf("nesting on a machine whose entry did not ask for it: %v", i2.Config)
	}
}

func TestAMachineMayNotTurnOffWhatItsEntryAsksFor(t *testing.T) {
	r, _ := kubeRig(t)
	put := func(m api.MachineSpec) error {
		_, err := r.eng.PutEnvironment(context.Background(), "shop", api.EnvironmentSpec{ProjectPath: "/p", Machines: []api.MachineSpec{m}})
		return err
	}
	for _, v := range []string{"false", "yes", ""} {
		err := put(kubeMachine("k", func(m *api.MachineSpec) { m.IncusConfig = map[string]string{"security.nesting": v} }))
		if err == nil || !strings.Contains(err.Error(), "/machines/0/incus_config/security.nesting") {
			t.Errorf("%q: %v", v, err)
		}
	}
	if err := put(kubeMachine("k", func(m *api.MachineSpec) { m.IncusConfig = map[string]string{"security.nesting": "true"} })); err != nil {
		t.Errorf("saying the same is fine: %v", err)
	}
	// The raw passthrough still refuses what only the daemon may set.
	if err := put(kubeMachine("k", func(m *api.MachineSpec) { m.IncusConfig = map[string]string{"security.privileged": "true"} })); err == nil || !strings.Contains(err.Error(), "/machines/0/incus_config/security.privileged") {
		t.Errorf("privileged through the passthrough: %v", err)
	}
}

func TestFilesThePublishedFirstBootLeavesGoIntoTheCredentialsVolume(t *testing.T) {
	r, fc := kubeRig(t)
	const cfg = "apiVersion: v1\nclusters:\n- cluster:\n    server: https://k.incus:6443\n"
	r.world.PublishFile(machine.InstanceName("shop", "k"), "kubeconfig", cfg)
	_, inst := upService(t, r, "shop", kubeMachine("k"))
	reqs := r.world.HookRequests(inst)
	if len(reqs) != 1 || len(reqs[0].Publish) != 1 || reqs[0].Publish[0] != "kubeconfig" {
		t.Fatalf("the guest is not told what to publish: %+v", reqs)
	}
	if got := string(fc.files["k-credentials"]["kubeconfig"]); got != cfg {
		t.Errorf("the volume has %q", got)
	}
	until(t, "the credentials of the service", func() bool {
		s := r.machine("shop", "k").Service
		return s != nil && s.Credentials != nil
	})
	keys := strings.Join(r.machine("shop", "k").Service.Credentials.Keys, ",")
	if !strings.Contains(keys, "kubeconfig") {
		t.Errorf("the Service pane doesn't list the published file: %s", keys)
	}
}

func TestAnOldAgentWithoutLifecycleIsRefusedAndNothingIsHalfMade(t *testing.T) {
	r, fc := kubeRig(t)
	r.world.OldLifecycle(true)
	r.put("shop", kubeMachine("k"))
	op := r.wait(r.eng.Up(context.Background(), "shop", upReq()))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "agent update") {
		t.Fatalf("%s: %s", op.Status, op.Error)
	}
	if _, has := fc.files["k-credentials"]["kubeconfig"]; has {
		t.Error("a file was published by an agent that can't")
	}
}
