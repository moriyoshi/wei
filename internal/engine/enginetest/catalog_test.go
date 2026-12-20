package enginetest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/catalog/build"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/operation"
	"github.com/moriyoshi/wei/internal/state"
)

func catFake(t *testing.T) (*Fake, *operation.Manager) {
	t.Helper()
	st, err := state.Open(t.TempDir())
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

func waitDone(t *testing.T, mgr *operation.Manager, id string) api.Operation {
	t.Helper()
	for i := 0; i < 2000; i++ {
		op, err := mgr.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if op.Status != api.OpRunning {
			return op
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the operation did not end")
	return api.Operation{}
}

func TestFakeBuildsStagesAndKnowsItIsBuilt(t *testing.T) {
	f, mgr := catFake(t)
	ctx := context.Background()
	op, err := f.CreateCatalogBox(ctx, api.CatalogBoxCreate{Catalog: api.CatalogSource{Name: "base"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := waitDone(t, mgr, op.ID); got.Status != api.OpSucceeded {
		t.Fatalf("%+v", got)
	}
	want := []build.Stage{build.StageResolve, build.StageLaunch, build.StageIsolate, build.StageBuild, build.StageStop, build.StagePublish}
	got := f.CatalogStages()
	if len(got) != len(want) {
		t.Fatalf("%v", got)
	}
	cs, _ := f.ListCatalog(ctx, false)
	if b := cs[0].Boxes[0]; !b.Built || b.Outdated || b.BuiltRecipeHash != b.RecipeHash {
		t.Errorf("%+v", b)
	}
	// again: nothing to do
	op, _ = f.CreateCatalogBox(ctx, api.CatalogBoxCreate{Catalog: api.CatalogSource{Name: "base"}})
	waitDone(t, mgr, op.ID)
	if n := len(f.CatalogStages()); n != len(want)+1 {
		t.Errorf("a cached build ran %d more stages: %v", n-len(want), f.CatalogStages())
	}
	// the base image moves: outdated for check_base, and built again
	f.SetCatalogBaseImage("fake-base-2")
	cs, _ = f.ListCatalog(ctx, false)
	if cs[0].Boxes[0].Outdated {
		t.Errorf("no check_base, no check")
	}
	cs, _ = f.ListCatalog(ctx, true)
	if !cs[0].Boxes[0].Outdated {
		t.Errorf("%+v", cs[0].Boxes[0])
	}
}

func TestFakeBuildFailureIsInjectedByStage(t *testing.T) {
	f, mgr := catFake(t)
	f.FailAt(api.ActionBoxCreate, "", build.StepPrefix+"build", errors.New("the script failed"))
	op, _ := f.CreateCatalogBox(context.Background(), api.CatalogBoxCreate{Catalog: api.CatalogSource{Name: "base"}})
	got := waitDone(t, mgr, op.ID)
	if got.Status != api.OpFailed || !strings.Contains(got.Error, "script failed") {
		t.Fatalf("%+v", got)
	}
	if bs, _ := f.ListBoxes(context.Background()); len(bs) != 0 {
		t.Errorf("%+v", bs)
	}
	if c := f.CatalogCleanups(); len(c) != 1 || c[0] == "" {
		t.Errorf("%v", c)
	}
}

func TestFakeRefusesWhatTheRealOneDoes(t *testing.T) {
	f, _ := catFake(t)
	ctx := context.Background()
	_, err := f.CreateCatalogBox(ctx, api.CatalogBoxCreate{Catalog: api.CatalogSource{Name: "nosuch"}})
	if ee, ok := engine.AsError(err); !ok || ee.Kind != engine.KindInvalid || ee.Fields[0].Pointer != "/catalog/name" || !strings.Contains(ee.Message, "wei/base") {
		t.Errorf("%#v", err)
	}
	spec := api.EnvironmentSpec{Machines: []api.MachineSpec{api.NewMachineSpec("a", "wei/nosuch")}}
	_, err = f.PutEnvironment(ctx, "e", spec)
	if ee, ok := engine.AsError(err); !ok || ee.Fields[0].Pointer != "/machines/0/box" {
		t.Errorf("%#v", err)
	}
}
