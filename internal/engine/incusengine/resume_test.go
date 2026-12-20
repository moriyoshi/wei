package incusengine

import (
	"context"
	"errors"
	iapi "github.com/lxc/incus/v7/shared/api"
	"github.com/moriyoshi/wei/internal/machine"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/incus/incustest"
)

// fullEnv is an environment that exercises every step of `up`: a forwarded
// port, a private network, a synced folder and a provisioner.
func fullEnv(r *rig) {
	web := machineSpec("web", func(m *api.MachineSpec) {
		fp := api.NewForwardedPort(80, 18081)
		pn := api.NewPrivateNetwork("192.168.77.10")
		m.Networks = []api.NetworkSpec{{Forwarded: &fp}, {Private: &pn}}
		m.SyncedFolders = []api.SyncedFolder{{Host: "/home/u/proj", Guest: "/vagrant"}}
		m.Provisioners = []api.ProvisionerSpec{shellProv("setup", "echo provisioned")}
	})
	r.put("shop", web)
}

// Whatever Incus call fails during `up`, running `up` again must finish the
// job and leave exactly one machine that ran its provisioner exactly once.
func TestUpAfterFailureAtEveryStep(t *testing.T) {
	base := newRig(t)
	fullEnv(base)
	base.ok(base.eng.Up(context.Background(), "shop", api.ProvisioningRequest{Provision: api.ProvisionAuto, Parallel: true}))
	seen := map[string]bool{}
	for _, c := range base.inc.Calls() {
		f := strings.Fields(c)
		if len(f) == 0 {
			continue
		}
		name := f[0]
		if name == "SetState" && len(f) > 1 {
			name += " " + f[1]
		}
		seen[name] = true
	}
	// Reading calls failing is covered by the retry in the watcher; the
	// mutating ones and the ones an operation depends on are what matter.
	var methods []string
	for m := range seen {
		methods = append(methods, m)
	}
	sort.Strings(methods)
	if len(methods) < 6 {
		t.Fatalf("the baseline made too few kinds of calls to be a useful test: %v", methods)
	}
	for _, method := range methods {
		t.Run(method, func(t *testing.T) {
			r := newRig(t)
			fullEnv(r)
			boom := errors.New("injected failure of " + method)
			r.inc.FailNext(method, "", boom, 1)
			ctx := context.Background()
			req := api.ProvisioningRequest{Provision: api.ProvisionAuto, Parallel: true}
			r.wait(r.eng.Up(ctx, "shop", req))
			// Some failures are absorbed (a retried read); the rest end the
			// operation. Either way the next `up` must complete things.
			r.ok(r.eng.Up(ctx, "shop", req))
			m := r.machine("shop", "web")
			if m.State != api.StateRunning || len(m.Provisioners) != 1 || m.Provisioners[0].Status != api.ProvSucceeded {
				t.Fatalf("after retry: %+v", m)
			}
			if names := r.inc.Names(); len(names) != 1 {
				t.Errorf("instances: %v", names)
			}
			total := 0
			for _, n := range r.world.AllStarts() {
				total += n
			}
			if total != 1 {
				t.Errorf("the provisioner ran %d times: %v", total, r.world.AllStarts())
			}
			if _, err := r.eng.GetSSHConfig(ctx, "shop", "web"); err != nil {
				t.Errorf("ssh-config: %v", err)
			}
		})
	}
}

func TestCancelLeavesTheMachineAndStopsTheProvisioner(t *testing.T) {
	r := newRig(t)
	r.put("shop", machineSpec("web", func(m *api.MachineSpec) {
		m.Provisioners = []api.ProvisionerSpec{shellProv("long", "echo start\nwait never")}
	}))
	ctx := context.Background()
	op, err := r.eng.Up(ctx, "shop", api.ProvisioningRequest{Provision: api.ProvisionAuto})
	if err != nil {
		t.Fatal(err)
	}
	until(t, "the provisioner to start", func() bool { return strings.Contains(r.output(op.ID, "long"), "start") })
	if _, err := r.ops.Cancel(op.ID); err != nil {
		t.Fatal(err)
	}
	done := r.waitID(op.ID)
	if done.Status != api.OpCancelled {
		t.Fatalf("status %s: %s", done.Status, done.Error)
	}
	m := r.machine("shop", "web")
	if m.State != api.StateRunning {
		t.Errorf("the machine was changed by the cancel: %s", m.State)
	}
	if len(m.Provisioners) != 1 || m.Provisioners[0].Status != api.ProvCancelled {
		t.Errorf("provisioner: %+v", m.Provisioners)
	}
	// The guest's job is gone too: asking again runs it afresh.
	r.world.Open("never")
	r.ok(r.eng.Provision(ctx, "shop", api.ProvisionRequest{}))
	if m := r.machine("shop", "web"); m.Provisioners[0].Status != api.ProvSucceeded {
		t.Errorf("%+v", m.Provisioners)
	}
}

func TestDaemonRestartMidProvisionerResumesWithoutDuplicates(t *testing.T) {
	r := newRig(t)
	r.put("shop", machineSpec("web", func(m *api.MachineSpec) {
		m.Provisioners = []api.ProvisionerSpec{
			shellProv("first", "echo one"),
			shellProv("long", "echo a\nwait go\necho b"),
			shellProv("last", "echo three"),
		}
	}))
	ctx := context.Background()
	op, err := r.eng.Up(ctx, "shop", api.ProvisioningRequest{Provision: api.ProvisionAuto})
	if err != nil {
		t.Fatal(err)
	}
	until(t, "output a", func() bool { return strings.Contains(r.output(op.ID, "long"), "a\n") })

	r.restart()
	done := make(chan api.Operation, 1)
	go func() { done <- r.waitID(op.ID) }()
	time.Sleep(100 * time.Millisecond)
	r.world.Open("go")
	got := <-done
	if got.Status != api.OpSucceeded {
		t.Fatalf("%s: %s", got.Status, got.Error)
	}
	if out := r.output(op.ID, "long"); out != "a\nb\n" {
		t.Errorf("output after the restart: %q", out)
	}
	if out := r.output(op.ID, "first"); out != "one\n" {
		t.Errorf("an earlier provisioner's output: %q", out)
	}
	if starts := r.world.AllStarts(); len(starts) != 3 {
		t.Errorf("expected three jobs: %v", starts)
	} else {
		for id, n := range starts {
			if n != 1 {
				t.Errorf("job %s started %d times", id, n)
			}
		}
	}
	m := r.machine("shop", "web")
	for _, p := range m.Provisioners {
		if p.Status != api.ProvSucceeded {
			t.Errorf("%s: %s", p.Name, p.Status)
		}
	}
}

func TestMaskingSensitiveValuesAcrossChunks(t *testing.T) {
	r := newRig(t)
	r.put("shop", machineSpec("web", func(m *api.MachineSpec) {
		m.Provisioners = []api.ProvisionerSpec{shellProv("secret", "env TOKEN\nchunks token=hunter2-hunter2 done", func(p *api.ShellProvisioner) {
			p.Env = map[string]string{"TOKEN": "hunter2-hunter2"}
			p.SensitiveEnv = []string{"TOKEN"}
		})}
	}))
	op := r.ok(r.eng.Up(context.Background(), "shop", api.ProvisioningRequest{Provision: api.ProvisionAuto}))
	out := r.output(op.ID, "secret")
	if strings.Contains(out, "hunter2") || !strings.Contains(out, "***") {
		t.Errorf("output leaks or lost the mask: %q", out)
	}
}

func TestOneMachineFailingDoesNotStopTheOthers(t *testing.T) {
	r := newRig(t)
	bad := machineSpec("bad", func(m *api.MachineSpec) {
		m.Provisioners = []api.ProvisionerSpec{shellProv("boom", "echo x\nexit 3")}
	})
	good := machineSpec("good", func(m *api.MachineSpec) {
		m.Provisioners = []api.ProvisionerSpec{shellProv("fine", "echo ok")}
	})
	other := machineSpec("other")
	r.put("shop", bad, good, other)
	for _, parallel := range []bool{true, false} {
		op := r.wait(r.eng.Up(context.Background(), "shop", api.ProvisioningRequest{Provision: api.ProvisionAlways, Parallel: parallel}))
		if op.Status != api.OpFailed || !strings.Contains(op.Error, "bad") || strings.Contains(op.Error, "good:") {
			t.Fatalf("parallel=%v: %s %q", parallel, op.Status, op.Error)
		}
		if g := r.machine("shop", "good"); g.State != api.StateRunning || g.Provisioners[0].Status != api.ProvSucceeded {
			t.Errorf("good machine: %+v", g)
		}
		if o := r.machine("shop", "other"); o.State != api.StateRunning {
			t.Errorf("other machine: %+v", o)
		}
	}
}

func TestIncusUnavailable(t *testing.T) {
	r := newRig(t)
	r.put("shop", machineSpec("web"))
	ctx := context.Background()
	s, err := r.eng.WatchState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	first, _ := s.Next(ctx)
	if first.Server == nil || !first.Server.Host.IncusReady || !first.Server.Features.VM {
		t.Fatalf("snapshot: %+v", first.Server)
	}

	r.inc.SetDown("Incus is restarting")
	until(t, "a server event reporting Incus down", func() bool {
		nctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		ev, err := s.Next(nctx)
		return err == nil && ev.Kind == api.StateKindServer && !ev.Server.Host.IncusReady && strings.Contains(ev.Server.Host.IncusError, "restarting")
	})
	srv, err := r.eng.Server(ctx)
	if err != nil || srv.Host.IncusReady || srv.Host.IncusError == "" {
		t.Errorf("Server() = %+v, %v", srv, err)
	}
	if _, err := r.eng.Up(ctx, "shop", api.ProvisioningRequest{}); err == nil || !strings.Contains(err.Error(), "not available") {
		t.Errorf("Up while Incus is down: %v", err)
	}
	// Reads that don't need Incus still work.
	if _, err := r.eng.GetEnvironment(ctx, "shop"); err != nil {
		t.Error(err)
	}

	r.inc.SetDown("")
	until(t, "Incus to be used again", func() bool {
		srv, _ := r.eng.Server(ctx)
		return srv.Host.IncusReady
	})
	r.ok(r.eng.Up(ctx, "shop", api.ProvisioningRequest{}))
}

var _ = incustest.New

// A reload that was already past the restart when the daemon stopped must not
// restart the machine a second time.
func TestResumedReloadDoesNotRestartTheMachineAgain(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.put("shop", machineSpec("web", func(m *api.MachineSpec) {
		m.Provisioners = []api.ProvisionerSpec{shellProv("long", "echo a\nwait go\necho b")}
	}))
	r.ok(r.eng.Up(ctx, "shop", api.ProvisioningRequest{Provision: api.ProvisionNever}))
	inst := r.machine("shop", "web").Instance
	if r.inc.Boots(inst) != 1 {
		t.Fatalf("boots %d", r.inc.Boots(inst))
	}
	op, err := r.eng.Reload(ctx, "shop", api.ProvisioningRequest{Provision: api.ProvisionAlways})
	if err != nil {
		t.Fatal(err)
	}
	until(t, "the provisioner to start after the reload's restart", func() bool { return strings.Contains(r.output(op.ID, "long"), "a\n") })

	r.restart()
	done := make(chan api.Operation, 1)
	go func() { done <- r.waitID(op.ID) }()
	time.Sleep(100 * time.Millisecond)
	r.world.Open("go")
	got := <-done
	if got.Status != api.OpSucceeded {
		t.Fatalf("%s: %s", got.Status, got.Error)
	}
	if n := r.inc.Boots(inst); n != 2 {
		t.Errorf("the machine started %d times; the reload should have restarted it once", n)
	}
}

// Suspending and resuming that the daemon stopped partway through finish
// instead of failing on the state they themselves produced.
func TestResumedSuspendAndResumeContinue(t *testing.T) {
	for _, typ := range []api.MachineType{api.MachineContainer, api.MachineVM} {
		t.Run(string(typ), func(t *testing.T) {
			r := newRig(t)
			ctx := context.Background()
			r.put("shop", machineSpec("web", func(m *api.MachineSpec) { m.Type = typ }))
			r.ok(r.eng.Up(ctx, "shop", upReq()))
			inst := r.machine("shop", "web").Instance
			stateful := typ == api.MachineVM
			must := func(put iapi.InstanceStatePut) {
				t.Helper()
				if err := r.inc.SetState(ctx, inst, put); err != nil {
					t.Fatal(err)
				}
			}

			// The old daemon saved the machine, then stopped before it said so.
			id := r.plantRunning(api.ActionSuspend, "shop", []string{"web"}, nil, func() {
				if stateful {
					must(iapi.InstanceStatePut{Action: "stop", Stateful: true, Timeout: 1})
				} else {
					must(iapi.InstanceStatePut{Action: "freeze"})
				}
			})
			if got := r.waitID(id); got.Status != api.OpSucceeded {
				t.Fatalf("resumed suspend: %s: %s", got.Status, got.Error)
			}
			if m := r.machine("shop", "web"); m.State != api.StateSaved {
				t.Fatalf("after the resumed suspend: %s", m.State)
			}

			// Then a resume that had already woken the machine.
			id = r.plantRunning(api.ActionResume, "shop", []string{"web"}, nil, func() {
				if stateful {
					must(iapi.InstanceStatePut{Action: "start", Stateful: true})
				} else {
					must(iapi.InstanceStatePut{Action: "unfreeze"})
				}
			})
			if got := r.waitID(id); got.Status != api.OpSucceeded {
				t.Fatalf("resumed resume: %s: %s", got.Status, got.Error)
			}
			if m := r.machine("shop", "web"); m.State != api.StateRunning {
				t.Fatalf("after the resumed resume: %s", m.State)
			}
			if i, _ := r.inc.Instance(inst); i.Config[machine.KeySuspend] != "" {
				t.Errorf("the suspended flag was left set")
			}
		})
	}
}
