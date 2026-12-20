package incusengine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/machine"
)

// What a restart does with an operation depends on one thing: whether the
// operation itself said it had passed its commit point. That it could be
// resumed, or was resumed and cut off again, says nothing about it.

// busyUntilCleared makes Incus refuse to delete snapshots, as it does while a
// copy is being made, until the returned function is called.
func (r *rig) busyUntilCleared() (clear func()) {
	var busy atomic.Bool
	busy.Store(true)
	r.inc.OnCall(func(method, _ string) error {
		if method == "DeleteSnapshot" && busy.Load() {
			return errors.New(`Instance is busy running a "create" operation`)
		}
		return nil
	})
	return func() { busy.Store(false) }
}

// A save killed before its commit point, while Incus is still copying: the
// restart can't remove the copy yet and says so. The copy never takes the
// real name, even though the operation had been resumed, and goes as soon as
// Incus lets go of it.
func TestSaveKilledBeforeCommitWithALateCopyIsNeverPutInPlace(t *testing.T) {
	r, web, db := pair(t)
	ctx := context.Background()
	var clear func()
	id := r.plantRunningAs(api.ActionSnapshotSave, "shop", []string{"web", "db"}, envSnapParams{Snapshot: "s1", Pause: true}, false, func(id string) {
		clear = r.busyUntilCleared()
		for _, inst := range []string{web, db} {
			if err := r.inc.CreateSnapshot(ctx, inst, iapi.InstanceSnapshotsPost{Name: tempSnapshot(id)}); err != nil {
				t.Fatal(err)
			}
		}
	})
	got := r.waitID(id)
	if got.Status != api.OpFailed {
		t.Fatalf("%s: %s", got.Status, got.Error)
	}
	if strings.Contains(got.Error, "nothing is changed") || !strings.Contains(got.Error, "couldn't be removed yet") || !strings.Contains(got.Error, "never put in place") {
		t.Errorf("the message doesn't tell the truth: %q", got.Error)
	}
	clear()
	until(t, "the late copies to be removed", func() bool {
		return len(r.snapNames(web))+len(r.snapNames(db)) == 0
	})
	if n := r.inc.CallCount("RenameSnapshot"); n != 0 {
		t.Errorf("%d snapshots were put in place", n)
	}
	if got, _ := r.eng.ListEnvironmentSnapshots(ctx, "shop"); len(got) != 0 {
		t.Errorf("%+v", got)
	}
}

// The copy may not even exist yet when the undo looks, and appear later.
func TestSaveKilledBeforeCommitWhoseCopyAppearsAfterTheUndo(t *testing.T) {
	r, web, db := pair(t)
	ctx := context.Background()
	id := r.plantRunningAs(api.ActionSnapshotSave, "shop", []string{"web", "db"}, envSnapParams{Snapshot: "s1", Pause: true}, false, nil)
	got := r.waitID(id)
	if got.Status != api.OpFailed || !strings.Contains(got.Error, "nothing is changed") {
		t.Fatalf("%s: %q", got.Status, got.Error)
	}
	for _, inst := range []string{web, db} {
		if err := r.inc.CreateSnapshot(ctx, inst, iapi.InstanceSnapshotsPost{Name: tempSnapshot(id)}); err != nil {
			t.Fatal(err)
		}
	}
	until(t, "the late copies to be removed", func() bool {
		return len(r.snapNames(web))+len(r.snapNames(db)) == 0
	})
	if n := r.inc.CallCount("RenameSnapshot"); n != 0 {
		t.Errorf("%d snapshots were put in place", n)
	}
}

// Killed again while the first restart was undoing: the record still says the
// save hadn't been committed, so the second restart undoes and doesn't finish.
func TestSaveKilledTwiceBeforeCommitIsUndone(t *testing.T) {
	r, web, db := pair(t)
	ctx := context.Background()
	var entered <-chan struct{}
	var release func()
	id := r.plantRunningAs(api.ActionSnapshotSave, "shop", []string{"web", "db"}, envSnapParams{Snapshot: "s1", Pause: true}, false, func(id string) {
		for _, inst := range []string{web, db} {
			if err := r.inc.CreateSnapshot(ctx, inst, iapi.InstanceSnapshotsPost{Name: tempSnapshot(id)}); err != nil {
				t.Fatal(err)
			}
		}
		entered, release = r.gateOn("DeleteSnapshot")
		t.Cleanup(func() { release(); time.Sleep(50 * time.Millisecond) })
	})
	<-entered // the resumed undo is under way
	if _, err := r.shutdown(100 * time.Millisecond); err == nil {
		t.Fatal("the shutdown reported no problem")
	}
	r.startAgain()
	got := r.waitID(id)
	if got.Status != api.OpFailed || !strings.Contains(got.Error, "nothing is changed") {
		t.Fatalf("%s: %q", got.Status, got.Error)
	}
	for _, inst := range []string{web, db} {
		if n := r.snapNames(inst); len(n) != 0 {
			t.Errorf("%s has %v", inst, n)
		}
	}
	if n := r.inc.CallCount("RenameSnapshot"); n != 0 {
		t.Errorf("%d snapshots were put in place", n)
	}
}

// Past the commit point it finishes, however often it is cut off.
func TestSaveKilledTwiceAfterCommitStillFinishes(t *testing.T) {
	r, web, db := pair(t)
	ctx := context.Background()
	var entered <-chan struct{}
	var release func()
	id := r.plantRunningAs(api.ActionSnapshotSave, "shop", []string{"web", "db"}, envSnapParams{Snapshot: "s1", Pause: true}, true, func(id string) {
		for _, inst := range []string{web, db} {
			if err := r.inc.CreateSnapshot(ctx, inst, iapi.InstanceSnapshotsPost{Name: tempSnapshot(id)}); err != nil {
				t.Fatal(err)
			}
		}
		entered, release = r.gateOn("RenameSnapshot")
		t.Cleanup(func() { release(); time.Sleep(50 * time.Millisecond) })
	})
	<-entered
	if _, err := r.shutdown(100 * time.Millisecond); err == nil {
		t.Fatal("the shutdown reported no problem")
	}
	r.startAgain()
	if got := r.waitID(id); got.Status != api.OpSucceeded {
		t.Fatalf("%s: %s", got.Status, got.Error)
	}
	for _, inst := range []string{web, db} {
		if n := r.snapNames(inst); !slices.Equal(n, []string{"s1"}) {
			t.Errorf("%s has %v", inst, n)
		}
	}
}

// A restore cut off before Incus had finished it is not taken for a finished
// one: nothing is started, nothing restored again, and it says so.
func TestRestoreKilledBeforeCommitStartsNothing(t *testing.T) {
	ctx := context.Background()
	t.Run("one machine", func(t *testing.T) {
		r, inst := snapshotRig(t)
		restores := r.inc.CallCount("RestoreSnapshot")
		id := r.plantRunningAs(api.ActionSnapshotRestore, "shop", []string{"web"},
			api.SnapshotRestoreRequest{Start: true, Provision: api.ProvisionNever}, false, func(string) {
				if err := r.inc.SetState(ctx, inst, iapi.InstanceStatePut{Action: "stop", Force: true}); err != nil {
					t.Fatal(err)
				}
			})
		got := r.waitID(id)
		if got.Status != api.OpFailed || !strings.Contains(got.Error, "before this snapshot restore had finished") {
			t.Fatalf("%s: %q", got.Status, got.Error)
		}
		if r.status(inst) == iapi.Running || r.inc.CallCount("RestoreSnapshot") != restores {
			t.Errorf("the machine is %v after %d restores", r.status(inst), r.inc.CallCount("RestoreSnapshot")-restores)
		}
	})
	t.Run("environment", func(t *testing.T) {
		r, web, db := pair(t)
		if op := r.saveEnv("s1", saveReq()); op.Status != api.OpSucceeded {
			t.Fatal(op.Error)
		}
		restores := r.inc.CallCount("RestoreSnapshot")
		id := r.plantRunningAs(api.ActionSnapshotRestore, "shop", []string{"web", "db"},
			envSnapParams{Snapshot: "s1", Start: true, Provision: api.ProvisionNever}, false, func(string) {
				for _, inst := range []string{web, db} {
					if err := r.inc.SetState(ctx, inst, iapi.InstanceStatePut{Action: "stop", Force: true}); err != nil {
						t.Fatal(err)
					}
				}
			})
		got := r.waitID(id)
		if got.Status != api.OpFailed || !strings.Contains(got.Error, "repeat the request") {
			t.Fatalf("%s: %q", got.Status, got.Error)
		}
		for _, inst := range []string{web, db} {
			if r.status(inst) == iapi.Running {
				t.Errorf("%s was started", inst)
			}
		}
		if r.inc.CallCount("RestoreSnapshot") != restores {
			t.Error("a restore was repeated")
		}
	})
}

// Past the commit point (Incus had restored) what is left is starting the
// machines, however often that is cut off; the snapshot is never restored a
// second time.
func TestRestoreKilledTwiceAfterCommitOnlyStarts(t *testing.T) {
	ctx := context.Background()
	t.Run("one machine", func(t *testing.T) {
		r, inst := snapshotRig(t)
		restores := r.inc.CallCount("RestoreSnapshot")
		var entered <-chan struct{}
		var release func()
		id := r.plantRunningAs(api.ActionSnapshotRestore, "shop", []string{"web"},
			api.SnapshotRestoreRequest{Start: true, Provision: api.ProvisionNever}, true, func(string) {
				must := func(err error) {
					t.Helper()
					if err != nil {
						t.Fatal(err)
					}
				}
				must(r.inc.SetState(ctx, inst, iapi.InstanceStatePut{Action: "stop", Force: true}))
				must(r.inc.RestoreSnapshot(ctx, inst, "s1", false))
				restores++
				entered, release = r.gateOn("SetState start")
				t.Cleanup(func() { release(); time.Sleep(50 * time.Millisecond) })
			})
		<-entered
		if _, err := r.shutdown(100 * time.Millisecond); err == nil {
			t.Fatal("the shutdown reported no problem")
		}
		r.startAgain()
		if got := r.waitID(id); got.Status != api.OpSucceeded {
			t.Fatalf("%s: %s", got.Status, got.Error)
		}
		if r.status(inst) != iapi.Running || r.inc.CallCount("RestoreSnapshot") != restores {
			t.Errorf("the machine is %v after %d restores", r.status(inst), r.inc.CallCount("RestoreSnapshot")-restores)
		}
	})
	t.Run("environment", func(t *testing.T) {
		r, web, db := pair(t)
		if op := r.saveEnv("s1", saveReq()); op.Status != api.OpSucceeded {
			t.Fatal(op.Error)
		}
		restores := r.inc.CallCount("RestoreSnapshot")
		var entered <-chan struct{}
		var release func()
		id := r.plantRunningAs(api.ActionSnapshotRestore, "shop", []string{"web", "db"},
			envSnapParams{Snapshot: "s1", Start: true, Provision: api.ProvisionNever}, true, func(string) {
				for _, inst := range []string{web, db} {
					if err := r.inc.SetState(ctx, inst, iapi.InstanceStatePut{Action: "stop", Force: true}); err != nil {
						t.Fatal(err)
					}
					if err := r.inc.RestoreSnapshot(ctx, inst, "s1", false); err != nil {
						t.Fatal(err)
					}
					restores++
				}
				entered, release = r.gateOn("SetState start")
				t.Cleanup(func() { release(); time.Sleep(50 * time.Millisecond) })
			})
		<-entered
		if _, err := r.shutdown(100 * time.Millisecond); err == nil {
			t.Fatal("the shutdown reported no problem")
		}
		r.startAgain()
		if got := r.waitID(id); got.Status != api.OpSucceeded {
			t.Fatalf("%s: %s", got.Status, got.Error)
		}
		for _, inst := range []string{web, db} {
			if r.status(inst) != iapi.Running || r.key(inst, machine.KeyPaused) != "" {
				t.Errorf("%s is %v", inst, r.status(inst))
			}
		}
		if r.inc.CallCount("RestoreSnapshot") != restores {
			t.Errorf("%d restores more than the planted ones", r.inc.CallCount("RestoreSnapshot")-restores)
		}
	})
}
