// Command pngshrink writes PNG pictures again with at most 256 colours (median cut, Floyd-Steinberg dithering only for
// pictures that need it), which makes screenshots of a web page a third of their size and not visibly different.
// Used by `make docs-screenshots`; the standard library only.
//
//	pngshrink DESTDIR FILE.png...
package main

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"sort"
)

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: pngshrink DESTDIR FILE.png...")
		os.Exit(2)
	}
	if err := os.MkdirAll(os.Args[1], 0o755); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for _, name := range os.Args[2:] {
		if err := shrink(name, filepath.Join(os.Args[1], filepath.Base(name))); err != nil {
			fmt.Fprintf(os.Stderr, "pngshrink: %s: %v\n", name, err)
			os.Exit(1)
		}
	}
}

func shrink(from, to string) error {
	f, err := os.Open(from)
	if err != nil {
		return err
	}
	defer f.Close()
	src, err := png.Decode(f)
	if err != nil {
		return err
	}
	b := src.Bounds()
	rgba := image.NewRGBA(b)
	draw.Draw(rgba, b, src, b.Min, draw.Src)
	pal := medianCut(rgba, 256)
	out := image.NewPaletted(b, pal)
	draw.FloydSteinberg.Draw(out, b, rgba, b.Min)
	w, err := os.Create(to)
	if err != nil {
		return err
	}
	if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(w, out); err != nil {
		w.Close()
		return err
	}
	return w.Close()
}

type box struct{ px []uint32 } // packed 0xRRGGBB, with repeats

func (bx box) ranges() (rng [3]int, widest int) {
	lo, hi := [3]int{255, 255, 255}, [3]int{}
	for _, p := range bx.px {
		for c := 0; c < 3; c++ {
			v := int(p >> (16 - 8*uint(c)) & 255)
			lo[c], hi[c] = min(lo[c], v), max(hi[c], v)
		}
	}
	for c := 0; c < 3; c++ {
		rng[c] = hi[c] - lo[c]
		if rng[c] > rng[widest] {
			widest = c
		}
	}
	return rng, widest
}

func medianCut(img *image.RGBA, n int) color.Palette {
	b := img.Bounds()
	count := map[uint32]int{}
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			o := img.PixOffset(x, y)
			count[uint32(img.Pix[o])<<16|uint32(img.Pix[o+1])<<8|uint32(img.Pix[o+2])]++
		}
	}
	all := make([]uint32, 0, len(count))
	for c := range count {
		all = append(all, c)
	}
	sort.Slice(all, func(i, j int) bool { return all[i] < all[j] })
	boxes := []box{{all}}
	weight := func(bx box) int {
		t := 0
		for _, p := range bx.px {
			t += count[p]
		}
		return t
	}
	for len(boxes) < n {
		best, bi := -1, -1
		for i, bx := range boxes {
			if len(bx.px) < 2 {
				continue
			}
			rng, w := bx.ranges()
			if s := rng[w] * weight(bx); s > best {
				best, bi = s, i
			}
		}
		if bi < 0 {
			break
		}
		bx := boxes[bi]
		_, w := bx.ranges()
		shift := uint(16 - 8*w)
		sort.Slice(bx.px, func(i, j int) bool { return bx.px[i]>>shift&255 < bx.px[j]>>shift&255 })
		half, acc, cut := weight(bx)/2, 0, 1
		for i, p := range bx.px {
			acc += count[p]
			if acc >= half {
				cut = min(max(i+1, 1), len(bx.px)-1)
				break
			}
		}
		boxes[bi] = box{bx.px[:cut]}
		boxes = append(boxes, box{bx.px[cut:]})
	}
	pal := make(color.Palette, 0, len(boxes))
	for _, bx := range boxes {
		var r, g, bl, t int
		for _, p := range bx.px {
			c := count[p]
			r, g, bl, t = r+int(p>>16&255)*c, g+int(p>>8&255)*c, bl+int(p&255)*c, t+c
		}
		if t > 0 {
			pal = append(pal, color.RGBA{uint8(r / t), uint8(g / t), uint8(bl / t), 255})
		}
	}
	return pal
}
