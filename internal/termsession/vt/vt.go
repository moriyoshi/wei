// Package vt is a small terminal emulator: it is fed the bytes a program
// writes to its terminal and keeps what a person would see. It exists so that
// an AI client can read "the screen" of a full-screen program (vim, top) and
// not only a stream of escape codes.
//
// Why our own and not a library: the input is untrusted guest output, so
// every size here is bounded and every sequence is parsed by a state machine
// we can fuzz and reason about; the third-party emulators we looked at either
// don't give wide characters two cells (hinshun/vt10x) or are young and bring
// several dependencies for features we don't need (charmbracelet/x/vt). What
// is here is what shells and curses programs use: cursor movement, erasing,
// scrolling regions, the alternate screen, SGR colours, the DEC line-drawing
// set, wide (East Asian) characters, application cursor keys, bracketed
// paste, titles, and the answers to the cursor-position and device-attribute
// queries. Everything else is parsed and ignored.
//
// A Screen is not safe for concurrent use.
package vt

import (
	"strconv"
	"unicode/utf8"

	"github.com/mattn/go-runewidth"
)

// Limits. They bound the memory and time a guest can make us spend.
const (
	MaxCols   = 500
	MaxRows   = 200
	maxParams = 16
	maxParam  = 65535
	maxOSC    = 1024
	maxTitle  = 256
	maxRepeat = 4096
	// MaxHistoryRows and maxHistoryCells bound the lines that have scrolled
	// off the top of the main screen. The cells bound is the one that holds
	// against a guest that prints very wide lines.
	MaxHistoryRows  = 2000
	maxHistoryCells = 1 << 18
	maxReplies      = 512
	tabWidth        = 8
	replacement     = '�'
)

// wide decides how wide a character is. Characters of ambiguous width count
// as one cell, as xterm does unless it is told otherwise.
var wide = func() *runewidth.Condition {
	c := runewidth.NewCondition()
	c.EastAsianWidth = false
	c.StrictEmojiNeutral = true
	return c
}()

// Attribute flags of a cell.
const (
	flBold uint16 = 1 << iota
	flDim
	flItalic
	flUnderline
	flBlink
	flReverse
	flHidden
	flStrike
)

// A colour is 0 (the default), 1<<24|index (the 256-colour palette) or
// 2<<24|0xRRGGBB.
type color uint32

type attr struct {
	fg, bg color
	fl     uint16
}

type cell struct {
	r    rune // 0 for an empty cell
	comb rune // the first combining mark, if any
	w    uint8
	at   attr
}

// width 0 marks the right half of a wide character.
var blank = cell{w: 1}

type state uint8

const (
	stGround state = iota
	stEscape
	stEscInter // ESC followed by an intermediate: ( ) * + # and the like
	stCSI
	stCSIIgnore
	stOSC
	stOSCEsc
	stString // DCS, APC, PM and SOS: skipped up to ST
	stStringEsc
)

type buffer struct {
	rows [][]cell
}

// Screen is the emulator.
type Screen struct {
	cols, rows int
	main, alt  buffer
	cur        *buffer
	useAlt     bool

	x, y      int
	wrap      bool // the last character filled the line; the next one wraps
	at        attr
	saved     savedCursor
	savedMain savedCursor // the cursor saved by ?1049h, restored by ?1049l
	top, bot  int         // scrolling region, inclusive
	tabs      []bool

	// Modes.
	originMode  bool
	autoWrap    bool
	insertMode  bool
	appCursor   bool
	appKeypad   bool
	bracketed   bool
	cursorShown bool
	mouse       bool
	focus       bool

	g0, g1 bool // the DEC line-drawing set is selected for G0 or G1
	shift  bool // SO: G1 is in use

	title string

	// hist holds the rows that scrolled off the top of the main screen, oldest
	// first, without their trailing blanks.
	hist      [][]cell
	histCells int

	// Parser.
	st       state
	params   [maxParams]int
	nparams  int
	private  byte
	inter    byte
	colon    bool
	hadParam bool
	osc      []byte
	utf      [4]byte
	utfN     int
	utfNeed  int
	last     rune // for REP

	replies []byte
}

type savedCursor struct {
	x, y          int
	wrap          bool
	at            attr
	origin        bool
	g0, g1, shift bool
	valid         bool
}

// New returns a screen of cols x rows, which are limited to MaxCols x MaxRows
// (and at least 1 x 1).
func New(cols, rows int) *Screen {
	s := &Screen{autoWrap: true, cursorShown: true}
	s.cols, s.rows = clamp(cols, 1, MaxCols), clamp(rows, 1, MaxRows)
	s.main = newBuffer(s.cols, s.rows)
	s.cur = &s.main
	s.top, s.bot = 0, s.rows-1
	s.resetTabs()
	return s
}

func clamp(v, lo, hi int) int { return min(max(v, lo), hi) }

func newBuffer(cols, rows int) buffer {
	b := buffer{rows: make([][]cell, rows)}
	for i := range b.rows {
		b.rows[i] = newRow(cols)
	}
	return b
}

func newRow(cols int) []cell {
	r := make([]cell, cols)
	for i := range r {
		r[i] = blank
	}
	return r
}

func (s *Screen) resetTabs() {
	s.tabs = make([]bool, s.cols)
	for i := 0; i < s.cols; i += tabWidth {
		s.tabs[i] = true
	}
}

// Size returns the screen's width and height in cells.
func (s *Screen) Size() (cols, rows int) { return s.cols, s.rows }

// Resize changes the size. What fits stays where it is.
func (s *Screen) Resize(cols, rows int) {
	cols, rows = clamp(cols, 1, MaxCols), clamp(rows, 1, MaxRows)
	if cols == s.cols && rows == s.rows {
		return
	}
	for _, b := range []*buffer{&s.main, &s.alt} {
		if b.rows == nil {
			continue
		}
		nb := newBuffer(cols, rows)
		for y := 0; y < min(rows, len(b.rows)); y++ {
			copy(nb.rows[y], b.rows[y][:min(cols, len(b.rows[y]))])
			// A wide character cut in half is no character.
			if cols < len(b.rows[y]) && nb.rows[y][cols-1].w == 2 {
				nb.rows[y][cols-1] = blank
			}
		}
		*b = nb
	}
	if s.useAlt {
		s.cur = &s.alt
	} else {
		s.cur = &s.main
	}
	s.cols, s.rows = cols, rows
	s.x, s.y = min(s.x, cols-1), min(s.y, rows-1)
	s.wrap = false
	s.top, s.bot = 0, rows-1
	s.resetTabs()
}

// Replies returns, and forgets, what the emulator wants to say to the
// program: answers to cursor-position and device-attribute queries.
func (s *Screen) Replies() []byte {
	r := s.replies
	s.replies = nil
	return r
}

func (s *Screen) reply(b string) {
	if len(s.replies)+len(b) <= maxReplies {
		s.replies = append(s.replies, b...)
	}
}

// Title is the window title the program set.
func (s *Screen) Title() string { return s.title }

// AltScreen says whether the alternate screen (vim, less, top) is showing.
func (s *Screen) AltScreen() bool { return s.useAlt }

// AppCursorKeys says whether the arrow keys are sent as ESC O A (DECCKM).
func (s *Screen) AppCursorKeys() bool { return s.appCursor }

// AppKeypad says whether the keypad is in application mode.
func (s *Screen) AppKeypad() bool { return s.appKeypad }

// BracketedPaste says whether the program asked for pastes to be bracketed.
func (s *Screen) BracketedPaste() bool { return s.bracketed }

// MouseReporting says whether the program asked for mouse events. They are
// not sent by this daemon; this is for the reader's information.
func (s *Screen) MouseReporting() bool { return s.mouse }

// Cursor returns the cursor's row and column (from 0) and whether it shows.
func (s *Screen) Cursor() (row, col int, visible bool) { return s.y, s.x, s.cursorShown }

// Write feeds output from the program.
func (s *Screen) Write(p []byte) {
	for _, b := range p {
		s.feed(b)
	}
}

func (s *Screen) feed(b byte) {
	// These end whatever is being parsed, in every state.
	switch b {
	case 0x18, 0x1a: // CAN, SUB
		s.st, s.utfN = stGround, 0
		return
	case 0x1b: // ESC
		switch s.st {
		case stOSC:
			s.st = stOSCEsc
			return
		case stString:
			s.st = stStringEsc
			return
		}
		s.flushUTF()
		s.st = stEscape
		return
	}
	switch s.st {
	case stGround:
		s.ground(b)
	case stEscape:
		s.escape(b)
	case stEscInter:
		s.escInter(b)
	case stCSI, stCSIIgnore:
		s.csi(b)
	case stOSC:
		switch {
		case b == 0x07:
			s.endOSC()
		case b >= 0x20 || b == '\t':
			if len(s.osc) < maxOSC {
				s.osc = append(s.osc, b)
			}
		}
	case stOSCEsc:
		if b == '\\' {
			s.endOSC()
		} else {
			// Not ST: the string is abandoned and this starts a new sequence.
			s.st = stEscape
			s.escape(b)
		}
	case stString:
		if b == 0x07 {
			s.st = stGround
		}
	case stStringEsc:
		if b == '\\' {
			s.st = stGround
		} else {
			s.st = stEscape
			s.escape(b)
		}
	}
}

func (s *Screen) flushUTF() {
	if s.utfN > 0 {
		s.utfN = 0
		s.put(replacement)
	}
}

func (s *Screen) ground(b byte) {
	if b < 0x20 || b == 0x7f {
		s.flushUTF()
		s.control(b)
		return
	}
	if b < 0x80 {
		s.flushUTF()
		s.put(rune(b))
		return
	}
	// UTF-8. A byte that doesn't fit the sequence in progress is an error and
	// is then looked at again as the start of a new one.
	if s.utfN > 0 && b&0xC0 == 0x80 {
		s.utf[s.utfN] = b
		s.utfN++
		if s.utfN == s.utfNeed {
			r, _ := utf8.DecodeRune(s.utf[:s.utfN])
			s.utfN = 0
			s.put(r)
		}
		return
	}
	s.flushUTF()
	switch {
	case b&0xE0 == 0xC0:
		s.utfNeed = 2
	case b&0xF0 == 0xE0:
		s.utfNeed = 3
	case b&0xF8 == 0xF0:
		s.utfNeed = 4
	default:
		s.put(replacement)
		return
	}
	s.utf[0], s.utfN = b, 1
}

func (s *Screen) control(b byte) {
	switch b {
	case '\b':
		if s.x > 0 {
			s.x--
		}
		s.wrap = false
	case '\t':
		s.wrap = false
		for s.x++; s.x < s.cols-1 && !s.tabs[s.x]; s.x++ {
		}
		s.x = min(s.x, s.cols-1)
	case '\n', 0x0b, 0x0c:
		s.lineFeed()
	case '\r':
		s.x, s.wrap = 0, false
	case 0x0e: // SO
		s.shift = true
	case 0x0f: // SI
		s.shift = false
	}
}

func (s *Screen) escape(b byte) {
	s.st = stGround
	switch {
	case b == '[':
		s.st = stCSI
		s.nparams, s.private, s.inter, s.colon = 0, 0, 0, false
		s.params = [maxParams]int{}
		s.hadParam = false
	case b == ']':
		s.st = stOSC
		s.osc = s.osc[:0]
	case b == 'P' || b == '_' || b == '^' || b == 'X':
		s.st = stString
	case b >= 0x20 && b <= 0x2f:
		s.st, s.inter = stEscInter, b
	case b == '7':
		s.saveCursor()
	case b == '8':
		s.restoreCursor()
	case b == 'D':
		s.lineFeed()
	case b == 'E':
		s.x, s.wrap = 0, false
		s.lineFeed()
	case b == 'M':
		s.reverseIndex()
	case b == 'H':
		if s.x < s.cols {
			s.tabs[s.x] = true
		}
	case b == 'c':
		s.reset()
	case b == '=':
		s.appKeypad = true
	case b == '>':
		s.appKeypad = false
	case b < 0x20:
		s.control(b)
		s.st = stEscape // a control inside an escape doesn't end it
	}
}

func (s *Screen) escInter(b byte) {
	switch {
	case b >= 0x20 && b <= 0x2f:
		// More intermediates: keep the first.
	case b >= 0x30 && b <= 0x7e:
		s.st = stGround
		special := b == '0'
		switch s.inter {
		case '(':
			s.g0 = special
		case ')':
			s.g1 = special
		case '#':
			if b == '8' { // DECALN: fill the screen with E
				for y := range s.cur.rows {
					for x := range s.cur.rows[y] {
						s.cur.rows[y][x] = cell{r: 'E', w: 1}
					}
				}
			}
		}
	default:
		s.st = stGround
	}
}

func (s *Screen) csi(b byte) {
	switch {
	case b < 0x20:
		s.control(b)
	case b >= '0' && b <= '9':
		if s.st == stCSIIgnore {
			return
		}
		if s.inter != 0 { // a digit after an intermediate: malformed
			s.st = stCSIIgnore
			return
		}
		s.hadParam = true
		if s.nparams == 0 {
			s.nparams = 1
		}
		if s.nparams <= maxParams {
			p := &s.params[s.nparams-1]
			*p = min(*p*10+int(b-'0'), maxParam)
		}
	case b == ';' || b == ':':
		if s.st == stCSIIgnore {
			return
		}
		if b == ':' {
			s.colon = true
		}
		if s.nparams == 0 {
			s.nparams = 1
		}
		s.nparams = min(s.nparams+1, maxParams+1)
	case b >= '<' && b <= '?':
		if s.nparams != 0 || s.private != 0 || s.hadParam {
			s.st = stCSIIgnore
			return
		}
		s.private = b
	case b >= 0x20 && b <= 0x2f:
		s.inter = b
	case b >= 0x40 && b <= 0x7e:
		if s.st == stCSI {
			s.dispatchCSI(b)
		}
		s.st = stGround
	default:
		s.st = stGround
	}
}

func (s *Screen) endOSC() {
	s.st = stGround
	i := 0
	n := 0
	for i < len(s.osc) && s.osc[i] >= '0' && s.osc[i] <= '9' && i < 4 {
		n = n*10 + int(s.osc[i]-'0')
		i++
	}
	if i == len(s.osc) || s.osc[i] != ';' {
		return
	}
	if n == 0 || n == 2 {
		s.title = cleanTitle(s.osc[i+1:])
	}
}

// cleanTitle keeps a title short and free of control characters, so that it
// is safe to show.
func cleanTitle(b []byte) string {
	out := make([]rune, 0, 64)
	size := 0
	for len(b) > 0 {
		r, n := utf8.DecodeRune(b)
		b = b[n:]
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == utf8.RuneError {
			continue
		}
		if size += utf8.RuneLen(r); size > maxTitle {
			break
		}
		out = append(out, r)
	}
	return string(out)
}

// arg is parameter i (from 0), or def if it is absent or 0.
func (s *Screen) arg(i, def int) int {
	if i < s.nparams && i < maxParams && s.params[i] > 0 {
		return s.params[i]
	}
	return def
}

func (s *Screen) rawArg(i int) int {
	if i < s.nparams && i < maxParams {
		return s.params[i]
	}
	return 0
}

func (s *Screen) dispatchCSI(f byte) {
	if s.inter != 0 {
		return // cursor styles, DECSTR and the like: nothing to keep
	}
	switch s.private {
	case '?':
		switch f {
		case 'h':
			s.setPrivate(true)
		case 'l':
			s.setPrivate(false)
		}
		return
	case '>':
		if f == 'c' {
			s.reply("\x1b[>0;0;0c")
		}
		return
	case 0:
	default:
		return
	}
	switch f {
	case '@':
		s.insertChars(s.arg(0, 1))
	case 'A':
		s.moveY(s.y-s.arg(0, 1), true)
	case 'B', 'e':
		s.moveY(s.y+s.arg(0, 1), true)
	case 'C', 'a':
		s.x, s.wrap = min(s.x+s.arg(0, 1), s.cols-1), false
	case 'D':
		s.x, s.wrap = max(s.x-s.arg(0, 1), 0), false
	case 'E':
		s.moveY(s.y+s.arg(0, 1), true)
		s.x, s.wrap = 0, false
	case 'F':
		s.moveY(s.y-s.arg(0, 1), true)
		s.x, s.wrap = 0, false
	case 'G', '`':
		s.x, s.wrap = min(s.arg(0, 1)-1, s.cols-1), false
	case 'H', 'f':
		s.setPos(s.arg(0, 1)-1, s.arg(1, 1)-1)
	case 'I':
		for n := s.arg(0, 1); n > 0 && s.x < s.cols-1; n-- {
			s.control('\t')
		}
	case 'J':
		s.eraseDisplay(s.rawArg(0))
	case 'K':
		s.eraseLine(s.rawArg(0))
	case 'L':
		s.insertLines(s.arg(0, 1))
	case 'M':
		s.deleteLines(s.arg(0, 1))
	case 'P':
		s.deleteChars(s.arg(0, 1))
	case 'S':
		s.scrollUpKeep(s.arg(0, 1))
	case 'T':
		s.scrollDown(s.arg(0, 1))
	case 'X':
		s.eraseChars(s.arg(0, 1))
	case 'Z':
		for n := s.arg(0, 1); n > 0 && s.x > 0; n-- {
			for s.x--; s.x > 0 && !s.tabs[s.x]; s.x-- {
			}
		}
		s.wrap = false
	case 'b':
		if s.last != 0 {
			for n := min(s.arg(0, 1), maxRepeat); n > 0; n-- {
				s.put(s.last)
			}
		}
	case 'c':
		if s.rawArg(0) == 0 {
			s.reply("\x1b[?62;c")
		}
	case 'd':
		s.moveY(s.arg(0, 1)-1, false)
	case 'g':
		switch s.rawArg(0) {
		case 0:
			s.tabs[s.x] = false
		case 3:
			clear(s.tabs)
		}
	case 'h', 'l':
		if s.rawArg(0) == 4 {
			s.insertMode = f == 'h'
		}
	case 'm':
		s.sgr()
	case 'n':
		switch s.rawArg(0) {
		case 5:
			s.reply("\x1b[0n")
		case 6:
			y := s.y
			if s.originMode {
				y -= s.top
			}
			s.reply("\x1b[" + strconv.Itoa(y+1) + ";" + strconv.Itoa(s.x+1) + "R")
		}
	case 'r':
		t, b := s.arg(0, 1)-1, s.arg(1, s.rows)-1
		if t < b && b < s.rows {
			s.top, s.bot = t, b
			s.setPos(0, 0)
		}
	case 's':
		s.saveCursor()
	case 'u':
		s.restoreCursor()
	}
}

func (s *Screen) setPrivate(on bool) {
	for i := 0; i < max(s.nparams, 1) && i < maxParams; i++ {
		switch s.params[i] {
		case 1:
			s.appCursor = on
		case 6:
			s.originMode = on
			s.setPos(0, 0)
		case 7:
			s.autoWrap = on
		case 25:
			s.cursorShown = on
		case 47, 1047:
			s.switchScreen(on, false)
		case 1048:
			if on {
				s.saveCursor()
			} else {
				s.restoreCursor()
			}
		case 1049:
			s.switchScreen(on, true)
		case 1000, 1002, 1003:
			s.mouse = on
		case 1004:
			s.focus = on
		case 2004:
			s.bracketed = on
		}
	}
}

func (s *Screen) switchScreen(toAlt, saveCursor bool) {
	if toAlt == s.useAlt {
		return
	}
	if toAlt {
		if saveCursor {
			s.savedMain = s.snapshotCursor()
		}
		s.useAlt = true
		s.alt = newBuffer(s.cols, s.rows)
		s.cur = &s.alt
		s.top, s.bot = 0, s.rows-1
		return
	}
	s.useAlt = false
	s.alt = buffer{}
	s.cur = &s.main
	s.top, s.bot = 0, s.rows-1
	if saveCursor && s.savedMain.valid {
		s.applyCursor(s.savedMain)
	}
}

func (s *Screen) snapshotCursor() savedCursor {
	return savedCursor{x: s.x, y: s.y, wrap: s.wrap, at: s.at, origin: s.originMode, g0: s.g0, g1: s.g1, shift: s.shift, valid: true}
}

func (s *Screen) applyCursor(c savedCursor) {
	s.x, s.y, s.wrap = min(c.x, s.cols-1), min(c.y, s.rows-1), c.wrap
	s.at, s.originMode, s.g0, s.g1, s.shift = c.at, c.origin, c.g0, c.g1, c.shift
}

func (s *Screen) saveCursor() { s.saved = s.snapshotCursor() }

func (s *Screen) restoreCursor() {
	if s.saved.valid {
		s.applyCursor(s.saved)
	} else {
		s.x, s.y, s.wrap, s.at = 0, 0, false, attr{}
	}
}

func (s *Screen) reset() {
	cols, rows := s.cols, s.rows
	title := s.title
	*s = Screen{}
	*s = *New(cols, rows)
	s.title = title
}

// sgr applies "select graphic rendition" parameters.
func (s *Screen) sgr() {
	if s.colon {
		return // colon sub-parameters (ITU colour syntax) are not supported
	}
	n := max(s.nparams, 1)
	for i := 0; i < n && i < maxParams; i++ {
		p := s.params[i]
		switch {
		case p == 0:
			s.at = attr{}
		case p == 1:
			s.at.fl |= flBold
		case p == 2:
			s.at.fl |= flDim
		case p == 3:
			s.at.fl |= flItalic
		case p == 4:
			s.at.fl |= flUnderline
		case p == 5 || p == 6:
			s.at.fl |= flBlink
		case p == 7:
			s.at.fl |= flReverse
		case p == 8:
			s.at.fl |= flHidden
		case p == 9:
			s.at.fl |= flStrike
		case p == 22:
			s.at.fl &^= flBold | flDim
		case p == 23:
			s.at.fl &^= flItalic
		case p == 24:
			s.at.fl &^= flUnderline
		case p == 25:
			s.at.fl &^= flBlink
		case p == 27:
			s.at.fl &^= flReverse
		case p == 28:
			s.at.fl &^= flHidden
		case p == 29:
			s.at.fl &^= flStrike
		case p >= 30 && p <= 37:
			s.at.fg = 1<<24 | color(p-30)
		case p >= 90 && p <= 97:
			s.at.fg = 1<<24 | color(p-90+8)
		case p == 39:
			s.at.fg = 0
		case p >= 40 && p <= 47:
			s.at.bg = 1<<24 | color(p-40)
		case p >= 100 && p <= 107:
			s.at.bg = 1<<24 | color(p-100+8)
		case p == 49:
			s.at.bg = 0
		case p == 38 || p == 48:
			c, used := s.extColor(i + 1)
			i += used
			if used > 0 {
				if p == 38 {
					s.at.fg = c
				} else {
					s.at.bg = c
				}
			}
		}
	}
}

// extColor reads the arguments of 38/48 that start at params[i]: 5;n or
// 2;r;g;b. It returns the colour and how many parameters it used.
func (s *Screen) extColor(i int) (color, int) {
	if i >= s.nparams || i >= maxParams {
		return 0, 0
	}
	switch s.params[i] {
	case 5:
		if i+1 < s.nparams && i+1 < maxParams {
			return 1<<24 | color(s.params[i+1]&0xff), 2
		}
	case 2:
		if i+3 < s.nparams && i+3 < maxParams {
			r, g, b := s.params[i+1]&0xff, s.params[i+2]&0xff, s.params[i+3]&0xff
			return 2<<24 | color(r<<16|g<<8|b), 4
		}
	}
	return 0, 0
}

// --- Movement and scrolling -------------------------------------------------

func (s *Screen) setPos(row, col int) {
	if s.originMode {
		s.y = clamp(s.top+row, s.top, s.bot)
	} else {
		s.y = clamp(row, 0, s.rows-1)
	}
	s.x, s.wrap = clamp(col, 0, s.cols-1), false
}

// moveY moves to a row. Relative moves stop at the scrolling region when the
// cursor is inside it.
func (s *Screen) moveY(y int, relative bool) {
	lo, hi := 0, s.rows-1
	if s.originMode {
		lo, hi = s.top, s.bot
		if !relative {
			y += s.top
		}
	} else if relative {
		if s.y >= s.top && s.y <= s.bot {
			lo, hi = s.top, s.bot
		}
	}
	s.y, s.wrap = clamp(y, lo, hi), false
}

func (s *Screen) lineFeed() {
	s.wrap = false
	switch {
	case s.y == s.bot:
		s.scrollUpKeep(1)
	case s.y < s.rows-1:
		s.y++
	}
}

func (s *Screen) reverseIndex() {
	s.wrap = false
	switch {
	case s.y == s.top:
		s.scrollDown(1)
	case s.y > 0:
		s.y--
	}
}

func (s *Screen) blankRow() []cell {
	r := newRow(s.cols)
	if s.at.bg != 0 {
		for i := range r {
			r[i].at.bg = s.at.bg
		}
	}
	return r
}

// scrollUpKeep is scrollUp for the scrolling that a person could scroll back
// to: the lines that leave a region that starts at the top of the main screen.
func (s *Screen) scrollUpKeep(n int) {
	if s.top == 0 && s.cur == &s.main {
		s.keep(s.cur.rows[:min(n, s.bot-s.top+1)])
	}
	s.scrollUp(n)
}

func (s *Screen) scrollUp(n int) {
	n = min(n, s.bot-s.top+1)
	rows := s.cur.rows
	copy(rows[s.top:], rows[s.top+n:s.bot+1])
	for i := s.bot - n + 1; i <= s.bot; i++ {
		rows[i] = s.blankRow()
	}
}

func (s *Screen) scrollDown(n int) {
	n = min(n, s.bot-s.top+1)
	rows := s.cur.rows
	copy(rows[s.top+n:s.bot+1], rows[s.top:s.bot+1-n])
	for i := s.top; i < s.top+n; i++ {
		rows[i] = s.blankRow()
	}
}

func (s *Screen) insertLines(n int) {
	if s.y < s.top || s.y > s.bot {
		return
	}
	saveTop := s.top
	s.top = s.y
	s.scrollDown(n)
	s.top = saveTop
	s.x, s.wrap = 0, false
}

func (s *Screen) deleteLines(n int) {
	if s.y < s.top || s.y > s.bot {
		return
	}
	saveTop := s.top
	s.top = s.y
	s.scrollUp(n)
	s.top = saveTop
	s.x, s.wrap = 0, false
}

// --- Erasing and editing ----------------------------------------------------

func (s *Screen) erased() cell {
	c := blank
	c.at.bg = s.at.bg
	return c
}

func (s *Screen) clearCells(y, from, to int) { // [from, to)
	row := s.cur.rows[y]
	from, to = max(from, 0), min(to, s.cols)
	// Never leave half of a wide character behind.
	if from > 0 && from < s.cols && row[from].w == 0 {
		row[from-1] = s.erased()
	}
	if to < s.cols && to > 0 && row[to].w == 0 {
		row[to] = s.erased()
	}
	for x := from; x < to; x++ {
		row[x] = s.erased()
	}
}

func (s *Screen) eraseDisplay(mode int) {
	switch mode {
	case 0:
		s.clearCells(s.y, s.x, s.cols)
		for y := s.y + 1; y < s.rows; y++ {
			s.clearCells(y, 0, s.cols)
		}
	case 1:
		for y := 0; y < s.y; y++ {
			s.clearCells(y, 0, s.cols)
		}
		s.clearCells(s.y, 0, s.x+1)
	case 2, 3:
		for y := 0; y < s.rows; y++ {
			s.clearCells(y, 0, s.cols)
		}
		if mode == 3 {
			s.hist, s.histCells = nil, 0
		}
	}
}

func (s *Screen) eraseLine(mode int) {
	switch mode {
	case 0:
		s.clearCells(s.y, s.x, s.cols)
	case 1:
		s.clearCells(s.y, 0, s.x+1)
	case 2:
		s.clearCells(s.y, 0, s.cols)
	}
}

func (s *Screen) eraseChars(n int) { s.clearCells(s.y, s.x, s.x+n) }

func (s *Screen) insertChars(n int) {
	n = min(n, s.cols-s.x)
	row := s.cur.rows[s.y]
	s.clearCells(s.y, s.x, s.x) // splits a wide character at the cursor
	copy(row[s.x+n:], row[s.x:s.cols-n])
	for x := s.x; x < s.x+n; x++ {
		row[x] = s.erased()
	}
	s.fixWideEnd(row)
	s.wrap = false
}

func (s *Screen) deleteChars(n int) {
	n = min(n, s.cols-s.x)
	row := s.cur.rows[s.y]
	s.clearCells(s.y, s.x, s.x+n)
	copy(row[s.x:], row[s.x+n:])
	for x := s.cols - n; x < s.cols; x++ {
		row[x] = s.erased()
	}
	if s.x < s.cols && row[s.x].w == 0 {
		row[s.x] = s.erased()
	}
	s.wrap = false
}

// fixWideEnd removes a wide character that a shift cut at the end of a row.
func (s *Screen) fixWideEnd(row []cell) {
	if row[len(row)-1].w == 2 {
		row[len(row)-1] = s.erased()
	}
}

// --- Printing ---------------------------------------------------------------

// decSpecial is the DEC line-drawing set, for 0x60 to 0x7e.
var decSpecial = []rune("◆▒␉␌␍␊°±␤␋┘┐┌└┼⎺⎻─⎼⎽├┤┴┬│≤≥π≠£·")

func special(r rune) rune {
	if i := int(r) - 0x60; i >= 0 && i < len(decSpecial) {
		return decSpecial[i]
	}
	return r
}

func (s *Screen) put(r rune) {
	if r < 0x80 && ((!s.shift && s.g0) || (s.shift && s.g1)) {
		r = special(r)
	}
	w := wide.RuneWidth(r)
	if r == replacement {
		w = 1
	}
	if w == 0 {
		s.combine(r)
		return
	}
	if w > 2 {
		w = 2
	}
	s.last = r
	if s.wrap && s.autoWrap {
		s.x, s.wrap = 0, false
		s.lineFeed()
	}
	if w == 2 && s.x == s.cols-1 {
		if s.cols < 2 {
			return
		}
		if s.autoWrap {
			s.cur.rows[s.y][s.x] = s.erased()
			s.x = 0
			s.lineFeed()
		} else {
			s.x = s.cols - 2
		}
	}
	row := s.cur.rows[s.y]
	if s.insertMode {
		n := min(w, s.cols-s.x)
		copy(row[s.x+n:], row[s.x:s.cols-n])
		s.fixWideEnd(row)
	}
	// Overwriting half of a wide character blanks the other half.
	if row[s.x].w == 0 && s.x > 0 {
		row[s.x-1] = s.erased()
	}
	if row[s.x].w == 2 && s.x+1 < s.cols {
		row[s.x+1] = s.erased()
	}
	row[s.x] = cell{r: r, w: uint8(w), at: s.at}
	if w == 2 {
		if s.x+2 < s.cols && row[s.x+1].w == 2 {
			row[s.x+2] = s.erased()
		}
		row[s.x+1] = cell{w: 0, at: s.at}
	}
	s.x += w
	if s.x >= s.cols {
		s.x, s.wrap = s.cols-1, true
	}
}

// combine attaches a combining mark to the character before the cursor.
func (s *Screen) combine(r rune) {
	x := s.x
	if !s.wrap {
		x--
	}
	if x < 0 {
		return
	}
	row := s.cur.rows[s.y]
	if row[x].w == 0 && x > 0 {
		x--
	}
	if row[x].r != 0 && row[x].comb == 0 {
		row[x].comb = r
	}
}
