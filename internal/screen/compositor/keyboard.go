package compositor

import (
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/moriyoshi/wei/internal/screen/compositor/keymaps"
	"github.com/moriyoshi/wei/internal/screen/compositor/wl"
)

// The keymaps are the layouts of xkeyboard-config as libxkbcommon compiled them
// (package keymaps; scripts/xkb/gen.sh makes the data). The compositor keeps
// the modifier state itself, from what the layout says each key does, and sends
// the masks of xkb with wl_keyboard.modifiers; no xkb code is linked.

// The xkb masks of the real modifiers.
const (
	modShift = keymaps.Shift
	modLock  = keymaps.Lock
	modMod2  = keymaps.Mod2 // NumLock
)

// loadLayout loads a layout, and falls back to "us" for a name that isn't one
// (the daemon and the agent have refused it before: this is defence).
func (c *Compositor) loadLayout(name string) *keymaps.Layout {
	if name == "" {
		name = "us"
	}
	l, err := keymaps.Load(name)
	if err != nil {
		c.logf("keyboard layout %q: %v: using us", name, err)
		l, err = keymaps.Load("us")
		if err != nil {
			panic(err)
		}
	}
	return l
}

func (s *Seat) sendKeymap(kb *wl.Resource) {
	txt := append([]byte(s.km.Text), 0)
	fd, err := unix.MemfdCreate("xkb-keymap", unix.MFD_CLOEXEC)
	if err != nil {
		s.c.logf("memfd_create: %v", err)
		return
	}
	if _, err := syscall.Write(fd, txt); err != nil {
		syscall.Close(fd)
		return
	}
	wl.WlKeyboardKeymap(kb, wl.WlKeyboard_KeymapFormat_XkbV1, fd, uint32(len(txt)))
}

// SetKeymap switches the layout (a name of package keymaps: "de",
// "de(nodeadkeys)", "us", "jp") and tells every client. The keys that are held
// stay held: their modifiers are put back in the new layout's state, so that
// none is left stuck by the switch or lost by it; caps and num lock stay as
// they are.
func (c *Compositor) SetKeymap(name string) {
	c.Post(func() { c.setLayout(c.loadLayout(name)) })
}

// SetLayout is SetKeymap for a layout that is not one of the data's, as the
// tests make with keymaps.Layout.WithoutSecondGroup.
func (c *Compositor) SetLayout(l *keymaps.Layout) {
	c.Post(func() { c.setLayout(l) })
}

func (c *Compositor) setLayout(l *keymaps.Layout) {
	s := c.seat
	s.km = l
	old := s.ms
	s.ms = s.km.NewModState()
	s.ms.SetLocked(old.Locked & (modLock | modMod2))
	for k := range s.keys {
		if k < 256 {
			s.ms.Press(uint8(k))
		}
	}
	s.group = 0
	seen := map[*wl.Client]bool{}
	for sf := range c.surfaces {
		if seen[sf.cl] {
			continue
		}
		seen[sf.cl] = true
		for _, kb := range cs(sf.cl).keyboards {
			s.sendKeymap(kb)
		}
	}
	if f := s.kfocus; f != nil {
		for _, kb := range cs(f.cl).keyboards {
			s.sendModifiers(kb)
		}
	}
}

// Keymap is the name of the layout in use.
func (c *Compositor) Keymap() string {
	ch := make(chan string, 1)
	c.Post(func() { ch <- c.seat.km.Name })
	return <-ch
}

func (s *Seat) sendModifiers(kb *wl.Resource) {
	wl.WlKeyboardModifiers(kb, s.c.nextSerial(), uint32(s.ms.Depressed), uint32(s.ms.Latched), uint32(s.ms.Locked), s.group)
}

func (s *Seat) kbEnter(kb *wl.Resource, f *Surface) {
	var keys []byte
	for k := range s.keys {
		keys = append(keys, byte(k), byte(k>>8), 0, 0)
	}
	wl.WlKeyboardEnter(kb, s.c.nextSerial(), f.res, keys)
	s.sendModifiers(kb)
}

func (s *Seat) setKeyboardFocus(f *Surface) {
	if f == s.kfocus {
		return
	}
	if old := s.kfocus; old != nil {
		serial := s.c.nextSerial()
		for _, kb := range cs(old.cl).keyboards {
			wl.WlKeyboardLeave(kb, serial, old.res)
		}
		s.textInputLeave(old)
	}
	s.kfocus = f
	if f != nil {
		for _, kb := range cs(f.cl).keyboards {
			s.kbEnter(kb, f)
		}
		s.textInputEnter(f)
		s.sendSelectionTo(f.cl, false)
		s.sendSelectionTo(f.cl, true)
	}
}

// Key injects a key event by Linux evdev code.
func (c *Compositor) Key(code uint32, pressed bool) {
	c.Post(func() { c.seat.kbDefer(func() { c.seat.key(code, pressed) }) })
}

func (s *Seat) key(code uint32, pressed bool) {
	if pressed == s.keys[code] {
		if pressed {
			// auto-repeat from the viewer: clients repeat on their own
			return
		}
		return
	}
	if pressed {
		s.keys[code] = true
	} else {
		delete(s.keys, code)
	}
	var changed bool
	if code < 256 {
		if pressed {
			changed = s.ms.Press(uint8(code))
		} else {
			changed = s.ms.Release(uint8(code))
		}
	}
	f := s.kfocus
	if f == nil {
		return
	}
	state := uint32(wl.WlKeyboard_KeyState_Released)
	if pressed {
		state = wl.WlKeyboard_KeyState_Pressed
	}
	serial := s.c.nextSerial()
	t := s.now()
	for _, kb := range cs(f.cl).keyboards {
		wl.WlKeyboardKey(kb, serial, t, code, state)
	}
	if changed {
		for _, kb := range cs(f.cl).keyboards {
			s.sendModifiers(kb)
		}
	}
}

// SetLocks sets the lock state from the viewer (caps, num).
func (c *Compositor) SetLocks(caps, num bool) {
	c.Post(func() { c.seat.kbDefer(func() { c.setLocks(caps, num) }) })
}

func (c *Compositor) setLocks(caps, num bool) {
	s := c.seat
	l := s.ms.Locked &^ (modLock | modMod2)
	if caps {
		l |= modLock
	}
	if num {
		l |= modMod2
	}
	if l == s.ms.Locked {
		return
	}
	s.ms.SetLocked(l)
	if f := s.kfocus; f != nil {
		for _, kb := range cs(f.cl).keyboards {
			s.sendModifiers(kb)
		}
	}
}

// ReleaseAllKeys releases held keys (the viewer disconnected or lost focus).
func (c *Compositor) ReleaseAllKeys() {
	c.Post(func() {
		c.seat.kbDefer(func() {
			for k := range c.seat.keys {
				c.seat.key(k, false)
			}
		})
		for b := range c.seat.buttons {
			c.seat.button(b, false)
		}
	})
}

// scancodeToEvdev maps PC XT set-1 scan codes (as SPICE sends them: an
// extended key has 0xE0 in the low byte and the code in the next byte) to
// Linux evdev codes. ok is false for unknown codes.
func ScancodeToEvdev(code uint32) (uint32, bool) {
	if code&0xff == 0xe1 { // Pause: E1 1D 45
		return 119, true
	}
	if code&0xff == 0xe0 {
		sc := (code >> 8) & 0x7f
		v, ok := xtExt[sc]
		return v, ok
	}
	sc := code & 0x7f
	if sc == 0 || sc > 0x7f {
		return 0, false
	}
	if v, ok := xtJP[sc]; ok {
		return v, true
	}
	if sc <= 0x58 {
		// codes 1..0x58 are the same in XT set 1 and Linux, except 0x54-0x56 handled below
		switch sc {
		case 0x54, 0x55:
			return 0, false
		case 0x56:
			return 86, true // KEY_102ND
		}
		return uint32(sc), true
	}
	return 0, false
}

var xtJP = map[uint32]uint32{
	0x70: 93,  // Katakana/Hiragana/Romaji (KEY_KATAKANAHIRAGANA)
	0x73: 89,  // Ro (backslash/underscore on a JIS keyboard)
	0x79: 92,  // Henkan
	0x7b: 94,  // Muhenkan
	0x7d: 124, // Yen
}

var xtExt = map[uint32]uint32{
	0x1c: 96,  // KP_Enter
	0x1d: 97,  // Right Ctrl
	0x35: 98,  // KP_Slash
	0x37: 99,  // PrintScreen (SysRq)
	0x38: 100, // Right Alt
	0x47: 102, // Home
	0x48: 103, // Up
	0x49: 104, // PageUp
	0x4b: 105, // Left
	0x4d: 106, // Right
	0x4f: 107, // End
	0x50: 108, // Down
	0x51: 109, // PageDown
	0x52: 110, // Insert
	0x53: 111, // Delete
	0x5b: 125, // Left Super
	0x5c: 126, // Right Super
	0x5d: 127, // Menu
	0x5e: 116, // Power? (unused)
	0x46: 119, // Pause (Ctrl+Break)
	0x20: 113, // Mute
	0x2e: 114, // Volume down
	0x30: 115, // Volume up
}
