package scriptspice

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"
	"math/rand/v2"

	xdraw "golang.org/x/image/draw"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

// Colours of the first picture: red, green, blue and white quarters, and a
// yellow 8x8 square in the middle of the top-left quarter. Tests read pixels back.
var (
	Red    = [3]byte{255, 0, 0}
	Green  = [3]byte{0, 255, 0}
	Blue   = [3]byte{0, 0, 255}
	White  = [3]byte{255, 255, 255}
	Yellow = [3]byte{255, 255, 0}
)

// Quarters returns the colour of the quarters of a w x h first picture.
func quarter(x, y, w, h int) [3]byte {
	switch {
	case x < w/2 && y < h/2:
		return Red
	case x >= w/2 && y < h/2:
		return Green
	case x < w/2:
		return Blue
	}
	return White
}

// picture is the first picture of a w x h surface: the quarters, or the configured picture scaled to fit.
func (ss *session) picture(w, h int) []byte {
	pic := ss.s.opt.Picture
	if pic == nil {
		return initialPicture(w, h)
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), pic, pic.Bounds(), xdraw.Src, nil)
	p := make([]byte, w*h*4)
	for i := 0; i < w*h; i++ {
		p[i*4], p[i*4+1], p[i*4+2] = dst.Pix[i*4+2], dst.Pix[i*4+1], dst.Pix[i*4]
	}
	return p
}

func initialPicture(w, h int) []byte {
	p := make([]byte, w*h*4)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := quarter(x, y, w, h)
			if x >= w/4-4 && x < w/4+4 && y >= h/4-4 && y < h/4+4 {
				c = Yellow
			}
			o := (y*w + x) * 4
			p[o], p[o+1], p[o+2] = c[2], c[1], c[0] // BGRX
		}
	}
	return p
}

// bitmap makes a DRAW_COPY of pixels (BGRX, top-down, tightly packed) into box.
func (ss *session) copyMsg(box spice.Rect, bgrx []byte, lz4 bool) []byte {
	im := &spice.Image{ID: rand.Uint64(), Width: uint32(box.Width()), Height: uint32(box.Height())}
	ss.mu.Lock()
	quic := ss.quic // set by the display channel's init, which a resize of the agent's may come before
	ss.mu.Unlock()
	if quic {
		im.Type, im.Data = spice.ImageQuic, quicImage
	} else if lz4 {
		im.Type, im.Data = spice.ImageLZ4, spice.EncodeLZ4Image(bgrx, spice.BitmapFmt32Bit)
	} else {
		im.Type, im.Format, im.BFlags, im.Stride, im.Data = spice.ImageBitmap, spice.BitmapFmt32Bit, spice.BitmapTopDown, uint32(box.Width()*4), bgrx
	}
	return spice.DrawCopy{Base: spice.DrawBase{Box: box}, Image: im, SrcArea: spice.Rect{Right: int32(box.Width()), Bottom: int32(box.Height())}, Rop: spice.RopOpPut}.Encode()
}

// quicImage is what stands for a QUIC picture: the client can't decode QUIC, and the scripted server has no encoder, so
// the bytes are not a QUIC stream. A client that decodes QUIC would fail on them, and is not one this tests.
var quicImage = []byte("QUIC (not a real stream)")

func (ss *session) serveDisplay(c *conn, lz4, prefCap bool) error {
	pref := uint8(0)
	for {
		h, body, err := spice.ReadMessage(c.c, c.mini)
		if err != nil {
			return err
		}
		if h.Type == spice.MsgcDisplayPreferredCompression {
			if p, err := spice.DecodePreferredCompression(body); err == nil {
				pref = p
			}
		}
		if h.Type == spice.MsgcDisplayInit {
			break
		}
	}
	// What QEMU does: the answer to the init message is the whole picture, in the format asked for so far.
	quic := false
	if prefCap {
		switch pref {
		case spice.ImageCompressionOff, spice.ImageCompressionLz:
			lz4 = false
		case spice.ImageCompressionLz4:
		default:
			quic = true
		}
	}
	quic = quic || ss.s.opt.Quic
	what := "raw"
	switch {
	case quic:
		what = "quic"
	case lz4:
		what = "lz4"
	}
	ss.s.event("display init: compression asked for %d, picture %s", pref, what)
	ss.mu.Lock()
	ss.quic = quic
	ss.disp = c
	w, h := ss.w, ss.h
	ss.mu.Unlock()
	if err := ss.surface(c, w, h, lz4); err != nil {
		return err
	}
	for { // acks, pongs and the rest
		if _, _, err := spice.ReadMessage(c.c, c.mini); err != nil {
			return err
		}
	}
}

func (ss *session) surface(c *conn, w, h int, lz4 bool) error {
	if err := c.send(spice.MsgDisplaySurfaceCreate, spice.SurfaceCreate{SurfaceID: 0, Width: uint32(w), Height: uint32(h), Format: spice.SurfaceFmt32_xRGB, Flags: spice.SurfaceFlagPrimary}.Encode()); err != nil {
		return err
	}
	if err := c.send(spice.MsgDisplayMark, nil); err != nil {
		return err
	}
	return c.send(spice.MsgDisplayDrawCopy, ss.copyMsg(spice.Rect{Right: int32(w), Bottom: int32(h)}, ss.picture(w, h), lz4))
}

// Resize makes the guest change its display size: the surface is replaced and the first picture drawn again.
func (ss *session) Resize(w, h int) {
	ss.mu.Lock()
	ss.w, ss.h = w, h
	ss.cx, ss.cy = min(ss.cx, w-1), min(ss.cy, h-1)
	c := ss.disp
	ss.mu.Unlock()
	if c == nil {
		return
	}
	_ = c.send(spice.MsgDisplaySurfaceDestroy, spice.EncodeSurfaceDestroy(0))
	_ = ss.surface(c, w, h, false)
}

// Resize resizes the current session's screen.
func (s *Server) Resize(w, h int) {
	if ss := s.Current(); ss != nil {
		ss.Resize(w, h)
	}
}

// SendDisplay sends one display message as it is, for tests of draw operations.
func (s *Server) SendDisplay(typ uint16, body []byte) error {
	ss := s.Current()
	if ss == nil || ss.disp == nil {
		return errNoSession
	}
	return ss.disp.send(typ, body)
}

// Fill draws a solid rectangle with DRAW_FILL.
func (s *Server) Fill(r spice.Rect, rgb [3]byte) error {
	return s.SendDisplay(spice.MsgDisplayDrawFill, spice.DrawFill{Base: spice.DrawBase{Box: r},
		Brush: spice.Brush{Type: spice.BrushSolid, Color: uint32(rgb[0])<<16 | uint32(rgb[1])<<8 | uint32(rgb[2])}, Rop: spice.RopOpPut}.Encode())
}

// Paint draws r in one colour with DRAW_COPY (raw or LZ4).
func (s *Server) Paint(r spice.Rect, rgb [3]byte, lz4 bool) error {
	px := make([]byte, r.Width()*r.Height()*4)
	for i := 0; i < len(px); i += 4 {
		px[i], px[i+1], px[i+2] = rgb[2], rgb[1], rgb[0]
	}
	ss := s.Current()
	if ss == nil {
		return errNoSession
	}
	return s.SendDisplay(spice.MsgDisplayDrawCopy, ss.copyMsg(r, px, lz4))
}

// PaintJPEG draws r in one colour with DRAW_COPY of a JPEG image. bad says what is wrong with it: "" nothing, "garbage" the
// data is not a JPEG, "size" the JPEG has other dimensions than the draw, "huge" its header promises 60000 by 60000 pixels.
func (s *Server) PaintJPEG(r spice.Rect, rgb [3]byte, bad string) error {
	w, h := r.Width(), r.Height()
	if w <= 0 || h <= 0 {
		return errors.New("empty rectangle")
	}
	var data []byte
	switch bad {
	case "garbage":
		data = []byte("this is not a JPEG, it only has a size")
	case "huge":
		data = []byte{0xff, 0xd8, 0xff, 0xc0, 0, 17, 8, 0xea, 0x60, 0xea, 0x60, 3, 1, 0x22, 0, 2, 0x11, 1, 3, 0x11, 1}
	default:
		iw, ih := w, h
		if bad == "size" {
			iw, ih = w/2, h/2
		}
		img := image.NewRGBA(image.Rect(0, 0, iw, ih))
		for i := 0; i < len(img.Pix); i += 4 {
			img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = rgb[0], rgb[1], rgb[2], 255
		}
		var b bytes.Buffer
		if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 90}); err != nil {
			return err
		}
		data = b.Bytes()
	}
	return s.SendDisplay(spice.MsgDisplayDrawCopy, spice.DrawCopy{Base: spice.DrawBase{Box: r},
		Image:   &spice.Image{ID: 1 << 40, Type: spice.ImageJPEG, Width: uint32(w), Height: uint32(h), Data: data},
		SrcArea: spice.Rect{Right: int32(w), Bottom: int32(h)}, Rop: spice.RopOpPut}.Encode())
}

// GuestCopy makes the guest take the clipboard: it offers text, and sends it when the client asks.
func (s *Server) GuestCopy(text string) error {
	ss := s.Current()
	if ss == nil {
		return errNoSession
	}
	ss.mu.Lock()
	ss.guestText = text
	ss.mu.Unlock()
	return ss.sendAgent(spice.AgentMsgClipboardGrab, spice.EncodeClipboardGrab(false, spice.ClipboardUTF8Text))
}

// SetCursorRect tells the client where the guest's text cursor is.
func (s *Server) SetCursorRect(c spice.CursorRect) error {
	ss := s.Current()
	if ss == nil {
		return errNoSession
	}
	return ss.sendAgent(spice.AgentMsgTextCursorRect, spice.EncodeCursorRect(c))
}

// GuestPaste makes something in the guest paste: it asks the client for its clipboard text.
func (s *Server) GuestPaste() error {
	ss := s.Current()
	if ss == nil {
		return errNoSession
	}
	return ss.sendAgent(spice.AgentMsgClipboardRequest, spice.EncodeClipboardRequest(false, spice.ClipboardUTF8Text))
}

// SendAgent sends one guest agent message as it is.
func (s *Server) SendAgent(typ uint32, data []byte) error {
	ss := s.Current()
	if ss == nil {
		return errNoSession
	}
	return ss.sendAgent(typ, data)
}

// SetAgent makes the guest's agent appear (the client then starts it, and the server announces what it can do) or go
// away, as when a desktop session starts or ends in the guest after the connection was made.
func (s *Server) SetAgent(on bool) error {
	ss := s.Current()
	if ss == nil {
		return errNoSession
	}
	ss.mu.Lock()
	m := ss.main
	ss.mu.Unlock()
	if on {
		s.event("agent appears")
		return m.send(spice.MsgMainAgentConnectedTokens, spice.EncodeU32(64))
	}
	s.event("agent goes away")
	return m.send(spice.MsgMainAgentDisconnected, spice.EncodeU32(0))
}

// Notify sends a SPICE notify message on the main channel, as a server does to say why it is about to end
// the session, and then (when disconnect is true) a disconnecting message.
func (s *Server) Notify(text string, disconnect bool) error {
	ss := s.Current()
	if ss == nil {
		return errNoSession
	}
	ss.mu.Lock()
	m := ss.main
	ss.mu.Unlock()
	if err := m.send(spice.MsgNotify, spice.Notify{Severity: spice.NotifyWarn, Message: text}.Encode()); err != nil {
		return err
	}
	if disconnect {
		var w spice.Writer
		w.U64(0)
		w.U32(0)
		return m.send(spice.MsgDisconnecting, w.B)
	}
	return nil
}
