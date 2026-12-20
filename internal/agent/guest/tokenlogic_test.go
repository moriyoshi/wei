package guest

import "testing"

// A terminal's token must not depend on whether somebody is signed in: the
// filtered token of a session is replaced by its linked one, the others stay.
func TestNeedsLinkedToken(t *testing.T) {
	for et, want := range map[uint32]bool{0: false, 1: false, 2: false, 3: true, 4: false} {
		if got := needsLinkedToken(et); got != want {
			t.Errorf("elevation type %d: got %v, want %v", et, got, want)
		}
	}
}
