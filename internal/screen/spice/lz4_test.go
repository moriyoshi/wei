package spice

import (
	"bytes"
	"math/rand"
	"testing"
)

func TestLZ4RoundTrip(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for _, w := range []int{1, 3, 17, 64, 301} {
		h := 11
		pix := make([]byte, w*h*4)
		for i := range pix {
			if rng.Intn(3) == 0 {
				pix[i] = byte(rng.Intn(256))
			} else if i >= 8 {
				pix[i] = pix[i-8]
			}
		}
		enc := EncodeLZ4Image(pix, BitmapFmt32Bit)
		rgba, err := DecodeLZ4Image(enc, w, h)
		if err != nil {
			t.Fatal(w, err)
		}
		raw := make([]byte, 0, len(rgba))
		for i := 0; i < w*h; i++ {
			raw = append(raw, rgba[i*4+2], rgba[i*4+1], rgba[i*4], 0)
		}
		for i := 0; i < w*h; i++ {
			if !bytes.Equal(raw[i*4:i*4+3], pix[i*4:i*4+3]) {
				t.Fatalf("w=%d pixel %d differs", w, i)
			}
		}
	}
}

func FuzzDecodeLZ4Image(f *testing.F) {
	f.Add(EncodeLZ4Image(bytes.Repeat([]byte{1, 2, 3, 0}, 64), BitmapFmt32Bit), 8, 8)
	f.Fuzz(func(t *testing.T, data []byte, w, h int) {
		if w > 200 || h > 200 {
			return
		}
		_, _ = DecodeLZ4Image(data, w, h)
	})
}
