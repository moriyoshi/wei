package termsession

import (
	"fmt"
	"strconv"
	"strings"
)

// keyNames lists the named keys for error messages.
const keyNames = "enter, tab, escape, backspace, delete, insert, home, end, pageup, pagedown, up, down, left, right, space, f1-f12, ctrl-<letter> (ctrl-c), alt-<key> (alt-b), shift-<key> (shift-tab), and combinations such as ctrl-alt-left"

type modifiers struct{ shift, alt, ctrl bool }

// param is the xterm modifier parameter: 1 plus shift 1, alt 2, ctrl 4.
func (m modifiers) param() int {
	p := 1
	if m.shift {
		p += 1
	}
	if m.alt {
		p += 2
	}
	if m.ctrl {
		p += 4
	}
	return p
}

func (m modifiers) any() bool { return m.shift || m.alt || m.ctrl }

// EncodeKeys turns key names into the bytes a terminal sends for them. The
// arrow keys and Home/End depend on whether the program turned on
// application cursor keys, which is why this belongs to a session.
func (s *Session) EncodeKeys(names []string) ([]byte, error) {
	s.mu.Lock()
	app := s.emu != nil && s.emu.AppCursorKeys()
	s.mu.Unlock()
	var out []byte
	for _, n := range names {
		b, err := encodeKey(n, app)
		if err != nil {
			return nil, err
		}
		out = append(out, b...)
	}
	return out, nil
}

func encodeKey(name string, appCursor bool) ([]byte, error) {
	orig := name
	name = strings.ToLower(strings.TrimSpace(name))
	var mod modifiers
	for {
		switch {
		case strings.HasPrefix(name, "ctrl-") || strings.HasPrefix(name, "control-"):
			mod.ctrl = true
			name = name[strings.Index(name, "-")+1:]
			continue
		case strings.HasPrefix(name, "alt-") || strings.HasPrefix(name, "meta-") || strings.HasPrefix(name, "option-"):
			mod.alt = true
			name = name[strings.Index(name, "-")+1:]
			continue
		case strings.HasPrefix(name, "shift-"):
			mod.shift = true
			name = name[len("shift-"):]
			continue
		}
		break
	}
	bad := func() ([]byte, error) {
		return nil, fmt.Errorf("unknown key %q; the keys are: %s", orig, keyNames)
	}
	if name == "" {
		return bad()
	}

	// Keys that are an escape sequence of the form CSI 1;m X or SS3 X.
	final := map[string]byte{"up": 'A', "down": 'B', "right": 'C', "left": 'D', "home": 'H', "end": 'F'}
	if f, ok := final[name]; ok {
		switch {
		case mod.any():
			return []byte("\x1b[1;" + strconv.Itoa(mod.param()) + string(f)), nil
		case appCursor:
			return []byte("\x1bO" + string(f)), nil
		}
		return []byte("\x1b[" + string(f)), nil
	}
	tilde := map[string]int{"insert": 2, "delete": 3, "del": 3, "pageup": 5, "page-up": 5, "pgup": 5, "pagedown": 6, "page-down": 6, "pgdn": 6}
	if n, ok := tilde[name]; ok {
		return csiTilde(n, mod), nil
	}
	if len(name) >= 2 && name[0] == 'f' {
		if n, err := strconv.Atoi(name[1:]); err == nil && n >= 1 && n <= 12 {
			if n <= 4 {
				f := byte('P' + n - 1)
				if mod.any() {
					return []byte("\x1b[1;" + strconv.Itoa(mod.param()) + string(f)), nil
				}
				return []byte("\x1bO" + string(f)), nil
			}
			return csiTilde([]int{15, 17, 18, 19, 20, 21, 23, 24}[n-5], mod), nil
		}
	}
	if name == "tab" && mod.shift && !mod.ctrl && !mod.alt {
		return []byte("\x1b[Z"), nil
	}

	var base []byte
	switch name {
	case "enter", "return":
		base = []byte{'\r'}
	case "tab":
		base = []byte{'\t'}
	case "escape", "esc":
		base = []byte{0x1b}
	case "backspace", "bs":
		base = []byte{0x7f}
	case "space":
		base = []byte{' '}
	default:
		r := []rune(name)
		if len(r) != 1 {
			return bad()
		}
		base = []byte(string(r))
	}
	if mod.ctrl && len(base) == 1 {
		c := base[0]
		switch {
		case c >= 'a' && c <= 'z':
			base = []byte{c - 'a' + 1}
		case c == ' ' || c == '@':
			base = []byte{0}
		case c >= '[' && c <= '_':
			base = []byte{c - '@'}
		case c == '?':
			base = []byte{0x7f}
		case c == '\r' || c == '\t' || c == 0x1b || c == 0x7f:
			// ctrl-enter and friends send what the plain key does
		default:
			return bad()
		}
	}
	if mod.shift && len(base) == 1 && base[0] >= 'a' && base[0] <= 'z' {
		base = []byte{base[0] - 'a' + 'A'}
	}
	if mod.alt {
		base = append([]byte{0x1b}, base...)
	}
	return base, nil
}

func csiTilde(n int, mod modifiers) []byte {
	if mod.any() {
		return []byte("\x1b[" + strconv.Itoa(n) + ";" + strconv.Itoa(mod.param()) + "~")
	}
	return []byte("\x1b[" + strconv.Itoa(n) + "~")
}

const (
	pasteStart = "\x1b[200~"
	pasteEnd   = "\x1b[201~"
)

// EncodeTextBytes is EncodeText for text that is typed as it is.
func (s *Session) EncodeTextBytes(text string) []byte {
	b, _ := s.EncodeText(text, false)
	return b
}

// EncodeText returns the bytes that typing text sends: a line feed is Enter,
// which a terminal sends as a carriage return. With paste, and only if the
// program turned on bracketed paste, the text is bracketed so that an editor
// takes it as one paste; bracketed says whether that happened. Whatever
// control character but tab and Enter is removed from a paste first, so the
// text can't close the bracket and carry on as keystrokes.
func (s *Session) EncodeText(text string, paste bool) (data []byte, bracketed bool) {
	s.mu.Lock()
	on := s.emu != nil && s.emu.BracketedPaste()
	s.mu.Unlock()
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\r"), "\n", "\r")
	if paste && on {
		text = strings.Map(func(r rune) rune {
			if r < 0x20 && r != '\t' && r != '\r' || r == 0x7f {
				return -1
			}
			return r
		}, text)
		return []byte(pasteStart + text + pasteEnd), true
	}
	return []byte(text), false
}
