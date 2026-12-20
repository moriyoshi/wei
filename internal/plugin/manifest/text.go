package manifest

import (
	"bytes"
	"strings"
)

// CleanReadme is a package's README as text that is safe to show: valid UTF-8 without control, bidirectional or invisible characters,
// and empty when it has a NUL (it is not text).
func CleanReadme(b []byte) string {
	if !bytes.ContainsRune(b, 0) {
		out := strings.Map(func(r rune) rune {
			if r == '\n' || r == '\t' || r >= 0x20 && r != 0x7f && !(r >= 0x80 && r < 0xa0) && !(r >= 0x202a && r <= 0x202e) && !(r >= 0x2066 && r <= 0x2069) && !(r >= 0x200b && r <= 0x200f) && r != 0xfeff {
				return r
			}
			return -1
		}, strings.ToValidUTF8(string(b), "�"))
		return out
	}
	return ""
}

// OneLine is s on one line (control characters become spaces), cut to n bytes with "..." after.
func OneLine(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	if len(s) > n {
		s = s[:n] + "..."
	}
	return s
}
