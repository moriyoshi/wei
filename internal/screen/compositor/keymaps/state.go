package keymaps

import (
	"math/bits"
	"regexp"
	"sort"
)

// The real modifier masks of xkb (as in every keymap of the data).
const (
	Shift   = 1 << 0
	Lock    = 1 << 1
	Control = 1 << 2
	Mod1    = 1 << 3 // Alt
	Mod2    = 1 << 4 // NumLock
	Mod3    = 1 << 5
	Mod4    = 1 << 6 // Super
	Mod5    = 1 << 7 // LevelThree (AltGr) in most layouts
)

// ModState is the modifier state of a keyboard, as libxkbcommon's xkb_state
// keeps it for the keys the layout has effects for (the data was made from it:
// tests replay what it did). Keys that have no effect change nothing, except
// that they use up a latched modifier.
type ModState struct {
	l       *Layout
	fx      map[uint8]Effect
	held    map[uint8]Effect // keys that are down, with the effect their press had
	pending map[uint8]bool   // latch keys that may latch when released
	unlock  map[uint8]uint8  // lock keys that unlock what they find locked when released
	// Depressed, Latched and Locked are the three masks of wl_keyboard.modifiers.
	Depressed, Latched, Locked uint8
}

// NewModState starts a state with nothing down, latched or locked.
func (l *Layout) NewModState() *ModState {
	return &ModState{l: l, fx: l.effectMap(), held: map[uint8]Effect{}, pending: map[uint8]bool{}, unlock: map[uint8]uint8{}}
}

func (l *Layout) effectMap() map[uint8]Effect {
	m := make(map[uint8]Effect, len(l.Effects))
	for _, e := range l.Effects {
		m[e.Key] = e
	}
	return m
}

// Effective is every modifier that counts: held, latched and locked.
func (m *ModState) Effective() uint8 { return m.Depressed | m.Latched | m.Locked }

func (m *ModState) recompute() {
	var d uint8
	for _, e := range m.held {
		d |= e.Dep
	}
	m.Depressed = d
}

// Press is a key going down; changed says whether the modifier masks changed.
// A key that is already down is ignored (an auto-repeat).
func (m *ModState) Press(key uint8) (changed bool) {
	if _, down := m.held[key]; down {
		return false
	}
	d, la, lo := m.Depressed, m.Latched, m.Locked
	e, mod := m.fx[key]
	if !mod {
		// an ordinary key uses up what was latched, and keeps the latch keys
		// that are down from latching
		m.Latched = 0
		for k := range m.pending {
			delete(m.pending, k)
		}
		m.held[key] = Effect{}
	} else {
		switch {
		case e.Latch != 0 && m.Latched&e.Latch == e.Latch && e.Again == AgainLock:
			// tapped twice: locked
			m.Latched &^= e.Latch
			m.Locked |= e.Latch
		case e.Latch != 0 && m.Latched&e.Latch == e.Latch && e.Again == AgainCancel:
			// tapped again: the latch is cancelled, and the key holds nothing
			m.Latched &^= e.Latch
			e.Dep = 0
		case e.Latch != 0 && m.Latched&e.Latch != e.Latch:
			m.pending[key] = true
		}
		// pressing a lock key locks what it controls, or, when that is locked
		// already, unlocks it when the key comes up
		if e.Lock != 0 {
			if m.Locked&e.Lock == e.Lock {
				m.unlock[key] = e.Lock
			} else {
				m.Locked |= e.Lock
			}
		}
		m.held[key] = e
		m.recompute()
	}
	return d != m.Depressed || la != m.Latched || lo != m.Locked
}

// Release is a key going up.
func (m *ModState) Release(key uint8) (changed bool) {
	e, down := m.held[key]
	if !down {
		return false
	}
	d, la, lo := m.Depressed, m.Latched, m.Locked
	delete(m.held, key)
	if u, ok := m.unlock[key]; ok {
		m.Locked &^= u
		delete(m.unlock, key)
	}
	m.recompute()
	if m.pending[key] {
		m.Latched |= e.Latch
		delete(m.pending, key)
	}
	return d != m.Depressed || la != m.Latched || lo != m.Locked
}

// Reset releases everything and clears the latches (locks stay).
func (m *ModState) Reset() {
	m.held = map[uint8]Effect{}
	m.pending = map[uint8]bool{}
	m.unlock = map[uint8]uint8{}
	m.Depressed, m.Latched = 0, 0
}

// SetLocked replaces the locked modifiers (the viewer's caps and num lock).
func (m *ModState) SetLocked(mask uint8) { m.Locked = mask }

// ModKeys finds keys to hold to get exactly the modifier mask: keys whose
// press only holds modifiers (no lock, no latch). ok is false when the layout
// has no such set (or none among the keys usable says a viewer has) (a level that needs Caps Lock, say).
func (l *Layout) ModKeys(mask uint8, usable func(key uint8) bool) (keys []uint8, ok bool) {
	if mask == 0 {
		return nil, true
	}
	// the key with the smallest code for each mask it holds, so that the
	// left-hand one wins over its twin
	byMask := map[uint8]uint8{}
	for _, e := range l.Effects {
		if e.Dep == 0 || e.Lock != 0 || e.Latch != 0 || (usable != nil && !usable(e.Key)) {
			continue
		}
		if k, have := byMask[e.Dep]; !have || e.Key < k {
			byMask[e.Dep] = e.Key
		}
	}
	// exact cover of the bits by masks of single keys, fewest keys first
	masks := make([]uint8, 0, len(byMask))
	for m := range byMask {
		if m&^mask == 0 {
			masks = append(masks, m)
		}
	}
	sort.Slice(masks, func(i, j int) bool {
		return bits.OnesCount8(masks[i]) > bits.OnesCount8(masks[j]) || bits.OnesCount8(masks[i]) == bits.OnesCount8(masks[j]) && masks[i] < masks[j]
	})
	var rec func(left uint8, from int) []uint8
	rec = func(left uint8, from int) []uint8 {
		if left == 0 {
			return []uint8{}
		}
		for i := from; i < len(masks); i++ {
			if masks[i]&left == 0 {
				continue
			}
			if masks[i]&^left != 0 {
				continue
			}
			if r := rec(left&^masks[i], i+1); r != nil {
				return append([]uint8{byMask[masks[i]]}, r...)
			}
		}
		return nil
	}
	r := rec(mask, 0)
	return r, r != nil
}

// A Stroke is how to type one character: the group and modifiers to have, and
// the key to press.
type Stroke struct {
	Key   uint8
	Group uint8
	Mods  uint8
}

var keypad = map[uint8]bool{55: true, 71: true, 72: true, 73: true, 74: true, 75: true, 76: true, 77: true, 78: true, 79: true,
	80: true, 81: true, 82: true, 83: true, 96: true, 98: true, 117: true, 121: true, 179: true, 180: true}

// StrokeFor says how to type r with this layout: the first group that has it,
// then the fewest modifiers, then the lowest level and key. '\n' is Return
// and '\t' Tab. ok is false for a character the layout can't make.
func (l *Layout) StrokeFor(r rune) (Stroke, bool) {
	l.strokeOnce.Do(func() { l.strokes = l.buildStrokes() })
	switch r {
	case '\n':
		r = '\r'
	}
	s, ok := l.strokes[r]
	return s, ok
}

func (l *Layout) buildStrokes() map[rune]Stroke {
	type cand struct {
		s     Stroke
		score uint32
	}
	best := map[rune]cand{}
	for _, row := range l.Rows {
		r, ok := Rune(row.Sym)
		if !ok {
			continue
		}
		if row.Mods&^(Shift|Control|Mod1|Mod4|Mod5|Mod3) != 0 && row.Mods&Lock == 0 && row.Mods&Mod2 == 0 {
			continue
		}
		// a level that needs a lock is typed with the lock set by hand; leave it
		if row.Mods&(Lock|Mod2) != 0 {
			continue
		}
		score := uint32(row.Group)<<24 | uint32(bits.OnesCount8(row.Mods))<<20 | uint32(row.Level)<<16 | uint32(row.Key)
		if keypad[row.Key] {
			score |= 1 << 28
		}
		if c, have := best[r]; !have || score < c.score {
			best[r] = cand{Stroke{Key: row.Key, Group: row.Group, Mods: row.Mods}, score}
		}
	}
	out := make(map[rune]Stroke, len(best))
	for r, c := range best {
		out[r] = c.s
	}
	return out
}

var secondGroup = regexp.MustCompile(`(?m)^(\s*symbols\[Group2\]\s*=\s*)\[[^\]]*\]`)

// WithoutSecondGroup is the layout as it would be without the US group added
// to a non-Latin one: the keymap text has no symbols in its second group. It
// is for tests that show what the second group is for.
func (l *Layout) WithoutSecondGroup() *Layout {
	c := &Layout{Name: l.Name, Groups: 1, Effects: l.Effects}
	c.Text = secondGroup.ReplaceAllString(l.Text, "${1}[ NoSymbol ]")
	for _, r := range l.Rows {
		if r.Group == 0 {
			c.Rows = append(c.Rows, r)
		}
	}
	return c
}
