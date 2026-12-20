package fontdata

import "testing"

func TestGlyphs(t *testing.T) {
	w, n := Count()
	if loadErr != nil || w < 6800 || n < 150 {
		t.Fatalf("%v %d %d", loadErr, w, n)
	}
	for _, c := range []struct {
		r     rune
		width int
	}{{'A', 8}, {'\\', 8}, {'あ', 16}, {'ア', 16}, {'日', 16}, {'語', 16}, {'ｱ', 8}, {'～', 16}, {'ж', 16}, {'α', 16}, {'鬱', 16}} {
		rows, width, ok := Glyph(c.r)
		if !ok || width != c.width || len(rows) != 16*width/8 {
			t.Errorf("%q: %v %d %d", c.r, ok, width, len(rows))
			continue
		}
		blank := true
		for _, b := range rows {
			if b != 0 {
				blank = false
			}
		}
		if blank {
			t.Errorf("%q is blank", c.r)
		}
	}
	// a space is blank but present; a character that is not in the font is absent
	if _, _, ok := Glyph(' '); !ok {
		t.Error("no space")
	}
	for _, r := range []rune{0, 0x1f600, 0xfffd, 'é'} {
		if _, _, ok := Glyph(r); ok {
			t.Errorf("%U should not be in the font", r)
		}
	}
	// the backslash is the mirror of the slash
	sl, _, _ := Glyph('/')
	bs, _, _ := Glyph('\\')
	if string(sl) == string(bs) {
		t.Error("backslash is the slash")
	}
}
