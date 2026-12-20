package incusengine

import (
	"context"
	"testing"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/internal/machine"
)

// oldLabelled is an instance as the product made it under its old name (incus-provision).
func oldLabelled(env, name string) iapi.Instance {
	return iapi.Instance{
		Name: machine.InstanceName(env, name), Type: "container", StatusCode: iapi.Running, Status: "Running",
		Config: map[string]string{
			"user.provision.managed": "true", "user.provision.environment": env, "user.provision.machine": name,
			"user.provision.type": "container", "limits.cpu": "2", "user.mine": "keep",
		},
	}
}

func (r *rig) rawKeys(inst string) map[string]string {
	i, _ := r.inc.Instance(inst)
	return i.Config
}

// An instance made under the old name is adopted: the engine lists it, and its
// labels are rewritten to the new names, leaving every other key alone.
func TestInstancesWithTheOldNameLabelsAreAdoptedAndRewritten(t *testing.T) {
	r := newRig(t)
	r.put("shop", machineSpec("web"))
	in := oldLabelled("shop", "web")
	r.inc.Seed(in)
	until(t, "the labels to be rewritten", func() bool { return r.rawKeys(in.Name)[machine.KeyManaged] == "true" })
	cfg := r.rawKeys(in.Name)
	for k := range cfg {
		if len(k) > 15 && k[:15] == "user.provision." {
			t.Errorf("old label %s remains", k)
		}
	}
	if cfg[machine.KeyEnv] != "shop" || cfg[machine.KeyMachine] != "web" || cfg["limits.cpu"] != "2" || cfg["user.mine"] != "keep" {
		t.Fatalf("config after: %v", cfg)
	}
	if got := r.machine("shop", "web"); got.Instance != in.Name {
		t.Fatalf("the engine does not list it: %+v", got)
	}
}

// What is not ours is not touched even when it carries a label of the old name: no managed mark, or a name we would not have made.
func TestAnInstanceThatIsNotOursIsNotRewritten(t *testing.T) {
	r := newRig(t)
	stranger := iapi.Instance{Name: "lookalike", Type: "container", StatusCode: iapi.Running, Status: "Running",
		Config: map[string]string{"user.provision.environment": "shop", "user.provision.machine": "web"}}
	copied := oldLabelled("shop", "web")
	copied.Name = "copy-of-web"
	r.inc.Seed(stranger)
	r.inc.Seed(copied)
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq())) // a full read happens
	if r.rawKeys("lookalike")["user.provision.environment"] != "shop" || r.rawKeys("copy-of-web")["user.provision.managed"] != "true" {
		t.Fatal("an object that is not ours was rewritten")
	}
}

// A bridge that carries the old labels is rewritten when it is ours (made by the daemon, or by bootstrap), and one that only looks like it is not.
func TestNetworksWithTheOldNameLabelsAreRewrittenWhenOurs(t *testing.T) {
	r := newRig(t)
	r.inc.SeedNetwork("incusbr7", map[string]string{"ipv4.address": "127.0.0.2/24", "user.incus-provision.bootstrap": "true"}, true)
	r.inc.SeedNetwork("incusbr8", map[string]string{"ipv4.address": "127.0.0.3/24", "user.provision.managed": "true"}, true) // prefix is not prv...: not ours
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	until(t, "the bootstrap bridge to be rewritten", func() bool {
		n, _ := r.inc.GetNetwork(context.Background(), "incusbr7")
		_, old := n.Config["user.incus-provision.bootstrap"]
		return !old
	})
	n7, _ := r.inc.GetNetwork(context.Background(), "incusbr7")
	if n7.Config["user.wei.bootstrap"] != "true" {
		t.Fatalf("%v", n7.Config)
	}
	n8, _ := r.inc.GetNetwork(context.Background(), "incusbr8")
	if n8.Config["user.provision.managed"] != "true" {
		t.Fatalf("a network that is not ours was rewritten: %v", n8.Config)
	}
}
