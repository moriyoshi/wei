// Messages: written from the public SPICE protocol documentation, structures
// compared with spice-native/src/wire/parsers.rs of github.com/hyecompany/ararat-web
// (Apache-2.0), Copyright (C) 2026 Hye Hosting LLC & Hye Ararat contributors.
package spice

import "fmt"

// Message bodies for the common, main, inputs and cursor channels. Every
// type has Encode (body bytes without header) and a Decode function; the
// decoders check all sizes and never allocate more than the input justifies.

// ---- common ----

type SetAck struct{ Generation, Window uint32 }

func (m SetAck) Encode() []byte { var w Writer; w.U32(m.Generation); w.U32(m.Window); return w.B }
func DecodeSetAck(b []byte) (SetAck, error) {
	r := NewReader(b)
	m := SetAck{r.U32(), r.U32()}
	return m, r.Err()
}

// AckSync is the client's reply to SetAck (MsgcAckSync).
func (m SetAck) EncodeAckSync() []byte { var w Writer; w.U32(m.Generation); return w.B }
func DecodeAckSync(b []byte) (uint32, error) {
	r := NewReader(b)
	g := r.U32()
	return g, r.Err()
}

type Ping struct {
	ID        uint32
	Timestamp uint64
	Data      []byte
}

func (m Ping) Encode() []byte {
	var w Writer
	w.U32(m.ID)
	w.U64(m.Timestamp)
	w.Bytes(m.Data)
	return w.B
}
func DecodePing(b []byte) (Ping, error) {
	r := NewReader(b)
	m := Ping{ID: r.U32(), Timestamp: r.U64()}
	m.Data = r.Rest()
	return m, r.Err()
}

// Pong has the same body as the first part of Ping.
func (m Ping) EncodePong() []byte { var w Writer; w.U32(m.ID); w.U64(m.Timestamp); return w.B }

type Notify struct {
	Timestamp  uint64
	Severity   uint32
	Visibility uint32
	What       uint32
	Message    string
}

func (m Notify) Encode() []byte {
	var w Writer
	w.U64(m.Timestamp)
	w.U32(m.Severity)
	w.U32(m.Visibility)
	w.U32(m.What)
	w.U32(uint32(len(m.Message)))
	w.Bytes([]byte(m.Message))
	w.U8(0)
	return w.B
}
func DecodeNotify(b []byte) (Notify, error) {
	r := NewReader(b)
	m := Notify{Timestamp: r.U64(), Severity: r.U32(), Visibility: r.U32(), What: r.U32()}
	n := r.U32()
	if n > 1<<16 {
		return m, ErrTooLarge
	}
	m.Message = string(r.Bytes(int(n)))
	return m, r.Err()
}

type Disconnecting struct {
	Timestamp uint64
	Reason    uint32
}

func (m Disconnecting) Encode() []byte { var w Writer; w.U64(m.Timestamp); w.U32(m.Reason); return w.B }
func DecodeDisconnecting(b []byte) (Disconnecting, error) {
	r := NewReader(b)
	m := Disconnecting{r.U64(), r.U32()}
	return m, r.Err()
}

type ChannelWait struct {
	Type   uint8
	ID     uint8
	Serial uint64
}
type WaitForChannels struct{ Waits []ChannelWait }

func (m WaitForChannels) Encode() []byte {
	var w Writer
	w.U8(uint8(len(m.Waits)))
	for _, c := range m.Waits {
		w.U8(c.Type)
		w.U8(c.ID)
		w.U64(c.Serial)
	}
	return w.B
}
func DecodeWaitForChannels(b []byte) (WaitForChannels, error) {
	r := NewReader(b)
	n := r.Count(uint32(r.U8()), 10)
	var m WaitForChannels
	for i := 0; i < n; i++ {
		m.Waits = append(m.Waits, ChannelWait{r.U8(), r.U8(), r.U64()})
	}
	return m, r.Err()
}

// ---- main ----

type MainInit struct {
	SessionID           uint32
	DisplayChannelsHint uint32
	SupportedMouseModes uint32
	CurrentMouseMode    uint32
	AgentConnected      uint32
	AgentTokens         uint32
	MultiMediaTime      uint32
	RAMHint             uint32
}

func (m MainInit) Encode() []byte {
	var w Writer
	for _, v := range []uint32{m.SessionID, m.DisplayChannelsHint, m.SupportedMouseModes, m.CurrentMouseMode, m.AgentConnected, m.AgentTokens, m.MultiMediaTime, m.RAMHint} {
		w.U32(v)
	}
	return w.B
}
func DecodeMainInit(b []byte) (MainInit, error) {
	r := NewReader(b)
	m := MainInit{r.U32(), r.U32(), r.U32(), r.U32(), r.U32(), r.U32(), r.U32(), r.U32()}
	return m, r.Err()
}

type ChannelID struct{ Type, ID uint8 }
type ChannelsList struct{ Channels []ChannelID }

func (m ChannelsList) Encode() []byte {
	var w Writer
	w.U32(uint32(len(m.Channels)))
	for _, c := range m.Channels {
		w.U8(c.Type)
		w.U8(c.ID)
	}
	return w.B
}
func DecodeChannelsList(b []byte) (ChannelsList, error) {
	r := NewReader(b)
	n := r.Count(r.U32(), 2)
	var m ChannelsList
	for i := 0; i < n; i++ {
		m.Channels = append(m.Channels, ChannelID{r.U8(), r.U8()})
	}
	return m, r.Err()
}

type MouseMode struct{ Supported, Current uint16 }

func (m MouseMode) Encode() []byte { var w Writer; w.U16(m.Supported); w.U16(m.Current); return w.B }
func DecodeMouseMode(b []byte) (MouseMode, error) {
	r := NewReader(b)
	m := MouseMode{r.U16(), r.U16()}
	return m, r.Err()
}

// MouseModeRequest is the client message (MsgcMainMouseModeRequest).
func EncodeMouseModeRequest(mode uint16) []byte { var w Writer; w.U16(mode); return w.B }
func DecodeMouseModeRequest(b []byte) (uint16, error) {
	r := NewReader(b)
	m := r.U16()
	return m, r.Err()
}

// EncodeU32 is the body of one-u32 messages (multimedia time, agent token,
// agent start, agent connected tokens).
func EncodeU32(v uint32) []byte { var w Writer; w.U32(v); return w.B }
func DecodeU32(b []byte) (uint32, error) {
	r := NewReader(b)
	v := r.U32()
	return v, r.Err()
}

// ---- inputs ----

func EncodeKey(code uint32) []byte       { return EncodeU32(code) } // KeyDown / KeyUp
func DecodeKey(b []byte) (uint32, error) { return DecodeU32(b) }

func EncodeModifiers(m uint16) []byte { var w Writer; w.U16(m); return w.B }
func DecodeModifiers(b []byte) (uint16, error) {
	r := NewReader(b)
	v := r.U16()
	return v, r.Err()
}

type MouseMotion struct {
	DX, DY  int32
	Buttons uint16
}

func (m MouseMotion) Encode() []byte {
	var w Writer
	w.I32(m.DX)
	w.I32(m.DY)
	w.U16(m.Buttons)
	return w.B
}
func DecodeMouseMotion(b []byte) (MouseMotion, error) {
	r := NewReader(b)
	m := MouseMotion{r.I32(), r.I32(), r.U16()}
	return m, r.Err()
}

type MousePosition struct {
	X, Y    uint32
	Buttons uint16
	Display uint8
}

func (m MousePosition) Encode() []byte {
	var w Writer
	w.U32(m.X)
	w.U32(m.Y)
	w.U16(m.Buttons)
	w.U8(m.Display)
	return w.B
}
func DecodeMousePosition(b []byte) (MousePosition, error) {
	r := NewReader(b)
	m := MousePosition{r.U32(), r.U32(), r.U16(), r.U8()}
	return m, r.Err()
}

type MouseButton struct {
	Button  uint8
	Buttons uint16
}

func (m MouseButton) Encode() []byte { var w Writer; w.U8(m.Button); w.U16(m.Buttons); return w.B }
func DecodeMouseButton(b []byte) (MouseButton, error) {
	r := NewReader(b)
	m := MouseButton{r.U8(), r.U16()}
	return m, r.Err()
}

// ---- cursor ----

// Cursor is a cursor shape as sent in Init and Set.
type Cursor struct {
	Flags  uint16
	Unique uint64
	Type   uint8
	Width  uint16
	Height uint16
	HotX   uint16
	HotY   uint16
	Data   []byte // pixel data (not present if CursorFlagNone or FromCache)
}

// MaxCursorDim bounds cursor width and height.
const MaxCursorDim = 512

func (r *Reader) cursor() Cursor {
	c := Cursor{Flags: r.U16()}
	if c.Flags&CursorFlagNone != 0 {
		return c
	}
	c.Unique = r.U64()
	if c.Flags&CursorFlagFromCache != 0 {
		return c
	}
	c.Type = r.U8()
	c.Width, c.Height, c.HotX, c.HotY = r.U16(), r.U16(), r.U16(), r.U16()
	if c.Width > MaxCursorDim || c.Height > MaxCursorDim {
		r.Fail(ErrTooLarge)
		return c
	}
	c.Data = r.Rest()
	return c
}

func (w *Writer) cursor(c Cursor) {
	w.U16(c.Flags)
	if c.Flags&CursorFlagNone != 0 {
		return
	}
	w.U64(c.Unique)
	if c.Flags&CursorFlagFromCache != 0 {
		return
	}
	w.U8(c.Type)
	w.U16(c.Width)
	w.U16(c.Height)
	w.U16(c.HotX)
	w.U16(c.HotY)
	w.Bytes(c.Data)
}

type CursorInit struct {
	Position       Point16
	TrailLength    uint16
	TrailFrequency uint16
	Visible        uint8
	Cursor         Cursor
}

func (m CursorInit) Encode() []byte {
	var w Writer
	w.Point16(m.Position)
	w.U16(m.TrailLength)
	w.U16(m.TrailFrequency)
	w.U8(m.Visible)
	w.cursor(m.Cursor)
	return w.B
}
func DecodeCursorInit(b []byte) (CursorInit, error) {
	r := NewReader(b)
	m := CursorInit{Position: r.Point16(), TrailLength: r.U16(), TrailFrequency: r.U16(), Visible: r.U8()}
	m.Cursor = r.cursor()
	return m, r.Err()
}

type CursorSet struct {
	Position Point16
	Visible  uint8
	Cursor   Cursor
}

func (m CursorSet) Encode() []byte {
	var w Writer
	w.Point16(m.Position)
	w.U8(m.Visible)
	w.cursor(m.Cursor)
	return w.B
}
func DecodeCursorSet(b []byte) (CursorSet, error) {
	r := NewReader(b)
	m := CursorSet{Position: r.Point16(), Visible: r.U8()}
	m.Cursor = r.cursor()
	return m, r.Err()
}

func EncodeCursorMove(p Point16) []byte { var w Writer; w.Point16(p); return w.B }
func DecodeCursorMove(b []byte) (Point16, error) {
	r := NewReader(b)
	p := r.Point16()
	return p, r.Err()
}

func EncodeU64(v uint64) []byte { var w Writer; w.U64(v); return w.B } // CursorInvalOne
func DecodeU64(b []byte) (uint64, error) {
	r := NewReader(b)
	v := r.U64()
	return v, r.Err()
}

// CursorRGBA converts decoded cursor data to non-premultiplied RGBA bytes
// (Width*Height*4). Alpha and monochrome cursors are supported.
func (c Cursor) RGBA() ([]byte, error) {
	w, h := int(c.Width), int(c.Height)
	if w == 0 || h == 0 {
		return nil, nil
	}
	switch c.Type {
	case CursorTypeAlpha:
		if len(c.Data) < w*h*4 {
			return nil, ErrShort
		}
		out := make([]byte, w*h*4)
		for i := 0; i < w*h; i++ {
			b, g, r, a := c.Data[i*4], c.Data[i*4+1], c.Data[i*4+2], c.Data[i*4+3]
			out[i*4], out[i*4+1], out[i*4+2], out[i*4+3] = r, g, b, a
		}
		return out, nil
	case CursorTypeMono:
		stride := (w + 7) / 8
		if len(c.Data) < 2*stride*h {
			return nil, ErrShort
		}
		and, xor := c.Data[:stride*h], c.Data[stride*h:2*stride*h]
		out := make([]byte, w*h*4)
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				a := and[y*stride+x/8]>>(7-x%8)&1 != 0
				xo := xor[y*stride+x/8]>>(7-x%8)&1 != 0
				o := (y*w + x) * 4
				switch {
				case a && !xo: // transparent
				case !a && xo:
					out[o], out[o+1], out[o+2], out[o+3] = 255, 255, 255, 255
				case !a && !xo:
					out[o+3] = 255
				default: // invert: show as white outline
					out[o], out[o+1], out[o+2], out[o+3] = 128, 128, 128, 255
				}
			}
		}
		return out, nil
	}
	return nil, fmt.Errorf("spice: unsupported cursor type %d", c.Type)
}

// ---- client side channel setup messages ----

// DisplayInit is MsgcDisplayInit.
type DisplayInit struct {
	PixmapCacheID       uint8
	PixmapCacheSize     int64 // in pixels
	GlzDictionaryID     uint8
	GlzDictionaryWindow int32
}

func (m DisplayInit) Encode() []byte {
	var w Writer
	w.U8(m.PixmapCacheID)
	w.U64(uint64(m.PixmapCacheSize))
	w.U8(m.GlzDictionaryID)
	w.I32(m.GlzDictionaryWindow)
	return w.B
}
func DecodeDisplayInit(b []byte) (DisplayInit, error) {
	r := NewReader(b)
	m := DisplayInit{PixmapCacheID: r.U8(), PixmapCacheSize: int64(r.U64()), GlzDictionaryID: r.U8(), GlzDictionaryWindow: r.I32()}
	return m, r.Err()
}

func EncodePreferredCompression(c uint8) []byte { return []byte{c} }
func DecodePreferredCompression(b []byte) (uint8, error) {
	if len(b) < 1 {
		return 0, ErrShort
	}
	return b[0], nil
}

// EncodePicture is MsgcDisplayPicture.
func EncodePicture(mode, flags uint8) []byte { return []byte{mode, flags} }

// DecodePicture reads MsgcDisplayPicture; a mode it does not know is an error.
func DecodePicture(b []byte) (mode, flags uint8, err error) {
	if len(b) < 2 {
		return 0, 0, ErrShort
	}
	if b[0] > PictureFast {
		return 0, 0, fmt.Errorf("spice: picture mode %d is not known", b[0])
	}
	return b[0], b[1], nil
}

// ---- VD agent (inside main channel AGENT_DATA) ----

// AgentHeader is the VDAgentMessage header; Data follows (Size bytes).
type AgentHeader struct {
	Protocol uint32
	Type     uint32
	Opaque   uint64
	Size     uint32
}

const AgentHeaderLen = 20

func (h AgentHeader) Encode() []byte {
	var w Writer
	w.U32(h.Protocol)
	w.U32(h.Type)
	w.U64(h.Opaque)
	w.U32(h.Size)
	return w.B
}

func DecodeAgentHeader(b []byte) (AgentHeader, error) {
	r := NewReader(b)
	h := AgentHeader{r.U32(), r.U32(), r.U64(), r.U32()}
	return h, r.Err()
}

// AgentMonitorsFlagUsePos says the monitors config carries positions (VD_AGENT_CONFIG_MONITORS_FLAG_USE_POS).
const AgentMonitorsFlagUsePos uint32 = 1

// MaxAgentMessage bounds a reassembled agent message. A clipboard message of the largest text
// (MaxClipboardText) is that text plus the data type and, with the selection capability, the selection:
// 1 MiB + 8 bytes, so the limit leaves room for it.
const MaxAgentMessage = MaxClipboardText + 64

// AgentMessage returns header+data for one agent message.
func AgentMessage(typ uint32, data []byte) []byte {
	h := AgentHeader{Protocol: AgentProtocol, Type: typ, Size: uint32(len(data))}
	return append(h.Encode(), data...)
}

type AgentMonitor struct {
	Height, Width, Depth uint32
	X, Y                 int32
}

// EncodeAgentMonitorsConfig is the body of AgentMsgMonitorsConfig.
func EncodeAgentMonitorsConfig(flags uint32, mons []AgentMonitor) []byte {
	var w Writer
	w.U32(uint32(len(mons)))
	w.U32(flags)
	for _, m := range mons {
		w.U32(m.Height)
		w.U32(m.Width)
		w.U32(m.Depth)
		w.I32(m.X)
		w.I32(m.Y)
	}
	return w.B
}

func DecodeAgentMonitorsConfig(b []byte) (flags uint32, mons []AgentMonitor, err error) {
	r := NewReader(b)
	n := r.Count(r.U32(), 20)
	flags = r.U32()
	for i := 0; i < n; i++ {
		mons = append(mons, AgentMonitor{r.U32(), r.U32(), r.U32(), r.I32(), r.I32()})
	}
	return flags, mons, r.Err()
}

// EncodeAgentCaps is the body of AgentMsgAnnounceCapabilities.
func EncodeAgentCaps(request bool, caps []uint32) []byte {
	var w Writer
	if request {
		w.U32(1)
	} else {
		w.U32(0)
	}
	for _, c := range caps {
		w.U32(c)
	}
	return w.B
}

func DecodeAgentCaps(b []byte) (request bool, caps []uint32, err error) {
	r := NewReader(b)
	request = r.U32() != 0
	for r.Remaining() >= 4 && len(caps) < MaxCaps {
		caps = append(caps, r.U32())
	}
	return request, caps, r.Err()
}
