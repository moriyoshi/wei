// Package fontdata is a small embedded bitmap font for title bars: the
// Shinonome 16 dot gothic font (public domain), 16x16 for JIS X 0208 (Japanese
// kana, symbols, Greek, Cyrillic and 6879 kanji) and 8x16 for Latin and half
// width katakana. It is the fallback for text that the guest's own fonts
// cannot draw, and it is stored compressed (see gen.go); nothing is
// decompressed until a glyph is asked for.
package fontdata

import (
	"bytes"
	"compress/flate"
	_ "embed"
	"encoding/binary"
	"io"
	"sort"
	"sync"
)

//go:embed shinonome.bin
var blob []byte

// Height is the height of every glyph in pixels, Ascent the rows above the baseline.
const (
	Height = 16
	Ascent = 14
)

type set struct {
	runes []rune
	bmp   []byte
	bpr   int // bytes per row: 1 (8 wide) or 2 (16 wide)
}

var (
	once         sync.Once
	wide, narrow set
	loadErr      error
)

func load() {
	zr := flate.NewReader(bytes.NewReader(blob))
	raw, err := io.ReadAll(io.LimitReader(zr, 4<<20))
	if err != nil {
		loadErr = err
		return
	}
	rd := bytes.NewReader(raw)
	for _, s := range []*set{&wide, &narrow} {
		s.bpr = 2
		if s == &narrow {
			s.bpr = 1
		}
		n, err := binary.ReadUvarint(rd)
		if err != nil || n > 1<<16 {
			loadErr = io.ErrUnexpectedEOF
			return
		}
		s.runes = make([]rune, n)
		prev := rune(0)
		for i := range s.runes {
			d, err := binary.ReadUvarint(rd)
			if err != nil {
				loadErr = err
				return
			}
			prev += rune(d)
			s.runes[i] = prev
		}
		s.bmp = make([]byte, int(n)*16*s.bpr)
		if _, err := io.ReadFull(rd, s.bmp); err != nil {
			loadErr = err
			return
		}
	}
}

func (s *set) find(r rune) []byte {
	i := sort.Search(len(s.runes), func(i int) bool { return s.runes[i] >= r })
	if i < len(s.runes) && s.runes[i] == r {
		n := 16 * s.bpr
		return s.bmp[i*n : (i+1)*n]
	}
	return nil
}

// Glyph returns the bitmap of r: width is 8 or 16, rows holds Height rows of
// width/8 bytes each, most significant bit on the left. ok is false when the
// font has no such character.
func Glyph(r rune) (rows []byte, width int, ok bool) {
	once.Do(load)
	if loadErr != nil {
		return nil, 0, false
	}
	if b := narrow.find(r); b != nil {
		return b, 8, true
	}
	if b := wide.find(r); b != nil {
		return b, 16, true
	}
	return nil, 0, false
}

// Count returns how many glyphs the font has (wide, narrow).
func Count() (int, int) {
	once.Do(load)
	return len(wide.runes), len(narrow.runes)
}
