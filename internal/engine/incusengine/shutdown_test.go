package incusengine

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/machine"
)

// shutdown stops the engine and the operation manager the way the daemon does,
// and says how long the manager took. The next start is r.start plus Recover.
func (r *rig) shutdown(wait time.Duration) (time.Duration, error) {
	r.t.Helper()
	r.eng.BeginShutdown()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	t0 := time.Now()
	err := r.ops.Shutdown(ctx)
	d := time.Since(t0)
	r.eng.Close()
	r.eng = nil
	return d, err
}

func (r *rig) startAgain() {
	r.t.Helper()
	r.start()
	r.ops.Recover()
}

// onFirst runs f when Incus is first asked for method, and signals started.
func (r *rig) onFirst(method string, f func()) <-chan struct{} {
	started := make(chan struct{})
	var once sync.Once
	r.inc.OnCall(func(m, _ string) error {
		if m == method {
			once.Do(func() {
				f()
				close(started)
			})
		}
		return nil
	})
	return started
}

func (r *rig) running(id string) bool {
	r.t.Helper()
	op, err := r.ops.Get(id)
	if err != nil {
		r.t.Fatal(err)
	}
	return op.Status == api.OpRunning
}

// A stop during the creation of a machine ends the creation at once. If Incus
// kept the half-made instance, the next start removes it and makes the machine
// again, and the finished machine doesn't keep the marker.
func TestShutdownDuringCreateMakesTheMachineAgain(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.put("shop", machineSpec("web"))
	r.inc.SetPartialCreateOnCancel(true)
	started := r.onFirst("CreateInstance", func() { r.inc.SetLatency(time.Minute) })
	op, err := r.eng.Up(ctx, "shop", upReq())
	if err != nil {
		t.Fatal(err)
	}
	<-started
	// The removal of the leftover fails too, as when Incus is still busy.
	r.inc.FailNext("DeleteInstance", "", errors.New("instance is busy"), 1)

	d, err := r.shutdown(10 * time.Second)
	if err != nil || d > 3*time.Second {
		t.Fatalf("the shutdown took %s: %v", d, err)
	}
	if !r.running(op.ID) {
		t.Fatalf("the interrupted operation was recorded as finished")
	}
	names := r.inc.Names()
	if len(names) != 1 {
		t.Fatalf("expected the half-made instance to be left: %v", names)
	}
	if i, _ := r.inc.Instance(names[0]); i.Config[machine.KeyCreating] == "" {
		t.Fatalf("the half-made instance isn't marked")
	}

	r.inc.SetLatency(0)
	r.startAgain()
	got := r.waitID(op.ID)
	if got.Status != api.OpSucceeded {
		t.Fatalf("%s: %s", got.Status, got.Error)
	}
	if n := r.inc.CallCount("CreateInstance"); n != 2 {
		t.Errorf("CreateInstance was called %d times", n)
	}
	if !strings.Contains(r.steps(op.ID), "creation was interrupted") {
		t.Errorf("the leftover wasn't mentioned:\n%s", r.steps(op.ID))
	}
	i, _ := r.inc.Instance(names[0])
	if i.Config[machine.KeyCreating] != "" || i.StatusCode != iapi.Running {
		t.Errorf("after the resumed create: %s, marker %q", i.Status, i.Config[machine.KeyCreating])
	}
}

// A stop while Incus is starting the machine neither waits for the start nor
// repeats it afterwards: the resumed operation waits for Incus to finish.
func TestShutdownDuringStartContinuesTheStartInIncus(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{}))
	inst := r.machine("shop", "web").Instance
	boots := r.inc.Boots(inst)

	started := r.onFirst("SetState start", func() { r.inc.SetLatency(2 * time.Second) })
	op, err := r.eng.Up(ctx, "shop", upReq())
	if err != nil {
		t.Fatal(err)
	}
	<-started
	d, err := r.shutdown(10 * time.Second)
	if err != nil || d > time.Second {
		t.Fatalf("the shutdown took %s: %v", d, err)
	}
	if i, _ := r.inc.Instance(inst); i.StatusCode != iapi.Starting {
		t.Fatalf("the shutdown waited for the start: %s", i.Status)
	}
	if !r.running(op.ID) {
		t.Fatal("the interrupted operation was recorded as finished")
	}

	r.inc.SetLatency(0)
	r.startAgain()
	if got := r.waitID(op.ID); got.Status != api.OpSucceeded {
		t.Fatalf("%s: %s", got.Status, got.Error)
	}
	if n := r.inc.Boots(inst); n != boots+1 {
		t.Errorf("the machine booted %d times since halting; once is right", n-boots)
	}
	if n := r.inc.CallCount("SetState start"); n != 2 {
		t.Errorf("start was asked of Incus %d times (one for the first up, one for this)", n)
	}
	if !strings.Contains(r.steps(op.ID), "Waiting for Incus to finish") {
		t.Errorf("the wait wasn't mentioned:\n%s", r.steps(op.ID))
	}
}

// A provisioner that runs for long doesn't hold the shutdown up; the
// operation resumes into the same job.
func TestShutdownDuringAProvisionerDoesNotWaitForIt(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.put("shop", machineSpec("web", func(m *api.MachineSpec) {
		m.Provisioners = []api.ProvisionerSpec{shellProv("long", "echo a\nwait go\necho b")}
	}))
	op, err := r.eng.Up(ctx, "shop", api.ProvisioningRequest{Provision: api.ProvisionAuto})
	if err != nil {
		t.Fatal(err)
	}
	until(t, "output a", func() bool { return strings.Contains(r.output(op.ID, "long"), "a\n") })

	d, err := r.shutdown(10 * time.Second)
	if err != nil || d > 2*time.Second {
		t.Fatalf("the shutdown took %s: %v", d, err)
	}
	if !r.running(op.ID) {
		t.Fatal("the interrupted operation was recorded as finished")
	}
	r.startAgain()
	time.Sleep(50 * time.Millisecond)
	r.world.Open("go")
	if got := r.waitID(op.ID); got.Status != api.OpSucceeded {
		t.Fatalf("%s: %s", got.Status, got.Error)
	}
	if out := r.output(op.ID, "long"); out != "a\nb\n" {
		t.Errorf("output across the restart: %q", out)
	}
	for id, n := range r.world.AllStarts() {
		if n != 1 {
			t.Errorf("job %s started %d times", id, n)
		}
	}
}

func snapshotRig(t *testing.T) (*rig, string) {
	r := newRig(t)
	ctx := context.Background()
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	r.ok(r.eng.SaveSnapshot(ctx, "shop", "web", "s1", api.SnapshotSaveRequest{}))
	return r, r.machine("shop", "web").Instance
}

// Incus finishes a restore in its own time and a restore can't be repeated
// harmlessly, so a stop waits for it. Once it is done, the rest (starting and
// provisioning) is interrupted at once and continues after the restart.
func TestShutdownDuringSnapshotRestoreWaitsForIncusThenContinues(t *testing.T) {
	r, inst := snapshotRig(t)
	ctx := context.Background()
	started := r.onFirst("RestoreSnapshot", func() { r.inc.SetLatency(300 * time.Millisecond) })
	op, err := r.eng.RestoreSnapshot(ctx, "shop", "web", "s1", api.SnapshotRestoreRequest{Start: true, Provision: api.ProvisionNever})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	d, err := r.shutdown(10 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if d < 200*time.Millisecond {
		t.Errorf("the shutdown didn't wait for the restore: %s", d)
	}
	if !r.running(op.ID) {
		t.Fatalf("the operation was recorded as finished before it started the machine")
	}
	r.inc.SetLatency(0)
	r.startAgain()
	if got := r.waitID(op.ID); got.Status != api.OpSucceeded {
		t.Fatalf("%s: %s", got.Status, got.Error)
	}
	if n := r.inc.CallCount("RestoreSnapshot"); n != 1 {
		t.Errorf("the snapshot was restored %d times", n)
	}
	if i, _ := r.inc.Instance(inst); i.StatusCode != iapi.Running {
		t.Errorf("the machine is %s", i.Status)
	}
}

// A restore that Incus is still doing when the bound runs out can't be
// continued; the next start says so instead of guessing.
func TestShutdownDuringALongSnapshotRestoreFailsItAtTheNextStart(t *testing.T) {
	r, _ := snapshotRig(t)
	ctx := context.Background()
	started := r.onFirst("RestoreSnapshot", func() { r.inc.SetLatency(5 * time.Second) })
	op, err := r.eng.RestoreSnapshot(ctx, "shop", "web", "s1", api.SnapshotRestoreRequest{Start: true})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	if _, err := r.shutdown(150 * time.Millisecond); err == nil {
		t.Fatal("the shutdown reported no problem")
	}
	r.inc.SetLatency(0)
	r.startAgain()
	got := r.waitID(op.ID)
	if got.Status != api.OpFailed || !strings.Contains(got.Error, "snapshot restore") {
		t.Fatalf("%s: %q", got.Status, got.Error)
	}
	if n := r.inc.CallCount("RestoreSnapshot"); n != 1 {
		t.Errorf("the snapshot was restored %d times", n)
	}
}

// A box add can't continue after a restart. It gets the bound to finish.
func TestShutdownDuringBoxAddWaitsThenFailsWhatItCannotFinish(t *testing.T) {
	ctx := context.Background()
	t.Run("finishes", func(t *testing.T) {
		r := newRig(t)
		r.inc.SetLatency(80 * time.Millisecond)
		op, err := r.eng.AddBox(ctx, api.BoxAdd{Name: "images:debian/13/cloud"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.shutdown(10 * time.Second); err != nil {
			t.Fatal(err)
		}
		if got, _ := r.ops.Get(op.ID); got.Status != api.OpSucceeded {
			t.Fatalf("%s: %s", got.Status, got.Error)
		}
	})
	t.Run("takes too long", func(t *testing.T) {
		r := newRig(t)
		r.inc.SetLatency(2 * time.Second)
		op, err := r.eng.AddBox(ctx, api.BoxAdd{Name: "images:debian/13/cloud"})
		if err != nil {
			t.Fatal(err)
		}
		until(t, "the download", func() bool { return r.inc.CallCount("CopyImage") > 0 })
		if _, err := r.shutdown(150 * time.Millisecond); err == nil {
			t.Fatal("the shutdown reported no problem")
		}
		r.inc.SetLatency(0)
		r.startAgain()
		got := r.waitID(op.ID)
		if got.Status != api.OpFailed || !strings.Contains(got.Error, "box add") {
			t.Fatalf("%s: %q", got.Status, got.Error)
		}
	})
}
