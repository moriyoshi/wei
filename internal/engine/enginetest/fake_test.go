package enginetest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/operation"
	"github.com/moriyoshi/wei/internal/state"
)

func newFake(t *testing.T) (*Fake, *operation.Manager) {
	t.Helper()
	st, err := state.Open(filepath.Join(t.TempDir(), "s"))
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := operation.Open(operation.Options{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	// An operation a test leaves running writes into the store's folder; it ends before the folder is removed (cleanups run last in, first out).
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = mgr.Shutdown(ctx)
	})
	return New(Options{Operations: mgr}), mgr
}

func spec(t *testing.T, mut ...func(*api.EnvironmentSpec)) api.EnvironmentSpec {
	t.Helper()
	web := api.NewMachineSpec("web", "images:debian/13/cloud")
	fp := api.NewForwardedPort(80, 8080)
	pn := api.NewPrivateNetwork("192.168.56.10")
	web.Networks = []api.NetworkSpec{{Forwarded: &fp}, {Private: &pn}}
	boot := api.NewShellProvisioner("bootstrap", "apt-get update\necho done")
	always := api.NewShellProvisioner("hello", "echo hi")
	always.Run = api.RunAlways
	web.Provisioners = []api.ProvisionerSpec{{Shell: &boot}, {Shell: &always}}
	db := api.NewMachineSpec("db", "images:debian/13/cloud")
	s := api.EnvironmentSpec{ProjectPath: "/p", Owner: api.Owner{UID: 1000, GID: 1000}, Machines: []api.MachineSpec{web, db}}
	for _, m := range mut {
		m(&s)
	}
	return s
}

func wait(t *testing.T, mgr *operation.Manager, op api.Operation, err error) api.Operation {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	for range 5000 {
		got, _ := mgr.Get(op.ID)
		if got.Status != api.OpRunning {
			return got
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("operation did not finish")
	return api.Operation{}
}

func events(t *testing.T, mgr *operation.Manager, id string) []api.OperationEvent {
	t.Helper()
	s, err := mgr.Stream(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var out []api.OperationEvent
	for {
		ev, err := s.Next(context.Background())
		if err != nil {
			return out
		}
		var e api.OperationEvent
		if err := json.Unmarshal(ev.Data, &e); err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
}

func outputText(evs []api.OperationEvent, provisioner string) string {
	var b strings.Builder
	for _, e := range evs {
		if e.Kind == api.EventOutput && string(e.Provisioner) == provisioner {
			b.Write(e.Data)
		}
	}
	return b.String()
}

func machine(t *testing.T, f *Fake, name string) api.Machine {
	t.Helper()
	m, err := f.GetMachine(context.Background(), "shop", name)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestPutAndGet(t *testing.T) {
	f, _ := newFake(t)
	ctx := context.Background()
	if _, err := f.GetEnvironment(ctx, "shop"); !isKind(err, engine.KindNotFound) {
		t.Fatalf("got %v", err)
	}
	env, err := f.PutEnvironment(ctx, "shop", spec(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(env.Machines) != 2 || env.Machines[0].State != api.StateNotCreated || env.Machines[0].Type != api.MachineContainer {
		t.Fatalf("%+v", env)
	}
	if len(env.Machines[0].Provisioners) != 2 || env.Machines[0].Provisioners[0].Status != api.ProvPending {
		t.Fatalf("%+v", env.Machines[0].Provisioners)
	}
	list, _ := f.ListEnvironments(ctx)
	if len(list) != 1 {
		t.Fatal(list)
	}
	if _, err := f.GetMachine(ctx, "shop", "nope"); !isKind(err, engine.KindNotFound) {
		t.Fatal(err)
	}
	if _, err := f.GetSSHConfig(ctx, "shop", "web"); !isKind(err, engine.KindConflict) {
		t.Fatalf("ssh-config of a machine that isn't running: %v", err)
	}
	if err := f.DeleteEnvironment(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if err := f.DeleteEnvironment(ctx, "shop"); !isKind(err, engine.KindNotFound) {
		t.Fatal(err)
	}
}

func isKind(err error, k engine.ErrorKind) bool {
	e, ok := engine.AsError(err)
	return ok && e.Kind == k
}

func TestUpLifecycle(t *testing.T) {
	f, mgr := newFake(t)
	ctx := context.Background()
	f.PutEnvironment(ctx, "shop", spec(t))

	op, err := f.Up(ctx, "shop", api.NewProvisioningRequest())
	got := wait(t, mgr, op, err)
	if got.Status != api.OpSucceeded {
		t.Fatalf("%+v", got)
	}
	web := machine(t, f, "web")
	if web.State != api.StateRunning || len(web.Addresses) != 2 || web.Instance != "shop-web" || web.Agent == nil || !web.Agent.Current {
		t.Fatalf("%+v", web)
	}
	if len(web.Ports) != 1 || web.Ports[0].Host != 8080 || web.Ports[0].RequestedHost != 8080 || web.Ports[0].Corrected || web.Ports[0].HostIP != "127.0.0.1" {
		t.Fatalf("%+v", web.Ports)
	}
	for _, p := range web.Provisioners {
		if p.Status != api.ProvSucceeded || p.ExitCode == nil || *p.ExitCode != 0 || p.Operation != op.ID {
			t.Fatalf("%+v", p)
		}
	}
	if machine(t, f, "db").State != api.StateRunning {
		t.Fatal("db not running")
	}
	evs := events(t, mgr, op.ID)
	if evs[len(evs)-1].Kind != api.EventDone {
		t.Fatal("no done event")
	}
	if text := outputText(evs, "bootstrap"); !strings.Contains(text, "+ apt-get update") {
		t.Fatalf("output: %q", text)
	}
	if cfg, err := f.GetSSHConfig(ctx, "shop", "web"); err != nil || cfg.User != "vagrant" || cfg.Port == 0 {
		t.Fatalf("%+v %v", cfg, err)
	}
	if k, err := f.GetSSHKey(ctx, "shop", "web"); err != nil || !strings.Contains(k.PrivateKey, "FAKE") {
		t.Fatalf("%+v %v", k, err)
	}
	boxes, _ := f.ListBoxes(ctx)
	if len(boxes) != 1 || boxes[0].Name != "images:debian/13/cloud" || len(boxes[0].ID) != 12 {
		t.Fatalf("boxes: %+v", boxes)
	}

	// A second up changes nothing and runs only `always` provisioners.
	op, err = f.Up(ctx, "shop", api.NewProvisioningRequest())
	wait(t, mgr, op, err)
	evs = events(t, mgr, op.ID)
	if outputText(evs, "bootstrap") != "" || !strings.Contains(outputText(evs, "hello"), "+ echo hi") {
		t.Fatalf("second up ran the wrong provisioners")
	}
}

func TestProvisionModes(t *testing.T) {
	f, mgr := newFake(t)
	ctx := context.Background()
	f.PutEnvironment(ctx, "shop", spec(t))
	op, err := f.Up(ctx, "shop", api.ProvisioningRequest{Machines: []api.Name{"web"}, Provision: api.ProvisionNever, Parallel: true})
	wait(t, mgr, op, err)
	if p := machine(t, f, "web").Provisioners[0]; p.Status != api.ProvPending {
		t.Fatalf("--no-provision ran something: %+v", p)
	}
	run := func(req api.ProvisionRequest) string {
		op, err := f.Provision(ctx, "shop", req)
		wait(t, mgr, op, err)
		evs := events(t, mgr, op.ID)
		return outputText(evs, "bootstrap") + "|" + outputText(evs, "hello")
	}
	if got := run(api.ProvisionRequest{Machines: []api.Name{"web"}, Parallel: true}); !strings.Contains(got, "apt-get") || !strings.Contains(got, "echo hi") {
		t.Fatalf(":provision should run everything not `never`: %q", got)
	}
	if got := run(api.ProvisionRequest{Machines: []api.Name{"web"}, Only: []string{"hello"}, Parallel: true}); strings.Contains(got, "apt-get") || !strings.Contains(got, "echo hi") {
		t.Fatalf("--provision-with: %q", got)
	}
	if got := run(api.ProvisionRequest{Machines: []api.Name{"web"}, Only: []string{"shell"}, Parallel: true}); !strings.Contains(got, "apt-get") || !strings.Contains(got, "echo hi") {
		t.Fatalf("only by type: %q", got)
	}
	// A `never` provisioner runs when named.
	f.PutEnvironment(ctx, "shop", spec(t, func(s *api.EnvironmentSpec) {
		s.Machines[0].Provisioners[0].Shell.Run = api.RunNever
	}))
	if got := run(api.ProvisionRequest{Machines: []api.Name{"web"}, Parallel: true}); strings.Contains(got, "apt-get") {
		t.Fatalf("never provisioner ran: %q", got)
	}
	if got := run(api.ProvisionRequest{Machines: []api.Name{"web"}, Only: []string{"bootstrap"}, Parallel: true}); !strings.Contains(got, "apt-get") {
		t.Fatalf("named never provisioner didn't run: %q", got)
	}
	// :provision needs a running machine.
	op, err = f.Provision(ctx, "shop", api.ProvisionRequest{Machines: []api.Name{"db"}, Parallel: true})
	wait(t, mgr, op, err)
	op2, err := f.Halt(ctx, "shop", api.StoppingRequest{Machines: []api.Name{"web"}, Parallel: true})
	wait(t, mgr, op2, err)
	op3, err := f.Provision(ctx, "shop", api.ProvisionRequest{Machines: []api.Name{"web"}, Parallel: true})
	if got := wait(t, mgr, op3, err); got.Status != api.OpFailed || !strings.Contains(got.Error, "not running") {
		t.Fatalf("%+v", got)
	}
}

func TestAutostartFalseIsSkippedUnlessNamed(t *testing.T) {
	f, mgr := newFake(t)
	ctx := context.Background()
	f.PutEnvironment(ctx, "shop", spec(t, func(s *api.EnvironmentSpec) { s.Machines[1].Autostart = false }))
	op, err := f.Up(ctx, "shop", api.NewProvisioningRequest())
	wait(t, mgr, op, err)
	if machine(t, f, "db").State != api.StateNotCreated {
		t.Fatal("autostart: false machine was started")
	}
	req := api.NewProvisioningRequest()
	req.Machines = []api.Name{"db"}
	op, err = f.Up(ctx, "shop", req)
	wait(t, mgr, op, err)
	if machine(t, f, "db").State != api.StateRunning {
		t.Fatal("named machine not started")
	}
	req.Machines = []api.Name{"nope"}
	if _, err := f.Up(ctx, "shop", req); !isKind(err, engine.KindNotFound) {
		t.Fatalf("got %v", err)
	}
	if _, err := f.Up(ctx, "other", api.NewProvisioningRequest()); !isKind(err, engine.KindNotFound) {
		t.Fatalf("got %v", err)
	}
}

func TestStateTransitions(t *testing.T) {
	f, mgr := newFake(t)
	ctx := context.Background()
	f.PutEnvironment(ctx, "shop", spec(t))
	one := []api.Name{"web"}
	do := func(op api.Operation, err error) api.Operation { return wait(t, mgr, op, err) }

	do(f.Up(ctx, "shop", api.ProvisioningRequest{Machines: one, Provision: api.ProvisionNever, Parallel: true}))
	check := func(want api.MachineState) {
		t.Helper()
		if got := machine(t, f, "web").State; got != want {
			t.Fatalf("state %q, want %q", got, want)
		}
	}
	check(api.StateRunning)
	do(f.Suspend(ctx, "shop", api.SelectionRequest{Machines: one}))
	check(api.StateSaved)
	if m := machine(t, f, "web"); len(m.Ports) != 0 {
		t.Fatal("suspended machine reports forwarded ports")
	}
	do(f.Resume(ctx, "shop", api.SelectionRequest{Machines: one}))
	check(api.StateRunning)
	if got := do(f.Resume(ctx, "shop", api.SelectionRequest{Machines: one})); got.Status != api.OpFailed {
		t.Fatalf("resuming a running machine: %+v", got)
	}
	if got := do(f.Halt(ctx, "shop", api.StoppingRequest{Machines: one, Force: true, Parallel: true})); got.Status != api.OpSucceeded {
		t.Fatal(got)
	}
	check(api.StatePoweroff)
	if got := do(f.Suspend(ctx, "shop", api.SelectionRequest{Machines: one})); got.Status != api.OpFailed {
		t.Fatalf("suspending a halted machine: %+v", got)
	}
	do(f.Up(ctx, "shop", api.ProvisioningRequest{Machines: one, Provision: api.ProvisionNever, Parallel: true}))
	check(api.StateRunning)
	do(f.Reload(ctx, "shop", api.ProvisioningRequest{Machines: one, Provision: api.ProvisionNever, Parallel: true}))
	check(api.StateRunning)
	do(f.Destroy(ctx, "shop", api.StoppingRequest{Machines: one, Parallel: true}))
	check(api.StateNotCreated)
	m := machine(t, f, "web")
	if m.CreatedAt != nil || m.Instance != "" || len(m.Ports) != 0 {
		t.Fatalf("destroyed machine keeps details: %+v", m)
	}
}

func TestPortCollisionsAndAutoCorrect(t *testing.T) {
	f, mgr := newFake(t)
	ctx := context.Background()
	f.PutEnvironment(ctx, "shop", spec(t))
	f.PutEnvironment(ctx, "blog", spec(t))
	do := func(env string) api.Operation {
		op, err := f.Up(ctx, env, api.ProvisioningRequest{Machines: []api.Name{"web"}, Provision: api.ProvisionNever, Parallel: true})
		return wait(t, mgr, op, err)
	}
	if do("shop").Status != api.OpSucceeded {
		t.Fatal("first up failed")
	}
	got := do("blog")
	if got.Status != api.OpFailed || !strings.Contains(got.Error, "8080") || !strings.Contains(got.Error, "shop/web") {
		t.Fatalf("%+v", got)
	}
	if m, _ := f.GetMachine(ctx, "blog", "web"); m.State != api.StateError || m.Error == "" {
		t.Fatalf("failed machine state: %+v", m)
	}
	f.PutEnvironment(ctx, "blog", spec(t, func(s *api.EnvironmentSpec) {
		s.Machines[0].Networks[0].Forwarded.AutoCorrect = true
	}))
	if do("blog").Status != api.OpSucceeded {
		t.Fatal("auto_correct up failed")
	}
	m, _ := f.GetMachine(ctx, "blog", "web")
	if len(m.Ports) != 1 || m.Ports[0].Host != 8081 || m.Ports[0].RequestedHost != 8080 || !m.Ports[0].Corrected {
		t.Fatalf("%+v", m.Ports)
	}
	// Halting frees the port.
	op, err := f.Halt(ctx, "shop", api.StoppingRequest{Parallel: true})
	wait(t, mgr, op, err)
	op, err = f.Destroy(ctx, "blog", api.StoppingRequest{Parallel: true})
	wait(t, mgr, op, err)
	if do("blog").Status != api.OpSucceeded {
		t.Fatal("port was not released")
	}
	if m, _ := f.GetMachine(ctx, "blog", "web"); m.Ports[0].Host != 8080 {
		t.Fatalf("%+v", m.Ports)
	}
}

func TestInjectedFailures(t *testing.T) {
	f, mgr := newFake(t)
	ctx := context.Background()
	f.PutEnvironment(ctx, "shop", spec(t))
	f.FailOn(api.ActionUp, "db", errors.New("disk full"))
	f.FailAt(api.ActionUp, "web", "Waiting for the network", errors.New("no DHCP lease"))
	op, err := f.Up(ctx, "shop", api.NewProvisioningRequest())
	got := wait(t, mgr, op, err)
	if got.Status != api.OpFailed || !strings.Contains(got.Error, "disk full") || !strings.Contains(got.Error, "no DHCP lease") {
		t.Fatalf("%+v", got)
	}
	if m := machine(t, f, "web"); m.State != api.StateError || !strings.Contains(m.Error, "DHCP") {
		t.Fatalf("%+v", m)
	}
	// Failures fire once; the retry succeeds and clears the error.
	op, err = f.Up(ctx, "shop", api.NewProvisioningRequest())
	if got := wait(t, mgr, op, err); got.Status != api.OpSucceeded {
		t.Fatalf("%+v", got)
	}
	if m := machine(t, f, "web"); m.State != api.StateRunning || m.Error != "" {
		t.Fatalf("%+v", m)
	}
}

func TestFailingProvisioner(t *testing.T) {
	f, mgr := newFake(t)
	ctx := context.Background()
	f.PutEnvironment(ctx, "shop", spec(t, func(s *api.EnvironmentSpec) {
		s.Machines[0].Provisioners[0].Shell.Script = "echo start\nexit 3\n"
		s.Machines[0].Provisioners[0].Shell.Env = map[string]string{"TOKEN": "hunter2", "MODE": "x"}
		s.Machines[0].Provisioners[0].Shell.SensitiveEnv = []string{"TOKEN"}
	}))
	op, err := f.Up(ctx, "shop", api.ProvisioningRequest{Machines: []api.Name{"web"}, Provision: api.ProvisionAuto, Parallel: true})
	got := wait(t, mgr, op, err)
	if got.Status != api.OpFailed || !strings.Contains(got.Error, "exit status 3") {
		t.Fatalf("%+v", got)
	}
	web := machine(t, f, "web")
	if web.State != api.StateRunning {
		t.Fatalf("a failed provisioner doesn't stop the machine: %+v", web)
	}
	if p := web.Provisioners[0]; p.Status != api.ProvFailed || *p.ExitCode != 3 {
		t.Fatalf("%+v", p)
	}
	evs := events(t, mgr, op.ID)
	text := outputText(evs, "bootstrap")
	if strings.Contains(text, "hunter2") || !strings.Contains(text, "TOKEN=***") || !strings.Contains(text, "MODE=x") {
		t.Fatalf("sensitive values must be masked in output: %q", text)
	}
	var sawStderr bool
	for _, e := range evs {
		sawStderr = sawStderr || (e.Kind == api.EventOutput && e.Stream == api.StreamStderr)
	}
	if !sawStderr {
		t.Error("no stderr output")
	}
}

func TestBusyMachineAndCancel(t *testing.T) {
	f, mgr := newFake(t)
	ctx := context.Background()
	f.PutEnvironment(ctx, "shop", spec(t))
	f.SetStepDelay(10 * time.Second)
	op, err := f.Up(ctx, "shop", api.NewProvisioningRequest())
	if err != nil {
		t.Fatal(err)
	}
	var busy *operation.BusyError
	if _, err := f.Halt(ctx, "shop", api.StoppingRequest{Machines: []api.Name{"web"}, Parallel: true}); !errors.As(err, &busy) || busy.Holder != op.ID {
		t.Fatalf("got %v", err)
	}
	if m := machine(t, f, "web"); m.Operation != op.ID {
		t.Fatalf("machine view lacks the holding operation: %+v", m)
	}
	if _, err := mgr.Cancel(op.ID); err != nil {
		t.Fatal(err)
	}
	if got := wait(t, mgr, op, nil); got.Status != api.OpCancelled {
		t.Fatalf("%+v", got)
	}
	if m := machine(t, f, "web"); m.Operation != "" {
		t.Fatalf("%+v", m)
	}
}

func TestSequentialUpFollowsSpecOrder(t *testing.T) {
	f, mgr := newFake(t)
	ctx := context.Background()
	f.PutEnvironment(ctx, "shop", spec(t))
	req := api.NewProvisioningRequest()
	req.Parallel = false
	op, err := f.Up(ctx, "shop", req)
	wait(t, mgr, op, err)
	var order []string
	for _, e := range events(t, mgr, op.ID) {
		if e.Kind == api.EventStep && strings.HasPrefix(e.Message, "Creating machine") {
			order = append(order, string(e.Machine))
		}
	}
	if len(order) != 2 || order[0] != "web" || order[1] != "db" {
		t.Fatalf("%v", order)
	}
}

func TestOrphansAndSpecPending(t *testing.T) {
	f, mgr := newFake(t)
	ctx := context.Background()
	f.PutEnvironment(ctx, "shop", spec(t))
	op, err := f.Up(ctx, "shop", api.ProvisioningRequest{Provision: api.ProvisionNever, Parallel: true})
	wait(t, mgr, op, err)
	if machine(t, f, "web").SpecPending {
		t.Fatal("fresh machine has pending changes")
	}
	// Drop db from the spec, change web.
	env, _ := f.PutEnvironment(ctx, "shop", spec(t, func(s *api.EnvironmentSpec) {
		s.Machines = s.Machines[:1]
		s.Machines[0].CPUs = 4
	}))
	if len(env.Machines) != 2 || !env.Machines[1].Orphaned || env.Machines[1].Name != "db" || env.Machines[0].Orphaned {
		t.Fatalf("%+v", env.Machines)
	}
	if !env.Machines[0].SpecPending {
		t.Fatal("changed spec not reported as pending")
	}
	// Reload applies it.
	op, err = f.Reload(ctx, "shop", api.ProvisioningRequest{Machines: []api.Name{"web"}, Provision: api.ProvisionNever, Parallel: true})
	wait(t, mgr, op, err)
	if machine(t, f, "web").SpecPending {
		t.Fatal("still pending after reload")
	}
	// The orphan can be destroyed, and then disappears.
	op, err = f.Destroy(ctx, "shop", api.StoppingRequest{Machines: []api.Name{"db"}, Parallel: true})
	if got := wait(t, mgr, op, err); got.Status != api.OpSucceeded {
		t.Fatalf("%+v", got)
	}
	env, _ = f.GetEnvironment(ctx, "shop")
	if len(env.Machines) != 1 {
		t.Fatalf("%+v", env.Machines)
	}
	if err := f.DeleteEnvironment(ctx, "shop"); !isKind(err, engine.KindConflict) {
		t.Fatalf("deleting an environment with machines: %v", err)
	}
}

func TestSnapshots(t *testing.T) {
	f, mgr := newFake(t)
	ctx := context.Background()
	f.PutEnvironment(ctx, "shop", spec(t))
	if _, err := f.SaveSnapshot(ctx, "shop", "web", "s1", api.SnapshotSaveRequest{}); !isKind(err, engine.KindConflict) {
		t.Fatalf("snapshot of a machine that doesn't exist yet: %v", err)
	}
	op, err := f.Up(ctx, "shop", api.ProvisioningRequest{Machines: []api.Name{"web"}, Provision: api.ProvisionNever, Parallel: true})
	wait(t, mgr, op, err)

	op, err = f.SaveSnapshot(ctx, "shop", "web", "s1", api.SnapshotSaveRequest{})
	wait(t, mgr, op, err)
	snaps, _ := f.ListSnapshots(ctx, "shop", "web")
	if len(snaps) != 1 || snaps[0].Name != "s1" {
		t.Fatalf("%+v", snaps)
	}
	if _, err := f.SaveSnapshot(ctx, "shop", "web", "s1", api.SnapshotSaveRequest{}); !isKind(err, engine.KindConflict) {
		t.Fatalf("duplicate: %v", err)
	}
	op, err = f.SaveSnapshot(ctx, "shop", "web", "s1", api.SnapshotSaveRequest{Force: true})
	wait(t, mgr, op, err)
	op, err = f.SaveSnapshot(ctx, "shop", "web", "s2", api.SnapshotSaveRequest{})
	wait(t, mgr, op, err)
	if snaps, _ = f.ListSnapshots(ctx, "shop", "web"); len(snaps) != 2 || snaps[0].Name != "s1" {
		t.Fatalf("%+v", snaps)
	}
	op, err = f.RestoreSnapshot(ctx, "shop", "web", "s1", api.SnapshotRestoreRequest{Start: false, Provision: api.ProvisionAuto})
	wait(t, mgr, op, err)
	if machine(t, f, "web").State != api.StatePoweroff {
		t.Fatal("restore with start=false should leave the machine stopped")
	}
	op, err = f.RestoreSnapshot(ctx, "shop", "web", "s1", api.NewSnapshotRestoreRequest())
	wait(t, mgr, op, err)
	if machine(t, f, "web").State != api.StateRunning {
		t.Fatal("restore with start=true should start the machine")
	}
	if _, err := f.RestoreSnapshot(ctx, "shop", "web", "nope", api.NewSnapshotRestoreRequest()); !isKind(err, engine.KindNotFound) {
		t.Fatal(err)
	}
	op, err = f.DeleteSnapshot(ctx, "shop", "web", "s1")
	wait(t, mgr, op, err)
	if snaps, _ = f.ListSnapshots(ctx, "shop", "web"); len(snaps) != 1 {
		t.Fatalf("%+v", snaps)
	}
	if _, err := f.DeleteSnapshot(ctx, "shop", "web", "s1"); !isKind(err, engine.KindNotFound) {
		t.Fatal(err)
	}
	// Destroy takes the snapshots with it.
	op, err = f.Destroy(ctx, "shop", api.StoppingRequest{Machines: []api.Name{"web"}, Parallel: true})
	wait(t, mgr, op, err)
	if snaps, _ = f.ListSnapshots(ctx, "shop", "web"); len(snaps) != 0 {
		t.Fatalf("%+v", snaps)
	}
}

func TestBoxesPackageAndUpload(t *testing.T) {
	f, mgr := newFake(t)
	ctx := context.Background()
	f.PutEnvironment(ctx, "shop", spec(t))
	op, err := f.AddBox(ctx, api.BoxAdd{Name: "team/web", Type: api.MachineVM, Version: "1"})
	wait(t, mgr, op, err)
	boxes, _ := f.ListBoxes(ctx)
	if len(boxes) != 1 || boxes[0].Type != api.MachineVM {
		t.Fatalf("%+v", boxes)
	}
	evs := events(t, mgr, op.ID)
	var pcts []int
	for _, e := range evs {
		if e.Kind == api.EventProgress && e.Percent != nil {
			pcts = append(pcts, *e.Percent)
		}
	}
	if len(pcts) < 3 || pcts[len(pcts)-1] != 100 {
		t.Fatalf("progress: %v", pcts)
	}
	if _, err := f.AddBox(ctx, api.BoxAdd{Name: "team/web", Type: api.MachineVM, Version: "1"}); !isKind(err, engine.KindConflict) {
		t.Fatalf("duplicate box: %v", err)
	}
	op, err = f.AddBox(ctx, api.BoxAdd{Name: "team/web", Type: api.MachineVM, Version: "1", Force: true})
	wait(t, mgr, op, err)
	if boxes, _ = f.ListBoxes(ctx); len(boxes) != 1 {
		t.Fatalf("force should replace, got %+v", boxes)
	}
	op, err = f.RemoveBox(ctx, boxes[0].ID)
	wait(t, mgr, op, err)
	if boxes, _ = f.ListBoxes(ctx); len(boxes) != 0 {
		t.Fatalf("%+v", boxes)
	}
	if _, err := f.RemoveBox(ctx, "abcdef012345"); !isKind(err, engine.KindNotFound) {
		t.Fatal(err)
	}

	up := api.UploadRequest{Upload: api.UploadID(strings.Repeat("a", 64)), Destination: "/tmp/x"}
	if _, err := f.Upload(ctx, "shop", "web", up); !isKind(err, engine.KindConflict) {
		t.Fatalf("upload to a machine that isn't running: %v", err)
	}
	if _, err := f.Package(ctx, "shop", "web", api.PackageRequest{Box: "mine"}); !isKind(err, engine.KindConflict) {
		t.Fatalf("package of a machine that isn't halted: %v", err)
	}
	op, err = f.Up(ctx, "shop", api.ProvisioningRequest{Machines: []api.Name{"web"}, Provision: api.ProvisionNever, Parallel: true})
	wait(t, mgr, op, err)
	op, err = f.Upload(ctx, "shop", "web", up)
	if got := wait(t, mgr, op, err); got.Status != api.OpSucceeded {
		t.Fatalf("%+v", got)
	}
	op, err = f.Halt(ctx, "shop", api.StoppingRequest{Parallel: true})
	wait(t, mgr, op, err)
	op, err = f.Package(ctx, "shop", "web", api.PackageRequest{Box: "mine"})
	if got := wait(t, mgr, op, err); got.Status != api.OpSucceeded {
		t.Fatalf("%+v", got)
	}
	boxes, _ = f.ListBoxes(ctx)
	found := false
	for _, b := range boxes {
		found = found || b.Name == "mine"
	}
	if !found {
		t.Fatalf("packaged box missing: %+v", boxes)
	}
}

func TestWatchStateSeesChanges(t *testing.T) {
	f, mgr := newFake(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	f.PutEnvironment(ctx, "shop", spec(t))
	s, err := f.WatchState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	first, err := s.Next(ctx)
	if err != nil || first.Kind != api.StateKindSnapshot || len(first.Environments) != 1 || first.Server == nil || !first.Server.Host.IncusReady {
		t.Fatalf("%+v %v", first, err)
	}
	op, err := f.Up(ctx, "shop", api.ProvisioningRequest{Machines: []api.Name{"web"}, Provision: api.ProvisionNever, Parallel: true})
	if err != nil {
		t.Fatal(err)
	}
	// Fold the events: the last environment event must show the machine up,
	// and the operation must be reported as started and finished.
	var sawStart, sawDone, running bool
	for !(sawDone && running) {
		ev, err := s.Next(ctx)
		if err != nil {
			t.Fatalf("%v (start %v done %v running %v)", err, sawStart, sawDone, running)
		}
		switch ev.Kind {
		case api.StateKindOperation:
			if ev.Operation.ID == op.ID {
				sawStart = sawStart || ev.Operation.Status == api.OpRunning
				sawDone = sawDone || ev.Operation.Status == api.OpSucceeded
			}
		case api.StateKindEnvironment:
			if ev.Environment.Machines[0].State == api.StateRunning {
				running = true
			}
		}
	}
	wait(t, mgr, op, nil)
	op2, _ := f.Halt(ctx, "shop", api.StoppingRequest{Parallel: true})
	wait(t, mgr, op2, nil)
	if err := f.DeleteEnvironment(ctx, "shop"); err == nil {
		t.Fatal("machines still exist")
	}
	op3, _ := f.Destroy(ctx, "shop", api.StoppingRequest{Parallel: true})
	wait(t, mgr, op3, nil)
	f.DeleteEnvironment(ctx, "shop")
	for {
		ev, err := s.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if ev.Kind == api.StateKindEnvironmentRemoved && ev.Name == "shop" {
			break
		}
	}
}

type pipeStream struct {
	r *io.PipeReader
	w io.Writer
}

func (p pipeStream) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p pipeStream) Write(b []byte) (int, error) { return p.w.Write(b) }

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func TestTerminal(t *testing.T) {
	f, _ := newFake(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	in, inW := io.Pipe()
	out := &syncBuf{}
	resize := make(chan api.TerminalSize, 1)
	type result struct {
		code int
		err  error
	}
	done := make(chan result, 1)
	go func() {
		c, err := f.Terminal(ctx, "shop", "web", api.TerminalSize{Cols: 80, Rows: 24}, pipeStream{in, out}, resize)
		done <- result{c, err}
	}()
	waitFor := func(want string) {
		t.Helper()
		for range 2000 {
			if strings.Contains(out.String(), want) {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatalf("output %q lacks %q", out.String(), want)
	}
	waitFor("fake terminal for shop/web (80x24)")
	inW.Write([]byte("ls\r"))
	waitFor("ls\r\n$ ")
	resize <- api.TerminalSize{Cols: 100, Rows: 30}
	waitFor("[resized to 100x30]")
	inW.Write([]byte("exit\r"))
	r := <-done
	if r.err != nil || r.code != 0 {
		t.Fatalf("%+v", r)
	}
	if rs := f.Resizes("shop", "web"); len(rs) != 2 || rs[1].Cols != 100 {
		t.Fatalf("%+v", rs)
	}

	// The client going away ends the shell without error.
	in2, in2W := io.Pipe()
	done2 := make(chan result, 1)
	go func() {
		c, err := f.Terminal(ctx, "shop", "web", api.TerminalSize{Cols: 1, Rows: 1}, pipeStream{in2, &syncBuf{}}, nil)
		done2 <- result{c, err}
	}()
	in2W.Close()
	if r := <-done2; r.err != nil {
		t.Fatalf("%+v", r)
	}
	// Cancelling the context ends it too.
	in3, _ := io.Pipe()
	ctx3, cancel3 := context.WithCancel(ctx)
	done3 := make(chan result, 1)
	go func() {
		c, err := f.Terminal(ctx3, "shop", "web", api.TerminalSize{Cols: 1, Rows: 1}, pipeStream{in3, &syncBuf{}}, nil)
		done3 <- result{c, err}
	}()
	cancel3()
	if r := <-done3; !errors.Is(r.err, context.Canceled) {
		t.Fatalf("%+v", r)
	}
}

func TestServer(t *testing.T) {
	f, _ := newFake(t)
	s, err := f.Server(context.Background())
	if err != nil || s.APIVersion != "1.0" || !s.Host.IncusReady || s.Host.CPUs < 1 {
		t.Fatalf("%+v %v", s, err)
	}
}

func TestEnvironmentSnapshots(t *testing.T) {
	f, mgr := newFake(t)
	ctx := context.Background()
	done := func(op api.Operation, err error) api.Operation { return wait(t, mgr, op, err) }
	if _, err := f.PutEnvironment(ctx, "shop", spec(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.SaveEnvironmentSnapshot(ctx, "shop", "s1", api.NewEnvSnapshotSaveRequest()); !isKind(err, engine.KindConflict) {
		t.Fatalf("with no machine created: %v", err)
	}
	up := api.NewProvisioningRequest()
	up.Provision = api.ProvisionNever
	up.Machines = []api.Name{"web"}
	if op := done(f.Up(ctx, "shop", up)); op.Status != api.OpSucceeded {
		t.Fatalf("%+v", op)
	}
	// Only web exists: db is left out, and the snapshot is complete.
	if op := done(f.SaveEnvironmentSnapshot(ctx, "shop", "s1", api.NewEnvSnapshotSaveRequest())); op.Status != api.OpSucceeded || len(op.Machines) != 1 {
		t.Fatalf("%+v", op)
	}
	list, err := f.ListEnvironmentSnapshots(ctx, "shop")
	if err != nil || len(list) != 1 || !list[0].Complete || len(list[0].Machines) != 1 {
		t.Fatalf("%+v %v", list, err)
	}
	if _, err := f.SaveEnvironmentSnapshot(ctx, "shop", "s1", api.NewEnvSnapshotSaveRequest()); !isKind(err, engine.KindConflict) {
		t.Fatalf("duplicate: %v", err)
	}
	req := api.NewEnvSnapshotSaveRequest()
	req.Machines = []api.Name{"web", "db"}
	if _, err := f.SaveEnvironmentSnapshot(ctx, "shop", "s2", req); !isKind(err, engine.KindConflict) {
		t.Fatalf("a machine that doesn't exist: %v", err)
	}
	if _, err := f.RestoreEnvironmentSnapshot(ctx, "shop", "nope", api.NewEnvSnapshotRestoreRequest()); !isKind(err, engine.KindConflict) {
		t.Fatalf("restore of a snapshot nobody has: %v", err)
	}
	if op := done(f.RestoreEnvironmentSnapshot(ctx, "shop", "s1", api.NewEnvSnapshotRestoreRequest())); op.Status != api.OpSucceeded {
		t.Fatalf("%+v", op)
	}
	if op := done(f.DeleteEnvironmentSnapshot(ctx, "shop", "s1")); op.Status != api.OpSucceeded {
		t.Fatalf("%+v", op)
	}
	if _, err := f.DeleteEnvironmentSnapshot(ctx, "shop", "s1"); !isKind(err, engine.KindNotFound) {
		t.Fatalf("second delete: %v", err)
	}
	if _, err := f.SaveEnvironmentSnapshot(ctx, "shop", api.SnapshotTempPrefix+"a", api.NewEnvSnapshotSaveRequest()); !isKind(err, engine.KindInvalid) {
		t.Fatalf("reserved: %v", err)
	}
}

func TestFakeShellExitStatus(t *testing.T) {
	for line, want := range map[string]int{"exit": 0, "exit 5": 5, "exit  7 ": 7} {
		got, ok := exitLine(line)
		if !ok || got != want {
			t.Errorf("%q: %d %v", line, got, ok)
		}
	}
	for _, line := range []string{"exiting", "exit x", "echo exit"} {
		if _, ok := exitLine(line); ok {
			t.Errorf("%q is not an exit", line)
		}
	}
}

// A machine that came up seconds ago has figures in the minute it is in, which is not over: the day by the minute has them, at
// whatever second of the minute it is (the real store gives the step that is not over, with what there is of it).
func TestAMachineThatCameUpSecondsAgoHasFiguresInTheDayByTheMinute(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "s"))
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := operation.Open(operation.Options{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	for _, second := range []int{0, 3, 29, 31, 58} {
		var clock atomic.Int64
		clock.Store(time.Date(2026, 12, 17, 10, 0, second, 0, time.UTC).Unix())
		now := func() time.Time { return time.Unix(clock.Load(), 0).UTC() }
		f := New(Options{Operations: mgr, Now: now})
		ctx := context.Background()
		name := api.Name("shop")
		f.PutEnvironment(ctx, "shop", spec(t))
		op, err := f.Up(ctx, "shop", api.ProvisioningRequest{Machines: []api.Name{"web"}, Provision: api.ProvisionNever})
		wait(t, mgr, op, err)
		clock.Add(20) // some seconds later: the machine is younger than half a minute
		got, err := f.MachineMetrics(ctx, string(name), "web", engine.MetricsQuery{Since: now().Add(-24*time.Hour + 2*time.Minute), Step: 60})
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Series) == 0 {
			t.Fatalf("second %d: no series", second)
		}
		for _, s := range got.Series {
			if n := len(s.Values); n == 0 || !s.Values[n-1].Has() {
				t.Errorf("second %d: %s has no figure for the minute the machine came up in (last step %v)", second, s.Name, got.Times[len(got.Times)-1])
			}
		}
	}
}

// The fake tells what it is asked to tell that a machine was destroyed, as the real engine does, for a machine that was made and for one that
// was not (the daemon's services forget a destroyed machine's state: internal/service).
func TestFakeTellsThatAMachineIsGone(t *testing.T) {
	f, mgr := newFake(t)
	ctx := context.Background()
	var mu sync.Mutex
	var told []string
	f.SetMachineGone(func(env, machine string) {
		mu.Lock()
		told = append(told, env+"/"+machine)
		mu.Unlock()
	})
	f.PutEnvironment(ctx, "shop", spec(t))
	one := []api.Name{"web"}
	do := func(op api.Operation, err error) api.Operation { return wait(t, mgr, op, err) }
	do(f.Up(ctx, "shop", api.ProvisioningRequest{Machines: one, Provision: api.ProvisionNever, Parallel: true}))
	do(f.Destroy(ctx, "shop", api.StoppingRequest{Machines: one, Parallel: true}))
	do(f.Destroy(ctx, "shop", api.StoppingRequest{Machines: []api.Name{"db"}, Parallel: true})) // never made
	mu.Lock()
	defer mu.Unlock()
	if len(told) != 2 || told[0] != "shop/web" || told[1] != "shop/db" {
		t.Fatalf("told %v", told)
	}
}

// An ask for Funnel is held for a person and changes nothing about the machine, as in the real engine (machine.SpecHash leaves it out):
// the fake must not call the machine out of date for it.
func TestSameSpecIgnoresWhatTheVagrantfileAsksOfTheTailnet(t *testing.T) {
	a := &api.MachineSpec{Name: "web", Box: "x"}
	b := &api.MachineSpec{Name: "web", Box: "x", Tailnet: &api.TailnetSpec{Funnel: []api.TailnetFunnelSpec{{PublicPort: 443, MachinePort: 8080}}}}
	if !sameSpec(a, b) {
		t.Error("an ask for Funnel made the machine out of date")
	}
	b.CPUs = 4
	if sameSpec(a, b) {
		t.Error("a change that is not an ask went unseen")
	}
}
