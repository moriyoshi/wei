package api

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// A terminal over the host's session (the target "shell", capability CapShell).
//
// The host sends one JSON line, ShellOpen, and reads one back, ShellOpened.
// From then on the stream carries messages: a type byte, a 16-bit length (little
// endian) and the payload.
//
//	host to guest: ShellData (keystrokes), ShellResize (columns, rows: two 16-bit numbers)
//	guest to host: ShellData (output), ShellExit (a 32-bit status), then the end of the stream
//
// Closing the stream from the host ends the shell.

// MuxTargetShell is the session target of a terminal; MuxTargetAPI that of
// the agent's HTTP API.
const (
	MuxTargetAPI   = "api"
	MuxTargetShell = "shell"
)

// MaxShellLine bounds the header line each side sends; MaxShellData the
// payload of one message.
const (
	MaxShellLine = 1024
	MaxShellData = 16 << 10
	// MaxTerminals is how many terminals one session carries at once: the
	// session's streams are shared with the API calls, and terminals must not
	// crowd those out.
	MaxTerminals = 8
)

// Message types of a terminal stream.
const (
	ShellData   byte = 1
	ShellResize byte = 2
	ShellExit   byte = 3
)

// ShellOpen is what the host sends to start a terminal.
type ShellOpen struct {
	User string `json:"user"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

// ShellOpened is the guest's answer.
type ShellOpened struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	// Unsupported: this agent has no terminal on this system (the host then
	// uses another way).
	Unsupported bool `json:"unsupported,omitempty"`
}

// ErrShellMessage is a message that breaks the format above.
var ErrShellMessage = errors.New("bad terminal message")

// WriteShellMsg writes one message (not split: payload is at most MaxShellData).
func WriteShellMsg(w io.Writer, typ byte, payload []byte) error {
	if len(payload) > MaxShellData {
		return fmt.Errorf("%w: %d bytes", ErrShellMessage, len(payload))
	}
	b := make([]byte, 3+len(payload))
	b[0] = typ
	binary.LittleEndian.PutUint16(b[1:], uint16(len(payload)))
	copy(b[3:], payload)
	_, err := w.Write(b)
	return err
}

// ReadShellMsg reads one message. A length above MaxShellData is refused
// before anything is allocated.
func ReadShellMsg(r io.Reader, buf []byte) (typ byte, payload []byte, err error) {
	var h [3]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, nil, err
	}
	n := int(binary.LittleEndian.Uint16(h[1:]))
	if n > MaxShellData {
		return 0, nil, fmt.Errorf("%w: %d bytes", ErrShellMessage, n)
	}
	if cap(buf) < n {
		buf = make([]byte, n)
	}
	buf = buf[:n]
	if _, err := io.ReadFull(r, buf); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return 0, nil, err
	}
	return h[0], buf, nil
}

// ReadShellLine reads the header line one byte at a time, so that nothing
// after the newline is consumed.
func ReadShellLine(r io.Reader) ([]byte, error) {
	var line []byte
	var b [1]byte
	for {
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return nil, err
		}
		if b[0] == '\n' {
			return line, nil
		}
		if len(line) >= MaxShellLine {
			return nil, fmt.Errorf("%w: header line too long", ErrShellMessage)
		}
		line = append(line, b[0])
	}
}
