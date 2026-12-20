// Package vdagent is the guest's end of the SPICE agent protocol, the one
// spice-vdagent speaks over the virtio serial port "com.redhat.spice.0" that
// QEMU gives every VM of Incus. Our guest agent speaks it itself, so a machine
// needs no spice-vdagent: the console can change the screen size and share the
// clipboard (UTF-8 text only) with the browser.
//
// The layouts follow the public spice-protocol header vd_agent.h
// (BSD-3-Clause). This package has no dependency on the viewer's codec on
// purpose: the tests check the two against each other.
//
// What comes from the port is the host's, which is trusted more than a guest
// but not blindly: every size is checked before anything is allocated, a
// message that is too large is skipped without being held, and a stream that
// makes no sense ends the connection (Serve returns an error and the caller
// opens the port again).
package vdagent

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Message types (VD_AGENT_*).
const (
	MsgMouseState           = 1
	MsgMonitorsConfig       = 2
	MsgReply                = 3
	MsgClipboard            = 4
	MsgDisplayConfig        = 5
	MsgAnnounceCapabilities = 6
	MsgClipboardGrab        = 7
	MsgClipboardRequest     = 8
	MsgClipboardRelease     = 9
	MsgFileXferStart        = 10
	MsgFileXferStatus       = 11
	MsgFileXferData         = 12
	MsgClientDisconnected   = 13
	MsgMaxClipboard         = 14
	MsgAudioVolumeSync      = 15
	MsgGraphicsDeviceInfo   = 16
	// MsgResizeHint is private to this product (cap CapResizeHint): u32 width, u32 height. QEMU gives a monitors
	// config of a virtio-gpu machine to the device and never to the agent; this reaches it.
	MsgResizeHint = 0x49500005
)

// Capability bits (VD_AGENT_CAP_*).
const (
	CapMouseState              = 0
	CapMonitorsConfig          = 1
	CapReply                   = 2
	CapClipboard               = 3
	CapDisplayConfig           = 4
	CapClipboardByDemand       = 5
	CapClipboardSelection      = 6
	CapSparseMonitors          = 7
	CapGuestLineEndLF          = 8
	CapGuestLineEndCRLF        = 9
	CapMaxClipboard            = 10
	CapAudioVolumeSync         = 11
	CapMonitorsConfigPos       = 12
	CapFileXferDisabled        = 13
	CapResizeHint              = 50
	maxCapWords                = 8 // 256 capability bits are more than anyone defines
	protocolVersion            = 1
	ClipboardNone              = 0 // VD_AGENT_CLIPBOARD_NONE
	ClipboardUTF8Text          = 1 // VD_AGENT_CLIPBOARD_UTF8_TEXT
	replySuccess               = 1 // VD_AGENT_SUCCESS
	replyError                 = 2 // VD_AGENT_ERROR
	portClient                 = 1 // VDP_CLIENT_PORT: what goes to the viewer
	portServer                 = 2 // VDP_SERVER_PORT: what the SPICE server itself deals with
	chunkHeaderLen             = 8
	headerLen                  = 20
	maxChunkData               = 2048 // VD_AGENT_MAX_DATA_SIZE: what we send in one chunk
	maxChunkIn                 = 64 << 10
	MaxClipboardText           = 1 << 20
	MaxMessage                 = MaxClipboardText + 64 // the largest message that is kept
	maxSkip                    = 64 << 20              // a message that says it is longer than this makes no sense
	maxMonitors                = 16
	MinScreenDim, MaxScreenDim = 64, 16384
)

// ErrCorrupt says the stream from the port is not the protocol.
var ErrCorrupt = errors.New("vdagent: the stream is not the SPICE agent protocol")

// message is one whole message of the guest agent protocol.
type message struct {
	typ  uint32
	body []byte
}

// assembler puts the chunks of one port back into messages.
type assembler struct {
	buf  []byte
	typ  uint32
	size uint32 // of the body of the message whose header was read
	have bool   // the header was read
	skip uint32 // bytes of a message that is too large still to be dropped
}

// feed adds the data of a chunk and returns the messages it completes.
func (a *assembler) feed(p []byte) ([]message, error) {
	var out []message
	for len(p) > 0 {
		if a.skip > 0 {
			n := min(uint32(len(p)), a.skip)
			a.skip -= n
			p = p[n:]
			continue
		}
		if !a.have {
			need := headerLen - len(a.buf)
			n := min(need, len(p))
			a.buf = append(a.buf, p[:n]...)
			p = p[n:]
			if len(a.buf) < headerLen {
				break
			}
			proto := binary.LittleEndian.Uint32(a.buf[0:])
			a.typ = binary.LittleEndian.Uint32(a.buf[4:])
			a.size = binary.LittleEndian.Uint32(a.buf[16:])
			a.buf = a.buf[:0]
			if proto != protocolVersion || a.size > maxSkip {
				return out, ErrCorrupt
			}
			if a.size > MaxMessage {
				a.skip = a.size // not held: a message of this size is not one we deal with
				continue
			}
			a.have = true
		}
		need := int(a.size) - len(a.buf)
		n := min(need, len(p))
		a.buf = append(a.buf, p[:n]...)
		p = p[n:]
		if len(a.buf) == int(a.size) {
			out = append(out, message{a.typ, append([]byte(nil), a.buf...)})
			a.buf, a.have = a.buf[:0], false
		}
	}
	return out, nil
}

// readChunk reads one chunk from the port.
func readChunk(r io.Reader, hdr *[chunkHeaderLen]byte, data []byte) (port uint32, n int, err error) {
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, 0, err
	}
	port = binary.LittleEndian.Uint32(hdr[0:])
	size := binary.LittleEndian.Uint32(hdr[4:])
	if size > maxChunkIn || int(size) > len(data) {
		return 0, 0, fmt.Errorf("%w: a chunk of %d bytes", ErrCorrupt, size)
	}
	if _, err := io.ReadFull(r, data[:size]); err != nil {
		return 0, 0, err
	}
	return port, int(size), nil
}

// encode returns the chunks (each ready to be written in one piece) of a message to the viewer.
func encode(typ uint32, body []byte) [][]byte {
	msg := make([]byte, headerLen, headerLen+len(body))
	binary.LittleEndian.PutUint32(msg[0:], protocolVersion)
	binary.LittleEndian.PutUint32(msg[4:], typ)
	binary.LittleEndian.PutUint32(msg[16:], uint32(len(body)))
	msg = append(msg, body...)
	var out [][]byte
	for len(msg) > 0 {
		n := min(len(msg), maxChunkData)
		c := make([]byte, chunkHeaderLen, chunkHeaderLen+n)
		binary.LittleEndian.PutUint32(c[0:], portClient)
		binary.LittleEndian.PutUint32(c[4:], uint32(n))
		out = append(out, append(c, msg[:n]...))
		msg = msg[n:]
	}
	return out
}

func u32s(v ...uint32) []byte {
	b := make([]byte, 4*len(v))
	for i, x := range v {
		binary.LittleEndian.PutUint32(b[4*i:], x)
	}
	return b
}

func capsBody(request bool, bits ...int) []byte {
	var words [maxCapWords]uint32
	top := 0
	for _, b := range bits {
		words[b/32] |= 1 << (b % 32)
		top = max(top, b/32+1)
	}
	var r uint32
	if request {
		r = 1
	}
	return u32s(append([]uint32{r}, words[:top]...)...)
}

// parseCaps returns the request flag and the capability words.
func parseCaps(b []byte) (request bool, words []uint32, err error) {
	if len(b) < 4 {
		return false, nil, errors.New("capabilities: truncated")
	}
	request = binary.LittleEndian.Uint32(b) != 0
	for i := 4; i+4 <= len(b) && len(words) < maxCapWords; i += 4 {
		words = append(words, binary.LittleEndian.Uint32(b[i:]))
	}
	return request, words, nil
}

func hasCap(words []uint32, bit int) bool {
	return bit/32 < len(words) && words[bit/32]&(1<<(bit%32)) != 0
}

// monitorsFirst returns the size of the first monitor of a monitors config.
func monitorsFirst(b []byte) (w, h int, err error) {
	if len(b) < 8 {
		return 0, 0, errors.New("monitors config: truncated")
	}
	n := binary.LittleEndian.Uint32(b)
	if n == 0 || n > maxMonitors {
		return 0, 0, fmt.Errorf("monitors config: %d monitors", n)
	}
	if uint64(len(b)) < 8+uint64(n)*20 {
		return 0, 0, errors.New("monitors config: truncated")
	}
	hh := binary.LittleEndian.Uint32(b[8:]) // height comes before width
	ww := binary.LittleEndian.Uint32(b[12:])
	if hh < MinScreenDim || hh > MaxScreenDim || ww < MinScreenDim || ww > MaxScreenDim {
		return 0, 0, fmt.Errorf("monitors config: %dx%d is out of range", ww, hh)
	}
	return int(ww), int(hh), nil
}

// hintSize returns the size of a resize hint.
func hintSize(b []byte) (w, h int, err error) {
	if len(b) < 8 {
		return 0, 0, errors.New("resize hint: truncated")
	}
	ww, hh := binary.LittleEndian.Uint32(b), binary.LittleEndian.Uint32(b[4:])
	if ww < MinScreenDim || ww > MaxScreenDim || hh < MinScreenDim || hh > MaxScreenDim {
		return 0, 0, fmt.Errorf("resize hint: %dx%d is out of range", ww, hh)
	}
	return int(ww), int(hh), nil
}

// Button bits of a pointer state (VD_AGENT_*BUTTON_MASK).
const (
	ButtonLeft   = 1 << 1
	ButtonMiddle = 1 << 2
	ButtonRight  = 1 << 3
	ButtonUp     = 1 << 4 // the wheel, up: set for the one event of a notch
	ButtonDown   = 1 << 5
	ButtonSide   = 1 << 6
	ButtonExtra  = 1 << 7
)

const maxMouseQueue = 64

// mouseState decodes a VDAgentMouseState: x, y, buttons and, from some servers, a display number (a byte that
// is not used: there is one screen).
func mouseState(b []byte) (x, y int, buttons uint32, err error) {
	if len(b) < 12 {
		return 0, 0, 0, errors.New("mouse state: truncated")
	}
	ux, uy := binary.LittleEndian.Uint32(b), binary.LittleEndian.Uint32(b[4:])
	if ux > MaxScreenDim*2 || uy > MaxScreenDim*2 { // a size far past any screen
		return 0, 0, 0, fmt.Errorf("mouse state: %d,%d is out of range", ux, uy)
	}
	return int(ux), int(uy), binary.LittleEndian.Uint32(b[8:]), nil
}
