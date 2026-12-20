package client

import (
	"errors"
	"fmt"
	"io"
)

// Error codes a session can end with.
const (
	CodePassword = "password" // the server refused the password
	CodeRefused  = "refused"  // the server refused the link for another reason
	CodeNetwork  = "network"  // the connection could not be made or was lost
	CodeProtocol = "protocol" // the server sent something that isn't SPICE
	CodeClosed   = "closed"   // the connection was closed in an orderly way

	// The ends that the daemon announces with a close code of its own
	// (see closeTakenOver and the like): the words come with them.
	CodeTakenOver      = "taken_over"       // an AI client took the screen over from this session (4001)
	CodeClientFinished = "client_finished"  // a watch: the AI client no longer holds the screen (4010)
	CodePersonTookOver = "person_took_over" // a watch: a person took the screen over (4011)
)

// The close codes of the daemon's channel (api.ScreenClose*). They are written out here and not imported: the api package pulls
// most of the daemon's types into the WebAssembly program, which then no longer fits its size limit. closecodes_test.go keeps
// them equal.
const (
	closeTakenOver      = 4001
	closeClientFinished = 4010
	closePersonTookOver = 4011
)

// Error is how a session ended.
type Error struct {
	Code    string
	Message string
	Err     error
}

func (e *Error) Error() string { return e.Message }
func (e *Error) Unwrap() error { return e.Err }

// CloseError is a WebSocket close: the code and reason the other end sent.
type CloseError struct {
	Code   int
	Reason string
}

func (e *CloseError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("connection closed (%d): %s", e.Code, e.Reason)
	}
	return fmt.Sprintf("connection closed (%d)", e.Code)
}

// Classify turns the error that ended a session into a code and a message
// fit to show. A nil error is an orderly close without a reason.
func Classify(err error) (code, message string) {
	if err == nil {
		return CodeClosed, ""
	}
	var e *Error
	if errors.As(err, &e) {
		return e.Code, e.Message
	}
	var ce *CloseError
	if errors.As(err, &ce) {
		switch ce.Code {
		case closeTakenOver:
			return CodeTakenOver, ce.Reason
		case closeClientFinished:
			return CodeClientFinished, ce.Reason
		case closePersonTookOver:
			return CodePersonTookOver, ce.Reason
		case 1000, 1001:
			return CodeClosed, ce.Reason
		case 1008, 1003:
			// The daemon refusing or ending the session on purpose (policy violation, unacceptable data),
			// with its reason in words: that is an end the viewer explains, not a lost connection.
			if ce.Reason != "" {
				return CodeClosed, ce.Reason
			}
		}
		if ce.Reason != "" {
			return CodeNetwork, ce.Reason
		}
		return CodeNetwork, fmt.Sprintf("the connection was closed (code %d)", ce.Code)
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe) {
		return CodeClosed, ""
	}
	return CodeNetwork, err.Error()
}
