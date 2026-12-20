//go:build ignore

// gen converts the Shinonome 16 dot BDF fonts (public domain; the Debian
// package xfonts-shinonome) into shinonome.bin:
//
//	go run gen.go shnmk16.bdf shnm8x16r.bdf shinonome.bin
//
// The first font is JIS X 0208 (16x16: kana, symbols, kanji), the second is
// JIS X 0201 (8x16: Latin and half width katakana). Only glyphs whose Unicode
// value is known are kept. Format (before flate): for each of the two fonts,
// uvarint count n, n uvarint code point deltas (sorted), then n bitmaps of 32
// or 16 bytes (rows, most significant bit left).
package main

import (
	"bufio"
	"bytes"
	"compress/flate"
	"encoding/binary"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/text/encoding/japanese"
)

type glyph struct {
	r   rune
	bmp []byte
}

func readBDF(path string, rows, bytesPerRow int, conv func(enc int) []rune) []glyph {
	f, err := os.Open(path)
	if err != nil {
		panic(err)
	}
	defer f.Close()
	var out []glyph
	sc := bufio.NewScanner(f)
	var enc int
	var in bool
	var bmp []byte
	for sc.Scan() {
		l := sc.Text()
		switch {
		case strings.HasPrefix(l, "ENCODING "):
			enc, _ = strconv.Atoi(strings.Fields(l)[1])
		case l == "BITMAP":
			in, bmp = true, nil
		case l == "ENDCHAR":
			in = false
			if len(bmp) == rows*bytesPerRow {
				for _, r := range conv(enc) {
					out = append(out, glyph{r, bmp})
				}
			}
		case in:
			b, err := bytesFromHex(l)
			if err != nil || len(b) != bytesPerRow {
				bmp = nil
				in = false
				continue
			}
			bmp = append(bmp, b...)
		}
	}
	return out
}

func bytesFromHex(s string) ([]byte, error) {
	var b []byte
	for i := 0; i+2 <= len(s); i += 2 {
		v, err := strconv.ParseUint(s[i:i+2], 16, 8)
		if err != nil {
			return nil, err
		}
		b = append(b, byte(v))
	}
	return b, nil
}

func jis0208(enc int) []rune {
	if enc < 0x2121 || enc > 0x7e7e || enc&0xff < 0x21 || enc&0xff > 0x7e {
		return nil
	}
	in := []byte{0x1b, '$', 'B', byte(enc >> 8), byte(enc), 0x1b, '(', 'B'}
	out, err := japanese.ISO2022JP.NewDecoder().Bytes(in)
	if err != nil {
		return nil
	}
	rs := []rune(string(out))
	if len(rs) != 1 || rs[0] == 0xfffd {
		return nil
	}
	if rs[0] == 0x301c { // wave dash: titles use the full width tilde as well
		return []rune{0x301c, 0xff5e}
	}
	return rs
}

func jis0201(enc int) []rune {
	switch {
	case enc == 0x5c: // yen sign in JIS X 0201; the backslash is made below
		return []rune{0xa5}
	case enc == 0x7e: // overline
		return []rune{0x203e}
	case enc >= 0x20 && enc < 0x7f:
		return []rune{rune(enc)}
	case enc >= 0xa1 && enc <= 0xdf: // half width katakana U+FF61..U+FF9F
		return []rune{rune(0xff61 + enc - 0xa1)}
	}
	return nil
}

func encode(w *bytes.Buffer, gs []glyph) {
	sort.Slice(gs, func(i, j int) bool { return gs[i].r < gs[j].r })
	var u [10]byte
	n := binary.PutUvarint(u[:], uint64(len(gs)))
	w.Write(u[:n])
	prev := rune(0)
	for _, g := range gs {
		n := binary.PutUvarint(u[:], uint64(g.r-prev))
		w.Write(u[:n])
		prev = g.r
	}
	for _, g := range gs {
		w.Write(g.bmp)
	}
}

func main() {
	if len(os.Args) != 4 {
		fmt.Fprintln(os.Stderr, "usage: go run gen.go kanji.bdf latin.bdf out.bin")
		os.Exit(2)
	}
	k := readBDF(os.Args[1], 16, 2, jis0208)
	l := readBDF(os.Args[2], 16, 1, jis0201)
	// the backslash is the slash mirrored
	for _, g := range l {
		if g.r == '/' {
			m := make([]byte, 16)
			for i, b := range g.bmp {
				var r byte
				for bit := 0; bit < 8; bit++ {
					if b&(1<<bit) != 0 {
						r |= 0x80 >> bit
					}
				}
				m[i] = r
			}
			l = append(l, glyph{'\\', m})
			break
		}
	}
	var raw bytes.Buffer
	encode(&raw, k)
	encode(&raw, l)
	var comp bytes.Buffer
	zw, _ := flate.NewWriter(&comp, flate.BestCompression)
	zw.Write(raw.Bytes())
	zw.Close()
	if err := os.WriteFile(os.Args[3], comp.Bytes(), 0o644); err != nil {
		panic(err)
	}
	fmt.Printf("%d wide glyphs, %d narrow glyphs, %d bytes raw, %d bytes compressed\n", len(k), len(l), raw.Len(), comp.Len())
}
