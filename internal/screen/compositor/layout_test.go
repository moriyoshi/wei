package compositor

import (
	"reflect"
	"testing"
	"time"
)

func lastMods(a *swApp) string {
	m := a.cl.Mods()
	if len(m) == 0 {
		return ""
	}
	return m[len(m)-1]
}

func waitMods(t *testing.T, a *swApp, want string) {
	t.Helper()
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if lastMods(a) == want {
			return
		}
	}
	t.Fatalf("modifiers %q, want %q (all: %v)", lastMods(a), want, a.cl.Mods())
}

// The modifiers a program is told are those the layout makes of the keys:
// AltGr is level 3 on German and Alt on US; caps lock is a lock; a held key
// stays held through a change of layout, and nothing stays stuck after it.
func TestModifiersFollowTheLayout(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	a := newSwApp(t, c, path, "a")
	const numLock = "0 0 16 0" // locked num lock: the desktop starts with it on
	waitMods(t, a, numLock)

	c.SetKeymap("de")
	waitFocus(t, "the German keymap", func() bool { return a.cl.Keymaps() == 2 })
	c.Key(100, true) // AltGr
	waitMods(t, a, "128 0 16 0")
	c.Key(100, false)
	waitMods(t, a, numLock)

	c.SetKeymap("us")
	waitFocus(t, "the US keymap", func() bool { return a.cl.Keymaps() == 3 })
	c.Key(100, true) // right Alt is Alt on the US layout
	waitMods(t, a, "8 0 16 0")
	c.Key(100, false)
	waitMods(t, a, numLock)

	// held through a change: the new layout reads the key as its own
	c.Key(100, true)
	waitMods(t, a, "8 0 16 0")
	c.SetKeymap("de")
	waitMods(t, a, "128 0 16 0")
	c.SetKeymap("us")
	waitMods(t, a, "8 0 16 0")
	c.Key(100, false)
	waitMods(t, a, numLock)

	// shift, control and the locks
	c.Key(42, true)
	c.Key(29, true)
	waitMods(t, a, "5 0 16 0")
	c.Key(42, false)
	c.Key(29, false)
	waitMods(t, a, numLock)
	c.Key(58, true)
	waitMods(t, a, "2 0 18 0")
	c.Key(58, false)
	waitMods(t, a, "0 0 18 0")
	c.Key(58, true) // the second press unlocks
	c.Key(58, false)
	waitMods(t, a, numLock)
	// a lock stays through a change of layout
	c.Key(58, true)
	c.Key(58, false)
	c.SetKeymap("fr")
	waitMods(t, a, "0 0 18 0")
	c.Key(58, true)
	c.Key(58, false)
	waitMods(t, a, numLock)
}

func TestKeymapNameIsKept(t *testing.T) {
	c, _, stop := startCompositor(t)
	defer stop()
	if got := c.Keymap(); got != "us" {
		t.Fatal(got)
	}
	c.SetKeymap("de(nodeadkeys)")
	if got := c.Keymap(); got != "de(nodeadkeys)" {
		t.Fatal(got)
	}
	c.SetKeymap("no such layout") // never reaches the compositor from the API; the compositor keeps working
	if got := c.Keymap(); got != "us" {
		t.Fatal(got)
	}
	if !reflect.DeepEqual(c.Keymap(), "us") {
		t.Fatal("changed")
	}
}
