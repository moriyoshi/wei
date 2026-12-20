package incusengine

import (
	"context"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/machine"
)

func TestUpCreatesAndProvisionsAContainer(t *testing.T) {
	r := newRig(t)
	web := machineSpec("web", func(m *api.MachineSpec) {
		fp := api.NewForwardedPort(80, 18080)
		m.Networks = []api.NetworkSpec{{Forwarded: &fp}}
		m.Provisioners = []api.ProvisionerSpec{shellProv("hello", "echo hi from the guest")}
	})
	r.put("shop", web)
	op := r.ok(r.eng.Up(context.Background(), "shop", api.ProvisioningRequest{Provision: api.ProvisionAuto, Parallel: true}))

	m := r.machine("shop", "web")
	if m.State != api.StateRunning || m.Instance == "" || m.SpecPending {
		t.Fatalf("%+v", m)
	}
	if len(m.Ports) != 1 || m.Ports[0].Host != 18080 || m.Ports[0].RequestedHost != 18080 || m.Ports[0].Corrected {
		t.Errorf("ports: %+v", m.Ports)
	}
	if len(m.Provisioners) != 1 || m.Provisioners[0].Status != api.ProvSucceeded || m.Provisioners[0].Operation != op.ID {
		t.Errorf("provisioners: %+v", m.Provisioners)
	}
	if got := r.output(op.ID, "hello"); got != "hi from the guest\n" {
		t.Errorf("output %q", got)
	}

	// The instance carries our keys and a proxy device bound on the host.
	inst, ok := r.inc.Instance(m.Instance)
	if !ok {
		t.Fatal("no instance")
	}
	if inst.Config[machine.KeyManaged] != "true" || inst.Config["boot.autostart"] != "false" {
		t.Errorf("config: %v", inst.Config)
	}
	d := inst.Devices["provision-port-0"]
	if d["type"] != "proxy" || d["bind"] != "host" || d["listen"] != "tcp:127.0.0.1:18080" || d["connect"] != "tcp:127.0.0.1:80" {
		t.Errorf("proxy device: %v", d)
	}
	if _, ok := r.world.User(m.Instance, "vagrant"); !ok {
		t.Error("the SSH user was not created")
	}

	cfg, err := r.eng.GetSSHConfig(context.Background(), "shop", "web")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "127.0.0.1" || cfg.Port < 2222 || cfg.User != "vagrant" {
		t.Errorf("ssh config: %+v", cfg)
	}
	if k, err := r.eng.GetSSHKey(context.Background(), "shop", "web"); err != nil || !strings.Contains(k.PrivateKey, "OPENSSH PRIVATE KEY") {
		t.Errorf("ssh key: %v", err)
	}
	if d := inst.Devices["provision-ssh"]; d["listen"] != "tcp:127.0.0.1:"+itoa(cfg.Port) {
		t.Errorf("ssh device: %v", d)
	}

	// A second `up` changes nothing and doesn't rerun a `once` provisioner.
	r.ok(r.eng.Up(context.Background(), "shop", api.ProvisioningRequest{Provision: api.ProvisionAuto, Parallel: true}))
	for id, n := range r.world.AllStarts() {
		if n != 1 {
			t.Errorf("job %s ran %d times", id, n)
		}
	}
}
