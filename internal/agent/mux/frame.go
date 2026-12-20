// Package mux carries many byte streams over one pipe: the stdin and stdout
// of a single `incus exec` of `wei-agent mux`.
//
// Why it exists: on a Windows guest the Incus agent's virtio socket can stop
// accepting connections after some new connections (a lost wake-up in the
// virtio-win socket driver), and every `incus exec` is a new connection. One
// long exec carrying all our traffic keeps the number of new connections at
// one per boot. See docs/windows.md and JOURNAL.md (2026-12-17).
//
// The peer on the guest's side is untrusted: every length, count and
// credit the guest sends is bounded and a violation ends the session.
//
// Wire format (little endian), one frame after the other:
//
//	type   uint8   bit 7 set: "critical" (a receiver that doesn't know the type closes the session;
//	               without the bit an unknown type is skipped)
//	stream uint32  0 for session-level frames
//	length uint32  payload bytes, at most MaxFrame (64 KiB is the hard limit of every receiver)
//	payload
//
// Frame types: hello (JSON, once each way, the client first), open (payload:
// the target's name), data, fin (the sender sends no more; the other
// direction goes on), reset (abort; payload: a short reason), credit (uint32:
// the receiver has room for that many more bytes), ping and pong (8 bytes,
// echoed), goodbye (uint16 reason, then text).
package mux

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Limits and defaults.
const (
	ProtoVersion = 1

	headerLen = 9
	// HardMaxFrame is the largest payload any receiver accepts.
	HardMaxFrame = 64 << 10
	// DefaultMaxFrame is what a sender uses: a typed key never waits for
	// more than one frame of someone else's bulk transfer.
	DefaultMaxFrame = 32 << 10
	// MinMaxFrame is the smallest frame size a hello may ask for: below it
	// the headers cost more than the data.
	MinMaxFrame = 512
	// maxClientStreamID is where the client ends its session instead of
	// letting the 32-bit ids wrap.
	maxClientStreamID = 1 << 31
	// maxCtrlQueue bounds the control frames waiting for the writer.
	maxCtrlQueue = 1024
	// DefaultWindow is the bytes a receiver buffers per stream.
	DefaultWindow     = 256 << 10
	DefaultMaxStreams = 32
	maxHello          = 4 << 10
	maxTargetLen      = 64
	maxReasonLen      = 256

	criticalBit = 0x80
)

type frameType uint8

const (
	tHello   frameType = 1
	tOpen    frameType = 2
	tData    frameType = 3
	tFin     frameType = 4
	tReset   frameType = 5
	tCredit  frameType = 6
	tPing    frameType = 7
	tPong    frameType = 8
	tGoodbye frameType = 9
)

var (
	// ErrProtocol is wrapped by every error caused by what the peer sent.
	ErrProtocol = errors.New("mux protocol error")
	// ErrClosed means the session or stream is closed.
	ErrClosed = errors.New("mux: closed")
	// ErrTimeout means the peer sent nothing for too long.
	ErrTimeout = errors.New("mux: the peer is silent")
	// ErrExhausted: the stream ids of the session are used up.
	ErrExhausted = errors.New("mux: stream ids exhausted")
)

func protoErr(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrProtocol, fmt.Sprintf(format, a...))
}

// frame is one frame as read from the wire.
type frame struct {
	typ      frameType
	critical bool
	stream   uint32
	payload  []byte
}

// appendFrame appends the wire form of a frame to b.
func appendFrame(b []byte, typ frameType, stream uint32, payload []byte) []byte {
	var h [headerLen]byte
	h[0] = byte(typ)
	binary.LittleEndian.PutUint32(h[1:], stream)
	binary.LittleEndian.PutUint32(h[5:], uint32(len(payload)))
	b = append(b, h[:]...)
	return append(b, payload...)
}

// readFrame reads one frame. max bounds the payload; a longer one is a
// protocol error and nothing of it is read or allocated.
func readFrame(r io.Reader, hdr *[headerLen]byte, max int) (frame, error) {
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return frame{}, err
	}
	f := frame{typ: frameType(hdr[0] &^ criticalBit), critical: hdr[0]&criticalBit != 0, stream: binary.LittleEndian.Uint32(hdr[1:])}
	n := binary.LittleEndian.Uint32(hdr[5:])
	if n > uint32(max) {
		return frame{}, protoErr("frame of %d bytes (limit %d)", n, max)
	}
	if n > 0 {
		f.payload = make([]byte, n)
		if _, err := io.ReadFull(r, f.payload); err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return frame{}, err
		}
	}
	return f, nil
}
