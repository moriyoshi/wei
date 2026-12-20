// Package netframe is the wire form of the machine's network link: IP packets
// in frames on a byte stream, and the checks on them. Both ends use it: the
// guest agent (which reads and writes a TUN interface) and the host program
// (which is the other end of that link). It imports nothing outside the
// standard library, so the agent stays free of libc and of large libraries.
//
// A frame is a 16-bit length, big endian, and that many bytes of one IPv4 or
// IPv6 packet. A frame of length 0 is a keep-alive and carries nothing. The
// peer on the guest's side is untrusted: no length it sends makes a receiver
// allocate more than MaxFrame, a frame that is too long is read and thrown
// away (the stream stays in step), and nothing here ends the stream because of
// what a packet contains.
package netframe

import (
	"bufio"
	"errors"
	"fmt"
	"io"
)

const (
	// MaxFrame is the longest packet a receiver accepts. The interface's MTU is
	// 1280 (the tailnet's), so a longer one is never made by an honest guest.
	MaxFrame = 1500
	// MTU is the interface's MTU: what Tailscale itself uses, small enough to
	// fit in a WireGuard packet on any path of 1360 bytes or more.
	MTU = 1280
	// DefaultName is the interface's name in the guest.
	DefaultName = "wei0"
)

// ErrTooLong is returned by Reader.Next for a frame longer than MaxFrame. Its
// bytes have been read and thrown away.
var ErrTooLong = errors.New("netframe: frame is longer than the limit")

// AppendFrame appends the frame of pkt to b. A packet longer than 65535 bytes
// can't be framed; the caller has checked it against MaxFrame.
func AppendFrame(b, pkt []byte) []byte {
	return append(append(b, byte(len(pkt)>>8), byte(len(pkt))), pkt...)
}

// Reader reads frames.
type Reader struct {
	r   *bufio.Reader
	hdr [2]byte
}

// NewReader returns a Reader on r.
func NewReader(r io.Reader) *Reader { return &Reader{r: bufio.NewReaderSize(r, 16<<10)} }

// Next reads the next frame into buf (which must hold MaxFrame bytes) and
// returns its length. Empty frames are skipped. A frame that is too long is
// skipped too, and reported with ErrTooLong (the next call goes on). Any other
// error is the stream's and is final.
func (r *Reader) Next(buf []byte) (int, error) {
	if len(buf) < MaxFrame {
		return 0, fmt.Errorf("netframe: buffer of %d bytes is smaller than %d", len(buf), MaxFrame)
	}
	for {
		if _, err := io.ReadFull(r.r, r.hdr[:]); err != nil {
			return 0, err
		}
		n := int(r.hdr[0])<<8 | int(r.hdr[1])
		switch {
		case n == 0:
			continue
		case n > MaxFrame:
			if _, err := r.r.Discard(n); err != nil {
				return 0, err
			}
			return 0, ErrTooLong
		}
		if _, err := io.ReadFull(r.r, buf[:n]); err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return 0, err
		}
		return n, nil
	}
}

// Buffered reports whether another frame's bytes are already read, so that a
// writer can batch.
func (r *Reader) Buffered() int { return r.r.Buffered() }
