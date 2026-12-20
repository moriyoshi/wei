package client

import (
	"bytes"
	"io"
	"testing"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

type discard struct{ io.Reader }

func (discard) Write(p []byte) (int, error) { return len(p), nil }
func (discard) Close() error                { return nil }

func testClient(t testing.TB) (*Client, *channel) {
	c := New(Options{})
	c.display.cacheLimit = 1 << 20
	if err := c.createSurface(spice.SurfaceCreate{SurfaceID: 0, Width: 64, Height: 48, Format: spice.SurfaceFmt32_xRGB, Flags: spice.SurfaceFlagPrimary}); err != nil {
		t.Fatal(err)
	}
	ch := &channel{c: c, conn: discard{bytes.NewReader(nil)}, mini: true}
	c.mainCh, c.inputs = ch, ch
	return c, ch
}

func validDraw() []byte {
	px := make([]byte, 8*8*4)
	return spice.DrawCopy{Base: spice.DrawBase{Box: spice.Rect{Right: 8, Bottom: 8}}, SrcArea: spice.Rect{Right: 8, Bottom: 8},
		Image: &spice.Image{ID: 1, Flags: spice.ImageFlagCacheMe, Type: spice.ImageBitmap, Width: 8, Height: 8, Format: spice.BitmapFmt32Bit, BFlags: spice.BitmapTopDown, Stride: 32, Data: px}}.Encode()
}

// FuzzHandlers feeds arbitrary message bodies of every type the handlers
// know to a client. Nothing may panic, hang or allocate without bound.
func FuzzHandlers(f *testing.F) {
	f.Add(uint8(0), uint16(spice.MsgDisplayDrawCopy), validDraw())
	f.Add(uint8(0), uint16(spice.MsgDisplaySurfaceCreate), spice.SurfaceCreate{SurfaceID: 1, Width: 10, Height: 10}.Encode())
	f.Add(uint8(1), uint16(spice.MsgCursorSet), spice.CursorSet{Visible: 1, Cursor: spice.Cursor{Type: spice.CursorTypeAlpha, Width: 1, Height: 1, Data: make([]byte, 4)}}.Encode())
	f.Add(uint8(2), uint16(spice.MsgMainInit), spice.MainInit{SessionID: 1, SupportedMouseModes: 3}.Encode())
	f.Add(uint8(2), uint16(spice.MsgMainAgentData), spice.AgentMessage(spice.AgentMsgAnnounceCapabilities, spice.EncodeAgentCaps(true, []uint32{3})))
	// every kind of draw, with masks and pattern brushes
	pat := bgrx(2, 2, [3]byte{1, 2, 3})
	m := mask1("#.#.", ".#.#")
	f.Add(uint8(0), uint16(spice.MsgDisplayDrawFill), fillMsg(rect(0, 0, 4, 2), spice.Clip{}, spice.Brush{Type: spice.BrushPattern}, pat, spice.Point{X: 1}, spice.RopOpXor, 1, spice.Point{X: 1}, m))
	f.Add(uint8(0), uint16(spice.MsgDisplayDrawCopy), copyMsg(rect(0, 0, 8, 8), bgrx(4, 4, [3]byte{9, 9, 9}), rect(0, 0, 4, 4), spice.RopOpOr|spice.RopInversRes, m))
	var b msgBuilder
	b.base(rect(0, 0, 2, 2), spice.Clip{})
	b.image(pat)
	b.w.Rect(rect(0, 0, 2, 2))
	b.brush(solid([3]byte{4, 5, 6}), nil, spice.Point{})
	b.w.U8(0xCA)
	b.w.U8(1)
	b.mask(0, spice.Point{}, nil)
	f.Add(uint8(0), uint16(spice.MsgDisplayDrawRop3), b.finish())
	f.Add(uint8(2), uint16(spice.MsgMainAgentData), spice.AgentMessage(spice.AgentMsgClipboardGrab, spice.EncodeClipboardGrab(false, spice.ClipboardUTF8Text)))
	f.Add(uint8(2), uint16(spice.MsgMainAgentData), spice.AgentMessage(spice.AgentMsgTextCursorRect, spice.EncodeCursorRect(spice.CursorRect{Enabled: true, W: 5, H: 5})))
	f.Fuzz(func(t *testing.T, which uint8, typ uint16, body []byte) {
		c, ch := testClient(t)
		switch which % 3 {
		case 0:
			_ = c.handleDisplay(ch, typ, body)
			// a second message after the first must still work
			_ = c.handleDisplay(ch, spice.MsgDisplayDrawCopy, validDraw())
		case 1:
			_ = c.handleCursor(ch, typ, body)
		case 2:
			_ = c.handleMain(ch, typ, body)
			_ = c.handleInputs(ch, typ, body)
		}
		w, h := c.Size()
		if w*h > spice.MaxSurfaceBytes {
			t.Fatalf("surface %dx%d", w, h)
		}
	})
}

// TestHugeSizes checks that size fields that promise gigabytes are refused
// without allocating.
func TestHugeSizes(t *testing.T) {
	c, ch := testClient(t)
	for _, m := range []spice.SurfaceCreate{{Width: 1 << 30, Height: 1 << 30}, {Width: 16385, Height: 1}, {Width: 16384, Height: 16384}} {
		if err := c.handleDisplay(ch, spice.MsgDisplaySurfaceCreate, m.Encode()); err == nil {
			t.Errorf("surface %+v accepted", m)
		}
	}
	d := spice.DrawCopy{Base: spice.DrawBase{Box: spice.Rect{Right: 8, Bottom: 8}}, SrcArea: spice.Rect{Right: 8, Bottom: 8},
		Image: &spice.Image{ID: 1, Type: spice.ImageLZ4, Width: 16384, Height: 16384, Data: []byte{1, 8, 0, 0, 0, 1, 0}}}
	if err := c.handleDisplay(ch, spice.MsgDisplayDrawCopy, d.Encode()); err != nil {
		t.Log("lz4 bomb:", err)
	}
	// message header with a huge size is refused before any allocation
	if _, err := spice.DecodeHeader([]byte{1, 0, 0xff, 0xff, 0xff, 0xff}, true); err == nil {
		t.Error("huge header accepted")
	}
	if _, _, err := spice.ReadMessage(bytes.NewReader([]byte{1, 0, 0, 0, 0, 3, 1, 2}), true); err == nil {
		t.Error("truncated body accepted")
	}
}
