package volumes_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/volumes"
)

func wantConflict(t *testing.T, err error, code string) *engine.Error {
	t.Helper()
	var ee *engine.Error
	if !errors.As(err, &ee) || ee.Kind != engine.KindConflict || ee.Code != code {
		t.Fatalf("want a conflict %q, got %v", code, err)
	}
	return ee
}

// A config volume's files are the daemon's, and so are its snapshots: saved, listed newest first, restored (the machines have the old
// files again, under a new generation) and deleted.
func TestAConfigVolumeSnapshotIsSavedRestoredAndDeleted(t *testing.T) {
	r := newRig(t, "web")
	ctx := context.Background()
	r.create(api.VolumeRequest{Name: "app", Kind: api.VolumeConfig, Members: []api.VolumeMemberSpec{{Machine: "web"}},
		Files: []api.VolumeFileRequest{{Key: "app.yml", Content: s("a: 1\n")}, {Key: "keep", Content: s("k")}}})
	r.wantFile("web", "/mnt/volumes/app/app.yml", "a: 1\n")
	sn, err := r.s.SaveSnapshot(ctx, "shop", "app", "before", "person")
	if err != nil || sn.Kind != api.VolumeConfig || sn.Files != 2 || sn.SizeBytes != 6 {
		t.Fatalf("save: %+v %v", sn, err)
	}
	if _, err := r.s.SaveSnapshot(ctx, "shop", "app", "before", "person"); err == nil || !strings.Contains(err.Error(), "already") {
		t.Fatalf("the same name twice: %v", err)
	}
	if _, err := r.s.SaveSnapshot(ctx, "shop", "app", "bad name", "person"); err == nil || !strings.Contains(err.Error(), "/name") {
		t.Fatalf("a bad name: %v", err)
	}
	if _, err := r.s.Patch(ctx, "shop", "app", api.VolumePatch{Files: []api.VolumeFileRequest{{Key: "app.yml", Content: s("a: 2\n")}, {Key: "keep", Remove: true}, {Key: "new", Content: s("n")}}}, "person"); err != nil {
		t.Fatal(err)
	}
	r.wantFile("web", "/mnt/volumes/app/app.yml", "a: 2\n")
	if _, err := r.s.SaveSnapshot(ctx, "shop", "app", "later", "person"); err != nil {
		t.Fatal(err)
	}
	list, err := r.s.Snapshots(ctx, "shop", "app")
	if err != nil || len(list) != 2 || list[0].Name != "later" || list[1].Name != "before" {
		t.Fatalf("list (newest first): %+v %v", list, err)
	}
	v, err := r.s.RestoreSnapshot(ctx, "shop", "app", "before", "person")
	if err != nil || v.Generation != 3 {
		t.Fatalf("restore: %+v %v", v, err)
	}
	r.wantFile("web", "/mnt/volumes/app/app.yml", "a: 1\n")
	r.wantFile("web", "/mnt/volumes/app/keep", "k")
	r.wantGone("web", "/mnt/volumes/app/new")
	// The snapshots are still there, and the restore is in the change log.
	if list, _ = r.s.Snapshots(ctx, "shop", "app"); len(list) != 2 {
		t.Fatalf("the restore removed a snapshot: %+v", list)
	}
	var saw []string
	for _, e := range r.changes().Entries {
		saw = append(saw, e.Action+":"+e.Outcome)
	}
	for _, want := range []string{"snapshot:ok", "restore:ok"} {
		if !strings.Contains(strings.Join(saw, " "), want) {
			t.Errorf("the change log has no %s: %v", want, saw)
		}
	}
	if _, err := r.s.RestoreSnapshot(ctx, "shop", "app", "nosuch", "person"); err == nil || !strings.Contains(err.Error(), "no snapshot") {
		t.Fatalf("restore of a missing snapshot: %v", err)
	}
	if err := r.s.DeleteSnapshot(ctx, "shop", "app", "before", "person"); err != nil {
		t.Fatal(err)
	}
	if err := r.s.DeleteSnapshot(ctx, "shop", "app", "before", "person"); err == nil {
		t.Fatal("deleted twice")
	}
	if list, _ = r.s.Snapshots(ctx, "shop", "app"); len(list) != 1 || list[0].Name != "later" {
		t.Fatalf("after the delete: %+v", list)
	}
	// They are the daemon's records: they survive a restart of the daemon, and go with the volume.
	r.reopen()
	if list, _ = r.s.Snapshots(ctx, "shop", "app"); len(list) != 1 {
		t.Fatalf("after a restart: %+v", list)
	}
	if err := r.s.Delete(ctx, "shop", "app", "person"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.Snapshots(ctx, "shop", "app"); err == nil {
		t.Fatal("a deleted volume has snapshots")
	}
}

// A secret volume has no snapshots: a restore would bring back values a person set aside, and nothing shows what a snapshot holds.
func TestASecretVolumeHasNoSnapshotsAndTheValuesStayOut(t *testing.T) {
	r := newRig(t, "web")
	ctx := context.Background()
	r.create(api.VolumeRequest{Name: "tok", Kind: api.VolumeSecret, Members: []api.VolumeMemberSpec{{Machine: "web"}},
		Files: []api.VolumeFileRequest{{Key: "t", Content: s("PLANTED-s3cret")}}})
	_, err := r.s.SaveSnapshot(ctx, "shop", "tok", "x", "person")
	wantConflict(t, err, api.CodeVolumeNoSnapshots)
	_, err = r.s.Snapshots(ctx, "shop", "tok")
	wantConflict(t, err, api.CodeVolumeNoSnapshots)
	_, err = r.s.RestoreSnapshot(ctx, "shop", "tok", "x", "person")
	wantConflict(t, err, api.CodeVolumeNoSnapshots)
	wantConflict(t, r.s.DeleteSnapshot(ctx, "shop", "tok", "x", "person"), api.CodeVolumeNoSnapshots)
	// A config volume's snapshot holds its files, and a person can read them (a config volume's files are readable); nothing of a secret
	// volume is in any record of the snapshots.
	for _, e := range r.changes().Entries {
		if strings.Contains(fmt.Sprint(e), "PLANTED") {
			t.Fatalf("a secret value is in the change log: %+v", e)
		}
	}
}

// Snapshots are bounded: a number for any volume, and the bytes that a config volume's snapshots hold together.
func TestSnapshotsAreBounded(t *testing.T) {
	r := newRig(t, "web")
	ctx := context.Background()
	r.create(api.VolumeRequest{Name: "app", Kind: api.VolumeConfig, Files: []api.VolumeFileRequest{{Key: "k", Content: s("v")}}})
	for i := 0; i < api.MaxVolumeSnapshots; i++ {
		if _, err := r.s.SaveSnapshot(ctx, "shop", "app", fmt.Sprintf("s%02d", i), "person"); err != nil {
			t.Fatalf("snapshot %d: %v", i, err)
		}
	}
	if _, err := r.s.SaveSnapshot(ctx, "shop", "app", "one-too-many", "person"); err == nil || !strings.Contains(err.Error(), "the most there are") {
		t.Fatalf("the %dth snapshot: %v", api.MaxVolumeSnapshots+1, err)
	}
	r.create(api.VolumeRequest{Name: "big", Kind: api.VolumeConfig, Files: []api.VolumeFileRequest{{Key: "blob", Content: s(strings.Repeat("x", api.MaxVolumeFileBytes))}, {Key: "b2", Content: s(strings.Repeat("y", api.MaxVolumeFileBytes))}, {Key: "b3", Content: s(strings.Repeat("z", api.MaxVolumeFileBytes))}}})
	if _, err := r.s.SaveSnapshot(ctx, "shop", "big", "one", "person"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.SaveSnapshot(ctx, "shop", "big", "two", "person"); err != nil {
		t.Fatal(err) // 6 MiB held: under the 8 MiB there may be
	}
	if _, err := r.s.SaveSnapshot(ctx, "shop", "big", "three", "person"); err == nil || !strings.Contains(err.Error(), "delete one first") {
		t.Fatalf("a snapshot over the bytes there may be: %v", err)
	}
}

// A shared volume is restored only when no machine that has it runs. The refusal names the machines and nothing is stopped or detached.
func TestASharedVolumeIsNotRestoredUnderRunningMachines(t *testing.T) {
	r := newRig(t, "web", "db", "off")
	ctx := context.Background()
	r.create(api.VolumeRequest{Name: "data", Members: []api.VolumeMemberSpec{{Machine: "web"}, {Machine: "db"}, {Machine: "off", Mount: api.MountOnDemand}}})
	r.h.stop("off")
	if _, err := r.s.SaveSnapshot(ctx, "shop", "data", "clean", "person"); err != nil {
		t.Fatalf("a snapshot of a volume that machines use: %v", err)
	}
	_, err := r.s.RestoreSnapshot(ctx, "shop", "data", "clean", "person")
	ee := wantConflict(t, err, api.CodeVolumeRunning)
	if !strings.Contains(ee.Message, "db, web") || strings.Contains(ee.Message, "off") || !strings.Contains(ee.Message, "wei halt db web") {
		t.Fatalf("the refusal must name the running machines that have it (and only those): %s", ee.Message)
	}
	// Nothing was changed on them.
	if v, _ := r.s.Get(ctx, "shop", "data"); len(v.Members) != 3 {
		t.Fatalf("members: %+v", v.Members)
	}
	r.h.stop("web")
	_, err = r.s.RestoreSnapshot(ctx, "shop", "data", "clean", "person")
	if ee = wantConflict(t, err, api.CodeVolumeRunning); !strings.Contains(ee.Message, "db") || strings.Contains(ee.Message, "web") {
		t.Fatalf("only db runs now: %s", ee.Message)
	}
	r.h.stop("db")
	if _, err := r.s.RestoreSnapshot(ctx, "shop", "data", "clean", "person"); err != nil {
		t.Fatalf("with every machine stopped: %v", err)
	}
	// The log has the refusals and the restore.
	var refused, ok int
	for _, e := range r.changes().Entries {
		if e.Action == "restore" && e.Outcome == "refused" {
			refused++
		}
		if e.Action == "restore" && e.Outcome == "ok" {
			ok++
		}
	}
	if refused != 2 || ok != 1 {
		t.Fatalf("the change log: %d refused, %d ok", refused, ok)
	}
}

// What Incus says is believed over what the daemon saw: a restore that Incus refuses for a running instance is the same refusal.
type runningStorage struct{ *volumes.MemStorage }

func (runningStorage) Restore(context.Context, string, string, string) error {
	return volumes.ErrRunning
}

func TestIncusRefusingARestoreIsTheSameRefusal(t *testing.T) {
	r := newRigWith(t, func(o *volumes.Options) { o.Storage = runningStorage{volumes.NewMemStorage()} }, "web")
	ctx := context.Background()
	r.create(api.VolumeRequest{Name: "data"})
	r.h.stop("web")
	if _, err := r.s.SaveSnapshot(ctx, "shop", "data", "s", "person"); err != nil {
		t.Fatal(err)
	}
	_, err := r.s.RestoreSnapshot(ctx, "shop", "data", "s", "person")
	wantConflict(t, err, api.CodeVolumeRunning)
}

// A kept volume (its environment was removed) can be listed and its snapshots deleted, and answers nothing else.
func TestSnapshotsOfAKeptVolumeCanBeListedAndDeletedOnly(t *testing.T) {
	r := newRig(t, "web")
	ctx := context.Background()
	r.create(api.VolumeRequest{Name: "app", Kind: api.VolumeConfig, Files: []api.VolumeFileRequest{{Key: "k", Content: s("v")}}})
	r.create(api.VolumeRequest{Name: "data"})
	for _, n := range []string{"app", "data"} {
		if _, err := r.s.SaveSnapshot(ctx, "shop", n, "s1", "person"); err != nil {
			t.Fatal(err)
		}
	}
	r.removeEnvironment()
	r.s.KeepEnvironment(ctx, "shop")
	for _, n := range []string{"app", "data"} {
		if list, err := r.s.Snapshots(ctx, "shop", n); err != nil || len(list) != 1 {
			t.Fatalf("%s: kept snapshots: %+v %v", n, list, err)
		}
		var ee *engine.Error
		if _, err := r.s.SaveSnapshot(ctx, "shop", n, "s2", "person"); !errors.As(err, &ee) || ee.Kind != engine.KindNotFound {
			t.Errorf("%s: a snapshot taken of a kept volume: %v", n, err)
		}
		if _, err := r.s.RestoreSnapshot(ctx, "shop", n, "s1", "person"); !errors.As(err, &ee) || ee.Kind != engine.KindNotFound {
			t.Errorf("%s: a kept volume restored: %v", n, err)
		}
		if err := r.s.DeleteSnapshot(ctx, "shop", n, "s1", "person"); err != nil {
			t.Errorf("%s: delete of a kept volume's snapshot: %v", n, err)
		}
		if list, _ := r.s.Snapshots(ctx, "shop", n); len(list) != 0 {
			t.Errorf("%s: %+v", n, list)
		}
	}
}

// A snapshot of a shared volume counts at its volume's size in volumes.max_total_bytes (Incus can't say what a snapshot holds); a
// snapshot, a resize and a new volume that would pass the cap are refused naming it, and a delete gives the space back.
func TestSnapshotsCountAtTheirVolumesSizeInTheCap(t *testing.T) {
	r := newRigWith(t, func(o *volumes.Options) { o.MaxTotalBytes = 5 << 30 }, "web")
	ctx := context.Background()
	r.create(api.VolumeRequest{Name: "a", SizeBytes: 2 << 30})
	if _, err := r.s.SaveSnapshot(ctx, "shop", "a", "s1", "person"); err != nil {
		t.Fatal(err)
	}
	set := r.s.Settings()
	if set.TotalBytes != 4<<30 || set.SnapshotBytes != 2<<30 || set.SnapshotCount != 1 {
		t.Fatalf("the cap with a snapshot: %+v", set)
	}
	if v, _ := r.s.Get(ctx, "shop", "a"); v.SnapshotCount != 1 || v.SnapshotBytes != 2<<30 {
		t.Fatalf("the volume: %+v", v)
	}
	// 4 + 2 > 5: a second snapshot is refused, naming the cap; the same name is a conflict before the cap is.
	_, err := r.s.SaveSnapshot(ctx, "shop", "a", "s2", "person")
	if ee := wantConflict(t, err, api.CodeVolumeCapReached); !strings.Contains(ee.Message, "volumes.max_total_bytes") {
		t.Fatalf("the refusal must name the setting: %s", ee.Message)
	}
	if _, err := r.s.SaveSnapshot(ctx, "shop", "a", "s1", "person"); err == nil || !strings.Contains(err.Error(), "already") {
		t.Fatalf("the same name: %v", err)
	}
	// A new volume and a resize count the snapshots too: 1 GiB more fits (5), 2 GiB does not; growing "a" by 1 GiB costs 2 (it has a snapshot).
	r.create(api.VolumeRequest{Name: "b", SizeBytes: 1 << 30})
	if _, err := r.s.Create(ctx, "shop", api.VolumeRequest{Name: "c", SizeBytes: 1 << 20}, "person"); err == nil || !strings.Contains(err.Error(), "volumes.max_total_bytes") {
		t.Fatalf("a new volume over the cap: %v", err)
	}
	if err := r.s.DeleteSnapshot(ctx, "shop", "a", "s1", "person"); err != nil {
		t.Fatal(err)
	}
	if set := r.s.Settings(); set.TotalBytes != 3<<30 || set.SnapshotCount != 0 {
		t.Fatalf("after the delete: %+v", set)
	}
	if _, err := r.s.SaveSnapshot(ctx, "shop", "a", "s1", "person"); err != nil {
		t.Fatal(err) // 3 + 2 = 5 fits exactly
	}
	if _, err := r.s.Patch(ctx, "shop", "a", api.VolumePatch{SizeBytes: 3 << 30}, "person"); err == nil || !strings.Contains(err.Error(), "snapshot") {
		t.Fatalf("growing a volume whose snapshot counts too: %v", err) // 5 + 2*1 > 5
	}
	// What was counted survives a restart, and the change log has the refusals.
	r.reopen()
	if set := r.s.Settings(); set.TotalBytes != 5<<30 || set.SnapshotCount != 1 {
		t.Fatalf("after a restart: %+v", set)
	}
	var refused int
	for _, e := range r.changes().Entries {
		if e.Action == "snapshot" && e.Outcome == "refused" {
			refused++
		}
	}
	if refused < 2 {
		t.Errorf("the change log has %d refused snapshots", refused)
	}
}

// A config volume's snapshots are the daemon's copies, outside the pool: they count for nothing.
func TestConfigSnapshotsAreNotInTheCap(t *testing.T) {
	r := newRigWith(t, func(o *volumes.Options) { o.MaxTotalBytes = 1 << 30 }, "web")
	r.create(api.VolumeRequest{Name: "app", Kind: api.VolumeConfig, Files: []api.VolumeFileRequest{{Key: "k", Content: s("v")}}})
	if _, err := r.s.SaveSnapshot(context.Background(), "shop", "app", "s", "person"); err != nil {
		t.Fatal(err)
	}
	if set := r.s.Settings(); set.TotalBytes != 0 || set.SnapshotCount != 0 {
		t.Fatalf("%+v", set)
	}
	if v, _ := r.s.Get(context.Background(), "shop", "app"); v.SnapshotCount != 1 || v.SnapshotBytes != 0 {
		t.Fatalf("%+v", v)
	}
}
