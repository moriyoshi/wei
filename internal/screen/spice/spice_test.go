package spice

import (
	"bytes"
	"reflect"
	"testing"
)

func TestLinkRoundTrip(t *testing.T) {
	m := LinkMess{ConnectionID: 7, ChannelType: ChannelDisplay, ChannelID: 1,
		CommonCaps: CapWords(CommonCapMiniHeader, CommonCapProtocolAuthSelection), ChannelCaps: CapWords(DisplayCapLZ4Compression)}
	got, raw, err := ReadLinkMess(bytes.NewReader(m.Encode()))
	if err != nil || !reflect.DeepEqual(got, m) || !bytes.Equal(raw, m.Encode()) {
		t.Fatalf("%v %+v", err, got)
	}
	k, err := NewServerKey()
	if err != nil || len(k.DER) != PubKeyBytes {
		t.Fatalf("key %v len %d", err, len(k.DER))
	}
	rep := LinkReply{PubKey: k.DER, CommonCaps: CapWords(0, 3)}
	gr, err := ReadLinkReply(bytes.NewReader(rep.Encode()))
	if err != nil || !reflect.DeepEqual(gr, rep) {
		t.Fatalf("%v %+v", err, gr)
	}
	ct, err := EncryptTicket(k.DER, "pw")
	if err != nil || len(ct) != TicketBytes {
		t.Fatal(err, len(ct))
	}
	if pw, err := k.DecryptTicket(ct); err != nil || pw != "pw" {
		t.Fatal(err, pw)
	}
}

func TestMessages(t *testing.T) {
	ci := CursorInit{Position: Point16{3, 4}, Visible: 1, Cursor: Cursor{Unique: 5, Type: CursorTypeAlpha, Width: 2, Height: 1, HotX: 1, Data: make([]byte, 8)}}
	g, err := DecodeCursorInit(ci.Encode())
	if err != nil || !reflect.DeepEqual(g, ci) {
		t.Fatalf("%v %+v", err, g)
	}
	mi := MainInit{SessionID: 9, SupportedMouseModes: 3, CurrentMouseMode: 1, AgentTokens: 10}
	if g, err := DecodeMainInit(mi.Encode()); err != nil || g != mi {
		t.Fatal(err)
	}
	px := bytes.Repeat([]byte{1, 2, 3, 0}, 6)
	dc := DrawCopy{Base: DrawBase{SurfaceID: 0, Box: Rect{0, 0, 2, 3}, Clip: Clip{Type: ClipRects, Rects: []Rect{{0, 0, 2, 3}}}},
		Image:   &Image{ID: 4, Type: ImageBitmap, Width: 3, Height: 2, Format: BitmapFmt32Bit, BFlags: BitmapTopDown, Stride: 12, Data: px},
		SrcArea: Rect{0, 0, 2, 3}, Rop: RopOpPut}
	gd, err := DecodeDrawCopy(dc.Encode())
	if err != nil || !bytes.Equal(gd.Image.Data, px) || gd.Image.Width != 3 {
		t.Fatalf("%v %+v", err, gd)
	}
	rgba, err := gd.Image.ToRGBA()
	if err != nil || rgba[0] != 3 || rgba[2] != 1 || rgba[3] != 255 {
		t.Fatal(err, rgba[:4])
	}
	mc := MonitorsConfig{MaxAllowed: 1, Heads: []MonitorHead{{Width: 10, Height: 20}}}
	if g, err := DecodeMonitorsConfig(mc.Encode()); err != nil || !reflect.DeepEqual(g, mc) {
		t.Fatal(err, g)
	}
	h := Header{Type: 5, Size: 3}
	for _, mini := range []bool{true, false} {
		g, err := DecodeHeader(AppendHeader(nil, h, mini), mini)
		if err != nil || g != h {
			t.Fatal(err, g)
		}
	}
	if KeyDownCode(0x1E) != 0x1E || KeyUpCode(0x1E) != 0x9E || KeyDownCode(ext|0x48) != 0x48E0 || KeyUpCode(ext|0x48) != 0xC8E0 {
		t.Fatal("scancodes")
	}
}

func FuzzDecoders(f *testing.F) {
	f.Add(uint8(0), []byte{})
	f.Add(uint8(1), (&CursorInit{Cursor: Cursor{Type: CursorTypeAlpha, Width: 1, Height: 1, Data: make([]byte, 4)}}).Encode())
	f.Add(uint8(2), (&DrawCopy{Image: &Image{Type: ImageBitmap, Width: 1, Height: 1, Format: BitmapFmt32Bit, Stride: 4, Data: make([]byte, 4)}}).Encode())
	f.Fuzz(func(t *testing.T, which uint8, b []byte) {
		switch which % 16 {
		case 0:
			DecodeMainInit(b)
			DecodeChannelsList(b)
			DecodeMouseMode(b)
		case 1:
			if m, err := DecodeCursorInit(b); err == nil {
				m.Cursor.RGBA()
			}
			if m, err := DecodeCursorSet(b); err == nil {
				m.Cursor.RGBA()
			}
		case 2:
			if m, err := DecodeDrawCopy(b); err == nil && m.Image != nil && m.Image.Type == ImageBitmap {
				if m.Image.Width*m.Image.Height < 1<<22 {
					m.Image.ToRGBA()
				}
			}
			DecodeDrawOpaque(b)
		case 3:
			DecodeDrawFill(b)
			DecodeCopyBits(b)
			DecodeDrawBase(b)
		case 4:
			DecodeMonitorsConfig(b)
			DecodeSurfaceCreate(b)
			DecodeInvalList(b)
			DecodeDisplayMode(b)
		case 5:
			DecodeStreamCreate(b)
			DecodeStreamData(b, true)
			DecodeStreamData(b, false)
		case 6:
			DecodeLinkMess(b)
			DecodeLinkReply(b)
			ParseLinkHeader(b)
		case 7:
			DecodeNotify(b)
			DecodeWaitForChannels(b)
			DecodePing(b)
			DecodeSetAck(b)
		case 8:
			DecodeAgentHeader(b)
			DecodeAgentMonitorsConfig(b)
			DecodeAgentCaps(b)
		case 9:
			DecodeHeader(b, true)
			DecodeHeader(b, false)
		case 11:
			DecodeLZImage(b, 8, 8)
			DecodeLZImage(b, 1, 1)
		case 10:
			DecodeMouseMotion(b)
			DecodeMousePosition(b)
			DecodeMouseButton(b)
		}
	})
}
