// Package logtext is what a person's eyes need of text that a machine wrote:
// the characters that a terminal or a page would act on (an escape sequence, a
// carriage return that overwrites a line, a bidirectional override that
// reorders what follows) are counted and shown as visible marks. A log record
// keeps the text as it was; everything that shows one to a person goes through
// Visible.
package logtext

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Hidden reports whether r acts on a terminal or a page rather than showing a
// letter: the control characters (but not the newline and the tab, which are
// text), the bidirectional controls and isolates, the zero-width and
// line-separating characters, and the byte order mark.
func Hidden(r rune) bool {
	switch {
	case r == '\n' || r == '\t':
		return false
	case unicode.IsControl(r):
		return true
	}
	switch r {
	case 0x061C, 0x200B, 0x200C, 0x200D, 0x200E, 0x200F, 0x2028, 0x2029, 0xFEFF:
		return true
	}
	return r >= 0x202A && r <= 0x202E || r >= 0x2066 && r <= 0x2069
}

// Count is how many characters of s are Hidden. A byte that is not valid text
// counts as one.
func Count(s string) int {
	n := 0
	for i := 0; i < len(s); {
		r, w := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && w == 1 || Hidden(r) {
			n++
		}
		i += w
	}
	return n
}

// Visible returns s with every Hidden character, and every byte that is not
// valid text, replaced by a mark that shows it: the picture of a control
// character (U+2400 and on: "␛" for escape), else <U+202E>. The newline and the
// tab stay; a caller that prints a record in a line of its own indents the
// lines after the first.
func Visible(s string) string {
	if Count(s) == 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 16)
	for i := 0; i < len(s); {
		r, w := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && w == 1:
			b.WriteString("<?>")
		case !Hidden(r):
			b.WriteRune(r)
		case r < 0x20:
			b.WriteRune(0x2400 + r)
		case r == 0x7F:
			b.WriteRune(0x2421)
		default:
			b.WriteString("<U+")
			const hex = "0123456789ABCDEF"
			started := false
			for shift := 20; shift >= 0; shift -= 4 {
				d := (r >> uint(shift)) & 0xF
				if d != 0 || started || shift <= 12 {
					b.WriteByte(hex[d])
					started = true
				}
			}
			b.WriteByte('>')
		}
		i += w
	}
	return b.String()
}
