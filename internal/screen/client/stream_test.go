package client

import (
	"context"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

var (
	keyOnce sync.Once
	theKey  *spice.ServerKey
)

func serverKey(t testing.TB) *spice.ServerKey {
	keyOnce.Do(func() {
		var err error
		if theKey, err = spice.NewServerKey(); err != nil {
			t.Fatal(err)
		}
	})
	return theKey
}

// serveRaw is the server end of one channel: a correct link, then the given
// bytes exactly as they are (this is what fuzzing the whole stream means), then
// the end of the connection. Without bytes of its own the main channel gives
// a correct start so that the other channels get opened.
func serveRaw(t testing.TB, conn net.Conn, raw map[uint8][]byte) {
	defer conn.Close()
	lm, _, err := spice.ReadLinkMess(conn)
	if err != nil {
		return
	}
	rep := spice.LinkReply{PubKey: serverKey(t).DER, CommonCaps: spice.CapWords(spice.CommonCapProtocolAuthSelection, spice.CommonCapMiniHeader)}
	if _, err := conn.Write(rep.Encode()); err != nil {
		return
	}
	var auth [4]byte
	if _, err := io.ReadFull(conn, auth[:]); err != nil {
		return
	}
	tk := make([]byte, spice.TicketBytes)
	if _, err := io.ReadFull(conn, tk); err != nil {
		return
	}
	if _, err := conn.Write(spice.EncodeU32(spice.LinkOK)); err != nil {
		return
	}
	go io.Copy(io.Discard, conn) // what the client sends isn't looked at
	stream, ok := raw[lm.ChannelType]
	if !ok && lm.ChannelType == spice.ChannelMain {
		stream = append(msg(spice.MsgMainInit, spice.MainInit{SessionID: 1, SupportedMouseModes: 3, AgentConnected: 1, AgentTokens: 10}.Encode()),
			msg(spice.MsgMainChannelsList, spice.ChannelsList{Channels: []spice.ChannelID{{Type: spice.ChannelDisplay}, {Type: spice.ChannelInputs}, {Type: spice.ChannelCursor}}}.Encode())...)
	}
	if ok || lm.ChannelType == spice.ChannelMain {
		_ = conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
		_, _ = conn.Write(stream)
	}
	// net.Pipe's Write returns once the client has read the bytes, and closing now only ends what follows
}

func msg(typ uint16, body []byte) []byte { return spice.Marshal(typ, body, 0, true) }

// runStream connects a client whose channels are served by serveRaw, and
// returns once the session has ended. The client must end, not hang.
func runStream(t testing.TB, raw map[uint8][]byte) *Client {
	c := New(Options{
		Dial: func(ctx context.Context, typ, id uint8) (io.ReadWriteCloser, error) {
			cs, ss := net.Pipe()
			go serveRaw(t, ss, raw)
			return cs, nil
		},
		TextInput: true, Clipboard: true,
	})
	if err := c.Run(context.Background()); err != nil {
		return c
	}
	select {
	case <-c.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the session did not end after its server hung up")
	}
	return c
}

func catMsgs(parts ...[]byte) []byte {
	var b []byte
	for _, p := range parts {
		b = append(b, p...)
	}
	return b
}

func streamSeeds() [][]byte {
	px := make([]byte, 16*16*4)
	return [][]byte{
		catMsgs(msg(spice.MsgMainInit, spice.MainInit{SessionID: 1, SupportedMouseModes: 3, AgentConnected: 1, AgentTokens: 10}.Encode()),
			msg(spice.MsgMainAgentData, spice.AgentMessage(spice.AgentMsgAnnounceCapabilities, spice.EncodeAgentCaps(true, spice.CapWords(spice.AgentCapMonitorsConfig, spice.AgentCapClipboardByDemand, spice.AgentCapTextInput)))),
			msg(spice.MsgMainAgentData, spice.AgentMessage(spice.AgentMsgClipboardGrab, spice.EncodeClipboardGrab(false, spice.ClipboardUTF8Text))),
			msg(spice.MsgMainAgentData, spice.AgentMessage(spice.AgentMsgClipboard, spice.EncodeClipboardData(false, spice.ClipboardUTF8Text, []byte("hi")))),
			msg(spice.MsgMainAgentData, spice.AgentMessage(spice.AgentMsgTextCursorRect, spice.EncodeCursorRect(spice.CursorRect{Enabled: true, X: 1, Y: 2, W: 3, H: 4}))),
			msg(spice.MsgMainMouseMode, spice.MouseMode{Supported: 3, Current: 2}.Encode()),
			msg(spice.MsgMainAgentToken, spice.EncodeU32(5)),
			msg(spice.MsgSetAck, spice.SetAck{Generation: 1, Window: 4}.Encode()),
			msg(spice.MsgPing, spice.Ping{ID: 1}.Encode()),
			msg(spice.MsgMainAgentDisconnected, nil)),
		catMsgs(msg(spice.MsgDisplaySurfaceCreate, spice.SurfaceCreate{SurfaceID: 0, Width: 32, Height: 32, Format: spice.SurfaceFmt32_xRGB, Flags: spice.SurfaceFlagPrimary}.Encode()),
			msg(spice.MsgDisplayDrawCopy, spice.DrawCopy{Base: spice.DrawBase{Box: rect(0, 0, 16, 16)}, SrcArea: rect(0, 0, 16, 16), Rop: spice.RopOpPut,
				Image: &spice.Image{ID: 1, Type: spice.ImageBitmap, Width: 16, Height: 16, Format: spice.BitmapFmt32Bit, BFlags: spice.BitmapTopDown, Stride: 64, Data: px}}.Encode()),
			msg(spice.MsgDisplayDrawFill, spice.DrawFill{Base: spice.DrawBase{Box: rect(0, 0, 8, 8)}, Brush: spice.Brush{Type: spice.BrushSolid, Color: 0xFF}, Rop: spice.RopOpPut}.Encode()),
			msg(spice.MsgDisplayCopyBits, spice.CopyBits{Base: spice.DrawBase{Box: rect(0, 0, 8, 8)}, Src: spice.Point{X: 4, Y: 4}}.Encode()),
			msg(spice.MsgDisplayInvalList, spice.InvalList{Resources: []spice.Resource{{Type: 1, ID: 1}}}.Encode()),
			msg(spice.MsgDisplayStreamCreate, make([]byte, 64)),
			msg(spice.MsgDisplayMonitorsConfig, spice.MonitorsConfig{MaxAllowed: 1, Heads: []spice.MonitorHead{{Width: 32, Height: 32}}}.Encode()),
			msg(spice.MsgDisplaySurfaceDestroy, spice.EncodeSurfaceDestroy(0))),
		catMsgs(msg(spice.MsgCursorInit, spice.CursorInit{Visible: 1, Cursor: spice.Cursor{Type: spice.CursorTypeAlpha, Width: 2, Height: 2, Data: make([]byte, 16)}}.Encode()),
			msg(spice.MsgCursorMove, spice.EncodeCursorMove(spice.Point16{X: 3, Y: 4})),
			msg(spice.MsgCursorHide, nil)),
		catMsgs(msg(spice.MsgInputsInit, spice.EncodeModifiers(0)), msg(spice.MsgInputsMouseMotionAck, nil), msg(spice.MsgInputsKeyModifiers, spice.EncodeModifiers(2))),
	}
}

// FuzzStream feeds arbitrary bytes, as the whole stream of one channel after
// a correct link, to a client that is connected to correct servers on its other
// channels. It must not panic, hang or use unbounded memory, and must end the session.
func FuzzStream(f *testing.F) {
	for i, s := range streamSeeds() {
		f.Add(uint8(i), s)
	}
	f.Fuzz(func(t *testing.T, which uint8, data []byte) {
		chans := []uint8{spice.ChannelMain, spice.ChannelDisplay, spice.ChannelCursor, spice.ChannelInputs}
		typ := chans[int(which)%len(chans)]
		raw := map[uint8][]byte{typ: data}
		c := runStream(t, raw)
		if w, h := c.Size(); w*h > spice.MaxSurfaceBytes {
			t.Fatalf("surface %dx%d", w, h)
		}
	})
}

// TestStreamEndsWhenTheServerHangsUp runs the seeds as a normal test, with the race detector when asked.
func TestStreamSeeds(t *testing.T) {
	for i, s := range streamSeeds() {
		c := runStream(t, map[uint8][]byte{[]uint8{spice.ChannelMain, spice.ChannelDisplay, spice.ChannelCursor, spice.ChannelInputs}[i]: s})
		select {
		case <-c.Done():
		default:
			t.Fatalf("seed %d: the session didn't end", i)
		}
	}
}

// A server that sends a lie of a size must not make the client allocate it.
func TestStreamWithALyingSize(t *testing.T) {
	huge := []byte{byte(spice.MsgDisplayDrawCopy & 0xFF), byte(spice.MsgDisplayDrawCopy >> 8), 0xFF, 0xFF, 0xFF, 0x7F}
	c := runStream(t, map[uint8][]byte{spice.ChannelDisplay: huge})
	if code, _ := Classify(c.Err()); code == CodePassword {
		t.Fatal("wrong code")
	}
}
