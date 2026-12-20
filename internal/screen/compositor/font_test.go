package compositor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/image/font/gofont/goregular"
)

func inkOf(b *bitmap, x0, x1 int) (n int) {
	for y := 0; y < b.h; y++ {
		for x := x0; x < x1 && x < b.w; x++ {
			if b.a[y*b.w+x] != 0 {
				n++
			}
		}
	}
	return
}

func TestEmbeddedFontDrawsJapanese(t *testing.T) {
	c := New(Config{Width: 320, Height: 200, Fonts: []string{}}, nil)
	b := c.fonts.render("日本語 ABC", 1)
	if b.w != 3*16+8+3*8 {
		t.Fatalf("width %d", b.w)
	}
	for i := 0; i < 3; i++ {
		if inkOf(b, i*16, i*16+16) < 20 {
			t.Errorf("kanji %d is blank", i)
		}
	}
	// twice the size: twice the width and height
	b2 := c.fonts.render("日本語 ABC", 2)
	if b2.w != 2*b.w || b2.h != 2*b.h {
		t.Fatalf("scaled %dx%d from %dx%d", b2.w, b2.h, b.w, b.h)
	}
	// controls are dropped, an unknown character is a question mark of 8 dots
	u := c.fonts.render("a\x00\x1b\u200bé", 1)
	if u.w != 8+8+8 {
		t.Fatalf("width %d", u.w)
	}
	if got := c.fonts.render("", 1); got.w != 0 {
		t.Fatalf("empty text has width %d", got.w)
	}
	// a long title is bounded
	long := make([]rune, 100000)
	for i := range long {
		long[i] = '語'
	}
	if l := c.fonts.render(string(long), 1); l.w > 8192+16 {
		t.Fatalf("width %d is not bounded", l.w)
	}
}

func TestGuestFontsComeFirstAndBrokenOnesAreSkipped(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "Good.ttf")
	os.WriteFile(good, goregular.TTF, 0o644)
	trunc := filepath.Join(dir, "Truncated.ttf")
	os.WriteFile(trunc, goregular.TTF[:3000], 0o644)
	junk := filepath.Join(dir, "Junk.ttf")
	os.WriteFile(junk, []byte("this is not a font, not even close to one"), 0o644)
	empty := filepath.Join(dir, "Empty.ttf")
	os.WriteFile(empty, nil, 0o644)
	// a font whose tables are damaged inside: flip bytes through the body
	dmg := append([]byte(nil), goregular.TTF...)
	for i := 200; i < len(dmg); i += 97 {
		dmg[i] ^= 0xa5
	}
	damaged := filepath.Join(dir, "Damaged.ttf")
	os.WriteFile(damaged, dmg, 0o644)

	var logs int
	c := New(Config{Width: 320, Height: 200, Fonts: []string{junk, empty, dir, trunc, damaged, good, filepath.Join(dir, "missing.ttf")},
		Logf: func(string, ...any) { logs++ }}, nil)
	b := c.fonts.render("Hello 日本語", 1)
	if b.w == 0 || inkOf(b, 0, b.w) == 0 {
		t.Fatalf("nothing drawn: %+v", b)
	}
	// the Latin text is not the 8 dot embedded font (Go Regular is proportional)
	e := New(Config{Width: 320, Height: 200, Fonts: []string{}}, nil).fonts.render("Hello 日本語", 1)
	if b.w == e.w {
		t.Fatalf("guest font not used: both %d wide", b.w)
	}
	// the kanji were not in Go Regular and came from the embedded font
	if k := c.fonts.render("日", 1); k.w != 16 {
		t.Fatalf("kanji width %d", k.w)
	}
	if logs == 0 {
		t.Error("broken fonts were skipped silently")
	}
}

func TestNoticeShownOnlyOnEmptyDesktop(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	notice := func() int {
		w, h, px := c.Screenshot()
		n := 0
		for y := h/2 - 100; y < h/2+100; y++ {
			for x := 0; x < w; x++ {
				if px[y*w+x] != bgColor {
					n++
				}
			}
		}
		return n
	}
	if n := notice(); n != 0 {
		t.Fatalf("%d pixels differ from the background of an empty desktop without a notice", n)
	}
	c.SetNotice([]string{"デスクトップは空です", "", "Start a program with the Apps button."})
	settle(c)
	if n := notice(); n < 300 {
		t.Fatalf("notice not drawn: %d pixels", n)
	}
	// a window takes the notice away, closing it brings it back
	tc := dialClient(t, path)
	var w wire
	c.setupWire(&w)
	tc.write(w.b)
	f := openWindow(t, c, tc, idFirst, 200, 100)
	tc.roundtrip()
	var ack wire // acknowledge the first configure, then show the content: the window maps
	ack.msg(idFirst+1, 4, uint32(1))
	ack.msg(idFirst, 1, uint32(idFirst+4), 0, 0)
	ack.msg(idFirst, 2, 0, 0, 200, 100)
	ack.msg(idFirst, 6)
	tc.write(ack.b)
	tc.roundtrip()
	if _, _, n, _ := c.Counts(); n != 1 {
		t.Fatalf("%d windows", n)
	}
	c.Do(func() {
		if !c.anyMapped() {
			t.Fatal("the window did not map")
		}
	})
	_, _, px := c.Screenshot()
	text := 0
	for _, p := range px[200*800 : 400*800] { // rows the window does not reach
		if p&0xffffff == 0xffffff || p&0xffffff == 0xdde3ea {
			text++
		}
	}
	if text != 0 {
		t.Fatalf("notice still visible next to a window (%d pixels)", text)
	}
	tc.close()
	f.Close()
	settle(c)
	waitCounts(t, c)
	if n := notice(); n < 300 {
		t.Fatalf("notice did not come back: %d pixels", n)
	}
	c.SetNotice(nil)
	settle(c)
	if n := notice(); n != 0 {
		t.Fatalf("notice not removed: %d pixels", n)
	}
}

func waitCounts(t *testing.T, c *Compositor) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if _, _, w, _ := c.Counts(); w == 0 {
			return
		}
		settle(c)
	}
	t.Fatal("window did not go away")
}

func TestFontScanPicksPlainSansFontsAndFollowsNoLinks(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "")
	dir := filepath.Join(home, ".fonts", "deep", "er")
	os.MkdirAll(dir, 0o755)
	w := func(name string) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, goregular.TTF, 0o644)
		return p
	}
	good := w("DejaVuSans.ttf")
	cjk := w("NotoSansCJK-Regular.ttc")
	w("DejaVuSans-Bold.ttf")
	w("Foo-Italic.otf")
	w("notes.txt")
	w("Some-Mono.ttf")
	os.Symlink("/etc/passwd", filepath.Join(dir, "Link.ttf"))
	c := New(Config{Width: 100, Height: 100}, nil)
	var mine []string
	for _, p := range c.fonts.scan() {
		if strings.HasPrefix(p, home) {
			mine = append(mine, p)
		}
	}
	if len(mine) != 3 || mine[0] != good || mine[1] != cjk {
		t.Fatalf("scan found %q", mine)
	}
	for _, p := range mine {
		if b := filepath.Base(p); strings.Contains(b, "Bold") || strings.Contains(b, "Italic") || strings.Contains(b, "Link") || strings.HasSuffix(b, ".txt") {
			t.Errorf("%s should not be used", p)
		}
	}
}
