package state

import (
	"errors"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
)

func yes() *bool { b := true; return &b }

func TestChoicesAreKeptBesideTheSpecAndSurviveANewSpec(t *testing.T) {
	s := newStore(t)
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := s.PutSpec("shop", testSpec(""), t0); err != nil {
		t.Fatal(err)
	}
	got, err := s.SetChoices("shop", "web", func(c MachineChoices) MachineChoices {
		c.Logs, c.LogsFromStart = yes(), true
		return c
	})
	if err != nil || got.Logs == nil || !*got.Logs || !got.LogsFromStart {
		t.Fatalf("%+v %v", got, err)
	}
	rec, _ := s.GetSpec("shop")
	if !rec.UpdatedAt.Equal(t0) {
		t.Errorf("a choice changed the time of the spec: %v", rec.UpdatedAt)
	}
	if rec.Spec.Machines[0].Logs != nil {
		t.Errorf("a choice was written into the spec: %v", *rec.Spec.Machines[0].Logs)
	}

	// A new spec that still has the machine keeps the choice; the machine that is gone loses it.
	if _, err := s.PutSpec("shop", testSpec(""), t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	rec, _ = s.GetSpec("shop")
	if c := rec.Choices["web"]; c.Logs == nil || !*c.Logs {
		t.Errorf("the choice did not survive a new spec: %+v", rec.Choices)
	}
	other := testSpec("")
	other.Machines = []api.MachineSpec{api.NewMachineSpec("db", "images:debian/13/cloud")}
	if _, err := s.PutSpec("shop", other, t0.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	rec, _ = s.GetSpec("shop")
	if len(rec.Choices) != 0 {
		t.Errorf("the choice of a machine that left the spec stayed: %+v", rec.Choices)
	}

	// Nothing to change writes nothing; a zero result removes the entry.
	if _, err := s.SetChoices("shop", "db", func(c MachineChoices) MachineChoices { return c }); err != nil {
		t.Fatal(err)
	}
	s.SetChoices("shop", "db", func(c MachineChoices) MachineChoices { c.Logs = yes(); return c })
	s.SetChoices("shop", "db", func(MachineChoices) MachineChoices { return MachineChoices{} })
	rec, _ = s.GetSpec("shop")
	if _, ok := rec.Choices["db"]; ok {
		t.Errorf("a forgotten choice is still stored: %+v", rec.Choices)
	}
	if _, err := s.SetChoices("nope", "db", func(c MachineChoices) MachineChoices { return c }); !errors.Is(err, ErrNotFound) {
		t.Errorf("an environment that is not there: %v", err)
	}
}
