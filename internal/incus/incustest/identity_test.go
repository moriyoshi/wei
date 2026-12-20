package incustest_test

import (
	"context"
	"testing"

	"github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/internal/incus/incustest"
)

// Like Incus: an instance has an id (volatile.uuid) that stays through a restore of a snapshot, whose generation id
// (volatile.uuid.generation) changes; an instance made anew under the same name has another id.
func TestInstanceIDStaysThroughARestoreAndNotThroughARecreate(t *testing.T) {
	ctx := context.Background()
	f := incustest.New()
	newVM(t, f, "a", "container", false)
	get := func() (string, string) {
		in, _, err := f.GetInstance(ctx, "a")
		if err != nil {
			t.Fatal(err)
		}
		return in.Config["volatile.uuid"], in.Config["volatile.uuid.generation"]
	}
	id1, gen1 := get()
	if id1 == "" || gen1 == "" {
		t.Fatalf("no ids: %q %q", id1, gen1)
	}
	if err := f.CreateSnapshot(ctx, "a", api.InstanceSnapshotsPost{Name: "s"}); err != nil {
		t.Fatal(err)
	}
	if err := f.RestoreSnapshot(ctx, "a", "s", false); err != nil {
		t.Fatal(err)
	}
	id2, gen2 := get()
	if id2 != id1 || gen2 == gen1 {
		t.Errorf("after a restore: id %q (was %q), generation %q (was %q)", id2, id1, gen2, gen1)
	}
	if err := f.DeleteInstance(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	newVM(t, f, "a", "container", false)
	if id3, _ := get(); id3 == "" || id3 == id1 {
		t.Errorf("a new instance under the same name has id %q (the old one %q)", id3, id1)
	}
}
