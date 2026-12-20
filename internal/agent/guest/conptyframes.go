package guest

import (
	"encoding/binary"
	"errors"
	"io"
)

// The terminal of a Windows machine runs in a helper started as the user (see
// terminal_windows.go): a pseudo console whose host (conhost) belongs to
// another account than its client refuses ReadConsoleOutput with "Access is
// denied", which breaks Get-ComputerInfo, Format-List and the like. The helper
// makes the pseudo console itself, as the user. What the shell prints goes out
// of the helper as it is; what goes in is framed, so that a resize can travel
// the same pipe:
//
//	'd' + length (4 bytes, big endian) + that many bytes: keystrokes
//	'r' + columns (2 bytes) + rows (2 bytes): the new size
const (
	conptyData   = 'd'
	conptyResize = 'r'
	conptyMax    = 1 << 20
)

func conptyDataFrame(p []byte) []byte {
	b := make([]byte, 5, 5+len(p))
	b[0] = conptyData
	binary.BigEndian.PutUint32(b[1:], uint32(len(p)))
	return append(b, p...)
}

func conptyResizeFrame(cols, rows int) []byte {
	b := make([]byte, 5)
	b[0] = conptyResize
	binary.BigEndian.PutUint16(b[1:], uint16(cols))
	binary.BigEndian.PutUint16(b[3:], uint16(rows))
	return b
}

// readConptyFrame reads one frame: data is set for 'd', cols and rows for 'r'.
func readConptyFrame(r io.Reader) (kind byte, data []byte, cols, rows int, err error) {
	var h [1]byte
	if _, err = io.ReadFull(r, h[:]); err != nil {
		return
	}
	kind = h[0]
	switch kind {
	case conptyData:
		var l [4]byte
		if _, err = io.ReadFull(r, l[:]); err != nil {
			return
		}
		n := binary.BigEndian.Uint32(l[:])
		if n > conptyMax {
			err = errors.New("terminal frame too long")
			return
		}
		data = make([]byte, n)
		_, err = io.ReadFull(r, data)
	case conptyResize:
		var d [4]byte
		if _, err = io.ReadFull(r, d[:]); err != nil {
			return
		}
		cols, rows = int(binary.BigEndian.Uint16(d[:2])), int(binary.BigEndian.Uint16(d[2:]))
	default:
		err = errors.New("unknown terminal frame")
	}
	return
}
