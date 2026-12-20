package volumes_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
)

func (r *rig) removeEnvironment() {
	r.h.mu.Lock()
	r.h.gone = true
	r.h.mu.Unlock()
}

func (r *rig) makeEnvironmentAgain() {
	r.h.mu.Lock()
	r.h.gone = false
	r.h.mu.Unlock()
}

// An environment removed with its volumes kept: they stay, are listed and deleted by name while it is gone, take no other change, are not
// removed for want of machines, and belong to an environment of that name that is made again.
func TestVolumesOfARemovedEnvironmentCanBeKept(t *testing.T) {
	r := newRig(t, "web")
	ctx := context.Background()
	r.create(api.VolumeRequest{Name: "data", Members: []api.VolumeMemberSpec{{Machine: "web"}}})
	r.create(api.VolumeRequest{Name: "app", Kind: api.VolumeConfig, Members: []api.VolumeMemberSpec{{Machine: "web"}}, Files: []api.VolumeFileRequest{{Key: "k", Content: s("v")}}})
	r.create(api.VolumeRequest{Name: "tok", Kind: api.VolumeSecret, Files: []api.VolumeFileRequest{{Key: "t", Content: s("s3cret")}}})
	r.removeEnvironment()
	r.s.KeepEnvironment(ctx, "shop")
	// The reconcile does not remove them, however often it looks.
	for i := 0; i < 6; i++ {
		r.s.Reconcile(ctx)
	}
	vs, err := r.s.List(ctx, "shop")
	if err != nil || len(vs) != 3 {
		t.Fatalf("kept: %+v %v", vs, err)
	}
	for _, v := range vs {
		if v.Name == "data" && (len(v.Members) != 1 || v.Members[0].Machine != "web") {
			t.Errorf("a member was dropped: %+v", v.Members)
		}
	}
	if _, err := r.s.Get(ctx, "shop", "app"); err != nil {
		t.Errorf("get: %v", err)
	}
	// Nothing else changes while the environment is gone.
	_, err = r.s.Create(ctx, "shop", api.VolumeRequest{Name: "more"}, "person")
	var ee *engine.Error
	if !errors.As(err, &ee) || ee.Kind != engine.KindNotFound {
		t.Errorf("a volume made in a removed environment: %v", err)
	}
	if _, err := r.s.Files(ctx, "shop", "tok"); err == nil {
		t.Error("files of a secret read in a removed environment")
	}
	// The audit says it.
	found := false
	for _, e := range r.changes().Entries {
		found = found || (e.Action == "keep" && strings.Contains(e.Detail, "3 volume"))
	}
	if !found {
		t.Errorf("no audit line for the keep: %+v", r.changes().Entries)
	}
	// One is deleted by name.
	if err := r.s.Delete(ctx, "shop", "tok", "person"); err != nil {
		t.Fatal(err)
	}
	if vs, _ := r.s.List(ctx, "shop"); len(vs) != 2 {
		t.Fatalf("%+v", vs)
	}
	// The environment is made again: the volumes are its again, and the machine of the same name has them.
	r.makeEnvironmentAgain()
	r.h.start("web")
	r.s.Reconcile(ctx)
	r.wantFile("web", "/mnt/volumes/app/k", "v")
	if vs, err := r.s.List(ctx, "shop"); err != nil || len(vs) != 2 {
		t.Fatalf("%+v %v", vs, err)
	}
	// And they are an ordinary environment's again: the last machine's destroy removes them.
	r.removeEnvironment()
	r.makeEnvironmentAgain()
	r.h.mu.Lock()
	delete(r.h.ms, "web")
	r.h.mu.Unlock()
	r.s.MachineGone(ctx, "shop", "web")
	if vs, _ := r.s.List(ctx, "shop"); len(vs) != 0 {
		t.Fatalf("an environment that was made again keeps its volumes for good: %+v", vs)
	}
}

// Removed with the choice "delete", they go with it; a waiting request goes too.
func TestVolumesOfARemovedEnvironmentCanBeDeleted(t *testing.T) {
	r := askRig(t, 0, "web")
	ctx := context.Background()
	r.create(api.VolumeRequest{Name: "data"})
	r.create(api.VolumeRequest{Name: "app", Kind: api.VolumeConfig})
	r.agentReady("web")
	a := r.ask("web", "mount", "app")
	r.waiting(1)
	r.removeEnvironment()
	r.s.ForgetEnvironment(ctx, "shop")
	a.wait(t) // the program is told nobody answered
	if vs, err := r.s.List(ctx, "shop"); err == nil && len(vs) != 0 {
		t.Fatalf("%+v", vs)
	}
	if got := r.s.Requests("shop"); len(got) > 0 && got[0].State == api.VolumeAskWaiting {
		t.Fatalf("a card waits for a removed environment: %+v", got)
	}
}
