package client

import (
	"fmt"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

// Video codecs of SPICE display streams (SPICE_VIDEO_CODEC_TYPE_*).
const (
	CodecMJPEG uint8 = 1
	CodecVP8   uint8 = 2
	CodecH264  uint8 = 3
	CodecVP9   uint8 = 4
)

// Limits on what a server may ask of the viewer for a stream: the numbers come from the machine and are not trusted.
const (
	maxStreams      = 8
	maxStreamSide   = 8192     // the coded size and the size on the screen, each side
	maxStreamClip   = 256      // rectangles of a clip
	maxStreamFrame  = 16 << 20 // bytes of one frame
	maxStreamCoords = 1 << 20  // a position is within this of the origin
)

// Stream is a video stream the server has created: what the viewer needs to put its frames on the screen.
type Stream struct {
	ID    uint32
	Codec uint8
	// W and H are the size of the coded frames; X, Y, DW and DH the rectangle of the screen they are scaled into.
	W, H, X, Y, DW, DH int
	// Clip is where the picture shows, in screen coordinates: nothing of it shows outside of these rectangles (a window in
	// front of the video). Empty means the whole rectangle.
	Clip []spice.Rect
}

func (s *Stream) clip() spice.Clip {
	if s.Clip == nil {
		return spice.Clip{}
	}
	return spice.Clip{Type: spice.ClipRects, Rects: s.Clip}
}

// StreamSink receives the video streams. It is called with the client's lock held: it must be quick, must not call the client, and
// must copy what it keeps of data.
type StreamSink interface {
	StreamCreate(s Stream)
	// StreamUpdate says that a stream's rectangle, size or clip changed.
	StreamUpdate(s Stream)
	StreamFrame(id uint32, mmTime uint32, data []byte)
	StreamDestroy(id uint32)
}

// videoCaps are the capabilities for the codecs that are asked for, in the order of the preference sent to the server.
func videoCaps(codecs []uint8) (bits []int) {
	if len(codecs) == 0 {
		return nil
	}
	bits = append(bits, spice.DisplayCapMultiCodec, spice.DisplayCapPrefVideoCodecType)
	for _, c := range codecs {
		switch c {
		case CodecMJPEG:
			bits = append(bits, spice.DisplayCapCodecMJPEG)
		case CodecVP8:
			bits = append(bits, spice.DisplayCapCodecVP8)
		case CodecH264:
			bits = append(bits, spice.DisplayCapCodecH264)
		case CodecVP9:
			bits = append(bits, spice.DisplayCapCodecVP9)
		}
	}
	return bits
}

func (c *Client) videoOn() bool { return c.opt.Streams != nil && len(c.opt.VideoCodecs) > 0 }

func (c *Client) wantsCodec(codec uint8) bool {
	for _, k := range c.opt.VideoCodecs {
		if k == codec {
			return true
		}
	}
	return false
}

// streamGeometry checks the sizes and the rectangle of a stream and returns what the sink is told. The rectangle is the server's
// to choose and may reach outside of the screen (painting is clipped to it); only absurd numbers are refused.
func streamGeometry(id uint32, codec uint8, w, h uint32, dest spice.Rect, clip spice.Clip) (Stream, error) {
	s := Stream{ID: id, Codec: codec}
	if w == 0 || h == 0 || w > maxStreamSide || h > maxStreamSide {
		return s, fmt.Errorf("video stream %d has a size of %dx%d", id, w, h)
	}
	for _, v := range []int32{dest.Left, dest.Top, dest.Right, dest.Bottom} {
		if v > maxStreamCoords || v < -maxStreamCoords {
			return s, fmt.Errorf("video stream %d is placed at %d", id, v)
		}
	}
	if dest.Empty() || dest.Width() > maxStreamSide || dest.Height() > maxStreamSide {
		return s, fmt.Errorf("video stream %d has a rectangle of %dx%d", id, dest.Width(), dest.Height())
	}
	s.W, s.H = int(w), int(h)
	s.X, s.Y, s.DW, s.DH = int(dest.Left), int(dest.Top), dest.Width(), dest.Height()
	if clip.Type == spice.ClipRects {
		if len(clip.Rects) > maxStreamClip {
			return s, fmt.Errorf("video stream %d has a clip of %d rectangles", id, len(clip.Rects))
		}
		for _, r := range clip.Rects {
			for _, v := range []int32{r.Left, r.Top, r.Right, r.Bottom} {
				if v > maxStreamCoords || v < -maxStreamCoords {
					return s, fmt.Errorf("video stream %d has a clip at %d", id, v)
				}
			}
			if !r.Empty() {
				s.Clip = append(s.Clip, r)
			}
		}
		if len(s.Clip) == 0 {
			// a clip of nothing: it is all hidden (it must not become "the whole rectangle")
			s.Clip = []spice.Rect{{}}
		}
	}
	return s, nil
}

// streamMsg handles the display messages of video streams. c.mu is held. A stream that can't be used (its codec is not one that was
// asked for, numbers that make no sense, too many of them) is not shown: its frames are dropped, and the log says so once.
func (c *Client) streamMsg(typ uint16, body []byte) error {
	d := &c.display
	switch typ {
	case spice.MsgDisplayStreamCreate:
		c.Stats.Streams.Add(1)
		m, err := spice.DecodeStreamCreate(body)
		if err != nil {
			return err
		}
		if d.streams == nil {
			d.streams = map[uint32]*Stream{}
		}
		delete(d.streams, m.ID) // the same number again: a new stream
		if !c.videoOn() || !c.wantsCodec(m.Codec) {
			c.warnOnce("stream", "the server created a video stream (codec %d) that this viewer did not ask for: it is not shown", m.Codec)
			return nil
		}
		if d.primary == nil || m.SurfaceID != d.primary.id {
			c.warnOnce("streamsurface", "a video stream is for a surface that is not the screen: it is not shown")
			return nil
		}
		s, err := streamGeometry(m.ID, m.Codec, m.StreamW, m.StreamH, m.Dest, m.Clip)
		if err != nil {
			c.warnOnce("streambad", "%v: it is not shown", err)
			return nil
		}
		if len(d.streams) >= maxStreams {
			c.warnOnce("streamsmany", "more than %d video streams at once: the rest are not shown", maxStreams)
			return nil
		}
		d.streams[m.ID] = &s
		c.opt.Streams.StreamCreate(s)
	case spice.MsgDisplayStreamData, spice.MsgDisplayStreamDataSized:
		m, err := spice.DecodeStreamData(body, typ == spice.MsgDisplayStreamDataSized)
		if err != nil {
			return err
		}
		s := d.streams[m.ID]
		if s == nil {
			return nil // not shown, or already gone
		}
		if len(m.Data) == 0 || len(m.Data) > maxStreamFrame {
			return nil
		}
		if m.Sized {
			n, err := streamGeometry(m.ID, s.Codec, m.W, m.H, m.Dest, s.clip())
			if err != nil {
				c.warnOnce("streambad", "%v: its frames are not shown", err)
				return nil
			}
			if n.W != s.W || n.H != s.H || n.X != s.X || n.Y != s.Y || n.DW != s.DW || n.DH != s.DH {
				n.Clip = s.Clip
				*s = n
				c.opt.Streams.StreamUpdate(*s)
			}
		}
		c.opt.Streams.StreamFrame(m.ID, m.MMTime, m.Data)
	case spice.MsgDisplayStreamClip:
		r := spice.NewReader(body)
		id := r.U32()
		clip := r.Clip()
		if err := r.Err(); err != nil {
			return err
		}
		s := d.streams[id]
		if s == nil {
			return nil
		}
		n, err := streamGeometry(id, s.Codec, uint32(s.W), uint32(s.H), spice.Rect{Left: int32(s.X), Top: int32(s.Y), Right: int32(s.X + s.DW), Bottom: int32(s.Y + s.DH)}, clip)
		if err != nil {
			c.warnOnce("streambad", "%v: it is not shown", err)
			c.dropStream(id)
			return nil
		}
		*s = n
		c.opt.Streams.StreamUpdate(*s)
	case spice.MsgDisplayStreamDestroy:
		if len(body) < 4 {
			return spice.ErrShort
		}
		id := uint32(body[0]) | uint32(body[1])<<8 | uint32(body[2])<<16 | uint32(body[3])<<24
		c.dropStream(id)
	case spice.MsgDisplayStreamDestroyAll:
		for id := range d.streams {
			c.dropStream(id)
		}
	case spice.MsgDisplayStreamActivateReport:
		// stream reports were not asked for (no capability): nothing to answer
	}
	return nil
}

func (c *Client) dropStream(id uint32) {
	if _, ok := c.display.streams[id]; ok {
		delete(c.display.streams, id)
		c.opt.Streams.StreamDestroy(id)
	}
}

// StreamFailed is for the sink: a stream can't be decoded here. The stream is not shown from now on (its frames are dropped). The server
// can't be asked for another codec (see the capabilities), so the next stream may fail the same way.
func (c *Client) StreamFailed(id uint32, why string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.display.streams[id]
	if s == nil {
		return
	}
	delete(c.display.streams, id)
	c.logf("video stream %d (codec %d) can't be shown: %s", id, s.Codec, why)
}

// PutPixels draws w*h RGBA pixels (opaque) into the screen's picture at x, y, and counts the area as changed. It is for a stream that has
// ended: the last frame stays in the picture as the server left it. Pieces outside of the screen are cut off.
func (c *Client) PutPixels(x, y, w, h int, rgba []byte) {
	if w <= 0 || h <= 0 || w > maxStreamSide || h > maxStreamSide || len(rgba) < w*h*4 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.display.primary
	if p == nil {
		return
	}
	x0, y0, x1, y1 := max(x, 0), max(y, 0), min(x+w, int(p.w)), min(y+h, int(p.h))
	if x1 <= x0 || y1 <= y0 {
		return
	}
	for row := y0; row < y1; row++ {
		src := rgba[((row-y)*w+(x0-x))*4:]
		dst := p.pix[(row*int(p.w)+x0)*4 : (row*int(p.w)+x1)*4]
		copy(dst, src[:len(dst)])
		for i := 3; i < len(dst); i += 4 {
			dst[i] = 255
		}
	}
	c.addDamage(spice.Rect{Left: int32(x0), Top: int32(y0), Right: int32(x1), Bottom: int32(y1)})
	if c.opt.OnDamage != nil {
		c.opt.OnDamage()
	}
}
