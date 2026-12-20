// Package mcpscript runs the mruby scripts that an AI client sends with
// terminal_script. A script runs in a process of its own, started from the
// daemon's own program (see worker), because the engine is a large piece of
// translated code: a bug in it, or a script that makes it overflow the stack
// or use all memory, must end that process and nothing else. The process runs
// as an unprivileged user with no network, and has no files and no commands to
// use; it can only ask the daemon, over a pipe, for the few operations on the
// script's terminal that this package answers. Every one of them checks again
// that the caller still owns the terminal and still has the right to.
package mcpscript

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
)

// Message is what the daemon and the worker send each other, one JSON document
// after a 4-byte big-endian length.
type Message struct {
	Kind string `json:"kind"`
	// run (daemon to worker)
	Source string `json:"source,omitempty"`
	Steps  uint64 `json:"steps,omitempty"`
	Memory uint64 `json:"memory,omitempty"`
	// Mode is "terminal" or "screen": which object the script gets.
	Mode string `json:"mode,omitempty"`
	// call (worker to daemon) and reply (daemon to worker)
	ID   uint64 `json:"id,omitempty"`
	Op   string `json:"op,omitempty"`
	Data []byte `json:"data,omitempty"` // call: the input; reply: the answer; out: the text
	Err  string `json:"err,omitempty"`
	// done (worker to daemon)
	Status string `json:"status,omitempty"`
	Used   uint64 `json:"used,omitempty"`
	// Conf is what the worker did to confine itself, for the log.
	Conf string `json:"conf,omitempty"`
}

// Kinds of Message.
const (
	KindRun   = "run"
	KindCall  = "call"
	KindReply = "reply"
	KindOut   = "out"
	KindDone  = "done"
)

// Statuses of a done message.
const (
	StatusOK          = "ok"
	StatusError       = "error" // the script raised; Err holds Ruby's report
	StatusSteps       = "steps" // the step budget ran out
	StatusInterrupted = "interrupted"
	StatusExit        = "exit"
	StatusUnavailable = "unavailable" // the engine is not in this build
	StatusEngine      = "engine"      // the engine failed in a way it reports
)

// MaxMessage bounds one message, so that neither side can be made to allocate
// without limit by the other.
const MaxMessage = 8 << 20

// Wire reads and writes messages.
type Wire struct {
	r *bufio.Reader
	w io.Writer
}

// NewWire makes a Wire.
func NewWire(r io.Reader, w io.Writer) *Wire { return &Wire{r: bufio.NewReader(r), w: w} }

// Send writes one message. It is not safe for concurrent use.
func (c *Wire) Send(m Message) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if len(b) > MaxMessage {
		return fmt.Errorf("message of %d bytes is too large", len(b))
	}
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len(b)))
	_, err = c.w.Write(append(n[:], b...))
	return err
}

// Receive reads the next message.
func (c *Wire) Receive() (Message, error) {
	var n [4]byte
	if _, err := io.ReadFull(c.r, n[:]); err != nil {
		return Message{}, err
	}
	size := binary.BigEndian.Uint32(n[:])
	if size > MaxMessage {
		return Message{}, fmt.Errorf("message of %d bytes is too large", size)
	}
	b := make([]byte, size)
	if _, err := io.ReadFull(c.r, b); err != nil {
		return Message{}, err
	}
	var m Message
	if err := json.Unmarshal(b, &m); err != nil {
		return Message{}, err
	}
	return m, nil
}
