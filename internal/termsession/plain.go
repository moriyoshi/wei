package termsession

import "unicode/utf8"

// Plain turns what a program wrote to its terminal into the text a person
// would read in a log: escape sequences are dropped, a carriage return that
// isn't followed by a line feed returns to the start of the line (so that a
// progress bar shows its last state), a backspace erases, and bytes that
// aren't text become U+FFFD or vanish. The result is valid UTF-8 and has no
// control characters but newline and tab.
func Plain(data []byte) string {
	var out []rune
	lineStart := 0 // where the current line starts in out
	col := 0       // the write position within the current line
	put := func(r rune) {
		at := lineStart + col
		if at < len(out) {
			out[at] = r
		} else {
			out = append(out, r)
		}
		col++
	}
	for i := 0; i < len(data); {
		b := data[i]
		switch {
		case b == 0x1b:
			i = skipEscape(data, i)
		case b == '\n':
			out = append(out, '\n')
			lineStart = len(out)
			col = 0
			i++
		case b == '\r':
			if i+1 < len(data) && data[i+1] == '\n' {
				i++ // the \n comes next
				continue
			}
			col = 0
			i++
		case b == '\b':
			if col > 0 {
				col--
			}
			i++
		case b == '\t':
			put('\t')
			i++
		case b < 0x20 || b == 0x7f:
			i++ // BEL, SO, SI and the rest don't read as text
		case b < 0x80:
			put(rune(b))
			i++
		default:
			r, n := utf8.DecodeRune(data[i:])
			if r == utf8.RuneError && n <= 1 {
				r, n = '�', 1
			}
			if r >= 0x80 && r < 0xa0 { // C1 controls
				i += n
				continue
			}
			put(r)
			i += n
		}
	}
	return string(out)
}

// skipEscape returns the index after the escape sequence that starts at i.
func skipEscape(data []byte, i int) int {
	i++
	if i >= len(data) {
		return i
	}
	switch c := data[i]; {
	case c == '[': // CSI: parameters, intermediates, one final byte
		i++
		for i < len(data) {
			b := data[i]
			i++
			if b >= 0x40 && b <= 0x7e {
				break
			}
			if b == 0x1b {
				return i - 1
			}
			if b == 0x18 || b == 0x1a { // CAN and SUB abort it
				return i
			}
		}
		return i
	case c == 0x1b:
		return i // a new escape starts here
	case c == ']' || c == 'P' || c == '_' || c == '^' || c == 'X': // strings: up to BEL or ST
		i++
		for i < len(data) {
			if data[i] == 0x07 || data[i] == 0x18 || data[i] == 0x1a {
				return i + 1
			}
			if data[i] == 0x1b {
				if i+1 < len(data) && data[i+1] == '\\' {
					return i + 2
				}
				return i
			}
			i++
		}
		return i
	case c >= 0x20 && c <= 0x2f: // ESC ( B and the like
		for i < len(data) && data[i] >= 0x20 && data[i] <= 0x2f {
			i++
		}
		return min(i+1, len(data))
	default:
		return i + 1
	}
}

// safeCut returns how many bytes of data can be taken without cutting an
// escape sequence or a UTF-8 character in two. If everything is inside one
// such unit it returns len(data): a unit is never longer than the limits of
// the sequences the emulator accepts.
func safeCut(data []byte) int {
	n := len(data)
	// An unfinished character at the end.
	for k := 1; k <= 3 && k <= n; k++ {
		b := data[n-k]
		if b&0xC0 == 0x80 {
			continue
		}
		if b >= 0xC0 {
			need := 2
			if b >= 0xF0 {
				need = 4
			} else if b >= 0xE0 {
				need = 3
			}
			if k < need {
				n -= k
			}
		}
		break
	}
	// An unfinished escape sequence at the end.
	lo := max(0, n-1100)
	for j := n - 1; j >= lo; j-- {
		if data[j] != 0x1b {
			continue
		}
		if skipEscape(data[:n], j) >= n && !finished(data[j:n]) {
			return j
		}
		break
	}
	return n
}

// finished says whether the escape sequence at the start of seq is complete.
func finished(seq []byte) bool {
	if len(seq) < 2 {
		return false
	}
	switch seq[1] {
	case '[':
		last := seq[len(seq)-1]
		return len(seq) > 2 && (last >= 0x40 && last <= 0x7e || last == 0x18 || last == 0x1a)
	case ']', 'P', '_', '^', 'X':
		last := seq[len(seq)-1]
		return last == 0x07 || last == 0x18 || last == 0x1a || (len(seq) > 2 && last == '\\' && seq[len(seq)-2] == 0x1b)
	case '(', ')', '*', '+', '#':
		return len(seq) >= 3
	}
	return true
}
