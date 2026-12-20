package mcpscreen

import (
	"fmt"
	"strings"
	"sync"

	"github.com/moriyoshi/wei/internal/screen/compositor/keymaps"
)

// A key is a KeyboardEvent.code, the names the SPICE client takes ("KeyA",
// "Enter"). Names are what a model writes: "enter", "ctrl-alt-delete".

var namedKeys = map[string]string{
	"enter": "Enter", "return": "Enter", "tab": "Tab", "escape": "Escape", "esc": "Escape",
	"space": "Space", "backspace": "Backspace", "delete": "Delete", "del": "Delete",
	"insert": "Insert", "home": "Home", "end": "End", "pageup": "PageUp", "pagedown": "PageDown",
	"up": "ArrowUp", "down": "ArrowDown", "left": "ArrowLeft", "right": "ArrowRight",
	"menu": "ContextMenu", "capslock": "CapsLock", "printscreen": "PrintScreen",
	"minus": "Minus", "equal": "Equal", "comma": "Comma", "period": "Period", "slash": "Slash",
	"semicolon": "Semicolon", "quote": "Quote", "backquote": "Backquote", "backslash": "Backslash",
	"bracketleft": "BracketLeft", "bracketright": "BracketRight",
}

var modifierKeys = map[string]string{
	"ctrl": "ControlLeft", "control": "ControlLeft", "shift": "ShiftLeft", "alt": "AltLeft",
	"altgr": "AltRight", "super": "MetaLeft", "meta": "MetaLeft", "win": "MetaLeft", "cmd": "MetaLeft",
}

// KeyNames is what the tool says keys can be called.
const KeyNames = "enter, tab, escape, space, backspace, delete, insert, home, end, pageup, pagedown, up, down, left, right, f1 to f12, a letter or digit, and chords with ctrl, shift, alt, altgr or super such as ctrl-c, alt-f4, ctrl-alt-delete, super"

// Chord is the keys of one key press: the modifiers go down first, then the
// key, and everything comes up in the opposite order.
type Chord struct {
	Mods []string
	Key  string
	Name string // as given, for messages
}

// ParseKey turns a name such as "ctrl-shift-t" into a chord. A modifier by
// itself ("super") is a chord with that key alone.
func ParseKey(name string) (Chord, error) {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return Chord{}, fmt.Errorf("an empty key name")
	}
	parts := strings.Split(n, "-")
	c := Chord{Name: name}
	for _, m := range parts[:len(parts)-1] {
		code, ok := modifierKeys[m]
		if !ok {
			return Chord{}, fmt.Errorf("unknown key %q: %q is not a modifier (ctrl, shift, alt, altgr, super); keys are %s", name, m, KeyNames)
		}
		c.Mods = append(c.Mods, code)
	}
	last := parts[len(parts)-1]
	switch code, ok := keyCode(last); {
	case ok:
		c.Key = code
	default:
		if m, isMod := modifierKeys[last]; isMod && len(parts) == 1 {
			c.Key = m
			return c, nil
		}
		return Chord{}, fmt.Errorf("unknown key %q; keys are %s", name, KeyNames)
	}
	return c, nil
}

func keyCode(n string) (string, bool) {
	if c, ok := namedKeys[n]; ok {
		return c, true
	}
	if len(n) == 1 {
		switch ch := n[0]; {
		case ch >= 'a' && ch <= 'z':
			return "Key" + strings.ToUpper(n), true
		case ch >= '0' && ch <= '9':
			return "Digit" + n, true
		}
	}
	if len(n) >= 2 && n[0] == 'f' {
		var k int
		if _, err := fmt.Sscanf(n[1:], "%d", &k); err == nil && k >= 1 && k <= 12 && fmt.Sprint(k) == n[1:] {
			return "F" + n[1:], true
		}
	}
	return "", false
}

// A stroke is one character typed on a keyboard layout: the key, and the
// modifier keys to hold while it goes down (Shift, AltGr, ...), all as codes.
type stroke struct {
	code string
	mods []string
}

// evdevCode names the keys of a layout (Linux key numbers, as package keymaps
// has them) with KeyboardEvent.code. The layouts of xkb don't move keys, so a
// character is typed with the same physical key on every keyboard.
var evdevCode = map[uint8]string{
	1: "Escape", 12: "Minus", 13: "Equal", 14: "Backspace", 15: "Tab",
	26: "BracketLeft", 27: "BracketRight", 28: "Enter", 29: "ControlLeft",
	39: "Semicolon", 40: "Quote", 41: "Backquote", 42: "ShiftLeft", 43: "Backslash",
	51: "Comma", 52: "Period", 53: "Slash", 54: "ShiftRight", 55: "NumpadMultiply", 56: "AltLeft",
	57: "Space", 58: "CapsLock", 86: "IntlBackslash", 89: "IntlRo", 92: "Convert", 93: "KanaMode", 94: "NonConvert",
	96: "NumpadEnter", 97: "ControlRight", 98: "NumpadDivide", 100: "AltRight", 124: "IntlYen",
	125: "MetaLeft", 126: "MetaRight",
}

func init() {
	for i, c := range "1234567890" {
		evdevCode[uint8(2+i)] = "Digit" + string(c)
	}
	for i, c := range "QWERTYUIOP" {
		evdevCode[uint8(16+i)] = "Key" + string(c)
	}
	for i, c := range "ASDFGHJKL" {
		evdevCode[uint8(30+i)] = "Key" + string(c)
	}
	for i, c := range "ZXCVBNM" {
		evdevCode[uint8(44+i)] = "Key" + string(c)
	}
}

// strokeFor says which keys type r on a layout (a name of package keymaps;
// "" is the US layout a VM console is assumed to have). ok is false when the
// layout can't make it from its first group without a lock, with keys the
// viewer has, and for a dead key: the caller then commits it as text.
func strokeFor(r rune, layout string) (stroke, bool) {
	l := layoutFor(layout)
	if l == nil {
		return stroke{}, false
	}
	st, ok := l.StrokeFor(r)
	if !ok || st.Group != 0 {
		return stroke{}, false
	}
	code, ok := evdevCode[st.Key]
	if !ok {
		return stroke{}, false
	}
	mods, ok := l.ModKeys(st.Mods, func(k uint8) bool { _, ok := evdevCode[k]; return ok })
	if !ok {
		return stroke{}, false
	}
	out := stroke{code: code}
	for _, m := range mods {
		c, ok := evdevCode[m]
		if !ok {
			return stroke{}, false
		}
		out.mods = append(out.mods, c)
	}
	return out, true
}

// KeysFor is the keys that type r on a layout: the modifier keys to hold and
// the key, as KeyboardEvent.code names.
func KeysFor(r rune, layout string) (code string, mods []string, ok bool) {
	st, ok := strokeFor(r, layout)
	return st.code, st.mods, ok
}

var layouts sync.Map // name -> *keymaps.Layout (nil: there is none)

func layoutFor(name string) *keymaps.Layout {
	if name == "" {
		name = "us"
	}
	if v, ok := layouts.Load(name); ok {
		l, _ := v.(*keymaps.Layout)
		return l
	}
	l, err := keymaps.Load(name)
	if err != nil {
		l = nil
	}
	layouts.Store(name, l)
	return l
}
