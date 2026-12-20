// Package remote lets the daemon use a logstore.Store that runs in a program of its own
// (cmd/wei-logd) over a Unix socket. It has no dependency on that program's code, only on the
// logstore interface, so the daemon stays one static file: package remote is pure Go.
//
// Protocol (version 1). A frame is a 4-byte big-endian length and a JSON object of that many bytes; a frame
// of more than MaxFrame bytes is not read and the connection is closed. The client speaks first, with a
// "hello"; the server answers with its own version and refuses a version it does not know. Every request has
// an id; the answer carries it and may come in any order. "cancel" names the id of a request in flight and
// stops its work (the library is told to stop the query); the answer of the cancelled request is an error.
// A server runs at most MaxInFlight requests of a connection at once and MaxConns connections.
package remote

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
)

// ProtocolVersion is the version of this protocol.
const ProtocolVersion = 1

const (
	// MaxFrame is the most a frame may hold, both ways.
	MaxFrame = 16 << 20
	// MaxPageBytes is the most a Query answer carries; a page that would be larger is cut, with a Next.
	MaxPageBytes = 8 << 20
	// MaxInFlight is the requests of one connection that run at once.
	MaxInFlight = 32
	// MaxConns is the connections a server takes at once.
	MaxConns = 16
)

// Request is a frame from the client.
type Request struct {
	ID     uint64          `json:"id"`
	Op     string          `json:"op"`
	Params json.RawMessage `json:"params,omitempty"`
}

// Response is a frame from the server.
type Response struct {
	ID     uint64          `json:"id"`
	Err    *WireError      `json:"err,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
}

// WireError is an error across the socket. Code is one of the constants.
type WireError struct {
	Code string `json:"code"`
	Msg  string `json:"msg,omitempty"`
}

func (e *WireError) Error() string { return e.Code + ": " + e.Msg }

// The codes.
const (
	CodeClosed    = "closed"
	CodeBadPage   = "bad_page"
	CodeCancelled = "cancelled"
	CodeBusy      = "busy"
	CodeTooLarge  = "too_large"
	CodeBadReq    = "bad_request"
	CodeInternal  = "internal"
)

// ErrUnavailable is what the client gives while the store program is not reachable (the daemon goes on and
// says so: see Client.Status).
var ErrUnavailable = logstore.ErrUnavailable

// Operations and their parameters.
const (
	OpHello      = "hello"
	OpCancel     = "cancel"
	OpAppend     = "append"
	OpCheckpoint = "checkpoint"
	OpQuery      = "query"
	OpDelete     = "delete_machine"
	OpMachineUse = "machine_usage"
	OpUsage      = "usage"
	OpPing       = "ping"
	OpProblems   = "problems"
)

// Hello is the first request and its answer.
type Hello struct {
	Proto  int    `json:"proto"`
	Client string `json:"client,omitempty"`
	Server string `json:"server,omitempty"`
	// Store describes the engine (IMBH version and commit) in the answer.
	Store    string `json:"store,omitempty"`
	MaxFrame int    `json:"max_frame,omitempty"`
}

// Problem is something the store found damaged and set aside (the daemon says it to the user).
type Problem struct {
	At      time.Time `json:"at"`
	Machine string    `json:"machine,omitempty"`
	What    string    `json:"what"`
	Where   string    `json:"where,omitempty"`
}

type cancelParams struct {
	ID uint64 `json:"id"`
}

type appendParams struct {
	Key     logstore.Key         `json:"key"`
	Records []api.LogRecord      `json:"records,omitempty"`
	CP      *logstore.Checkpoint `json:"cp,omitempty"`
}

type appendResult struct {
	Kept    []api.LogRecord `json:"kept,omitempty"`
	NotKept int             `json:"not_kept,omitempty"`
}

type keyParams struct {
	Key logstore.Key `json:"key"`
}

type checkpointResult struct {
	CP logstore.Checkpoint `json:"cp"`
	OK bool                `json:"ok"`
}

type queryParams struct {
	Key   logstore.Key   `json:"key"`
	Query logstore.Query `json:"query"`
}

func writeFrame(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(b) > MaxFrame {
		return &WireError{Code: CodeTooLarge, Msg: fmt.Sprintf("%d bytes is more than the %d of a frame", len(b), MaxFrame)}
	}
	buf := make([]byte, 4+len(b))
	binary.BigEndian.PutUint32(buf, uint32(len(b)))
	copy(buf[4:], b)
	_, err = w.Write(buf)
	return err
}

func readFrame(r io.Reader, v any) error {
	var n [4]byte
	if _, err := io.ReadFull(r, n[:]); err != nil {
		return err
	}
	size := binary.BigEndian.Uint32(n[:])
	if size > MaxFrame {
		return &WireError{Code: CodeTooLarge, Msg: fmt.Sprintf("a frame of %d bytes", size)}
	}
	b := make([]byte, size)
	if _, err := io.ReadFull(r, b); err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func toWire(err error) *WireError {
	var we *WireError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &we):
		return we
	case errors.Is(err, logstore.ErrClosed):
		return &WireError{Code: CodeClosed, Msg: err.Error()}
	case errors.Is(err, logstore.ErrBadPage):
		return &WireError{Code: CodeBadPage, Msg: err.Error()}
	case errors.Is(err, errCancelled):
		return &WireError{Code: CodeCancelled, Msg: err.Error()}
	}
	return &WireError{Code: CodeInternal, Msg: err.Error()}
}

var errCancelled = errors.New("cancelled")

func fromWire(e *WireError) error {
	switch e.Code {
	case CodeClosed:
		return logstore.ErrClosed
	case CodeBadPage:
		return logstore.ErrBadPage
	}
	return e
}
