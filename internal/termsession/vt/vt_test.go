package vt

import (
	"math/rand"
	"strconv"
	"strings"
	"testing"
	"time"
)

func feed(s *Screen, text string) { s.Write([]byte(text)) }

func lines(s *Screen) string { return s.Text() }

func TestPlainTextAndCursor(t *testing.T) {
	s := New(20, 5)
	feed(s, "hello\r\nworld")
	if got := lines(s); got != "hello\nworld" {
		t.Fatalf("%q", got)
	}
	if r, c, v := s.Cursor(); r != 1 || c != 5 || !v {
		t.Fatalf("cursor %d,%d %v", r, c, v)
	}
}

func TestWrapAndScroll(t *testing.T) {
	s := New(5, 3)
	feed(s, "abcdefghij\r\nk\r\nl\r\nm")
	// 3 rows: after scrolling the first lines are gone.
	if got := s.Lines(); got[0] != "k" || got[1] != "l" || got[2] != "m" {
		t.Fatalf("%q", got)
	}
	s = New(5, 3)
	feed(s, "abcdefg")
	if got := s.Lines(); got[0] != "abcde" || got[1] != "fg" {
		t.Fatalf("wrap: %q", got)
	}
}

func TestWideCharactersTakeTwoCells(t *testing.T) {
	s := New(10, 3)
	feed(s, "日本語ab")
	if _, c, _ := s.Cursor(); c != 8 {
		t.Fatalf("three wide characters and two narrow ones end at column 8, not %d", c)
	}
	if got := s.Lines()[0]; got != "日本語ab" {
		t.Fatalf("%q", got)
	}
	// A wide character that doesn't fit at the end of a line goes to the next.
	s = New(5, 3)
	feed(s, "abcd日")
	if got := s.Lines(); got[0] != "abcd" || got[1] != "日" {
		t.Fatalf("%q", got)
	}
	// Overwriting half of one blanks the other half.
	s = New(10, 2)
	feed(s, "日\rx")
	if got := s.Lines()[0]; got != "x" {
		t.Fatalf("%q", got)
	}
	feed(s, "\x1b[1;2H") // second cell of the (now narrow) line
	s = New(10, 2)
	feed(s, "日本\x1b[1;2Hy")
	if got := s.Lines()[0]; got != "y本" && got != " y本" {
		t.Fatalf("%q", got)
	}
}

func TestUTF8SplitAcrossWrites(t *testing.T) {
	s := New(10, 2)
	b := []byte("あい")
	for i := range b {
		s.Write(b[i : i+1])
	}
	if got := s.Lines()[0]; got != "あい" {
		t.Fatalf("%q", got)
	}
	// Invalid bytes become U+FFFD and don't swallow what follows.
	s = New(10, 2)
	s.Write([]byte{0xe3, 0x81, 'a', 0xff, 'b'})
	if got := s.Lines()[0]; got != "�a�b" {
		t.Fatalf("%q", got)
	}
}

func TestEraseAndEditing(t *testing.T) {
	s := New(10, 3)
	feed(s, "0123456789\x1b[1;4H\x1b[K")
	if got := s.Lines()[0]; got != "012" {
		t.Fatalf("EL: %q", got)
	}
	feed(s, "\x1b[1;1H\x1b[2P")
	if got := s.Lines()[0]; got != "2" {
		t.Fatalf("DCH: %q", got)
	}
	feed(s, "\x1b[2@ab")
	if got := s.Lines()[0]; got != "ab2" {
		t.Fatalf("ICH: %q", got)
	}
	feed(s, "\x1b[2J")
	if s.Text() != "" {
		t.Fatalf("ED: %q", s.Text())
	}
}

func TestScrollRegion(t *testing.T) {
	s := New(4, 5)
	feed(s, "1\r\n2\r\n3\r\n4\r\n5\x1b[2;4r\x1b[4;1H\n")
	got := s.Lines()
	if got[0] != "1" || got[1] != "3" || got[2] != "4" || got[3] != "" || got[4] != "5" {
		t.Fatalf("%q", got)
	}
	feed(s, "\x1b[2;1H\x1bM")
	got = s.Lines()
	if got[1] != "" || got[2] != "3" {
		t.Fatalf("reverse index: %q", got)
	}
}

func TestAlternateScreen(t *testing.T) {
	s := New(10, 3)
	feed(s, "shell$ \x1b[?1049h\x1b[Hvim")
	if !s.AltScreen() || s.Text() != "vim" {
		t.Fatalf("%v %q", s.AltScreen(), s.Text())
	}
	feed(s, "\x1b[?1049l")
	if s.AltScreen() || s.Text() != "shell$" {
		t.Fatalf("%v %q", s.AltScreen(), s.Text())
	}
	if _, c, _ := s.Cursor(); c != 7 {
		t.Fatalf("the cursor comes back: %d", c)
	}
}

func TestModesAndTitle(t *testing.T) {
	s := New(10, 3)
	feed(s, "\x1b[?1h\x1b[?2004h\x1b[?25l\x1b]0;my\x01 title\x07")
	if !s.AppCursorKeys() || !s.BracketedPaste() {
		t.Fatal("modes not set")
	}
	if _, _, v := s.Cursor(); v {
		t.Fatal("cursor should be hidden")
	}
	if s.Title() != "my title" {
		t.Fatalf("control characters must not stay in a title: %q", s.Title())
	}
	feed(s, "\x1b]2;second\x1b\\\x1b[?1l\x1b[?2004l")
	if s.AppCursorKeys() || s.BracketedPaste() || s.Title() != "second" {
		t.Fatal("modes not cleared")
	}
	feed(s, "\x1b]0;"+strings.Repeat("x", 5000)+"\x07")
	if len(s.Title()) > maxTitle {
		t.Fatalf("title of %d bytes", len(s.Title()))
	}
}

func TestRepliesToQueries(t *testing.T) {
	s := New(80, 24)
	feed(s, "\x1b[5;9H\x1b[6n\x1b[c\x1b[>c\x1b[5n")
	got := string(s.Replies())
	for _, want := range []string{"\x1b[5;9R", "\x1b[?62;c", "\x1b[>0;0;0c", "\x1b[0n"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in %q", want, got)
		}
	}
	if len(s.Replies()) != 0 {
		t.Error("replies are handed out once")
	}
	// A program can't make the replies grow without bound.
	for i := 0; i < 10000; i++ {
		feed(s, "\x1b[6n")
	}
	if n := len(s.Replies()); n > maxReplies {
		t.Fatalf("%d bytes of replies", n)
	}
}

func TestLineDrawingSet(t *testing.T) {
	s := New(10, 2)
	feed(s, "\x1b(0lqk\x1b(Bx")
	if got := s.Lines()[0]; got != "┌─┐x" {
		t.Fatalf("%q", got)
	}
}

func TestSGRIsKeptForSnapshots(t *testing.T) {
	s := New(10, 3)
	feed(s, "\x1b[1;31mred\x1b[0m \x1b[38;2;1;2;3mrgb\x1b[48;5;200mbg")
	snap := string(s.Snapshot())
	for _, want := range []string{"1;38;5;1m", "38;2;1;2;3", "48;5;200"} {
		if !strings.Contains(snap, want) {
			t.Errorf("no %q in %q", want, snap)
		}
	}
	// What the snapshot says, replayed on a new screen, gives the same text.
	s2 := New(10, 3)
	s2.Write([]byte(snap))
	if s2.Text() != s.Text() {
		t.Fatalf("%q != %q", s2.Text(), s.Text())
	}
	if r, c, _ := s2.Cursor(); r != 0 || c != 9 {
		t.Fatalf("cursor %d,%d", r, c)
	}
}

func TestSnapshotOfAlternateScreenAndModes(t *testing.T) {
	s := New(12, 4)
	feed(s, "main text\x1b[?1049h\x1b[?1h\x1b[?2004h\x1b[2;3Htop")
	s2 := New(12, 4)
	s2.Write(s.Snapshot())
	if !s2.AltScreen() || !s2.AppCursorKeys() || !s2.BracketedPaste() || s2.Text() != s.Text() {
		t.Fatalf("%v %v %v %q", s2.AltScreen(), s2.AppCursorKeys(), s2.BracketedPaste(), s2.Text())
	}
}

func TestResizeKeepsWhatFits(t *testing.T) {
	s := New(10, 5)
	feed(s, "abcdefghij\r\nsecond\x1b[5;10H")
	s.Resize(5, 2)
	if got := s.Lines(); got[0] != "abcde" || got[1] != "secon" {
		t.Fatalf("%q", got)
	}
	if r, c, _ := s.Cursor(); r != 1 || c != 4 {
		t.Fatalf("%d,%d", r, c)
	}
	s.Resize(100000, 100000)
	if c, r := s.Size(); c != MaxCols || r != MaxRows {
		t.Fatalf("%d x %d", c, r)
	}
}

func TestRepeatAndHugeParameters(t *testing.T) {
	s := New(80, 24)
	feed(s, "x\x1b[99999999b")
	feed(s, "\x1b[99999999999999999999A\x1b[99999;99999H\x1b[99999999L\x1b[99999999P\x1b[99999999@")
	if r, c, _ := s.Cursor(); r >= 24 || c >= 80 {
		t.Fatalf("cursor escaped: %d,%d", r, c)
	}
}

func TestStringsAreSkipped(t *testing.T) {
	s := New(20, 2)
	feed(s, "a\x1bPq#0;2;0;0;0\x1b\\b\x1b_apc data\x07c\x1b]8;;http://x\x07d")
	if got := s.Lines()[0]; got != "abcd" {
		t.Fatalf("%q", got)
	}
	// An unterminated string doesn't eat the rest for good: CAN ends it.
	feed(s, "\x1bPnever ends\x18e")
	if got := s.Lines()[0]; got != "abcde" {
		t.Fatalf("%q", got)
	}
}

func FuzzScreen(f *testing.F) {
	for _, seed := range []string{
		"hello\r\n", "\x1b[1;31mx\x1b[0m", "\x1b[?1049h\x1b[2J\x1b[H", "日本語\x1b[3D\x1b[2P", "\x1b[999;999H\x1b[999L",
		"\x1b]0;title\x07", "\x1b(0lqk\x1b(B", "\x1b[38;2;1;2;3m\x1b[48;5;9m", "\x1bPdcs\x1b\\", "\xe3\x81", "\x1b[6n\x1b[c",
		"\x1b[2;4r\x1b[4;1H\n\n\n\x1bM\x1bM", "\x1b[5@\x1b[5P\x1b[5X\x1b[5b", "\x1b7\x1b[10;10H\x1b8", "\x1bc",
	} {
		f.Add([]byte(seed), uint8(40), uint8(10))
	}
	f.Fuzz(func(t *testing.T, data []byte, cols, rows uint8) {
		s := New(int(cols), int(rows))
		for i := 0; i < len(data); i += 7 { // odd chunk sizes split sequences
			s.Write(data[i:min(i+7, len(data))])
			if i%3 == 0 {
				s.Resize(int(cols)/2+1, int(rows)/2+1)
			}
		}
		c, r := s.Size()
		if c < 1 || r < 1 || c > MaxCols || r > MaxRows {
			t.Fatalf("size %dx%d", c, r)
		}
		y, x, _ := s.Cursor()
		if y < 0 || y >= r || x < 0 || x >= c {
			t.Fatalf("cursor %d,%d outside %dx%d", y, x, c, r)
		}
		_ = s.Text()
		_ = s.Lines()
		snap := s.Snapshot()
		// A snapshot is itself valid input, and shows the same text.
		s2 := New(c, r)
		s2.Write(snap)
		if s2.Text() != s.Text() {
			t.Fatalf("snapshot replays differently:\n%q\n%q", s.Text(), s2.Text())
		}
		if len(s.Replies()) > maxReplies {
			t.Fatal("replies too long")
		}
		if len(s.Title()) > maxTitle {
			t.Fatal("title too long")
		}
	})
}

// A program (or a machine that is hostile) can print megabytes of escape
// sequences; the emulator must take them at a rate that doesn't hold up the
// terminal's output, and with memory that doesn't grow.
func TestHostileOutputIsFastAndBounded(t *testing.T) {
	s := New(120, 32)
	rnd := rand.New(rand.NewSource(7))
	chunks := [][]byte{
		[]byte("\x1b[" + strings.Repeat("9;", 5000) + "H"),          // a parameter list that never ends
		[]byte("\x1b]0;" + strings.Repeat("t", 100000) + "\x07"),    // a huge title
		[]byte("\x1b]52;c;" + strings.Repeat("A", 100000) + "\x07"), // a huge OSC
		[]byte("\x1bP" + strings.Repeat("q", 100000) + "\x1b\\"),    // a huge DCS
		[]byte(strings.Repeat("日本語́\u200d", 20000)),                 // wide and combining
		[]byte(strings.Repeat("\x1b[6n\x1b[c\x1b[>c", 20000)),       // asks for many replies
		[]byte(strings.Repeat("\x1b[3J\x1b[2J\x1b[1;1H\x1b[?1049h\x1b[?1049l", 20000)),
		[]byte(strings.Repeat("\x1b[500;500H\x1b[10000S\x1b[10000T\x1b[1000L\x1b[1000M", 20000)),
	}
	start := time.Now()
	total := 0
	for total < 4<<20 {
		var c []byte
		if rnd.Intn(4) == 0 {
			c = make([]byte, 1+rnd.Intn(65536))
			rnd.Read(c)
		} else {
			c = chunks[rnd.Intn(len(chunks))]
		}
		s.Write(c)
		s.Replies() // the caller drains them, as the session does
		total += len(c)
	}
	if d := time.Since(start); d > 20*time.Second*raceSlowdown {
		t.Fatalf("%d MiB of hostile output took %v", total>>20, d)
	}
	if cols, rows := s.Size(); cols < 1 || cols > MaxCols || rows < 1 || rows > MaxRows {
		t.Fatalf("size %dx%d", cols, rows)
	}
	if len(s.Title()) > 4096 {
		t.Fatalf("the title grew to %d bytes", len(s.Title()))
	}
	if len(s.Text()) > 1<<20 {
		t.Fatalf("the text of the screen is %d bytes", len(s.Text()))
	}
}

func TestLinesThatScrollOffTheTopAreKept(t *testing.T) {
	s := New(20, 4)
	for i := 1; i <= 10; i++ {
		s.Write([]byte("line " + strconv.Itoa(i) + "\r\n"))
	}
	// Ten lines and a cursor on a fourth row: seven have scrolled off.
	if got := s.HistoryLen(); got != 7 {
		t.Fatalf("%d", got)
	}
	h := string(s.History())
	if !strings.HasPrefix(h, "line 1\r\nline 2\r\n") || !strings.Contains(h, "line 7\r\n") || strings.Contains(h, "line 8") {
		t.Fatalf("%q", h)
	}
	// What the terminal gets is what a person would have scrolled back to:
	// fed to a new terminal, the history comes out the same, above the same screen.
	t2 := New(20, 4)
	t2.Write(s.History())
	t2.Write(s.Snapshot())
	if t2.HistoryLen() != 7 || !equalLines(t2.Lines(), s.Lines()) {
		t.Fatalf("%d %q vs %q", t2.HistoryLen(), t2.Lines(), s.Lines())
	}
	if t2.hist[0] == nil || rowText(t2.hist[0]) != "line 1" || rowText(t2.hist[6]) != "line 7" {
		t.Fatalf("%q", rowText(t2.hist[0]))
	}
}

func equalLines(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestHistoryKeepsColoursAndIsNotMadeByWhatIsNotScrolling(t *testing.T) {
	s := New(20, 4)
	s.Write([]byte("\x1b[31mred\x1b[0m plain\r\n\r\n\r\n\r\n\r\n"))
	if !strings.Contains(string(s.History()), "\x1b[0;38;5;1mred\x1b[0m plain") {
		t.Fatalf("%q", s.History())
	}
	// The alternate screen has no scrollback: a full-screen program's lines
	// are not history.
	alt := New(20, 4)
	alt.Write([]byte("\x1b[?1049h"))
	for i := 0; i < 20; i++ {
		alt.Write([]byte("x\r\n"))
	}
	if alt.HistoryLen() != 0 {
		t.Fatal("alternate screen scrolled into the history")
	}
	// Deleting a line in place is not scrolling.
	del := New(20, 4)
	del.Write([]byte("a\r\nb\r\n\x1b[H\x1b[3M"))
	if del.HistoryLen() != 0 {
		t.Fatal("DL scrolled into the history")
	}
	// A scrolling region that doesn't start at the top keeps nothing.
	reg := New(20, 6)
	reg.Write([]byte("\x1b[3;5r\x1b[5;1H"))
	for i := 0; i < 10; i++ {
		reg.Write([]byte("y\n"))
	}
	if reg.HistoryLen() != 0 {
		t.Fatal("a region below the top scrolled into the history")
	}
	// Clear scrollback (3J) empties it.
	s.Write([]byte("\x1b[3J"))
	if s.HistoryLen() != 0 || s.History() != nil {
		t.Fatal("3J did not clear the history")
	}
}

func TestHistoryIsBounded(t *testing.T) {
	s := New(80, 24)
	for i := 0; i < 5000; i++ {
		s.Write([]byte("row " + strconv.Itoa(i) + "\r\n"))
	}
	if got := s.HistoryLen(); got != MaxHistoryRows {
		t.Fatalf("%d", got)
	}
	if !strings.HasPrefix(string(s.History()), "row "+strconv.Itoa(5001-24-MaxHistoryRows)+"\r\n") {
		t.Fatalf("the oldest lines go first: %q", s.History()[:20])
	}
	// Wide lines are bounded by what they hold, not by how many there are.
	w := New(MaxCols, 24)
	line := strings.Repeat("W", MaxCols-1)
	for i := 0; i < 3000; i++ {
		w.Write([]byte(line + "\r\n"))
	}
	if w.histCells > maxHistoryCells || w.HistoryLen() >= MaxHistoryRows {
		t.Fatalf("%d lines, %d cells", w.HistoryLen(), w.histCells)
	}
}
