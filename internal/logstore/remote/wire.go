// Package remote is the protocol of the log store's program (the IMBH plugin, cmd wei-logd) and the typed client of it. It has no dependency
// on the program's code, only on the logstore interface, so the daemon stays one static file: package remote is pure Go.
//
// Protocol (version 2). One request is one call: a Request (an operation and its parameters) and the Response that answers it, both JSON. The
// plugin carries them as the body of `POST /v1/store` (the manifest's `otlp_query` endpoint), one in each. Version 1 had frames over a Unix
// socket (4-byte length, a hello, many requests in flight on one connection); the socket, its hello and its reconnects went with the host
// service (wei-logs), and the operations, their parameters and their errors did not change.
package remote

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
)

// ProtocolVersion is the version of this protocol.
const ProtocolVersion = 2

const (
	// MaxFrame is the most a request or an answer may hold.
	MaxFrame = 16 << 20
	// MaxPageBytes is the most a Query answer carries; a page that would be larger is cut, with a Next.
	MaxPageBytes = 8 << 20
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
	CodeTooLarge  = "too_large"
	CodeBadReq    = "bad_request"
	CodeInternal  = "internal"
)

// ErrUnavailable is what the client gives while the store program is not reachable (the daemon goes on and says so).
var ErrUnavailable = logstore.ErrUnavailable

// Operations and their parameters.
const (
	OpAppend     = "append"
	OpCheckpoint = "checkpoint"
	OpQuery      = "query"
	OpDelete     = "delete_machine"
	OpMachineUse = "machine_usage"
	OpUsage      = "usage"
	OpPing       = "ping"
	OpProblems   = "problems"
)

// Problem is something the store found damaged and set aside (the daemon says it to the user).
type Problem struct {
	At      time.Time `json:"at"`
	Machine string    `json:"machine,omitempty"`
	What    string    `json:"what"`
	Where   string    `json:"where,omitempty"`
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
