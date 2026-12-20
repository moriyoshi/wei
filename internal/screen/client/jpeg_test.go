package client

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/jpeg"
	"math"
	"math/rand"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

// photoImage is a photograph-like picture: smooth structure, grain, many colours.
func photoImage(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	rng := rand.New(rand.NewSource(3))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			fx, fy := float64(x), float64(y)
			n := float64(rng.Intn(9) - 4)
			o := (y*w + x) * 4
			img.Pix[o] = clamp(128 + 70*math.Sin(fx/23) + 40*math.Sin((fx+fy)/13) + n)
			img.Pix[o+1] = clamp(128 + 60*math.Sin(fy/31) + 40*math.Sin(fx/17+fy/29) + n)
			img.Pix[o+2] = clamp(128 + 50*math.Sin((fx-fy)/19) + 40*math.Cos(fy/11) + n)
			img.Pix[o+3] = 255
		}
	}
	return img
}

func clamp(v float64) uint8 { return uint8(math.Max(0, math.Min(255, v))) }

func jpegOf(t testing.TB, img image.Image, q int) []byte {
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: q}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func psnr(a, b []byte) float64 {
	var se float64
	n := 0
	for i := 0; i+3 < len(a); i += 4 {
		for k := 0; k < 3; k++ {
			d := float64(a[i+k]) - float64(b[i+k])
			se += d * d
			n++
		}
	}
	if se == 0 {
		return 99
	}
	return 10 * math.Log10(255*255/(se/float64(n)))
}

func jpegDraw(box spice.Rect, w, h int, data []byte) []byte {
	return spice.DrawCopy{Base: spice.DrawBase{Box: box}, SrcArea: spice.Rect{Right: int32(w), Bottom: int32(h)},
		Image: &spice.Image{ID: 5, Type: spice.ImageJPEG, Width: uint32(w), Height: uint32(h), Data: data}, Rop: spice.RopOpPut}.Encode()
}

func TestJPEGDrawLandsInTheFramebuffer(t *testing.T) {
	c, ch := testClient(t)
	src := photoImage(48, 32)
	if err := c.handleDisplay(ch, spice.MsgDisplayDrawCopy, jpegDraw(rect(8, 8, 56, 40), 48, 32, jpegOf(t, src, 80))); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 48*32*4)
	c.CopyRect(got, 8, 8, 48, 32)
	if p := psnr(src.Pix, got); p < 30 {
		t.Fatalf("PSNR %.1f dB", p)
	}
	if c.Stats.JPEGDrops.Load() != 0 || c.Stats.BytesJPEG.Load() == 0 {
		t.Fatalf("stats: drops %d, bytes %d", c.Stats.JPEGDrops.Load(), c.Stats.BytesJPEG.Load())
	}
}

// recConn records what the client sends.
type recConn struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (r *recConn) Read([]byte) (int, error) { select {} }
func (r *recConn) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.Write(p)
}
func (r *recConn) Close() error { return nil }
func (r *recConn) bytes() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]byte(nil), r.buf.Bytes()...)
}

func TestJPEGThatCannotBeDecodedDropsOnlyThatDrawAndAsksForTheWholePicture(t *testing.T) {
	c, ch := testClient(t)
	rec := &recConn{}
	ch.conn = rec
	c.dispCh = ch
	good := photoImage(16, 16)
	for _, tc := range []struct {
		name string
		body []byte
	}{
		{"garbage", jpegDraw(rect(0, 0, 16, 16), 16, 16, []byte("not a jpeg at all, no"))},
		{"wrong size", jpegDraw(rect(0, 0, 16, 16), 16, 16, jpegOf(t, photoImage(32, 32), 70))},
		{"truncated", jpegDraw(rect(0, 0, 16, 16), 16, 16, jpegOf(t, good, 70)[:200])},
		{"bigger than the surface", jpegDraw(rect(0, 0, 16, 16), 128, 128, jpegOf(t, photoImage(128, 128), 70))},
	} {
		c.lastResync = time.Time{}
		before := rec.bytes()
		drops := c.Stats.JPEGDrops.Load()
		if err := c.handleDisplay(ch, spice.MsgDisplayDrawCopy, tc.body); err != nil {
			t.Fatalf("%s: the session ended: %v", tc.name, err)
		}
		if c.Stats.JPEGDrops.Load() != drops+1 {
			t.Errorf("%s: not counted", tc.name)
		}
		waitUntil(t, tc.name+": no request for the whole picture", func() bool { return len(rec.bytes()) > len(before) })
		got := rec.bytes()[len(before):]
		// mini header: u16 type, u32 size, then mode and flags
		if len(got) < 8 || binary.LittleEndian.Uint16(got) != spice.MsgcDisplayPicture || got[7] != spice.PictureFlagResync {
			t.Errorf("%s: sent % x", tc.name, got)
		}
	}
	// a good one after the bad ones still draws
	if err := c.handleDisplay(ch, spice.MsgDisplayDrawCopy, jpegDraw(rect(0, 0, 16, 16), 16, 16, jpegOf(t, good, 90))); err != nil {
		t.Fatal(err)
	}
	px := make([]byte, 16*16*4)
	c.CopyRect(px, 0, 0, 16, 16)
	if psnr(good.Pix, px) < 30 {
		t.Fatal("the picture after the bad ones is wrong")
	}
	// at most one request a second
	n := len(rec.bytes())
	c.mu.Lock()
	c.requestResync()
	c.requestResync()
	c.mu.Unlock()
	time.Sleep(50 * time.Millisecond)
	if len(rec.bytes()) != n {
		t.Error("requests are not limited to one a second")
	}
}

func waitUntil(t *testing.T, what string, f func() bool) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal(what)
}

func TestJPEGHeaderPromisingAHugePictureIsRefusedBeforeDecoding(t *testing.T) {
	// SOI, SOF0 with 65535x65535, 3 components; nothing after it
	huge := []byte{0xff, 0xd8, 0xff, 0xc0, 0, 17, 8, 0xff, 0xff, 0xff, 0xff, 3, 1, 0x22, 0, 2, 0x11, 1, 3, 0x11, 1}
	out := make([]byte, 16*16*4)
	if err := jpegToRGBA(out, huge, 16, 16, 64, 48); err == nil {
		t.Fatal("accepted")
	}
	if err := jpegToRGBA(out, huge, 65535, 65535, 64, 48); err == nil {
		t.Fatal("accepted a size over the surface")
	}
	if err := jpegToRGBA(out, make([]byte, maxJPEGBytes+1), 16, 16, 64, 48); err == nil {
		t.Fatal("accepted too much data")
	}
}

func TestJPEGGrayIsDecoded(t *testing.T) {
	g := image.NewGray(image.Rect(0, 0, 20, 20))
	for i := range g.Pix {
		g.Pix[i] = uint8(i)
	}
	out := make([]byte, 20*20*4)
	if err := jpegToRGBA(out, jpegOf(t, g, 90), 20, 20, 64, 48); err != nil {
		t.Fatal(err)
	}
	if out[3] != 255 || out[0] != out[1] || out[1] != out[2] {
		t.Fatalf("gray pixel % x", out[:4])
	}
}

// lzAlpha is an LZ stream of an alpha plane stored as literals.
func lzAlpha(w, h int, alpha []byte) []byte {
	var b []byte
	be := binary.BigEndian
	hd := make([]byte, 28)
	be.PutUint32(hd[0:], 0x20205a4c)
	be.PutUint32(hd[4:], 0x00010001)
	be.PutUint32(hd[8:], 10) // XXXA
	be.PutUint32(hd[12:], uint32(w))
	be.PutUint32(hd[16:], uint32(h))
	be.PutUint32(hd[20:], uint32(w))
	be.PutUint32(hd[24:], 1) // top down
	b = append(b, hd...)
	for i := 0; i < len(alpha); i += 32 {
		n := min(32, len(alpha)-i)
		b = append(b, byte(n-1))
		b = append(b, alpha[i:i+n]...)
	}
	return b
}

func TestJPEGAlphaDecodesBothPlanes(t *testing.T) {
	src := photoImage(16, 16)
	jp := jpegOf(t, src, 90)
	alpha := make([]byte, 16*16)
	for i := range alpha {
		alpha[i] = byte(i)
	}
	lz := lzAlpha(16, 16, alpha)
	c, _ := testClient(t)
	im := &spice.Image{Type: spice.ImageJPEGAlpha, Width: 16, Height: 16, Data: append(append([]byte(nil), jp...), lz...), JPEGSize: uint32(len(jp)), AlphaSize: uint32(len(lz))}
	// through the wire format and back
	dec, err := spice.DecodeImage(im.Encode(), 0)
	if err != nil {
		t.Fatal(err)
	}
	rgba, w, h, err := c.imageRGBA(&dec)
	if err != nil || w != 16 || h != 16 {
		t.Fatalf("%v %d %d", err, w, h)
	}
	for i := range alpha {
		if rgba[i*4+3] != alpha[i] {
			t.Fatalf("alpha %d is %d, want %d", i, rgba[i*4+3], alpha[i])
		}
	}
	if psnr(src.Pix, rgba) < 30 {
		t.Fatal("colour plane differs")
	}
}

// FuzzJPEG gives arbitrary data to the JPEG decoder with the sizes of a small surface: no panic, no hang, and the
// memory stays bounded by the surface (the header is checked first).
func FuzzJPEG(f *testing.F) {
	f.Add(jpegOf(f, photoImage(16, 16), 70), uint8(16), uint8(16))
	f.Add(jpegOf(f, photoImage(40, 24), 30), uint8(40), uint8(24))
	f.Add([]byte{0xff, 0xd8, 0xff, 0xc0, 0, 17, 8, 0xff, 0xff, 0xff, 0xff, 3, 1, 0x22, 0, 2, 0x11, 1, 3, 0x11, 1}, uint8(16), uint8(16))
	f.Fuzz(func(t *testing.T, data []byte, w, h uint8) {
		if w == 0 || h == 0 {
			return
		}
		out := make([]byte, int(w)*int(h)*4)
		_ = jpegToRGBA(out, data, int(w), int(h), 64, 48)
		c, ch := testClient(t)
		if len(data) > 0 {
			_ = c.handleDisplay(ch, spice.MsgDisplayDrawCopy, jpegDraw(rect(0, 0, int(w), int(h)), int(w), int(h), data))
			im := &spice.Image{Type: spice.ImageJPEGAlpha, Width: uint32(w), Height: uint32(h), Data: data, JPEGSize: uint32(len(data) / 2), AlphaSize: uint32(len(data) - len(data)/2)}
			_ = c.handleDisplay(ch, spice.MsgDisplayDrawCopy, spice.DrawCopy{Base: spice.DrawBase{Box: rect(0, 0, int(w), int(h))}, SrcArea: rect(0, 0, int(w), int(h)), Image: im}.Encode())
		}
	})
}
