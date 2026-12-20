package client

import (
	"fmt"
	"testing"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

type sinkLog struct{ ev []string }

func (s *sinkLog) StreamCreate(st Stream) {
	s.ev = append(s.ev, fmt.Sprintf("create %d codec %d %dx%d at %d,%d %dx%d clip %d", st.ID, st.Codec, st.W, st.H, st.X, st.Y, st.DW, st.DH, len(st.Clip)))
}
func (s *sinkLog) StreamUpdate(st Stream) {
	s.ev = append(s.ev, fmt.Sprintf("update %d %dx%d at %d,%d %dx%d clip %d", st.ID, st.W, st.H, st.X, st.Y, st.DW, st.DH, len(st.Clip)))
}
func (s *sinkLog) StreamFrame(id, mm uint32, d []byte) {
	s.ev = append(s.ev, fmt.Sprintf("frame %d %d bytes", id, len(d)))
}
func (s *sinkLog) StreamDestroy(id uint32) { s.ev = append(s.ev, fmt.Sprintf("destroy %d", id)) }

func videoRig(t *testing.T, codecs ...uint8) (*drawRig, *sinkLog) {
	r := newDrawRig(t)
	sink := &sinkLog{}
	r.c.opt.Streams, r.c.opt.VideoCodecs = sink, codecs
	return r, sink
}

func create(id uint32, codec uint8, dest spice.Rect, clip spice.Clip) []byte {
	return spice.StreamCreate{SurfaceID: 0, ID: id, Codec: codec, StreamW: 32, StreamH: 24, SrcW: 32, SrcH: 24, Dest: dest, Clip: clip}.Encode()
}

func (s *sinkLog) last() string {
	if len(s.ev) == 0 {
		return ""
	}
	return s.ev[len(s.ev)-1]
}

func TestStreamLifecycle(t *testing.T) {
	r, s := videoRig(t, CodecVP8, CodecMJPEG)
	r.do(spice.MsgDisplayStreamCreate, create(1, CodecVP8, rect(8, 4, 40, 28), spice.Clip{}))
	r.do(spice.MsgDisplayStreamData, spice.StreamData{ID: 1, MMTime: 5, Data: []byte{1, 2, 3}}.Encode())
	r.do(spice.MsgDisplayStreamDataSized, spice.StreamData{ID: 1, Sized: true, W: 64, H: 48, Dest: rect(0, 0, 64, 48), Data: []byte{9}}.Encode())
	clip := spice.Clip{Type: spice.ClipRects, Rects: []spice.Rect{rect(0, 0, 10, 10), rect(20, 20, 30, 30)}}
	var w spice.Writer
	w.U32(1)
	w.Clip(clip)
	r.do(spice.MsgDisplayStreamClip, w.B)
	r.do(spice.MsgDisplayStreamDestroy, spice.EncodeU32(1))
	want := []string{
		"create 1 codec 2 32x24 at 8,4 32x24 clip 0", "frame 1 3 bytes",
		"update 1 64x48 at 0,0 64x48 clip 0", "frame 1 1 bytes",
		"update 1 64x48 at 0,0 64x48 clip 2", "destroy 1",
	}
	if fmt.Sprint(s.ev) != fmt.Sprint(want) {
		t.Fatalf("events:\n%q\nwant\n%q", s.ev, want)
	}
	// after its end a stream's frames are dropped
	r.do(spice.MsgDisplayStreamData, spice.StreamData{ID: 1, Data: []byte{1}}.Encode())
	if s.last() != "destroy 1" {
		t.Fatalf("a frame of a destroyed stream reached the sink: %q", s.ev)
	}
}

func TestStreamRefusals(t *testing.T) {
	cases := map[string][]byte{
		"codec not asked for": create(1, CodecH264, rect(0, 0, 10, 10), spice.Clip{}),
		"unknown codec":       create(1, 77, rect(0, 0, 10, 10), spice.Clip{}),
		"empty rectangle":     create(1, CodecVP8, rect(5, 5, 5, 9), spice.Clip{}),
		"far away":            create(1, CodecVP8, rect(1<<30, 0, 1<<30+10, 10), spice.Clip{}),
		"huge rectangle":      create(1, CodecVP8, rect(0, 0, 100000, 10), spice.Clip{}),
		"zero size":           spice.StreamCreate{ID: 1, Codec: CodecVP8, Dest: rect(0, 0, 10, 10)}.Encode(),
		"huge size":           spice.StreamCreate{ID: 1, Codec: CodecVP8, StreamW: 1 << 20, StreamH: 10, Dest: rect(0, 0, 10, 10)}.Encode(),
		"other surface":       spice.StreamCreate{SurfaceID: 9, ID: 1, Codec: CodecVP8, StreamW: 8, StreamH: 8, Dest: rect(0, 0, 10, 10)}.Encode(),
		"too many clip rects": create(1, CodecVP8, rect(0, 0, 10, 10), spice.Clip{Type: spice.ClipRects, Rects: make([]spice.Rect, maxStreamClip+1)}),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			r, s := videoRig(t, CodecVP8)
			r.do(spice.MsgDisplayStreamCreate, body)
			r.do(spice.MsgDisplayStreamData, spice.StreamData{ID: 1, Data: []byte{1}}.Encode())
			if len(s.ev) != 0 {
				t.Fatalf("a refused stream reached the sink: %q", s.ev)
			}
		})
	}
	t.Run("no sink", func(t *testing.T) {
		r := newDrawRig(t)
		r.do(spice.MsgDisplayStreamCreate, create(1, CodecMJPEG, rect(0, 0, 10, 10), spice.Clip{}))
		r.do(spice.MsgDisplayStreamData, spice.StreamData{ID: 1, Data: []byte{1}}.Encode())
	})
	t.Run("a clip of nothing hides the stream", func(t *testing.T) {
		r, s := videoRig(t, CodecVP8)
		r.do(spice.MsgDisplayStreamCreate, create(1, CodecVP8, rect(0, 0, 10, 10), spice.Clip{Type: spice.ClipRects, Rects: []spice.Rect{{}}}))
		if s.last() != "create 1 codec 2 32x24 at 0,0 10x10 clip 1" {
			t.Fatalf("%q", s.ev)
		}
	})
	t.Run("a bad frame size ends nothing but is not passed", func(t *testing.T) {
		r, s := videoRig(t, CodecVP8)
		r.do(spice.MsgDisplayStreamCreate, create(1, CodecVP8, rect(0, 0, 10, 10), spice.Clip{}))
		r.do(spice.MsgDisplayStreamDataSized, spice.StreamData{ID: 1, Sized: true, W: 0, H: 5, Dest: rect(0, 0, 10, 10), Data: []byte{1}}.Encode())
		if len(s.ev) != 1 {
			t.Fatalf("%q", s.ev)
		}
	})
	t.Run("at most maxStreams", func(t *testing.T) {
		r, s := videoRig(t, CodecVP8)
		for i := uint32(1); i <= maxStreams+3; i++ {
			r.do(spice.MsgDisplayStreamCreate, create(i, CodecVP8, rect(0, 0, 10, 10), spice.Clip{}))
		}
		if len(s.ev) != maxStreams {
			t.Fatalf("%d streams shown", len(s.ev))
		}
	})
}

func TestStreamFailedStopsTheStream(t *testing.T) {
	r, s := videoRig(t, CodecVP8, CodecMJPEG)
	r.do(spice.MsgDisplayStreamCreate, create(1, CodecVP8, rect(0, 0, 10, 10), spice.Clip{}))
	r.c.StreamFailed(1, "decoder said no")
	r.do(spice.MsgDisplayStreamData, spice.StreamData{ID: 1, Data: []byte{1}}.Encode())
	if len(s.ev) != 1 {
		t.Fatalf("frames after a failure: %q", s.ev)
	}
}

func TestVideoCaps(t *testing.T) {
	if len(videoCaps(nil)) != 0 {
		t.Fatal("caps without codecs")
	}
	got := videoCaps([]uint8{CodecVP8, CodecH264})
	want := []int{spice.DisplayCapMultiCodec, spice.DisplayCapPrefVideoCodecType, spice.DisplayCapCodecVP8, spice.DisplayCapCodecH264}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("%v", got)
	}
}
