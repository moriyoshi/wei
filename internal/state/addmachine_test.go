package state

import (
	"errors"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
)

func launchedRecord(t *testing.T, s *Store) StoredSpec {
	t.Helper()
	spec := api.EnvironmentSpec{Owner: api.DefaultOwner, Machines: []api.MachineSpec{api.NewMachineSpec("scratch", "team/web")}}
	rec, err := s.CreateSpec("scratch", spec, "team/web", "aaaaaaaaaaaa", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestAddLaunchedMachine(t *testing.T) {
	s := newStore(t)
	launchedRecord(t, s)
	rec, err := s.AddLaunchedMachine("scratch", api.NewMachineSpec("second", "team/db"), "bbbbbbbbbbbb", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetSpec("scratch")
	if len(got.Spec.Machines) != 2 || got.Spec.Machines[1].Name != "second" || got.LaunchedFrom != "team/web" || got.LaunchedBoxID != "aaaaaaaaaaaa" || !got.UpdatedAt.Equal(rec.UpdatedAt) {
		t.Fatalf("%+v", got)
	}
	// Each machine finds the box it was made from.
	if id := got.BoxIDFor("scratch", "team/web"); id != "aaaaaaaaaaaa" {
		t.Errorf("first machine: %q", id)
	}
	if id := got.BoxIDFor("second", "team/db"); id != "bbbbbbbbbbbb" {
		t.Errorf("added machine: %q", id)
	}
	if id := got.BoxIDFor("third", "team/web"); id != "" {
		t.Errorf("a machine that was not launched or added pins no box: %q", id)
	}
	// The same name twice is refused and changes nothing.
	if _, err := s.AddLaunchedMachine("scratch", api.NewMachineSpec("second", "team/db"), "cccccccccccc", time.Now()); !errors.Is(err, ErrMachineExists) {
		t.Fatalf("%v", err)
	}
	if again, _ := s.GetSpec("scratch"); len(again.Spec.Machines) != 2 || again.AddedBoxes["second"] != "bbbbbbbbbbbb" {
		t.Fatalf("%+v", again)
	}
}

func TestAddLaunchedMachineRefusals(t *testing.T) {
	s := newStore(t)
	m := api.NewMachineSpec("second", "team/db")
	if _, err := s.AddLaunchedMachine("nothing", m, "bbbbbbbbbbbb", time.Now()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("%v", err)
	}
	if _, err := s.PutSpec("ordinary", api.EnvironmentSpec{Owner: api.DefaultOwner, Machines: []api.MachineSpec{api.NewMachineSpec("web", "x")}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddLaunchedMachine("ordinary", m, "bbbbbbbbbbbb", time.Now()); !errors.Is(err, ErrNotLaunched) {
		t.Fatalf("%v", err)
	}
	if _, err := s.PutSpec("project", api.EnvironmentSpec{ProjectPath: "/home/u/p", Owner: api.DefaultOwner, Machines: []api.MachineSpec{api.NewMachineSpec("web", "x")}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddLaunchedMachine("project", m, "bbbbbbbbbbbb", time.Now()); !errors.Is(err, ErrProjectEnvironment) {
		t.Fatalf("%v", err)
	}
}

// A PUT makes the record ordinary and drops what was pinned; a take-back of an earlier add does not touch it.
func TestRemoveAddedMachineNeverTouchesAPutSpec(t *testing.T) {
	s := newStore(t)
	launchedRecord(t, s)
	added, err := s.AddLaunchedMachine("scratch", api.NewMachineSpec("second", "team/db"), "bbbbbbbbbbbb", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.RemoveAddedMachine(added, "second", time.Now()); err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	got, _ := s.GetSpec("scratch")
	if len(got.Spec.Machines) != 1 || len(got.AddedBoxes) != 0 || got.LaunchedFrom == "" {
		t.Fatalf("%+v", got)
	}

	added, _ = s.AddLaunchedMachine("scratch", api.NewMachineSpec("second", "team/db"), "bbbbbbbbbbbb", time.Now())
	put := api.EnvironmentSpec{Owner: api.DefaultOwner, Machines: []api.MachineSpec{api.NewMachineSpec("scratch", "team/web"), api.NewMachineSpec("second", "mine")}}
	if _, err := s.PutSpec("scratch", put, time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.RemoveAddedMachine(added, "second", time.Now()); ok {
		t.Fatal("took a machine out of a spec that a PUT made")
	}
	if got, _ := s.GetSpec("scratch"); len(got.Spec.Machines) != 2 || got.LaunchedFrom != "" || len(got.AddedBoxes) != 0 {
		t.Fatalf("%+v", got)
	}
}
