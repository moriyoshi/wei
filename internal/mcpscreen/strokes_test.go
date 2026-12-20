package mcpscreen

import (
	"reflect"
	"testing"

	"github.com/moriyoshi/wei/internal/screen/compositor"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

// Every key name of a stroke is one the viewer sends, and the desktop turns
// it back into the key the layout was read for.
func TestEvdevCodesAreTheKeysOfTheViewer(t *testing.T) {
	for ev, code := range evdevCode {
		sc, ok := spice.Scancode(code)
		if !ok {
			t.Errorf("key %d: the viewer has no %s", ev, code)
			continue
		}
		got, ok := compositor.ScancodeToEvdev(spice.KeyDownCode(sc))
		if !ok || got != uint32(ev) {
			t.Errorf("%s: the desktop reads scancode %#x as key %d, not %d", code, sc, got, ev)
		}
	}
}

func TestStrokeForFollowsTheLayout(t *testing.T) {
	for _, tc := range []struct {
		layout string
		r      rune
		want   stroke
		ok     bool
	}{
		{"", 'a', stroke{code: "KeyA"}, true},
		{"us", 'A', stroke{code: "KeyA", mods: []string{"ShiftLeft"}}, true},
		{"us", '@', stroke{code: "Digit2", mods: []string{"ShiftLeft"}}, true},
		{"us", '\n', stroke{code: "Enter"}, true},
		{"us", ' ', stroke{code: "Space"}, true},
		{"us", 'é', stroke{}, false},
		{"de", 'z', stroke{code: "KeyY"}, true},
		{"de", 'y', stroke{code: "KeyZ"}, true},
		{"de", '@', stroke{code: "KeyQ", mods: []string{"AltRight"}}, true},
		{"de", 'ä', stroke{code: "Quote"}, true},
		{"fr", 'a', stroke{code: "KeyQ"}, true},
		{"fr", '1', stroke{code: "Digit1", mods: []string{"ShiftLeft"}}, true},
		{"jp", '@', stroke{code: "BracketLeft"}, true},
		{"jp", '"', stroke{code: "Digit2", mods: []string{"ShiftLeft"}}, true},
		{"ru", 'я', stroke{code: "KeyZ"}, true},
		{"ru", 'a', stroke{}, false}, // Latin is the second group: committed as text
		{"us(intl)", 'é', stroke{code: "KeyE", mods: []string{"AltRight"}}, true},
		{"nonesuch", 'a', stroke{}, false},
	} {
		got, ok := strokeFor(tc.r, tc.layout)
		if ok != tc.ok || (ok && !reflect.DeepEqual(got, tc.want)) {
			t.Errorf("%q on %q: %+v %v, want %+v %v", tc.r, tc.layout, got, ok, tc.want, tc.ok)
		}
	}
}
