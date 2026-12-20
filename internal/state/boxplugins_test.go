package state

import (
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
)

func TestBoxSuggestionsRoundTripAndForget(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if m, err := s.BoxSuggestions(); err != nil || len(m) != 0 {
		t.Fatalf("nothing said yet: %v %v", m, err)
	}
	if err := s.SetBoxSuggestions("images:debian/13", []string{"certs", "gossip"}); err != nil {
		t.Fatal(err)
	}
	// None is said, not forgotten: a catalog box then suggests nothing though its entry does.
	if err := s.SetBoxSuggestions("wei/k3s", nil); err != nil {
		t.Fatal(err)
	}
	// A new store on the same directory reads the same.
	s2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	m, err := s2.BoxSuggestions()
	if err != nil || !slices.Equal(m["images:debian/13"], []string{"certs", "gossip"}) {
		t.Fatalf("%v %v", m, err)
	}
	if v, ok := m["wei/k3s"]; !ok || len(v) != 0 {
		t.Errorf("an empty list is kept: %v %v", v, ok)
	}
	// The map is the caller's.
	m["images:debian/13"][0] = "changed"
	if got, _ := s2.BoxSuggestions(); got["images:debian/13"][0] != "certs" {
		t.Error("the caller changed what is stored")
	}
	if err := s2.ForgetBoxSuggestions("images:debian/13"); err != nil {
		t.Fatal(err)
	}
	if err := s2.ForgetBoxSuggestions("never/there"); err != nil {
		t.Fatalf("forgetting what was never said is no error: %v", err)
	}
	if got, _ := s2.BoxSuggestions(); len(got) != 1 {
		t.Errorf("%v", got)
	}
	fi, err := os.Stat(filepath.Join(dir, "box-plugins.json"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("%v %v", fi, err)
	}
}

func TestBoxSuggestionsAreSafeToChangeTogether(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = s.SetBoxSuggestions("box-"+string(rune('a'+i)), []string{"certs"})
		}()
	}
	wg.Wait()
	if m, err := s.BoxSuggestions(); err != nil || len(m) != 20 {
		t.Fatalf("a change was lost: %d %v", len(m), err)
	}
}

func TestADamagedSuggestionsFileIsAnErrorNotAnEmptyList(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir)
	if err := os.WriteFile(filepath.Join(dir, "box-plugins.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BoxSuggestions(); err == nil {
		t.Error("a damaged file was read as empty")
	}
	// ... and a change is refused rather than overwriting what a person may want to repair.
	if err := s.SetBoxSuggestions("x", []string{"certs"}); err == nil {
		t.Error("a damaged file was overwritten")
	}
}
