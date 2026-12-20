package mcpscreen

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

// Action is one thing to do with the pointer or the keyboard.
type Action struct {
	// Action is move, click, double_click, drag, wheel, type, keys or wait.
	Action string `json:"action" jsonschema:"move, click, double_click, drag, wheel, type, keys or wait"`
	X      *int   `json:"x,omitempty" jsonschema:"pointer position for move, click, double_click, wheel (and where a drag starts); in the pixels of the screenshot given, or of the screen"`
	Y      *int   `json:"y,omitempty"`
	ToX    *int   `json:"to_x,omitempty" jsonschema:"where a drag ends"`
	ToY    *int   `json:"to_y,omitempty"`
	// Button is left (default), middle or right.
	Button string `json:"button,omitempty" jsonschema:"left (default), middle or right, for click, double_click and drag"`
	// Amount is the wheel's steps: positive scrolls down, negative up.
	Amount int `json:"amount,omitempty" jsonschema:"wheel steps for wheel: positive scrolls down, negative up (at most 50)"`
	// Text is typed for type.
	Text string `json:"text,omitempty" jsonschema:"text for type; a newline is Enter"`
	// Keys are pressed one after the other for keys.
	Keys []string `json:"keys,omitempty" jsonschema:"keys for keys, pressed one after the other: enter, tab, escape, space, backspace, delete, home, end, pageup, pagedown, up, down, left, right, f1 to f12, letters, digits, chords such as ctrl-c, alt-f4, ctrl-alt-delete, and super"`
	// Hold names modifiers held down during a click, a drag or a wheel.
	Hold []string `json:"hold,omitempty" jsonschema:"modifiers held during click, double_click, drag or wheel: ctrl, shift, alt, super"`
	// Ms is how long a wait lasts.
	Ms int `json:"ms,omitempty" jsonschema:"how long a wait waits, in milliseconds (at most 10000)"`
	// PauseMS is a wait after this action; the default is 50.
	PauseMS *int `json:"pause_ms,omitempty" jsonschema:"wait this many milliseconds after the action (default 50, at most 10000)"`
}

// Limits on one call.
const (
	MaxActions   = 100
	MaxTextRunes = 4096
	MaxWheel     = 50
	maxPause     = 10 * time.Second
	maxCallTime  = 90 * time.Second
	defaultPause = 50 * time.Millisecond
)

// InputError is an action that can't be done, and why, naming the field.
type InputError struct {
	Index int    // of the action, from 0
	Field string // "x", "text", ...
	Msg   string
}

func (e *InputError) Error() string {
	if e.Index < 0 {
		return e.Field + ": " + e.Msg
	}
	if e.Field == "" {
		return fmt.Sprintf("actions[%d]: %s", e.Index, e.Msg)
	}
	return fmt.Sprintf("actions[%d].%s: %s", e.Index, e.Field, e.Msg)
}

type stepKind int

const (
	stMove stepKind = iota
	stClick
	stDouble
	stDrag
	stWheel
	stType
	stKeys
	stWait
)

type typePart struct {
	strokes []stroke
	commit  string
}

type step struct {
	kind    stepKind
	name    string
	x, y    int
	tx, ty  int
	button  uint8
	amount  int
	hold    []string
	chords  []Chord
	parts   []typePart
	wait    time.Duration
	pause   time.Duration
	pointer bool
}

// Report is what a call did.
type Report struct {
	// Done is how many actions were done in full.
	Done int
	// Notes are things worth telling: a text that went as committed text.
	Notes []string
}

// Run does the actions in order. Coordinates are those of the screenshot with
// id shot, or of the screen when shot is empty. Everything is checked before
// the first action starts, so an action that can't be done stops the call
// before anything has happened. Whatever happens, every key and button that
// was pressed comes up again.
func (s *Session) Run(ctx context.Context, shot string, actions []Action) (Report, error) {
	if s.Ended() {
		return Report{}, ErrEnded
	}
	steps, notes, err := s.plan(shot, actions)
	if err != nil {
		return Report{}, err
	}
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.Touch()
	// An input just after the open, or after a reconnect, waits a moment for
	// the inputs channel instead of failing.
	s.waitInputs(ctx, inputWait)
	// A key or a button left down would stay down in the guest. This runs
	// whatever way the call ends: an error, the client going away, the end of
	// the session.
	defer func() {
		if s.viewer.InputReady() {
			_ = s.viewer.ReleaseAll()
		}
		s.released.Add(1)
		s.Touch()
	}()

	ctx, cancel := context.WithTimeout(ctx, maxCallTime)
	defer cancel()
	rep := Report{Notes: notes}
	for i, st := range steps {
		if err := s.exec(ctx, st); err != nil {
			if cerr := ctx.Err(); cerr != nil {
				err = cerr
			}
			return rep, fmt.Errorf("actions[%d] (%s): %w", i, st.name, err)
		}
		rep.Done = i + 1
		if st.pause > 0 {
			if err := sleep(ctx, st.pause); err != nil {
				return rep, err
			}
		}
	}
	return rep, nil
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// plan checks and resolves every action.
func (s *Session) plan(shot string, actions []Action) ([]step, []string, error) {
	if len(actions) == 0 {
		return nil, nil, &InputError{Index: 0, Field: "", Msg: "give at least one action"}
	}
	if len(actions) > MaxActions {
		return nil, nil, &InputError{Index: MaxActions, Msg: fmt.Sprintf("at most %d actions in one call", MaxActions)}
	}
	sw, sh := s.viewer.Size()
	var pic *Shot
	if shot != "" {
		p, ok := s.Shot(shot)
		if !ok {
			return nil, nil, &InputError{Index: -1, Field: "screenshot", Msg: fmt.Sprintf("%q is not one of this screen's recent pictures: take a new one with screen_screenshot", shot)}
		}
		if p.ScreenW != sw || p.ScreenH != sh {
			return nil, nil, &InputError{Index: -1, Field: "screenshot", Msg: fmt.Sprintf("the screen was resized (%dx%d, now %dx%d) since %s: take a new one", p.ScreenW, p.ScreenH, sw, sh, shot)}
		}
		pic = &p
	}
	var (
		steps   []step
		notes   []string
		total   time.Duration
		runes   int
		textMsg bool
	)
	point := func(i int, name string, x, y *int) (int, int, error) {
		if x == nil || y == nil {
			f := "x"
			if x != nil {
				f = "y"
			}
			return 0, 0, &InputError{i, f, "x and y are needed for " + name}
		}
		px, py := *x, *y
		if pic != nil {
			if px < 0 || py < 0 || px >= pic.W || py >= pic.H {
				return 0, 0, &InputError{i, "x", fmt.Sprintf("(%d,%d) is outside screenshot %s, which is %dx%d", px, py, shot, pic.W, pic.H)}
			}
			px, py = pic.ToScreen(px, py)
		}
		if px < 0 || py < 0 || px >= sw || py >= sh {
			return 0, 0, &InputError{i, "x", fmt.Sprintf("(%d,%d) is outside the screen, which is %dx%d", px, py, sw, sh)}
		}
		return px, py, nil
	}
	for i, a := range actions {
		st := step{name: a.Action, pause: defaultPause}
		if a.PauseMS != nil {
			if *a.PauseMS < 0 || time.Duration(*a.PauseMS)*time.Millisecond > maxPause {
				return nil, nil, &InputError{i, "pause_ms", "from 0 to 10000"}
			}
			st.pause = time.Duration(*a.PauseMS) * time.Millisecond
		}
		hold := func() error {
			for _, h := range a.Hold {
				code, ok := modifierKeys[strings.ToLower(h)]
				if !ok {
					return &InputError{i, "hold", fmt.Sprintf("%q is not a modifier (ctrl, shift, alt, altgr, super)", h)}
				}
				st.hold = append(st.hold, code)
			}
			return nil
		}
		button := func() error {
			switch strings.ToLower(a.Button) {
			case "", "left":
				st.button = spice.ButtonLeft
			case "middle":
				st.button = spice.ButtonMiddle
			case "right":
				st.button = spice.ButtonRight
			default:
				return &InputError{i, "button", fmt.Sprintf("%q is not left, middle or right", a.Button)}
			}
			return nil
		}
		var err error
		switch a.Action {
		case "move":
			st.kind, st.pointer = stMove, true
			st.x, st.y, err = point(i, "move", a.X, a.Y)
		case "click", "double_click":
			st.kind, st.pointer = stClick, true
			if a.Action == "double_click" {
				st.kind = stDouble
			}
			if st.x, st.y, err = point(i, a.Action, a.X, a.Y); err == nil {
				if err = button(); err == nil {
					err = hold()
				}
			}
		case "drag":
			st.kind, st.pointer = stDrag, true
			if st.x, st.y, err = point(i, "drag", a.X, a.Y); err == nil {
				if a.ToX == nil || a.ToY == nil {
					err = &InputError{i, "to_x", "to_x and to_y are needed for drag"}
				} else if st.tx, st.ty, err = point(i, "drag", a.ToX, a.ToY); err != nil {
					err.(*InputError).Field = "to_x"
				} else if err = button(); err == nil {
					err = hold()
				}
			}
		case "wheel":
			st.kind, st.pointer = stWheel, true
			switch {
			case a.Amount == 0:
				err = &InputError{i, "amount", "give the steps: positive scrolls down, negative up"}
			case a.Amount > MaxWheel || a.Amount < -MaxWheel:
				err = &InputError{i, "amount", fmt.Sprintf("at most %d steps in one action", MaxWheel)}
			case a.X != nil || a.Y != nil:
				st.x, st.y, err = point(i, "wheel", a.X, a.Y)
			default:
				st.pointer = false // wherever the pointer is
			}
			if err == nil {
				st.amount = a.Amount
				err = hold()
			}
		case "type":
			st.kind = stType
			if a.Text == "" {
				err = &InputError{i, "text", "give the text to type"}
				break
			}
			runes += utf8.RuneCountInString(a.Text)
			if runes > MaxTextRunes {
				err = &InputError{i, "text", fmt.Sprintf("at most %d characters to type in one call", MaxTextRunes)}
				break
			}
			var commit bool
			if st.parts, commit, err = s.typePlan(i, a.Text); err == nil && commit && !textMsg {
				textMsg = true
				notes = append(notes, "Characters that are not on the keyboard layout went in as committed text, which a program that has a text field accepts and a shortcut or a terminal does not.")
			}
		case "keys":
			st.kind = stKeys
			if len(a.Keys) == 0 {
				err = &InputError{i, "keys", "give the keys to press"}
				break
			}
			if len(a.Keys) > 64 {
				err = &InputError{i, "keys", "at most 64 keys in one action"}
				break
			}
			for _, k := range a.Keys {
				c, kerr := ParseKey(k)
				if kerr != nil {
					err = &InputError{i, "keys", kerr.Error()}
					break
				}
				st.chords = append(st.chords, c)
			}
		case "wait":
			st.kind = stWait
			if a.Ms <= 0 || time.Duration(a.Ms)*time.Millisecond > maxPause {
				err = &InputError{i, "ms", "give how long to wait, from 1 to 10000 milliseconds"}
				break
			}
			st.wait = time.Duration(a.Ms) * time.Millisecond
		case "":
			err = &InputError{i, "action", "name the action: move, click, double_click, drag, wheel, type, keys or wait"}
		default:
			err = &InputError{i, "action", fmt.Sprintf("unknown action %q: use move, click, double_click, drag, wheel, type, keys or wait", a.Action)}
		}
		if err != nil {
			return nil, nil, err
		}
		if st.pointer && s.viewer.MouseMode() != spice.MouseModeClient {
			return nil, nil, &InputError{i, "action", "this console's pointer is relative (it has no tablet device), so it can't be put at a position: use keys, or a desktop"}
		}
		total += st.wait + st.pause
		if total > maxCallTime {
			return nil, nil, &InputError{i, "pause_ms", fmt.Sprintf("the waits add up to more than %d seconds: split the call", int(maxCallTime/time.Second))}
		}
		steps = append(steps, st)
	}
	return steps, notes, nil
}

// typePlan splits text into runs of key strokes and runs of committed text.
// A character that has no key goes as committed text on a desktop whose guest
// takes it, and is refused, by name, anywhere else.
func (s *Session) typePlan(i int, text string) (parts []typePart, committed bool, err error) {
	var cur typePart
	flush := func() {
		if len(cur.strokes) > 0 || cur.commit != "" {
			parts = append(parts, cur)
		}
		cur = typePart{}
	}
	for _, r := range text {
		if r == '\r' {
			continue
		}
		// The guest drops the connection to a viewer that sends committed text
		// with control characters (a protocol violation to it), so refuse them
		// here, with the way to do it right.
		if r == 0 || (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f {
			return nil, false, &InputError{i, "text", fmt.Sprintf("the control character U+%04X can't be typed as text: press it with keys (for example ctrl-c, escape or backspace)", r)}
		}
		if st, ok := strokeFor(r, s.keymap); ok {
			if cur.commit != "" {
				flush()
			}
			cur.strokes = append(cur.strokes, st)
			continue
		}
		if s.kind != api.ScreenDesktop {
			return nil, false, &InputError{i, "text", fmt.Sprintf("the character %q (U+%04X) is not on the keyboard (a US layout is assumed) and a VM console has no text input: type it with keys another way", r, r)}
		}
		if !s.viewer.TextInputSupported() {
			return nil, false, &InputError{i, "text", fmt.Sprintf("the character %q (U+%04X) is not on the %s keyboard layout, and the desktop's guest takes no committed text (its agent isn't connected): type it with keys", r, r, orUS(s.keymap))}
		}
		if len(cur.strokes) > 0 {
			flush()
		}
		cur.commit += string(r)
		committed = true
	}
	flush()
	return parts, committed, nil
}

func orUS(k string) string {
	if k == "" {
		return "US"
	}
	return k
}

const (
	keyDown  = 12 * time.Millisecond
	keyGap   = 8 * time.Millisecond
	clickGap = 45 * time.Millisecond
)

func (s *Session) exec(ctx context.Context, st step) error {
	v := s.viewer
	if st.kind != stWait {
		defer s.markAction() // what the screen shows next answers this
	}
	switch st.kind {
	case stWait:
		return sleep(ctx, st.wait)
	case stMove:
		return v.MouseAbs(st.x, st.y)
	case stClick, stDouble:
		if err := v.MouseAbs(st.x, st.y); err != nil {
			return err
		}
		if err := sleep(ctx, keyGap); err != nil {
			return err
		}
		n := 1
		if st.kind == stDouble {
			n = 2
		}
		return s.withHeld(ctx, st.hold, func() error {
			for k := 0; k < n; k++ {
				if err := v.MouseButton(st.button, true); err != nil {
					return err
				}
				if err := sleep(ctx, clickGap); err != nil {
					return err
				}
				if err := v.MouseButton(st.button, false); err != nil {
					return err
				}
				if k+1 < n {
					if err := sleep(ctx, clickGap); err != nil {
						return err
					}
				}
			}
			return nil
		})
	case stDrag:
		return s.withHeld(ctx, st.hold, func() error {
			if err := v.MouseAbs(st.x, st.y); err != nil {
				return err
			}
			if err := sleep(ctx, clickGap); err != nil {
				return err
			}
			if err := v.MouseButton(st.button, true); err != nil {
				return err
			}
			if err := sleep(ctx, clickGap); err != nil {
				return err
			}
			// Many small moves: an application that tracks a drag (a scrollbar's
			// thumb) wants motion, not a jump.
			d := math.Hypot(float64(st.tx-st.x), float64(st.ty-st.y))
			steps := min(max(int(d/12), 4), 60)
			for k := 1; k <= steps; k++ {
				x := st.x + (st.tx-st.x)*k/steps
				y := st.y + (st.ty-st.y)*k/steps
				if err := v.MouseAbs(x, y); err != nil {
					return err
				}
				if err := sleep(ctx, 12*time.Millisecond); err != nil {
					return err
				}
			}
			if err := sleep(ctx, clickGap); err != nil {
				return err
			}
			return v.MouseButton(st.button, false)
		})
	case stWheel:
		if st.pointer {
			if err := v.MouseAbs(st.x, st.y); err != nil {
				return err
			}
			if err := sleep(ctx, keyGap); err != nil {
				return err
			}
		}
		return s.withHeld(ctx, st.hold, func() error {
			n, dir := st.amount, 1
			if n < 0 {
				n, dir = -n, -1
			}
			for n > 0 {
				k := min(n, 5)
				if err := v.Wheel(dir * k); err != nil {
					return err
				}
				n -= k
				if err := sleep(ctx, 25*time.Millisecond); err != nil {
					return err
				}
			}
			return nil
		})
	case stKeys:
		for _, c := range st.chords {
			if err := s.press(ctx, c); err != nil {
				return err
			}
		}
		return nil
	case stType:
		for _, p := range st.parts {
			if p.commit != "" {
				for rs := []rune(p.commit); len(rs) > 0; {
					n := min(len(rs), 128)
					if err := v.TextCommit(string(rs[:n])); err != nil {
						return err
					}
					rs = rs[n:]
					if err := sleep(ctx, keyGap); err != nil {
						return err
					}
				}
				continue
			}
			for _, k := range p.strokes {
				if err := s.stroke(ctx, k); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return errors.New("unknown action")
}

// withHeld holds modifiers down around f.
func (s *Session) withHeld(ctx context.Context, mods []string, f func() error) error {
	for _, m := range mods {
		if err := s.viewer.Key(m, true); err != nil {
			return err
		}
	}
	err := f()
	for i := len(mods) - 1; i >= 0; i-- {
		if kerr := s.viewer.Key(mods[i], false); kerr != nil && err == nil {
			err = kerr
		}
	}
	return err
}

// press presses one chord: the modifiers down, the key down and up, the
// modifiers up.
func (s *Session) press(ctx context.Context, c Chord) error {
	return s.withHeld(ctx, c.Mods, func() error {
		if err := s.viewer.Key(c.Key, true); err != nil {
			return err
		}
		if err := sleep(ctx, keyDown); err != nil {
			return err
		}
		if err := s.viewer.Key(c.Key, false); err != nil {
			return err
		}
		return sleep(ctx, keyGap)
	})
}

func (s *Session) stroke(ctx context.Context, k stroke) error {
	return s.press(ctx, Chord{Key: k.code, Mods: k.mods})
}
