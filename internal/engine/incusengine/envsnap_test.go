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
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/machine"
)

// pair is a rig with two running machines, web and db.
func pair(t *testing.T) (r *rig, web, db string) {
	t.Helper()
	r = newRig(t)
	r.put("shop", machineSpec("web"), machineSpec("db"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	return r, r.machine("shop", "web").Instance, r.machine("shop", "db").Instance
}

func (r *rig) snapNames(inst string) []string {
	r.t.Helper()
	snaps, err := r.inc.ListSnapshots(context.Background(), inst)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, s := range snaps {
		out = append(out, s.Name)
	}
	return out
}

func (r *rig) snapTime(inst, name string) time.Time {
	r.t.Helper()
	snaps, _ := r.inc.ListSnapshots(context.Background(), inst)
	for _, s := range snaps {
		if s.Name == name {
			return s.CreatedAt
		}
	}
	r.t.Fatalf("%s has no snapshot %s", inst, name)
	return time.Time{}
}

func (r *rig) status(inst string) iapi.StatusCode {
	i, ok := r.inc.Instance(inst)
	if !ok {
		r.t.Fatalf("no instance %s", inst)
	}
	return i.StatusCode
}

func (r *rig) key(inst, k string) string {
	i, _ := r.inc.Instance(inst)
	return i.Config[k]
}

// gateOn holds the first Incus call of method until release is called.
func (r *rig) gateOn(method string) (entered <-chan struct{}, release func()) {
	in, gate := make(chan struct{}), make(chan struct{})
	var once sync.Once
	r.inc.OnCall(func(m, _ string) error {
		if m == method {
			first := false
			once.Do(func() { first = true; close(in) })
			if first {
				<-gate
			}
		}
		return nil
	})
	var rel sync.Once
	return in, func() { rel.Do(func() { close(gate) }) }
}

func (r *rig) saveEnv(snap string, req api.EnvSnapshotSaveRequest) api.Operation {
	r.t.Helper()
	op, err := r.eng.SaveEnvironmentSnapshot(context.Background(), "shop", snap, req)
	if err != nil {
		r.t.Fatal(err)
	}
	return r.waitID(op.ID)
}

func saveReq(mut ...func(*api.EnvSnapshotSaveRequest)) api.EnvSnapshotSaveRequest {
	q := api.NewEnvSnapshotSaveRequest()
	for _, f := range mut {
		f(&q)
	}
	return q
}

func restoreReq(mut ...func(*api.EnvSnapshotRestoreRequest)) api.EnvSnapshotRestoreRequest {
	q := api.NewEnvSnapshotRestoreRequest()
	q.Provision = api.ProvisionNever
	for _, f := range mut {
		f(&q)
	}
	return q
}

func isKind(err error, kind engine.ErrorKind) bool {
	var ee *engine.Error
	return errors.As(err, &ee) && ee.Kind == kind
}

// The machines are frozen together, snapshotted, then thawed together, and
// nothing is left behind that shows how it was done.
func TestEnvironmentSnapshotPausesAllMachinesTogether(t *testing.T) {
	r, web, db := pair(t)
	op := r.saveEnv("s1", saveReq())
	if op.Status != api.OpSucceeded {
		t.Fatalf("%s: %s", op.Status, op.Error)
	}
	for _, inst := range []string{web, db} {
		if got := r.snapNames(inst); !slices.Equal(got, []string{"s1"}) {
			t.Errorf("%s has snapshots %v", inst, got)
		}
		if r.status(inst) != iapi.Running || r.key(inst, machine.KeyPaused) != "" {
			t.Errorf("%s is %v, marker %q", inst, r.status(inst), r.key(inst, machine.KeyPaused))
		}
	}
	calls := r.inc.Calls()
	last := func(prefix string) int {
		n := -1
		for i, c := range calls {
			if strings.HasPrefix(c, prefix) {
				n = i
			}
		}
		return n
	}
	first := func(prefix string) int {
		for i, c := range calls {
			if strings.HasPrefix(c, prefix) && i > last("SetState start") {
				return i
			}
		}
		return -1
	}
	if f, s := last("SetState freeze"), first("CreateSnapshot"); f < 0 || s < f {
		t.Errorf("a snapshot was made before every machine was frozen:\n%s", strings.Join(calls, "\n"))
	}
	if u := first("SetState unfreeze"); u < last("CreateSnapshot") {
		t.Errorf("a machine was thawed before every snapshot was made")
	}
	if r.inc.CallCount("RenameSnapshot") != 2 {
		t.Errorf("the temporary snapshots weren't renamed: %d", r.inc.CallCount("RenameSnapshot"))
	}

	list, err := r.eng.ListEnvironmentSnapshots(context.Background(), "shop")
	if err != nil || len(list) != 1 || list[0].Name != "s1" || !list[0].Complete || len(list[0].Machines) != 2 {
		t.Fatalf("%+v %v", list, err)
	}
}

// Without pause the machines run on, and are never frozen.
func TestEnvironmentSnapshotWithoutPauseNeverFreezes(t *testing.T) {
	r, _, _ := pair(t)
	op := r.saveEnv("s1", saveReq(func(q *api.EnvSnapshotSaveRequest) { q.Pause = false }))
	if op.Status != api.OpSucceeded {
		t.Fatalf("%s: %s", op.Status, op.Error)
	}
	if n := r.inc.CallCount("SetState freeze"); n != 0 {
		t.Errorf("%d freezes", n)
	}
}

// A machine the user had suspended stays suspended: it is neither frozen again
// nor thawed, and its snapshot is made all the same.
func TestEnvironmentSnapshotLeavesASuspendedMachineSuspended(t *testing.T) {
	r, web, db := pair(t)
	ctx := context.Background()
	r.ok(r.eng.Suspend(ctx, "shop", api.SelectionRequest{Machines: []api.Name{"db"}}))
	if r.status(db) != iapi.Frozen {
		t.Fatalf("db is %v", r.status(db))
	}
	if op := r.saveEnv("s1", saveReq()); op.Status != api.OpSucceeded {
		t.Fatalf("%s: %s", op.Status, op.Error)
	}
	if r.status(db) != iapi.Frozen || r.status(web) != iapi.Running {
		t.Errorf("db %v, web %v", r.status(db), r.status(web))
	}
	if n := r.inc.CallCount("SetState unfreeze"); n != 1 {
		t.Errorf("%d thaws; only web was ours to thaw", n)
	}
	if got := r.snapNames(db); !slices.Equal(got, []string{"s1"}) {
		t.Errorf("db has %v", got)
	}
}

// One machine failing takes the others' snapshots with it; everything is
// thawed.
func TestEnvironmentSnapshotThatFailsHalfwayLeavesNothing(t *testing.T) {
	r, web, db := pair(t)
	r.inc.FailNext("CreateSnapshot", db, errors.New("no space left"), 1)
	op := r.saveEnv("s1", saveReq())
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "no space left") || !strings.Contains(op.Error, "db") {
		t.Fatalf("%s: %q", op.Status, op.Error)
	}
	for _, inst := range []string{web, db} {
		if got := r.snapNames(inst); len(got) != 0 {
			t.Errorf("%s was left with %v", inst, got)
		}
		if r.status(inst) != iapi.Running || r.key(inst, machine.KeyPaused) != "" {
			t.Errorf("%s: %v, marker %q", inst, r.status(inst), r.key(inst, machine.KeyPaused))
		}
	}
}

// With force the old snapshots are replaced only once every new one exists.
func TestEnvironmentSnapshotForceKeepsTheOldOnesOnFailure(t *testing.T) {
	r, web, db := pair(t)
	if op := r.saveEnv("s1", saveReq()); op.Status != api.OpSucceeded {
		t.Fatalf("%s: %s", op.Status, op.Error)
	}
	was := map[string]time.Time{web: r.snapTime(web, "s1"), db: r.snapTime(db, "s1")}
	time.Sleep(5 * time.Millisecond)

	r.inc.FailNext("CreateSnapshot", db, errors.New("no space left"), 1)
	op := r.saveEnv("s1", saveReq(func(q *api.EnvSnapshotSaveRequest) { q.Force = true }))
	if op.Status != api.OpFailed {
		t.Fatalf("%s: %s", op.Status, op.Error)
	}
	for inst, at := range was {
		if got := r.snapNames(inst); !slices.Equal(got, []string{"s1"}) || !r.snapTime(inst, "s1").Equal(at) {
			t.Errorf("%s: %v, the old snapshot was not kept", inst, got)
		}
	}

	op = r.saveEnv("s1", saveReq(func(q *api.EnvSnapshotSaveRequest) { q.Force = true }))
	if op.Status != api.OpSucceeded {
		t.Fatalf("%s: %s", op.Status, op.Error)
	}
	for inst, at := range was {
		if got := r.snapNames(inst); !slices.Equal(got, []string{"s1"}) || !r.snapTime(inst, "s1").After(at) {
			t.Errorf("%s: %v, not replaced", inst, got)
		}
	}
}

// Cancelling while the machines are frozen thaws them and removes what was made.
func TestCancelledEnvironmentSnapshotThawsTheMachines(t *testing.T) {
	r, web, db := pair(t)
	entered, release := r.gateOn("CreateSnapshot")
	op, err := r.eng.SaveEnvironmentSnapshot(context.Background(), "shop", "s1", saveReq())
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	if _, err := r.ops.Cancel(op.ID); err != nil {
		t.Fatal(err)
	}
	release()
	got := r.waitID(op.ID)
	if got.Status != api.OpCancelled {
		t.Fatalf("%s: %s", got.Status, got.Error)
	}
	for _, inst := range []string{web, db} {
		if r.status(inst) != iapi.Running || r.key(inst, machine.KeyPaused) != "" || len(r.snapNames(inst)) != 0 {
			t.Errorf("%s: %v, marker %q, snapshots %v", inst, r.status(inst), r.key(inst, machine.KeyPaused), r.snapNames(inst))
		}
	}
}

// A daemon killed while the machines are frozen leaves the marks on the
// instances; the next one thaws exactly those, removes the temporary snapshots
// and fails the operation. A machine the user suspended is not touched.
func TestKilledDaemonThawsWhatItFroze(t *testing.T) {
	r, web, db := pair(t)
	ctx := context.Background()
	r.ok(r.eng.Suspend(ctx, "shop", api.SelectionRequest{Machines: []api.Name{"db"}}))
	id := r.plantRunningAs(api.ActionSnapshotSave, "shop", []string{"web", "db"}, envSnapParams{Snapshot: "s1", Pause: true}, false, func(id string) {
		if err := r.inc.SetState(ctx, web, iapi.InstanceStatePut{Action: "freeze"}); err != nil {
			t.Fatal(err)
		}
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		i, _ := r.inc.Instance(web)
		put := i.Writable()
		put.Config[machine.KeyPaused] = id
		must(r.inc.UpdateInstance(ctx, web, put, ""))
		must(r.inc.CreateSnapshot(ctx, web, iapi.InstanceSnapshotsPost{Name: tempSnapshot(id)}))
	})
	got := r.waitID(id)
	if got.Status != api.OpFailed || !strings.Contains(got.Error, "nothing is changed") {
		t.Fatalf("%s: %q", got.Status, got.Error)
	}
	if r.status(web) != iapi.Running || r.key(web, machine.KeyPaused) != "" || len(r.snapNames(web)) != 0 {
		t.Errorf("web: %v, marker %q, snapshots %v", r.status(web), r.key(web, machine.KeyPaused), r.snapNames(web))
	}
	if r.status(db) != iapi.Frozen {
		t.Errorf("db, which the user had suspended, is %v", r.status(db))
	}
}

// A daemon that dies after the new snapshots were all made finishes putting
// them in place.
func TestKilledDaemonFinishesReplacingSnapshots(t *testing.T) {
	r, web, db := pair(t)
	ctx := context.Background()
	if op := r.saveEnv("s1", saveReq()); op.Status != api.OpSucceeded {
		t.Fatal(op.Error)
	}
	old := r.snapTime(web, "s1")
	time.Sleep(5 * time.Millisecond)
	id := r.plantRunningAs(api.ActionSnapshotSave, "shop", []string{"web", "db"}, envSnapParams{Snapshot: "s1", Force: true, Pause: true}, true, func(id string) {
		for _, inst := range []string{web, db} {
			if err := r.inc.CreateSnapshot(ctx, inst, iapi.InstanceSnapshotsPost{Name: tempSnapshot(id)}); err != nil {
				t.Fatal(err)
			}
		}
		// Halfway: web is done, db still has the old snapshot in place.
		if err := r.inc.DeleteSnapshot(ctx, web, "s1"); err != nil {
			t.Fatal(err)
		}
		if err := r.inc.RenameSnapshot(ctx, web, tempSnapshot(id), "s1"); err != nil {
			t.Fatal(err)
		}
	})
	if got := r.waitID(id); got.Status != api.OpSucceeded {
		t.Fatalf("%s: %s", got.Status, got.Error)
	}
	for _, inst := range []string{web, db} {
		if got := r.snapNames(inst); !slices.Equal(got, []string{"s1"}) || !r.snapTime(inst, "s1").After(old) {
			t.Errorf("%s: %v", inst, got)
		}
	}
}

// The temporary snapshots are never listed, and their names can't be used.
func TestTemporarySnapshotsAreHidden(t *testing.T) {
	r, web, _ := pair(t)
	ctx := context.Background()
	if err := r.inc.CreateSnapshot(ctx, web, iapi.InstanceSnapshotsPost{Name: tempSnapshot("0123456789abcdef")}); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.eng.ListSnapshots(ctx, "shop", "web"); len(got) != 0 {
		t.Errorf("machine list: %v", got)
	}
	if got, _ := r.eng.ListEnvironmentSnapshots(ctx, "shop"); len(got) != 0 {
		t.Errorf("environment list: %v", got)
	}
	if _, err := r.eng.SaveEnvironmentSnapshot(ctx, "shop", api.SnapshotTempPrefix+"x", saveReq()); !isKind(err, engine.KindInvalid) {
		t.Errorf("a reserved name: %v", err)
	}
	if _, err := r.eng.SaveSnapshot(ctx, "shop", "web", api.SnapshotTempPrefix+"x", api.SnapshotSaveRequest{}); !isKind(err, engine.KindInvalid) {
		t.Errorf("a reserved name on one machine: %v", err)
	}
}

func TestEnvironmentSnapshotConflicts(t *testing.T) {
	ctx := context.Background()
	t.Run("no machine exists", func(t *testing.T) {
		r := newRig(t)
		r.put("shop", machineSpec("web"))
		if _, err := r.eng.SaveEnvironmentSnapshot(ctx, "shop", "s1", saveReq()); !isKind(err, engine.KindConflict) {
			t.Errorf("%v", err)
		}
	})
	t.Run("a named machine doesn't exist", func(t *testing.T) {
		r, _, _ := pair(t)
		r.put("shop", machineSpec("web"), machineSpec("db"), machineSpec("cache"))
		_, err := r.eng.SaveEnvironmentSnapshot(ctx, "shop", "s1", saveReq(func(q *api.EnvSnapshotSaveRequest) { q.Machines = []api.Name{"web", "cache"} }))
		if !isKind(err, engine.KindConflict) || !strings.Contains(err.Error(), "cache") {
			t.Errorf("%v", err)
		}
	})
	t.Run("without machines it skips those that don't exist and says so", func(t *testing.T) {
		r, _, _ := pair(t)
		r.put("shop", machineSpec("web"), machineSpec("db"), machineSpec("cache"))
		op := r.saveEnv("s1", saveReq())
		if op.Status != api.OpSucceeded || !strings.Contains(r.steps(op.ID), "cache") {
			t.Errorf("%s %s\n%s", op.Status, op.Error, r.steps(op.ID))
		}
		list, _ := r.eng.ListEnvironmentSnapshots(ctx, "shop")
		if len(list) != 1 || !list[0].Complete {
			t.Errorf("%+v", list)
		}
	})
	t.Run("the name is taken", func(t *testing.T) {
		r, _, _ := pair(t)
		r.ok(r.eng.SaveSnapshot(ctx, "shop", "db", "s1", api.SnapshotSaveRequest{}))
		_, err := r.eng.SaveEnvironmentSnapshot(ctx, "shop", "s1", saveReq())
		if !isKind(err, engine.KindConflict) || !strings.Contains(err.Error(), "db") {
			t.Errorf("%v", err)
		}
		if r.inc.CallCount("SetState freeze") != 0 {
			t.Error("something was changed before the refusal")
		}
	})
	t.Run("unknown environment", func(t *testing.T) {
		r := newRig(t)
		if _, err := r.eng.SaveEnvironmentSnapshot(ctx, "nope", "s1", saveReq()); !isKind(err, engine.KindNotFound) {
			t.Errorf("%v", err)
		}
	})
	t.Run("delete of a snapshot nobody has", func(t *testing.T) {
		r, _, _ := pair(t)
		if _, err := r.eng.DeleteEnvironmentSnapshot(ctx, "shop", "s1"); !isKind(err, engine.KindNotFound) {
			t.Errorf("%v", err)
		}
	})
}

// A name saved on one machine at a time is listed, incomplete, and can't be
// restored for the whole environment.
func TestIncompleteSnapshotSets(t *testing.T) {
	r, web, db := pair(t)
	ctx := context.Background()
	r.ok(r.eng.SaveSnapshot(ctx, "shop", "web", "only-web", api.SnapshotSaveRequest{}))
	list, err := r.eng.ListEnvironmentSnapshots(ctx, "shop")
	if err != nil || len(list) != 1 || list[0].Complete || len(list[0].Machines) != 1 || list[0].Machines[0].Name != "web" {
		t.Fatalf("%+v %v", list, err)
	}
	stops := r.inc.CallCount("SetState stop")
	_, err = r.eng.RestoreEnvironmentSnapshot(ctx, "shop", "only-web", restoreReq())
	if !isKind(err, engine.KindConflict) || !strings.Contains(err.Error(), "db") || strings.Contains(err.Error(), "web,") {
		t.Fatalf("%v", err)
	}
	if r.inc.CallCount("SetState stop") != stops || r.inc.CallCount("RestoreSnapshot") != 0 {
		t.Error("the refusal came after something was changed")
	}
	op := r.ok(r.eng.RestoreEnvironmentSnapshot(ctx, "shop", "only-web", restoreReq(func(q *api.EnvSnapshotRestoreRequest) { q.Machines = []api.Name{"web"} })))
	if r.status(web) != iapi.Running || r.inc.CallCount("RestoreSnapshot "+db) != 0 {
		t.Errorf("web %v, db restored %d", r.status(web), r.inc.CallCount("RestoreSnapshot "+db))
	}
	_ = op
	r.ok(r.eng.DeleteEnvironmentSnapshot(ctx, "shop", "only-web"))
	if got := r.snapNames(web); len(got) != 0 {
		t.Errorf("%v", got)
	}
}

// A restore brings back what the snapshot had, and the marks of whatever was
// going on when it was taken must not come with it.
func TestRestoredMachinesDoNotKeepStaleMarks(t *testing.T) {
	r, web, db := pair(t)
	ctx := context.Background()
	if op := r.saveEnv("s1", saveReq()); op.Status != api.OpSucceeded {
		t.Fatal(op.Error)
	}
	// What a snapshot taken in the middle of other work holds.
	for _, inst := range []string{web, db} {
		i, _ := r.inc.Instance(inst)
		put := i.Writable()
		put.Config[machine.KeyPaused] = "an-old-operation"
		put.Config[machine.KeySuspend] = "true"
		put.Config[machine.KeyCreating] = "another-one"
		if err := r.inc.UpdateInstance(ctx, inst, put, ""); err != nil {
			t.Fatal(err)
		}
		if err := r.inc.DeleteSnapshot(ctx, inst, "s1"); err != nil {
			t.Fatal(err)
		}
		if err := r.inc.CreateSnapshot(ctx, inst, iapi.InstanceSnapshotsPost{Name: "s1"}); err != nil {
			t.Fatal(err)
		}
	}
	r.ok(r.eng.RestoreEnvironmentSnapshot(ctx, "shop", "s1", restoreReq()))
	for _, inst := range []string{web, db} {
		for _, k := range []string{machine.KeyPaused, machine.KeySuspend, machine.KeyCreating} {
			if v := r.key(inst, k); v != "" {
				t.Errorf("%s kept %s=%q", inst, k, v)
			}
		}
		if r.status(inst) != iapi.Running {
			t.Errorf("%s is %v", inst, r.status(inst))
		}
	}

	// The same goes for restoring one machine.
	i, _ := r.inc.Instance(web)
	put := i.Writable()
	put.Config[machine.KeyPaused] = "again"
	_ = r.inc.UpdateInstance(ctx, web, put, "")
	_ = r.inc.DeleteSnapshot(ctx, web, "s1")
	_ = r.inc.CreateSnapshot(ctx, web, iapi.InstanceSnapshotsPost{Name: "s1"})
	r.ok(r.eng.RestoreSnapshot(ctx, "shop", "web", "s1", api.SnapshotRestoreRequest{Start: true, Provision: api.ProvisionNever}))
	if v := r.key(web, machine.KeyPaused); v != "" {
		t.Errorf("a single restore kept the pause mark %q", v)
	}
}

// When one machine can't be restored none is started, the error says which
// were restored, and repeating the request finishes the job.
func TestEnvironmentRestoreThatFailsStartsNothing(t *testing.T) {
	r, web, db := pair(t)
	ctx := context.Background()
	if op := r.saveEnv("s1", saveReq()); op.Status != api.OpSucceeded {
		t.Fatal(op.Error)
	}
	r.inc.FailNext("RestoreSnapshot", db, errors.New("pool is gone"), 1)
	starts := r.inc.CallCount("SetState start")
	op, err := r.eng.RestoreEnvironmentSnapshot(ctx, "shop", "s1", restoreReq())
	if err != nil {
		t.Fatal(err)
	}
	got := r.waitID(op.ID)
	if got.Status != api.OpFailed || !strings.Contains(got.Error, "restored: web") || !strings.Contains(got.Error, "pool is gone") {
		t.Fatalf("%s: %q", got.Status, got.Error)
	}
	if r.inc.CallCount("SetState start") != starts || r.status(web) != iapi.Stopped || r.status(db) != iapi.Stopped {
		t.Errorf("a machine was started: web %v, db %v", r.status(web), r.status(db))
	}
	r.ok(r.eng.RestoreEnvironmentSnapshot(ctx, "shop", "s1", restoreReq()))
	if r.status(web) != iapi.Running || r.status(db) != iapi.Running {
		t.Errorf("web %v, db %v", r.status(web), r.status(db))
	}
}

// The three stages of a restore, each cut short by the daemon stopping.
func TestEnvironmentRestoreInterruptedAtEachStage(t *testing.T) {
	prep := func(t *testing.T) (*rig, string, string) {
		r, web, db := pair(t)
		if op := r.saveEnv("s1", saveReq()); op.Status != api.OpSucceeded {
			t.Fatal(op.Error)
		}
		return r, web, db
	}
	ctx := context.Background()

	t.Run("while stopping", func(t *testing.T) {
		r, _, _ := prep(t)
		started := r.onFirst("SetState stop", func() { r.inc.SetLatency(2 * time.Second) })
		op, err := r.eng.RestoreEnvironmentSnapshot(ctx, "shop", "s1", restoreReq())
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
		if got.Status != api.OpFailed || !strings.Contains(got.Error, "repeat the request") {
			t.Fatalf("%s: %q", got.Status, got.Error)
		}
		if n := r.inc.CallCount("RestoreSnapshot"); n != 0 {
			t.Errorf("%d restores", n)
		}
	})

	t.Run("while restoring", func(t *testing.T) {
		r, web, db := prep(t)
		started := r.onFirst("RestoreSnapshot", func() { r.inc.SetLatency(300 * time.Millisecond) })
		op, err := r.eng.RestoreEnvironmentSnapshot(ctx, "shop", "s1", restoreReq())
		if err != nil {
			t.Fatal(err)
		}
		<-started
		if _, err := r.shutdown(10 * time.Second); err != nil {
			t.Fatal(err)
		}
		r.inc.SetLatency(0)
		r.startAgain()
		if got := r.waitID(op.ID); got.Status != api.OpSucceeded {
			t.Fatalf("%s: %s", got.Status, got.Error)
		}
		if n := r.inc.CallCount("RestoreSnapshot"); n != 2 {
			t.Errorf("%d restores for two machines", n)
		}
		if r.status(web) != iapi.Running || r.status(db) != iapi.Running {
			t.Errorf("web %v, db %v", r.status(web), r.status(db))
		}
	})

	t.Run("while starting", func(t *testing.T) {
		r, web, db := prep(t)
		started := r.onFirst("SetState start", func() { r.inc.SetLatency(2 * time.Second) })
		op, err := r.eng.RestoreEnvironmentSnapshot(ctx, "shop", "s1", restoreReq())
		if err != nil {
			t.Fatal(err)
		}
		<-started
		d, err := r.shutdown(10 * time.Second)
		if err != nil || d > time.Second {
			t.Fatalf("the shutdown took %s: %v", d, err)
		}
		r.inc.SetLatency(0)
		r.startAgain()
		if got := r.waitID(op.ID); got.Status != api.OpSucceeded {
			t.Fatalf("%s: %s", got.Status, got.Error)
		}
		// Restoring again would have thrown away what the started machine
		// has written since.
		if n := r.inc.CallCount("RestoreSnapshot"); n != 2 {
			t.Errorf("%d restores for two machines", n)
		}
		if r.status(web) != iapi.Running || r.status(db) != iapi.Running {
			t.Errorf("web %v, db %v", r.status(web), r.status(db))
		}
	})
}

// A stop while the machines are frozen: the save is short, so the daemon waits
// for it; if that takes too long the machines are thawed and nothing is kept.
func TestShutdownDuringEnvironmentSnapshot(t *testing.T) {
	ctx := context.Background()
	t.Run("finishes within the bound", func(t *testing.T) {
		r, web, db := pair(t)
		started := r.onFirst("CreateSnapshot", func() { r.inc.SetLatency(100 * time.Millisecond) })
		op, err := r.eng.SaveEnvironmentSnapshot(ctx, "shop", "s1", saveReq())
		if err != nil {
			t.Fatal(err)
		}
		<-started
		if _, err := r.shutdown(10 * time.Second); err != nil {
			t.Fatal(err)
		}
		if got, _ := r.ops.Get(op.ID); got.Status != api.OpSucceeded {
			t.Fatalf("%s: %s", got.Status, got.Error)
		}
		for _, inst := range []string{web, db} {
			if r.status(inst) != iapi.Running || !slices.Equal(r.snapNames(inst), []string{"s1"}) {
				t.Errorf("%s: %v %v", inst, r.status(inst), r.snapNames(inst))
			}
		}
	})
	t.Run("takes too long", func(t *testing.T) {
		r, web, db := pair(t)
		started := r.onFirst("CreateSnapshot", func() { r.inc.SetLatency(5 * time.Second) })
		op, err := r.eng.SaveEnvironmentSnapshot(ctx, "shop", "s1", saveReq())
		if err != nil {
			t.Fatal(err)
		}
		<-started
		// Both snapshots are under way, slowly; what comes after is quick.
		time.Sleep(50 * time.Millisecond)
		r.inc.SetLatency(0)
		_, _ = r.shutdown(150 * time.Millisecond)
		for _, inst := range []string{web, db} {
			if r.status(inst) != iapi.Running || r.key(inst, machine.KeyPaused) != "" {
				t.Errorf("%s is %v, marker %q", inst, r.status(inst), r.key(inst, machine.KeyPaused))
			}
		}
		r.startAgain()
		if got := r.waitID(op.ID); got.Status != api.OpFailed {
			t.Fatalf("%s: %s", got.Status, got.Error)
		}
		for _, inst := range []string{web, db} {
			if len(r.snapNames(inst)) != 0 {
				t.Errorf("%s has %v", inst, r.snapNames(inst))
			}
		}
	})
}

func TestEnvironmentSnapshotDelete(t *testing.T) {
	r, web, db := pair(t)
	ctx := context.Background()
	if op := r.saveEnv("s1", saveReq()); op.Status != api.OpSucceeded {
		t.Fatal(op.Error)
	}
	r.ok(r.eng.SaveSnapshot(ctx, "shop", "web", "keep", api.SnapshotSaveRequest{}))
	r.ok(r.eng.DeleteEnvironmentSnapshot(ctx, "shop", "s1"))
	if got := r.snapNames(web); !slices.Equal(got, []string{"keep"}) {
		t.Errorf("web %v", got)
	}
	if got := r.snapNames(db); len(got) != 0 {
		t.Errorf("db %v", got)
	}
}
