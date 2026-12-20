package incusengine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/machine"
)

// Incus going away while the machines are frozen leaves the operation unable
// to thaw them. They are thawed, and the temporary snapshots removed, when
// Incus is back, and a machine that was never marked is left alone.
func TestMachinesFrozenWhileIncusWentAwayAreThawedWhenItReturns(t *testing.T) {
	r, web, db := pair(t)
	ctx := context.Background()
	r.ok(r.eng.Suspend(ctx, "shop", api.SelectionRequest{Machines: []api.Name{"db"}}))
	unfreezesOfDB := r.inc.CallCount("SetState unfreeze " + db)

	entered, release := r.gateOn("CreateSnapshot")
	op, err := r.eng.SaveEnvironmentSnapshot(ctx, "shop", "s1", saveReq(func(q *api.EnvSnapshotSaveRequest) { q.Machines = []api.Name{"web"} }))
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	if r.status(web) != iapi.Frozen || r.key(web, machine.KeyPaused) != op.ID {
		t.Fatalf("web is %v with mark %q", r.status(web), r.key(web, machine.KeyPaused))
	}
	r.inc.SetDown("Incus is restarting")
	release()
	got := r.waitID(op.ID)
	if got.Status != api.OpFailed {
		t.Fatalf("%s: %s", got.Status, got.Error)
	}
	if r.status(web) != iapi.Frozen || r.key(web, machine.KeyPaused) == "" {
		t.Fatalf("nothing could have thawed web: %v, mark %q", r.status(web), r.key(web, machine.KeyPaused))
	}

	r.inc.SetDown("")
	until(t, "web to be thawed", func() bool {
		return r.status(web) == iapi.Running && r.key(web, machine.KeyPaused) == "" && len(r.snapNames(web)) == 0
	})
	if r.status(db) != iapi.Frozen || r.inc.CallCount("SetState unfreeze "+db) != unfreezesOfDB {
		t.Errorf("db, which the user suspended and nothing marked, was touched: %v", r.status(db))
	}
}

// A snapshot Incus is still copying when the operation is cancelled shows up
// afterwards, hidden from every listing. It is removed all the same, and the
// machines were thawed without waiting for the copy.
func TestSlowSnapshotThatOutlivesItsCancelledOperationIsRemoved(t *testing.T) {
	r, web, db := pair(t)
	r.inc.SetSnapshotsOutliveCancel(true)
	// Both copies begin together, slowly.
	var mu sync.Mutex
	entered, both := 0, make(chan struct{})
	r.inc.OnCall(func(method, _ string) error {
		if method != "CreateSnapshot" {
			return nil
		}
		mu.Lock()
		entered++
		if entered == 2 {
			r.inc.SetLatency(time.Second)
			close(both)
		}
		mu.Unlock()
		<-both
		return nil
	})
	op, err := r.eng.SaveEnvironmentSnapshot(context.Background(), "shop", "s1", saveReq())
	if err != nil {
		t.Fatal(err)
	}
	<-both
	time.Sleep(50 * time.Millisecond)
	r.inc.SetLatency(0)
	t0 := time.Now()
	if _, err := r.ops.Cancel(op.ID); err != nil {
		t.Fatal(err)
	}
	if got := r.waitID(op.ID); got.Status != api.OpCancelled {
		t.Fatalf("%s: %s", got.Status, got.Error)
	}
	if time.Since(t0) > 600*time.Millisecond {
		t.Errorf("the cancel waited for the copy: %s", time.Since(t0))
	}
	for _, inst := range []string{web, db} {
		if r.status(inst) != iapi.Running || r.key(inst, machine.KeyPaused) != "" {
			t.Errorf("%s is %v, mark %q", inst, r.status(inst), r.key(inst, machine.KeyPaused))
		}
	}

	// Wait for what happened, not for a moment: the late copy is made (the
	// fake counts it), and then nothing is left.
	until(t, "both late snapshots to be made", func() bool { return r.inc.CallCount("LateSnapshot") == 2 })
	until(t, "the late snapshots to be removed", func() bool {
		return len(r.snapNames(web))+len(r.snapNames(db)) == 0
	})
	if got, _ := r.eng.ListEnvironmentSnapshots(context.Background(), "shop"); len(got) != 0 {
		t.Errorf("%+v", got)
	}
}

// The mark a snapshot carries comes back when it is restored with Incus
// itself. It must not make the daemon thaw a machine someone suspended since.
func TestPauseMarkRestoredByIncusDoesNotThawASuspendedMachine(t *testing.T) {
	r := newRig(t, func(o *Options) { o.ResyncEvery = time.Hour })
	ctx := context.Background()
	r.put("shop", machineSpec("web"), machineSpec("db"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	db := r.machine("shop", "db").Instance
	op := r.saveEnv("s1", saveReq())
	if op.Status != api.OpSucceeded {
		t.Fatal(op.Error)
	}
	snaps, _ := r.inc.ListSnapshots(ctx, db)
	if len(snaps) != 1 || snaps[0].Config[machine.KeyPaused] != op.ID {
		t.Fatalf("the snapshot should carry the mark of the pause it was made in: %+v", snaps)
	}

	if err := r.inc.RestoreSnapshot(ctx, db, "s1", false); err != nil {
		t.Fatal(err)
	}
	if r.key(db, machine.KeyPaused) != op.ID {
		t.Fatal("the mark didn't come back with the restore")
	}
	// The user starts the machine and suspends it, with Incus.
	for _, a := range []string{"start", "freeze"} {
		if err := r.inc.SetState(ctx, db, iapi.InstanceStatePut{Action: a}); err != nil {
			t.Fatal(err)
		}
	}
	unfreezes := r.inc.CallCount("SetState unfreeze " + db)
	r.eng.refresh(ctx, db)
	if r.eng.reconcilePass() {
		t.Error("the pass wants to be repeated")
	}
	if r.status(db) != iapi.Frozen || r.inc.CallCount("SetState unfreeze "+db) != unfreezes {
		t.Errorf("the suspended machine was thawed: %v", r.status(db))
	}
	if r.key(db, machine.KeyPaused) != "" {
		t.Error("the stale mark was left")
	}
}

func TestHousekeepingLockExcludesOperations(t *testing.T) {
	r, _, _ := pair(t)
	release, err := r.ops.Hold("shop", []string{"web"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.eng.Halt(context.Background(), "shop", api.StoppingRequest{Machines: []api.Name{"web"}}); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Errorf("an operation started on a held machine: %v", err)
	}
	if _, err := r.ops.Hold("shop", []string{"web"}); err == nil {
		t.Error("a second hold")
	}
	release()
	r.ok(r.eng.Halt(context.Background(), "shop", api.StoppingRequest{Machines: []api.Name{"web"}}))
}

// partlyPutInPlace leaves a save that committed but couldn't rename on db: db
// keeps the new snapshot under its temporary name, and the save is recorded as
// failed. The rig never resyncs by itself, so the test chooses when the
// leftovers are looked at.
func partlyPutInPlace(t *testing.T, force bool) (r *rig, web, db string, a api.Operation) {
	t.Helper()
	r = newRig(t, func(o *Options) { o.ResyncEvery = time.Hour })
	ctx := context.Background()
	r.put("shop", machineSpec("web"), machineSpec("db"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	web, db = r.machine("shop", "web").Instance, r.machine("shop", "db").Instance
	if force {
		if op := r.saveEnv("s1", saveReq()); op.Status != api.OpSucceeded {
			t.Fatal(op.Error)
		}
		time.Sleep(5 * time.Millisecond)
	}
	r.inc.FailNext("RenameSnapshot", db, errors.New("pool busy"), 1)
	a = r.saveEnv("s1", saveReq(func(q *api.EnvSnapshotSaveRequest) { q.Force = force }))
	if a.Status != api.OpFailed || !strings.Contains(a.Error, "pool busy") {
		t.Fatalf("%s: %q", a.Status, a.Error)
	}
	if got := r.snapNames(db); !slices.Contains(got, tempSnapshot(a.ID)) {
		t.Fatalf("db has %v", got)
	}
	time.Sleep(5 * time.Millisecond)
	return r, web, db, a
}

func (r *rig) settle(inst string) {
	r.t.Helper()
	r.eng.refresh(context.Background(), inst)
	r.eng.reconcilePass()
}

// Putting the new snapshot in place late is right only if nothing has happened
// since.
func TestLeftoverTemporarySnapshotIsFinishedOnlyIfNothingHappenedSince(t *testing.T) {
	ctx := context.Background()

	t.Run("nothing happened", func(t *testing.T) {
		r, _, db, a := partlyPutInPlace(t, false)
		r.settle(db)
		if got := r.snapNames(db); !slices.Equal(got, []string{"s1"}) {
			t.Errorf("db has %v", got)
		}
		_ = a
	})

	t.Run("a newer save replaced it", func(t *testing.T) {
		r, web, db, a := partlyPutInPlace(t, true)
		if op := r.saveEnv("s1", saveReq(func(q *api.EnvSnapshotSaveRequest) { q.Force = true })); op.Status != api.OpSucceeded {
			t.Fatalf("%s: %s", op.Status, op.Error)
		}
		newer := r.snapTime(db, "s1")
		r.settle(db)
		if got := r.snapNames(db); !slices.Equal(got, []string{"s1"}) || !r.snapTime(db, "s1").Equal(newer) {
			t.Errorf("db has %v; the newer snapshot was lost", got)
		}
		_ = web
		_ = a
	})

	t.Run("it was deleted since", func(t *testing.T) {
		r, web, db, _ := partlyPutInPlace(t, true)
		r.ok(r.eng.DeleteEnvironmentSnapshot(ctx, "shop", "s1")) // only web has it now
		r.settle(db)
		if len(r.snapNames(db)) != 0 || len(r.snapNames(web)) != 0 {
			t.Errorf("an old snapshot came back: web %v, db %v", r.snapNames(web), r.snapNames(db))
		}
	})

	t.Run("it was restored since", func(t *testing.T) {
		r, web, db, _ := partlyPutInPlace(t, true)
		r.ok(r.eng.RestoreEnvironmentSnapshot(ctx, "shop", "s1", restoreReq(func(q *api.EnvSnapshotRestoreRequest) { q.Machines = []api.Name{"web"} })))
		r.settle(db)
		if len(r.snapNames(db)) != 0 || !slices.Equal(r.snapNames(web), []string{"s1"}) {
			t.Errorf("web %v, db %v", r.snapNames(web), r.snapNames(db))
		}
	})

	t.Run("one machine's own snapshot took the name", func(t *testing.T) {
		r, _, db, _ := partlyPutInPlace(t, false)
		r.ok(r.eng.SaveSnapshot(ctx, "shop", "db", "s1", api.SnapshotSaveRequest{}))
		own := r.snapTime(db, "s1")
		r.settle(db)
		if got := r.snapNames(db); !slices.Equal(got, []string{"s1"}) || !r.snapTime(db, "s1").Equal(own) {
			t.Errorf("db has %v", got)
		}
		// And nothing is left to be tried again at every resync.
		before := r.inc.CallCount("RenameSnapshot")
		r.settle(db)
		if r.inc.CallCount("RenameSnapshot") != before {
			t.Error("the pass tried again")
		}
	})

	t.Run("a snapshot with the name appeared without force", func(t *testing.T) {
		r, _, db, a := partlyPutInPlace(t, false)
		// Made with Incus itself, so no operation records it.
		if err := r.inc.CreateSnapshot(ctx, db, iapi.InstanceSnapshotsPost{Name: "s1"}); err != nil {
			t.Fatal(err)
		}
		r.settle(db)
		if got := r.snapNames(db); !slices.Equal(got, []string{"s1"}) {
			t.Errorf("db has %v (temporary %s)", got, tempSnapshot(a.ID))
		}
	})
}
