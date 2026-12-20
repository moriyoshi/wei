package state

import (
	"errors"
	"testing"
	"time"
)

// What a caller kept of a spec stands while SpecInfo says the file is the same, and not after the spec was put again.
func TestSpecInfoTellsAChangedSpecFromAnUnchangedOne(t *testing.T) {
	s := newStore(t)
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := s.SpecInfo("shop"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no spec: %v", err)
	}
	if _, err := s.SpecInfo("../x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a bad name: %v", err)
	}
	if _, err := s.PutSpec("shop", testSpec(""), t0); err != nil {
		t.Fatal(err)
	}
	a, err := s.SpecInfo("shop")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := s.SpecInfo("shop")
	if !SameSpecFile(a, b) {
		t.Error("two looks at a spec nobody changed differ")
	}
	if _, err := s.PutSpec("shop", testSpec(""), t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	c, _ := s.SpecInfo("shop")
	if SameSpecFile(a, c) {
		t.Error("a spec that was put again looks the same")
	}
	if SameSpecFile(nil, c) || SameSpecFile(c, nil) {
		t.Error("nothing is the same as something")
	}
}
