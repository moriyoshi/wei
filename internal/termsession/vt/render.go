package vt

import (
	"strconv"
	"strings"
)

// Lines returns the text of each row, with trailing spaces removed. A wide
// character is one character of the text and two cells of the screen, so a
// column of the cursor is a cell, not an index into the text.
func (s *Screen) Lines() []string {
	out := make([]string, len(s.cur.rows))
	for y, row := range s.cur.rows {
		out[y] = rowText(row)
	}
	return out
}

func rowText(row []cell) string {
	var b strings.Builder
	last := -1
	for x, c := range row {
		if c.w != 0 && c.r != 0 && c.r != ' ' {
			last = x
		}
	}
	for x := 0; x <= last; x++ {
		c := row[x]
		switch {
		case c.w == 0:
		case c.r == 0:
			b.WriteByte(' ')
		default:
			b.WriteRune(c.r)
			if c.comb != 0 {
				b.WriteRune(c.comb)
			}
		}
	}
	return b.String()
}

// Text is Lines joined with newlines, without the empty rows at the end.
func (s *Screen) Text() string {
	lines := s.Lines()
	n := len(lines)
	for n > 0 && lines[n-1] == "" {
		n--
	}
	return strings.Join(lines[:n], "\n")
}

// Snapshot returns escape codes that repaint the screen on a terminal that
// is in its initial state: text with its colours, the cursor, and the modes
// that change what keys mean. A person who starts watching sees what the
// program shows now, and the live bytes that follow fit on it.
func (s *Screen) Snapshot() []byte {
	var b []byte
	b = append(b, "\x1b[0m\x1b[?1049l\x1b[2J\x1b[H"...)
	if s.useAlt {
		b = append(b, "\x1b[?1049h\x1b[2J\x1b[H"...)
	}
	if s.title != "" {
		b = append(b, "\x1b]2;"...)
		b = append(b, s.title...)
		b = append(b, '\a')
	}
	cur := attr{}
	for y, row := range s.cur.rows {
		if y > 0 {
			b = append(b, "\r\n"...)
		}
		b = appendRow(b, row, &cur)
	}
	if cur != (attr{}) {
		b = append(b, "\x1b[0m"...)
	}
	b = append(b, "\x1b["+strconv.Itoa(s.y+1)+";"+strconv.Itoa(s.x+1)+"H"...)
	if s.appCursor {
		b = append(b, "\x1b[?1h"...)
	}
	if s.bracketed {
		b = append(b, "\x1b[?2004h"...)
	}
	if !s.autoWrap {
		b = append(b, "\x1b[?7l"...)
	}
	if !s.cursorShown {
		b = append(b, "\x1b[?25l"...)
	}
	return b
}

// appendRow paints a row up to its last visible cell; nothing after it needs
// painting. cur is the rendition the terminal is in, and is kept up to date.
func appendRow(b []byte, row []cell, cur *attr) []byte {
	last := -1
	for x, c := range row {
		if c.w != 0 && (c.r != 0 && c.r != ' ' || c.at != attr{}) {
			last = x
		}
	}
	for x := 0; x <= last; x++ {
		c := row[x]
		if c.w == 0 {
			continue
		}
		if c.at != *cur {
			b = appendSGR(b, c.at)
			*cur = c.at
		}
		if c.r == 0 {
			b = append(b, ' ')
			continue
		}
		b = utf8Append(b, c.r)
		if c.comb != 0 {
			b = utf8Append(b, c.comb)
		}
	}
	return b
}

// keep puts rows that are about to scroll off the top into the history.
func (s *Screen) keep(rows [][]cell) {
	for _, row := range rows {
		last := -1
		for x, c := range row {
			if c.w != 0 && (c.r != 0 && c.r != ' ' || c.at != attr{}) {
				last = x
			}
		}
		var kept []cell
		if last >= 0 {
			kept = append(make([]cell, 0, last+1), row[:last+1]...)
		}
		s.hist = append(s.hist, kept)
		s.histCells += len(kept)
	}
	drop := 0
	for len(s.hist)-drop > MaxHistoryRows || s.histCells > maxHistoryCells {
		s.histCells -= len(s.hist[drop])
		s.hist[drop] = nil
		drop++
	}
	if drop > 0 {
		s.hist = s.hist[drop:]
	}
}

// HistoryLen is how many lines have scrolled off the top of the screen and
// are kept.
func (s *Screen) HistoryLen() int { return len(s.hist) }

// History returns escape codes that put the kept lines into the scrollback of
// a terminal in its initial state, and leave its screen blank for Snapshot to
// paint: the lines, then as many line feeds as the screen has rows, so that
// the last of the lines scrolls off too. It is empty when nothing is kept.
func (s *Screen) History() []byte {
	if len(s.hist) == 0 {
		return nil
	}
	var b []byte
	cur := attr{}
	for i, row := range s.hist {
		if i > 0 {
			b = append(b, "\r\n"...)
		}
		b = appendRow(b, row, &cur)
		if cur != (attr{}) {
			b = append(b, "\x1b[0m"...)
			cur = attr{}
		}
	}
	for range s.rows {
		b = append(b, "\r\n"...)
	}
	return b
}

func utf8Append(b []byte, r rune) []byte { return append(b, string(r)...) }

func appendSGR(b []byte, a attr) []byte {
	b = append(b, "\x1b[0"...)
	for i, code := range []string{"1", "2", "3", "4", "5", "7", "8", "9"} {
		if a.fl&(1<<i) != 0 {
			b = append(b, ';')
			b = append(b, code...)
		}
	}
	b = appendColor(b, a.fg, "38")
	b = appendColor(b, a.bg, "48")
	return append(b, 'm')
}

func appendColor(b []byte, c color, base string) []byte {
	switch c >> 24 {
	case 1:
		b = append(b, ';')
		b = append(b, base...)
		b = append(b, ";5;"...)
		b = strconv.AppendInt(b, int64(c&0xff), 10)
	case 2:
		b = append(b, ';')
		b = append(b, base...)
		b = append(b, ";2;"...)
		b = strconv.AppendInt(b, int64(c>>16&0xff), 10)
		b = append(b, ';')
		b = strconv.AppendInt(b, int64(c>>8&0xff), 10)
		b = append(b, ';')
		b = strconv.AppendInt(b, int64(c&0xff), 10)
	}
	return b
}
