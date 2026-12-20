package incusengine

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/box"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/operation"
	"github.com/moriyoshi/wei/internal/state"
)

// addedBox adds a box from the image server and returns it as listed.
func (r *rig) addedBox(name string, typ api.MachineType) api.Box {
	r.t.Helper()
	ctx := context.Background()
	r.ok(r.eng.AddBox(ctx, api.BoxAdd{Name: api.BoxName(name), Type: typ}))
	boxes, err := r.eng.ListBoxes(ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, b := range boxes {
		if string(b.Name) == name && b.Type == typ {
			return b
		}
	}
	r.t.Fatalf("box %s (%s) is not listed: %+v", name, typ, boxes)
	return api.Box{}
}

func launchReq(name string, ports ...api.ForwardedPort) api.BoxLaunch {
	return api.BoxLaunch{Name: api.Name(name), ForwardedPorts: ports}
}

func (r *rig) envExists(env string) bool {
	_, err := r.eng.GetEnvironment(context.Background(), env)
	return err == nil
}

func TestLaunchCreatesAndStartsAnEnvironment(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	b := r.addedBox("images:debian/13/cloud", api.MachineContainer)

	fp := api.NewForwardedPort(80, 18080)
	op := r.ok(r.eng.LaunchBox(ctx, b.ID, api.BoxLaunch{Name: "scratch", CPUs: 2, MemoryMiB: 512, ForwardedPorts: []api.ForwardedPort{fp}}))
	if op.Action != api.ActionUp || op.Environment != "scratch" || len(op.Machines) != 1 || op.Machines[0] != "scratch" {
		t.Fatalf("%+v", op)
	}
	env, err := r.eng.GetEnvironment(ctx, "scratch")
	if err != nil {
		t.Fatal(err)
	}
	if env.LaunchedFrom != b.Name || env.ProjectPath != "" {
		t.Fatalf("%+v", env)
	}
	m := env.Machines[0]
	if m.State != api.StateRunning || m.Type != b.Type || m.Box != b.Name || m.Name != "scratch" {
		t.Fatalf("%+v", m)
	}
	if len(m.Ports) != 1 || m.Ports[0].Guest != 80 || m.Ports[0].Host != 18080 {
		t.Fatalf("ports %+v", m.Ports)
	}
	inst, _ := r.inc.Instance(m.Instance)
	if inst.Config["limits.cpu"] != "2" || inst.Config["limits.memory"] != "512MiB" {
		t.Fatalf("limits: %v", inst.Config)
	}

	spec, err := r.eng.GetEnvironmentSpec(ctx, "scratch")
	if err != nil {
		t.Fatal(err)
	}
	// Without a project there is no owner to speak of; it must not be root.
	if spec.ProjectPath != "" || spec.Owner != api.DefaultOwner || len(spec.Machines[0].SyncedFolders) != 0 {
		t.Fatalf("%+v", spec)
	}
	if m.Operation != "" {
		t.Fatalf("machine still held by %s", m.Operation)
	}
}

func TestLaunchMatchesBoxesByNameAndType(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	// One name, two boxes: the container image and the VM image.
	c := r.addedBox("images:debian/13/cloud", api.MachineContainer)
	v := r.addedBox("images:debian/13/cloud", api.MachineVM)
	if c.ID == v.ID {
		t.Fatalf("the two boxes share an ID: %+v %+v", c, v)
	}
	r.ok(r.eng.LaunchBox(ctx, c.ID, launchReq("box-c")))
	r.ok(r.eng.LaunchBox(ctx, v.ID, launchReq("box-v")))

	boxes, _ := r.eng.ListBoxes(ctx)
	envs, _ := r.eng.ListEnvironments(ctx)
	matched := map[string]string{}
	for _, e := range envs {
		for _, m := range e.Machines {
			n := 0
			for _, b := range boxes {
				if b.Name == m.Box && b.Type == m.Type {
					n++
					matched[string(e.Name)] = b.ID
				}
			}
			if n != 1 {
				t.Fatalf("%s/%s (%s, %s) matches %d boxes", e.Name, m.Name, m.Box, m.Type, n)
			}
		}
	}
	if matched["box-c"] != c.ID || matched["box-v"] != v.ID {
		t.Fatalf("%v", matched)
	}
	if inst, _ := r.inc.Instance(r.machine("box-v", "box-v").Instance); inst.Type != "virtual-machine" {
		t.Fatalf("the VM box made a %s", inst.Type)
	}
}

func TestLaunchFromABoxWithAVersion(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.ok(r.eng.AddBox(ctx, api.BoxAdd{Name: "images:debian/13/cloud", Version: "20260101"}))
	boxes, _ := r.eng.ListBoxes(ctx)
	if len(boxes) != 1 || boxes[0].Version != "20260101" {
		t.Fatalf("%+v", boxes)
	}
	r.ok(r.eng.LaunchBox(ctx, boxes[0].ID, launchReq("scratch")))
	spec, _ := r.eng.GetEnvironmentSpec(ctx, "scratch")
	if spec.Machines[0].BoxVersion != "20260101" {
		t.Fatalf("%+v", spec.Machines[0])
	}
}

func TestLaunchRefusalsLeaveNothingBehind(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	b := r.addedBox("images:debian/13/cloud", api.MachineContainer)

	reserved := api.NewForwardedPort(80, 8443) // Incus's own port in this rig
	for name, tc := range map[string]struct {
		id   string
		req  api.BoxLaunch
		kind engine.ErrorKind
	}{
		"unknown box":   {strings.Repeat("a", 12), launchReq("ghost"), engine.KindNotFound},
		"reserved port": {b.ID, launchReq("ghost", reserved), engine.KindInvalid},
	} {
		_, err := r.eng.LaunchBox(ctx, tc.id, tc.req)
		var ee *engine.Error
		if !errors.As(err, &ee) || ee.Kind != tc.kind {
			t.Fatalf("%s: %v", name, err)
		}
		if r.envExists("ghost") {
			t.Fatalf("%s: an environment was left behind", name)
		}
	}
	_, err := r.eng.LaunchBox(ctx, b.ID, launchReq("ghost", reserved))
	var ee *engine.Error
	if errors.As(err, &ee) && (len(ee.Fields) != 1 || ee.Fields[0].Pointer != "/forwarded_ports/0/host") {
		t.Fatalf("fields %+v", ee.Fields)
	}
	if specs, _ := r.st.ListSpecs(); len(specs) != 0 {
		t.Fatalf("specs: %+v", specs)
	}

	// An Incus that is down is a refusal too.
	r.inc.SetDown("maintenance")
	until(t, "the engine to notice", func() bool { return r.eng.requireReady() != nil })
	if _, err := r.eng.LaunchBox(ctx, b.ID, launchReq("ghost")); err == nil {
		t.Fatal("launched while Incus is down")
	}
	if r.envExists("ghost") {
		t.Fatal("an environment was left behind")
	}
}

func TestLaunchNameTaken(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	b := r.addedBox("images:debian/13/cloud", api.MachineContainer)

	r.put("project", machineSpec("web"))
	_, err := r.eng.LaunchBox(ctx, b.ID, launchReq("project"))
	var ee *engine.Error
	if !errors.As(err, &ee) || ee.Kind != engine.KindConflict {
		t.Fatalf("over an ordinary environment: %v", err)
	}
	if spec, _ := r.eng.GetEnvironmentSpec(ctx, "project"); spec.ProjectPath != "/home/u/proj" {
		t.Fatalf("the existing environment was touched: %+v", spec)
	}

	r.ok(r.eng.LaunchBox(ctx, b.ID, launchReq("scratch")))
	if _, err := r.eng.LaunchBox(ctx, b.ID, launchReq("scratch")); !errors.As(err, &ee) || ee.Kind != engine.KindConflict {
		t.Fatalf("second launch: %v", err)
	}
}

func TestSimultaneousLaunchesOfOneNameGiveOne409(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	b := r.addedBox("images:debian/13/cloud", api.MachineContainer)
	const n = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	var ops []api.Operation
	conflicts := 0
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			op, err := r.eng.LaunchBox(ctx, b.ID, launchReq("scratch"))
			mu.Lock()
			defer mu.Unlock()
			var ee *engine.Error
			switch {
			case err == nil:
				ops = append(ops, op)
			case errors.As(err, &ee) && ee.Kind == engine.KindConflict:
				conflicts++
			default:
				t.Errorf("unexpected: %v", err)
			}
		}()
	}
	wg.Wait()
	if len(ops) != 1 || conflicts != n-1 {
		t.Fatalf("%d launches won and %d were refused", len(ops), conflicts)
	}
	r.ok(ops[0], nil)
	if ups := r.inc.CallCount("CreateInstance"); ups != 1 {
		t.Fatalf("%d instances created", ups)
	}
}

func TestDestroyForgetsALaunchedEnvironment(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	b := r.addedBox("images:debian/13/cloud", api.MachineContainer)
	r.ok(r.eng.LaunchBox(ctx, b.ID, launchReq("scratch")))
	inst := r.machine("scratch", "scratch").Instance
	keyDir := r.eng.keyPath(inst)
	if _, err := os.Stat(keyDir); err != nil {
		t.Fatalf("no SSH key to forget: %v", err)
	}

	sub, err := r.eng.WatchState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	if ev, _ := sub.Next(ctx); ev.Kind != api.StateKindSnapshot || len(ev.Environments) != 1 {
		t.Fatalf("%+v", ev)
	}

	op := r.ok(r.eng.Destroy(ctx, "scratch", api.StoppingRequest{Parallel: true}))
	if r.envExists("scratch") {
		t.Fatal("the environment survived its machine")
	}
	if _, err := r.st.GetSpec("scratch"); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("spec: %v", err)
	}
	if _, ok := r.inc.Instance(inst); ok {
		t.Fatal("the instance is still in Incus")
	}
	if _, err := os.Stat(keyDir); !os.IsNotExist(err) {
		t.Fatalf("the SSH key stayed: %v", err)
	}
	// The log stays: it is the only record of what happened.
	got, err := r.ops.Get(op.ID)
	if err != nil || got.Status != api.OpSucceeded || got.Environment != "scratch" {
		t.Fatalf("%+v %v", got, err)
	}
	if steps := r.steps(op.ID); !strings.Contains(steps, "Forgot the environment") {
		t.Fatalf("steps:\n%s", steps)
	}
	// The web UI hears of it.
	tctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		ev, err := sub.Next(tctx)
		if err != nil {
			t.Fatalf("no environment_removed event: %v", err)
		}
		if ev.Kind == api.StateKindEnvironmentRemoved {
			if ev.Name != "scratch" {
				t.Fatalf("%+v", ev)
			}
			break
		}
	}
	// And the name is free.
	r.ok(r.eng.LaunchBox(ctx, b.ID, launchReq("scratch")))
}

// A launched environment that has a plugin on, or a plugin's data (KeepsLaunched), is not forgotten with its last machine: it stays with no
// machine created, until a person removes it (the plugin's data is deleted only with the environment). One with nothing of the kind is
// forgotten as before. Without the check the environment, and with it the way to remove the plugin's data, was gone.
func TestLaunchedEnvironmentWithAPluginIsKeptWhenItsLastMachineIsDestroyed(t *testing.T) {
	var kept atomic.Bool
	r := newRig(t, func(o *Options) { o.KeepsLaunched = func(env string) bool { return kept.Load() && env == "scratch" } })
	ctx := context.Background()
	b := r.addedBox("images:debian/13/cloud", api.MachineContainer)

	kept.Store(true)
	r.ok(r.eng.LaunchBox(ctx, b.ID, launchReq("scratch")))
	op := r.ok(r.eng.Destroy(ctx, "scratch", api.StoppingRequest{Parallel: true}))
	if !r.envExists("scratch") {
		t.Fatal("the environment was forgotten although a plugin of it is on")
	}
	if m := r.machine("scratch", "scratch"); m.State != api.StateNotCreated {
		t.Fatalf("%+v", m)
	}
	env, err := r.eng.GetEnvironment(ctx, "scratch")
	if err != nil || env.LaunchedFrom == "" {
		t.Fatalf("the kept environment lost its source: %+v %v", env, err)
	}
	steps := r.steps(op.ID)
	if strings.Contains(steps, "Forgot") || !strings.Contains(steps, "Kept the environment scratch") {
		t.Fatalf("steps:\n%s", steps)
	}
	// The machine can be made again in it, and destroyed again: it is kept again.
	r.ok(r.eng.Up(ctx, "scratch", upReq()))
	if m := r.machine("scratch", "scratch"); m.State != api.StateRunning {
		t.Fatalf("%+v", m)
	}
	r.ok(r.eng.Destroy(ctx, "scratch", api.StoppingRequest{Parallel: true}))
	if !r.envExists("scratch") {
		t.Fatal("the environment was forgotten the second time")
	}
	// Removing it is what deletes it, and then the name is free for a launch.
	if err := r.eng.DeleteEnvironment(ctx, "scratch"); err != nil {
		t.Fatal(err)
	}
	if r.envExists("scratch") {
		t.Fatal("the environment survived its removal")
	}
	kept.Store(false)
	r.ok(r.eng.LaunchBox(ctx, b.ID, launchReq("scratch")))

	// An environment with no plugin is forgotten with its last machine.
	r.ok(r.eng.Destroy(ctx, "scratch", api.StoppingRequest{Parallel: true}))
	if r.envExists("scratch") {
		t.Fatal("an environment without a plugin survived its last machine")
	}
}

func TestFailedDestroyForgetsNothing(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	b := r.addedBox("images:debian/13/cloud", api.MachineContainer)
	r.ok(r.eng.LaunchBox(ctx, b.ID, launchReq("scratch")))
	inst := r.machine("scratch", "scratch").Instance

	r.inc.FailNext("DeleteInstance", inst, errors.New("storage error"), 1)
	op := r.wait(r.eng.Destroy(ctx, "scratch", api.StoppingRequest{Parallel: true}))
	if op.Status != api.OpFailed {
		t.Fatalf("%+v", op)
	}
	if !r.envExists("scratch") {
		t.Fatal("the environment was forgotten although its machine wasn't destroyed")
	}
	if _, ok := r.inc.Instance(inst); !ok {
		t.Fatal("the instance is gone")
	}
	// Try again.
	r.ok(r.eng.Destroy(ctx, "scratch", api.StoppingRequest{Parallel: true}))
	if r.envExists("scratch") {
		t.Fatal("still there after a good destroy")
	}
}

func TestFailedFirstUpKeepsTheEnvironment(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	b := r.addedBox("images:debian/13/cloud", api.MachineContainer)
	r.inc.FailNext("CreateInstance", "", errors.New("no space"), 1)
	op := r.wait(r.eng.LaunchBox(ctx, b.ID, launchReq("scratch")))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "no space") {
		t.Fatalf("%+v", op)
	}
	env, err := r.eng.GetEnvironment(ctx, "scratch")
	if err != nil || env.LaunchedFrom == "" || env.Machines[0].State != api.StateNotCreated {
		t.Fatalf("%+v %v", env, err)
	}
	// The log is readable and `up` can be repeated.
	if got, err := r.ops.Get(op.ID); err != nil || got.Status != api.OpFailed {
		t.Fatalf("%+v %v", got, err)
	}
	r.ok(r.eng.Up(ctx, "scratch", upReq()))
	if m := r.machine("scratch", "scratch"); m.State != api.StateRunning {
		t.Fatalf("%+v", m)
	}
}

func TestDestroyOfAMachineThatNeverStartedForgetsToo(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	b := r.addedBox("images:debian/13/cloud", api.MachineContainer)
	r.inc.FailNext("CreateInstance", "", errors.New("no space"), 1)
	r.wait(r.eng.LaunchBox(ctx, b.ID, launchReq("scratch")))
	r.ok(r.eng.Destroy(ctx, "scratch", api.StoppingRequest{}))
	if r.envExists("scratch") {
		t.Fatal("a launched environment with no machine survived `destroy`")
	}
}

func TestPutMakesALaunchedEnvironmentOrdinary(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	b := r.addedBox("images:debian/13/cloud", api.MachineContainer)
	r.ok(r.eng.LaunchBox(ctx, b.ID, launchReq("scratch")))

	spec, _ := r.eng.GetEnvironmentSpec(ctx, "scratch")
	spec.Machines[0].CPUs = 1
	env, err := r.eng.PutEnvironment(ctx, "scratch", spec)
	if err != nil || env.LaunchedFrom != "" {
		t.Fatalf("%+v %v", env, err)
	}
	r.ok(r.eng.Destroy(ctx, "scratch", api.StoppingRequest{Parallel: true}))
	if !r.envExists("scratch") {
		t.Fatal("an ordinary environment was forgotten by destroy")
	}
	if err := r.eng.DeleteEnvironment(ctx, "scratch"); err != nil {
		t.Fatal(err)
	}
}

// The daemon died after storing the spec and before starting the operation.
func TestEnvironmentLeftByACrashedLaunchIsUsableAndRemovable(t *testing.T) {
	for _, mode := range []string{"up", "delete"} {
		t.Run(mode, func(t *testing.T) {
			r := newRig(t)
			ctx := context.Background()
			b := r.addedBox("images:debian/13/cloud", api.MachineContainer)
			spec := launchReq("scratch").LaunchSpec(b)
			if _, err := r.st.CreateSpec("scratch", spec, b.Name, b.ID, time.Now()); err != nil {
				t.Fatal(err)
			}
			r.restart()
			env, err := r.eng.GetEnvironment(ctx, "scratch")
			if err != nil || env.LaunchedFrom != b.Name || env.Machines[0].State != api.StateNotCreated {
				t.Fatalf("%+v %v", env, err)
			}
			if mode == "delete" {
				if err := r.eng.DeleteEnvironment(ctx, "scratch"); err != nil {
					t.Fatal(err)
				}
				if r.envExists("scratch") {
					t.Fatal("still there")
				}
				return
			}
			r.ok(r.eng.Up(ctx, "scratch", upReq()))
			if m := r.machine("scratch", "scratch"); m.State != api.StateRunning {
				t.Fatalf("%+v", m)
			}
			r.ok(r.eng.Destroy(ctx, "scratch", api.StoppingRequest{}))
			if r.envExists("scratch") {
				t.Fatal("not forgotten")
			}
		})
	}
}

// A destroy the daemon's restart interrupted is resumed, and forgets as well.
func TestResumedDestroyForgetsALaunchedEnvironment(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	b := r.addedBox("images:debian/13/cloud", api.MachineContainer)
	r.ok(r.eng.LaunchBox(ctx, b.ID, launchReq("scratch")))
	id := r.plantRunningAs(api.ActionDestroy, "scratch", []string{"scratch"}, api.StoppingRequest{Parallel: true}, true, func(string) {})
	op := r.waitID(id)
	if op.Status != api.OpSucceeded {
		t.Fatalf("%+v", op)
	}
	if r.envExists("scratch") {
		t.Fatal("not forgotten")
	}
}

func TestLaunchedVMCanBeLaunchedAndForgotten(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	b := r.addedBox("images:debian/13/cloud", api.MachineVM)
	r.inc.SetVMBootDelay(20 * time.Millisecond)
	r.ok(r.eng.LaunchBox(ctx, b.ID, launchReq("vmscratch")))
	m := r.machine("vmscratch", "vmscratch")
	if m.Type != api.MachineVM || m.State != api.StateRunning {
		t.Fatalf("%+v", m)
	}
	r.ok(r.eng.Destroy(ctx, "vmscratch", api.StoppingRequest{Parallel: true}))
	if r.envExists("vmscratch") {
		t.Fatal("not forgotten")
	}
}

// baseImage is the fingerprint an instance was created from, as Incus records it.
func (r *rig) baseImage(env string) string {
	r.t.Helper()
	inst, ok := r.inc.Instance(r.machine(env, env).Instance)
	if !ok {
		r.t.Fatalf("no instance for %s", env)
	}
	return inst.Config["volatile.base_image"]
}

// fullFingerprint is the image a box's alias points at.
func (r *rig) fullFingerprint(b api.Box) string {
	r.t.Helper()
	imgs, err := r.inc.ListImages(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	for _, i := range imgs {
		if strings.HasPrefix(i.Fingerprint, b.ID) {
			return i.Fingerprint
		}
	}
	r.t.Fatalf("no image for box %s", b.ID)
	return ""
}

// A box named after an image server stands for the image it had when it was
// added; the server publishing a newer one, or being out of reach, changes
// nothing about what a launch creates.
func TestLaunchUsesTheImageOfTheBoxThatWasClicked(t *testing.T) {
	for name, offline := range map[string]bool{"newer image on the server": false, "server unreachable": true} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			ctx := context.Background()
			b := r.addedBox("images:debian/13/cloud", api.MachineContainer)
			shown := r.fullFingerprint(b)
			if offline {
				r.inc.SetRemoteDown(true)
			} else {
				r.inc.SetRemoteImage(box.Remotes["images"].URL, "debian/13/cloud", "container", strings.Repeat("f", 64))
			}
			r.ok(r.eng.LaunchBox(ctx, b.ID, launchReq("scratch")))
			if got := r.baseImage("scratch"); got != shown {
				t.Fatalf("the machine was made from %s, the box shows %s", got, shown)
			}
			if m := r.machine("scratch", "scratch"); m.Box != b.Name || m.Type != b.Type || m.State != api.StateRunning {
				t.Fatalf("%+v", m)
			}
		})
	}
}

// What the user's distro has: the image was in Incus before the box was added,
// so the box only names it. It is still the image that is used.
func TestLaunchUsesAnImageThatWasAlreadyInIncus(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	remote := box.Remotes["images"].URL
	fp, err := r.inc.RemoteFingerprint(ctx, incus.ImageRef{Server: remote, Alias: "debian/13/cloud", Type: "container"})
	if err != nil {
		t.Fatal(err)
	}
	r.inc.SeedImage(fp, "", "container", map[string]string{"description": "the user's own"})
	b := r.addedBox("images:debian/13/cloud", api.MachineContainer)
	if img, _ := r.inc.GetImage(ctx, fp); img.Properties[box.PropManaged] == "true" {
		t.Fatal("the image was not the user's own")
	}
	r.inc.SetRemoteImage(remote, "debian/13/cloud", "container", strings.Repeat("e", 64))
	r.inc.SetRemoteDown(true)
	r.ok(r.eng.LaunchBox(ctx, b.ID, launchReq("scratch")))
	if got := r.baseImage("scratch"); got != fp {
		t.Fatalf("made from %s, want the user's image %s", got, fp)
	}
}

// An ordinary machine of that box name still follows the name: the box's id
// pins launches only.
func TestOrdinaryEnvironmentStillResolvesTheBoxName(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.addedBox("images:debian/13/cloud", api.MachineContainer)
	newer := strings.Repeat("d", 64)
	r.inc.SetRemoteImage(box.Remotes["images"].URL, "debian/13/cloud", "container", newer)
	r.put("ordinary", machineSpec("m"))
	r.ok(r.eng.Up(ctx, "ordinary", upReq()))
	if got := r.baseImage2("ordinary", "m"); got != newer {
		t.Fatalf("base image %q, machine %+v", got, r.machine("ordinary", "m"))
	}
}

func (r *rig) baseImage2(env, name string) string {
	inst, _ := r.inc.Instance(r.machine(env, name).Instance)
	return inst.Config["volatile.base_image"]
}

// A launched machine whose first start failed, and whose box is gone when `up`
// is repeated: a clear error naming the box, not another image.
func TestRepeatedUpAfterTheBoxWasRemoved(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	b := r.addedBox("images:debian/13/cloud", api.MachineContainer)
	r.inc.FailNext("CreateInstance", "", errors.New("no space"), 1)
	if op := r.wait(r.eng.LaunchBox(ctx, b.ID, launchReq("scratch"))); op.Status != api.OpFailed {
		t.Fatalf("%+v", op)
	}
	r.ok(r.eng.RemoveBox(ctx, b.ID))

	op := r.wait(r.eng.Up(ctx, "scratch", upReq()))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, string(b.Name)) || !strings.Contains(op.Error, "removed") {
		t.Fatalf("%+v", op)
	}
	if m := r.machine("scratch", "scratch"); m.State != api.StateNotCreated {
		t.Fatalf("a machine was made without the box: %+v", m)
	}
	if !r.envExists("scratch") {
		t.Fatal("the environment was forgotten")
	}

	// The box added again is the same image, so the same id: up works.
	b2 := r.addedBox("images:debian/13/cloud", api.MachineContainer)
	if b2.ID != b.ID {
		t.Fatalf("ids differ: %s %s", b.ID, b2.ID)
	}
	r.ok(r.eng.Up(ctx, "scratch", upReq()))
	if m := r.machine("scratch", "scratch"); m.State != api.StateRunning {
		t.Fatalf("%+v", m)
	}
}

// A PUT between the check and the delete of a forget makes the environment an
// ordinary one; its new spec must not be deleted.
func TestForgetNeverDeletesASpecPutMeanwhile(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	b := r.addedBox("images:debian/13/cloud", api.MachineContainer)
	r.ok(r.eng.LaunchBox(ctx, b.ID, launchReq("scratch")))

	r.eng.hooks.beforeForget = func(env string) {
		spec, err := r.eng.GetEnvironmentSpec(ctx, env)
		if err != nil {
			t.Error(err)
			return
		}
		spec.Machines[0].CPUs = 3
		if _, err := r.eng.PutEnvironment(ctx, env, spec); err != nil {
			t.Error(err)
		}
	}
	op := r.ok(r.eng.Destroy(ctx, "scratch", api.StoppingRequest{Parallel: true}))
	if m := r.machine("scratch", "scratch"); m.State != api.StateNotCreated {
		t.Fatalf("%+v", m)
	}
	spec, err := r.eng.GetEnvironmentSpec(ctx, "scratch")
	if err != nil {
		t.Fatalf("the put spec was deleted: %v", err)
	}
	if spec.Machines[0].CPUs != 3 {
		t.Fatalf("%+v", spec.Machines[0])
	}
	if env, _ := r.eng.GetEnvironment(ctx, "scratch"); env.LaunchedFrom != "" {
		t.Fatalf("%+v", env)
	}
	if strings.Contains(r.steps(op.ID), "Forgot") {
		t.Fatalf("the log says it forgot: %s", r.steps(op.ID))
	}
	// It is an ordinary environment now, with its own box resolution.
	if stored, _ := r.st.GetSpec("scratch"); stored.LaunchedBoxID != "" {
		t.Fatalf("%+v", stored)
	}
}

// The same for a launch whose `up` is refused: a PUT that came after the spec
// was stored keeps its spec.
func TestRefusedLaunchNeverDeletesASpecPutMeanwhile(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	b := r.addedBox("images:debian/13/cloud", api.MachineContainer)
	var first api.Operation
	r.eng.hooks.afterLaunchStored = func(env string) {
		spec, err := r.eng.GetEnvironmentSpec(ctx, env)
		if err != nil {
			t.Error(err)
			return
		}
		spec.Machines[0].CPUs = 2
		if _, err := r.eng.PutEnvironment(ctx, env, spec); err != nil {
			t.Error(err)
			return
		}
		// Another client starts the machine, so the launch's own `up` is refused as busy. That one must still be running when
		// the launch asks: Incus takes time (under load the fake finished first, and nothing was refused).
		r.inc.SetLatency(300 * time.Millisecond)
		if first, err = r.eng.Up(ctx, env, upReq()); err != nil {
			t.Error(err)
		}
	}
	_, err := r.eng.LaunchBox(ctx, b.ID, launchReq("scratch"))
	r.eng.hooks.afterLaunchStored = nil
	r.inc.SetLatency(0)
	var busy *operation.BusyError
	if !errors.As(err, &busy) {
		t.Fatalf("the launch's up was not refused as busy: %v", err)
	}
	r.waitID(first.ID)
	spec, serr := r.eng.GetEnvironmentSpec(ctx, "scratch")
	if serr != nil || spec.Machines[0].CPUs != 2 {
		t.Fatalf("the put spec did not survive: %+v %v", spec, serr)
	}
}

// A destroy tells the daemon's services (internal/service), so that what they keep for a machine (an introspection grant, an ssh-agent
// policy) goes with it; a failed destroy tells nobody.
func TestDestroyTellsTheServicesTheMachineIsGone(t *testing.T) {
	var mu sync.Mutex
	var told []string
	r := newRig(t, func(o *Options) {
		o.MachineGone = func(env, machine string) {
			mu.Lock()
			told = append(told, env+"/"+machine)
			mu.Unlock()
		}
	})
	got := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), told...)
	}
	ctx := context.Background()
	b := r.addedBox("images:debian/13/cloud", api.MachineContainer)
	r.ok(r.eng.LaunchBox(ctx, b.ID, launchReq("scratch")))
	inst := r.machine("scratch", "scratch").Instance

	r.inc.FailNext("DeleteInstance", inst, errors.New("storage error"), 1)
	if op := r.wait(r.eng.Destroy(ctx, "scratch", api.StoppingRequest{Parallel: true})); op.Status != api.OpFailed {
		t.Fatalf("%+v", op)
	}
	if len(got()) != 0 {
		t.Fatalf("told after a failed destroy: %v", got())
	}
	r.ok(r.eng.Destroy(ctx, "scratch", api.StoppingRequest{Parallel: true}))
	if g := got(); len(g) != 1 || g[0] != "scratch/scratch" {
		t.Fatalf("told after a destroy: %v", g)
	}
}
