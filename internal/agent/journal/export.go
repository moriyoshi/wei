// Package journal follows the systemd journal for the guest agent: it runs
// journalctl in the export format, reads it with fixed bounds whatever the
// journal holds (a guest is not trusted: any process in it can write what it
// likes), and gives records that the host takes in order, each with the cursor
// that says where to go on from.
//
// The agent is pure Go and free of libc, so the journal's files are not read
// here; journalctl is, wherever a journal is. The export format is used and
// not the JSON one because it says the size of a binary field before the field:
// a message of many megabytes is skipped without being read into memory, and
// the first part of it is kept.
package journal

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logtext"
)

// Limits bound what is kept of an entry.
type Limits struct {
	MaxMessage         int // bytes of the message kept
	MaxOversizeMessage int // bytes of the message kept of an entry over OversizeEntry
	OversizeEntry      int64
	MaxFields          int // fields kept besides the ones that have a place of their own
	MaxFieldValue      int
	MaxFieldsSeen      int // fields looked at; the rest are skipped
	MaxBinary          int64
}

// DefaultLimits are the limits of the contract (package api).
func DefaultLimits() Limits {
	return Limits{
		MaxMessage: api.LogMaxMessage, MaxOversizeMessage: api.LogMaxOversize, OversizeEntry: api.LogOversizeEntry,
		MaxFields: api.LogMaxFields, MaxFieldValue: api.LogMaxFieldValue, MaxFieldsSeen: api.LogMaxFieldsSeen,
		MaxBinary: 1 << 30,
	}
}

// ErrCorrupt is a stream that is not the export format (or a field larger than
// the journal allows). Nothing after it can be trusted: the reader is stopped
// and journalctl started again from the last cursor.
var ErrCorrupt = errors.New("the journal's output is not in the export format")

// Entry is one record of the journal, bounded.
type Entry struct {
	Cursor string
	// Seq and SeqID are the sequence number of the entry in its journal and the id of that
	// series of numbers (0 and "" when journalctl didn't say).
	Seq   uint64
	SeqID string
	// Realtime is microseconds since 1970 as the journal says (0: none).
	Realtime int64
	// Mono is the entry's monotonic time in microseconds since its boot began (0: none): it only grows within a
	// boot, whatever happens to the wall clock.
	Mono     int64
	Boot     string
	Priority int // 0 to 7, -1 when none
	Unit     string
	Ident    string
	PID      int
	Message  string
	// Truncated: the message was cut. Control: Hidden characters in it.
	Truncated bool
	Control   int
	// Binary: the message was not text (bytes that are not UTF-8 were replaced).
	Binary bool
	// Oversize: the entry, all its fields, was over Limits.OversizeEntry.
	Oversize bool
	// Fields are the other fields kept; More says some were left out or cut.
	Fields map[string]string
	More   bool
	// Size is the bytes of the entry's fields as the journal wrote them.
	Size int64
}

// Reader reads entries of the export format.
type Reader struct {
	br  *bufio.Reader
	lim Limits
	buf []byte
}

// NewReader reads from r.
func NewReader(r io.Reader, lim Limits) *Reader {
	return &Reader{br: bufio.NewReaderSize(r, 64<<10), lim: lim}
}

const maxName = 128

// Next returns the next entry. io.EOF is the end between two entries; a stream
// that ends inside one is io.ErrUnexpectedEOF; a stream that isn't the export
// format is ErrCorrupt.
func (r *Reader) Next() (*Entry, error) {
	e := &Entry{Priority: -1}
	var msg []byte
	var msgLen int64
	seen := 0
	first := true
	for {
		name, val, n, err := r.field()
		if err != nil {
			if err == io.EOF && first {
				return nil, io.EOF
			}
			if err == io.EOF {
				return nil, io.ErrUnexpectedEOF
			}
			return nil, err
		}
		if name == "" { // the blank line that ends an entry
			if first {
				continue // a stray blank line between entries
			}
			break
		}
		first = false
		e.Size += n + int64(len(name)) + 2
		seen++
		switch name {
		case "__CURSOR":
			e.Cursor = ascii(val, 1024)
		case "__REALTIME_TIMESTAMP":
			e.Realtime, _ = strconv.ParseInt(ascii(val, 24), 10, 64)
		case "__MONOTONIC_TIMESTAMP":
			e.Mono, _ = strconv.ParseInt(ascii(val, 24), 10, 64)
		case "__SEQNUM":
			e.Seq, _ = strconv.ParseUint(ascii(val, 24), 10, 64)
		case "__SEQNUM_ID":
			e.SeqID = ascii(val, 64)
		case "_BOOT_ID":
			e.Boot = ascii(val, 64)
		case "PRIORITY":
			if p, err := strconv.Atoi(ascii(val, 4)); err == nil && p >= 0 && p <= 7 {
				e.Priority = p
			}
		case "MESSAGE":
			msg, msgLen = append(msg[:0], val...), n
		case "SYSLOG_IDENTIFIER":
			e.Ident = plain(val, api.LogMaxUnit)
		case "_PID":
			e.PID, _ = strconv.Atoi(ascii(val, 12))
		case "_SYSTEMD_UNIT":
			e.Unit = plain(val, api.LogMaxUnit)
		case "_SYSTEMD_USER_UNIT":
			if e.Unit == "" {
				e.Unit = plain(val, api.LogMaxUnit)
			}
		default:
			if seen > r.lim.MaxFieldsSeen || !fieldName(name) {
				e.More = true
				break
			}
			if len(e.Fields) >= r.lim.MaxFields {
				e.More = true
				break
			}
			if n > int64(len(val)) {
				e.More = true
			}
			if e.Fields == nil {
				e.Fields = map[string]string{}
			}
			e.Fields[name] = plain(val, r.lim.MaxFieldValue)
		}
	}
	limit := r.lim.MaxMessage
	if e.Size > r.lim.OversizeEntry {
		e.Oversize = true
		limit = min(limit, r.lim.MaxOversizeMessage)
	}
	if len(msg) > limit {
		msg = msg[:limit]
	}
	e.Truncated = msgLen > int64(len(msg))
	if len(msg) > 0 {
		if e.Truncated {
			msg = trimPartialRune(msg)
		}
		valid := utf8.Valid(msg)
		s := string(msg)
		if !valid {
			s = strings.ToValidUTF8(s, "�")
			e.Binary = true
		}
		e.Message = s
		e.Control = logtext.Count(s)
	}
	return e, nil
}

// trimPartialRune removes the start of a character that the cut left.
func trimPartialRune(b []byte) []byte {
	for i := 1; i <= utf8.UTFMax && i <= len(b); i++ {
		if utf8.RuneStart(b[len(b)-i]) {
			if !utf8.FullRune(b[len(b)-i:]) {
				return b[:len(b)-i]
			}
			return b
		}
	}
	return b
}

// fieldName: capital letters, digits and underscores, as the journal has it.
func fieldName(n string) bool {
	if n == "" || len(n) > 64 || n[0] == '_' && len(n) < 2 {
		return false
	}
	for i := 0; i < len(n); i++ {
		c := n[i]
		if !(c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

// ascii returns val as text for a field that is a number or an id.
func ascii(val []byte, max int) string {
	if len(val) > max {
		val = val[:max]
	}
	for _, c := range val {
		if c < 0x20 || c > 0x7e {
			return ""
		}
	}
	return string(val)
}

// plain makes a short label (a unit, an identifier, a field's value) from
// bytes the guest wrote: valid text, with control characters made into "?".
func plain(val []byte, max int) string {
	s := strings.ToValidUTF8(string(val), "�")
	if logtext.Count(s) == 0 && len(s) <= max {
		return s
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= max {
			break
		}
		if logtext.Hidden(r) || r == '\n' {
			r = '?'
		}
		b.WriteRune(r)
		n += utf8.RuneLen(r)
	}
	return b.String()
}

// field reads one field of an entry: its name and the start of its value
// (at most the limit for that field), and the length the value has. An empty
// name is the blank line that ends the entry.
func (r *Reader) field() (name string, val []byte, n int64, err error) {
	var nb [maxName]byte
	i := 0
	var c byte
	for {
		c, err = r.br.ReadByte()
		if err != nil {
			return "", nil, 0, err
		}
		if c == '=' || c == '\n' {
			break
		}
		if i == maxName {
			return "", nil, 0, fmt.Errorf("%w: a field name over %d bytes", ErrCorrupt, maxName)
		}
		nb[i] = c
		i++
	}
	if c == '=' && i == 0 {
		return "", nil, 0, fmt.Errorf("%w: a field with no name", ErrCorrupt)
	}
	name = string(nb[:i])
	keep := r.lim.MaxFieldValue
	switch name {
	case "MESSAGE":
		keep = r.lim.MaxMessage
	case "__CURSOR":
		keep = 1024
	}
	r.buf = r.buf[:0]
	if c == '=' {
		// text: up to the newline
		for {
			chunk, err := r.br.ReadSlice('\n')
			end := len(chunk)
			done := err == nil
			if done {
				end--
			}
			n += int64(end)
			if room := keep - len(r.buf); room > 0 {
				r.buf = append(r.buf, chunk[:min(end, room)]...)
			}
			if done {
				break
			}
			if err != bufio.ErrBufferFull {
				if err == io.EOF {
					err = io.ErrUnexpectedEOF
				}
				return "", nil, 0, err
			}
		}
		return name, r.buf, n, nil
	}
	if i == 0 {
		return "", nil, 0, nil // the blank line
	}
	// binary: the size (64 bits, little endian), the bytes, a newline
	var sz [8]byte
	if _, err := io.ReadFull(r.br, sz[:]); err != nil {
		return "", nil, 0, unexpected(err)
	}
	size := binary.LittleEndian.Uint64(sz[:])
	if size > uint64(r.lim.MaxBinary) {
		return "", nil, 0, fmt.Errorf("%w: a field of %d bytes", ErrCorrupt, size)
	}
	n = int64(size)
	take := min(int64(keep), n)
	if cap(r.buf) < int(take) {
		r.buf = make([]byte, 0, take)
	}
	r.buf = r.buf[:take]
	if _, err := io.ReadFull(r.br, r.buf); err != nil {
		return "", nil, 0, unexpected(err)
	}
	if _, err := io.CopyN(io.Discard, r.br, n-take); err != nil {
		return "", nil, 0, unexpected(err)
	}
	if c, err := r.br.ReadByte(); err != nil {
		return "", nil, 0, unexpected(err)
	} else if c != '\n' {
		return "", nil, 0, fmt.Errorf("%w: a binary field not followed by a newline", ErrCorrupt)
	}
	return name, r.buf, n, nil
}

func unexpected(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}
