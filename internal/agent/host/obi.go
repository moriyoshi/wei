package host

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/logtext"
)

// OpenTelemetry eBPF Instrumentation (OBI) in a virtual machine, over the machine's session (see internal/agent/api/obi.go and
// .agents/docs/design/obi.md). The agent runs OBI in the machine for as long as the stream is open.

// ErrOBIUnsupported means the machine's agent can't run OBI over the session: the session is turned off, or the agent is older than
// this (it has no api.CapOBI).
var ErrOBIUnsupported = errors.New("the machine's agent can't run OBI")

// OBIUnsupportedError is what the agent said when it refused to run OBI because of the machine itself: the kernel is too old, there is
// no BTF, the architecture is not the program's, the agent is not root, or it is a Windows machine. Reason is the agent's own text, cut
// and made harmless (it is the guest's word).
type OBIUnsupportedError struct{ Reason string }

func (e *OBIUnsupportedError) Error() string {
	return "OBI can't run in this machine: " + e.Reason
}

// OBIFailedError is what the agent said when it could not set OBI up (a program that did not match the checksum, a disk that is full,
// OBI already running). Reason is the agent's text, cut and made harmless.
type OBIFailedError struct{ Reason string }

func (e *OBIFailedError) Error() string { return "OBI in the machine: " + e.Reason }

// OBIStream is the host's end of a running OBI of a machine, which the fake agents of the tests give too.
type OBIStream interface {
	// Next reads the next state of the OBI in the machine, checked (the state is one of starting, running, failing, and the reason is
	// plain text). It returns io.EOF when the agent ended the stream (the machine stopped or the session was replaced). A line that is
	// not valid is an error: the guest is not trusted.
	Next() (api.OBIState, error)
	// Close ends the stream, which stops OBI in the machine.
	Close() error
}

var _ OBIStream = (*OBIConn)(nil)

// OBIConn is the host's end of an OBI stream (api.MuxTargetOBI).
type OBIConn struct {
	st   net.Conn
	br   *bufio.Reader
	once sync.Once
	c    *Client
}

// maxOBIReason is how much of a reason from the guest the host keeps.
const maxOBIReason = 400

// OBIReason makes a text the guest sent a short plain text: valid, with the characters a terminal or a page would act on made into
// "?", and at most maxOBIReason bytes.
func OBIReason(s string) string {
	s = strings.ToValidUTF8(s, "�")
	if logtext.Count(s) != 0 || strings.ContainsRune(s, '\n') {
		s = strings.Map(func(r rune) rune {
			if logtext.Hidden(r) || r == '\n' {
				return '?'
			}
			return r
		}, s)
	}
	if len(s) > maxOBIReason {
		s = s[:maxOBIReason]
		for len(s) > 0 && !utf8.ValidString(s[max(0, len(s)-utf8.UTFMax):]) {
			s = s[:len(s)-1]
		}
	}
	return s
}

// OpenOBI starts OBI in the machine over the machine's session (started if there is none): it sends the program's identity, and when the
// agent asks for the program, the bytes (program is called then, and must give exactly open.Size bytes; the agent checks them against
// open.SHA256). It returns when the agent says the program is ready; the states of the OBI in the machine then come from Next.
// *OBIUnsupportedError means the machine can't run OBI, *OBIFailedError that the agent could not set it up, ErrOBIUnsupported that
// the agent can't do it at all.
func (c *Client) OpenOBI(ctx context.Context, open api.OBIOpen, program func() (io.ReadCloser, error)) (OBIStream, error) {
	if c.opts.Mux == MuxOff {
		return nil, fmt.Errorf("%w: the session is turned off (WEI_AGENT_MUX)", ErrOBIUnsupported)
	}
	var st net.Conn
	for try := 0; ; try++ {
		sess, err := c.ensureSession(ctx)
		if errors.Is(err, errMuxUnsupported) {
			return nil, ErrOBIUnsupported
		}
		if err != nil {
			return nil, err
		}
		if !api.HasCapability(sess.s.Peer.Features, api.CapOBI) {
			return nil, fmt.Errorf("%w: the agent in the machine is older than this (it is replaced at the next start of the machine)", ErrOBIUnsupported)
		}
		st, err = sess.s.Open(ctx, api.MuxTargetOBI)
		if err == nil {
			break
		}
		if ctx.Err() != nil || try >= 1 {
			return nil, err
		}
	}
	// A cancelled context ends the handshake, which may be a transfer of 150 MB: the stream and the program being read are closed.
	oc := &OBIConn{st: st, br: bufio.NewReaderSize(st, 4<<10), c: c}
	var pmu sync.Mutex
	var prog io.Closer
	stop := context.AfterFunc(ctx, func() {
		_ = st.Close()
		pmu.Lock()
		defer pmu.Unlock()
		if prog != nil {
			_ = prog.Close()
		}
	})
	opened := func() (io.ReadCloser, error) {
		rc, err := program()
		if err == nil {
			pmu.Lock()
			prog = rc
			pmu.Unlock()
			if ctx.Err() != nil {
				_ = rc.Close()
			}
		}
		return rc, err
	}
	if program == nil {
		opened = nil
	}
	if err := oc.handshake(open, opened); err != nil {
		stop()
		_ = st.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	if !stop() { // the context ended just now: the stream is closed
		_ = st.Close()
		return nil, ctx.Err()
	}
	c.mu.Lock()
	if c.obi == nil {
		c.obi = map[*OBIConn]struct{}{}
	}
	c.obi[oc] = struct{}{}
	c.mu.Unlock()
	return oc, nil
}

func (o *OBIConn) handshake(open api.OBIOpen, program func() (io.ReadCloser, error)) error {
	open.V = api.OBIProto
	if err := api.WriteOBILine(o.st, open); err != nil {
		return err
	}
	rep, err := o.reply()
	if err != nil {
		return err
	}
	if rep.State == api.OBINeed {
		if err := o.send(open.Size, program); err != nil {
			return err
		}
		if rep, err = o.reply(); err != nil {
			return err
		}
	}
	switch rep.State {
	case api.OBIReady:
		return nil
	case api.OBINeed:
		return fmt.Errorf("%w: the agent asked for the program twice", ErrInvalidReply)
	}
	return replyError(rep)
}

// reply reads one answer of the agent, checked: a state of the protocol and a reason that is plain text.
func (o *OBIConn) reply() (api.OBIReply, error) {
	var rep api.OBIReply
	if err := api.ReadOBILine(o.br, &rep); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return rep, fmt.Errorf("the agent ended the stream before it answered: %w", err)
		}
		return rep, fmt.Errorf("%w: %v", ErrInvalidReply, err)
	}
	rep.Reason = OBIReason(rep.Reason)
	switch rep.State {
	case api.OBIReady, api.OBINeed, api.OBIUnsupported, api.OBIFailing:
		return rep, nil
	}
	return rep, fmt.Errorf("%w: the agent answered %q", ErrInvalidReply, OBIReason(rep.State))
}

func replyError(rep api.OBIReply) error {
	reason := rep.Reason
	if reason == "" {
		reason = "no reason given"
	}
	if rep.State == api.OBIUnsupported {
		return &OBIUnsupportedError{Reason: reason}
	}
	return &OBIFailedError{Reason: reason}
}

// send gives the agent exactly size bytes of the program.
func (o *OBIConn) send(size int64, program func() (io.ReadCloser, error)) error {
	return CopyOBIProgram(o.st, size, program)
}

// CopyOBIProgram writes exactly size bytes of the program to w, and refuses a program that is shorter or longer than that (the agent would hold a
// different file from the one the checksum is of). The fake agents of the tests use it too.
func CopyOBIProgram(w io.Writer, size int64, program func() (io.ReadCloser, error)) error {
	if program == nil {
		return errors.New("OBI: the agent asked for the program, and there is none to give")
	}
	rc, err := program()
	if err != nil {
		return fmt.Errorf("OBI: opening the program: %w", err)
	}
	defer rc.Close()
	n, err := io.CopyN(w, rc, size)
	if err != nil {
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("OBI: the program is shorter than the %d bytes stated (%d read)", size, n)
		}
		return err
	}
	var one [1]byte
	if m, err := rc.Read(one[:]); m > 0 {
		return fmt.Errorf("OBI: the program is longer than the %d bytes stated", size)
	} else if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("OBI: reading the program: %w", err)
	}
	return nil
}

// Next implements OBIStream.
func (o *OBIConn) Next() (api.OBIState, error) {
	var s api.OBIState
	if err := api.ReadOBILine(o.br, &s); err != nil {
		if errors.Is(err, io.EOF) {
			return s, io.EOF
		}
		if errors.Is(err, io.ErrUnexpectedEOF) || isNetClosed(err) {
			return s, err
		}
		return s, fmt.Errorf("%w: OBI state: %v", ErrInvalidReply, err)
	}
	switch s.State {
	case api.OBIStarting, api.OBIRunning, api.OBIFailing:
	default:
		return s, fmt.Errorf("%w: OBI state %q", ErrInvalidReply, OBIReason(s.State))
	}
	s.Reason = OBIReason(s.Reason)
	if s.Restarts < 0 {
		s.Restarts = 0
	}
	if s.Restarts > 1<<20 {
		s.Restarts = 1 << 20
	}
	return s, nil
}

func isNetClosed(err error) bool {
	var ne net.Error
	return errors.Is(err, net.ErrClosed) || errors.As(err, &ne)
}

// Close ends the stream, and with it the OBI in the machine.
func (o *OBIConn) Close() error {
	o.once.Do(func() {
		o.c.mu.Lock()
		delete(o.c.obi, o)
		o.c.mu.Unlock()
	})
	return o.st.Close()
}

// closeOBI closes every OBI stream (the session ends or is replaced; the caller opens a new one).
func (c *Client) closeOBI() {
	c.mu.Lock()
	ls := make([]*OBIConn, 0, len(c.obi))
	for l := range c.obi {
		ls = append(ls, l)
	}
	c.mu.Unlock()
	for _, l := range ls {
		_ = l.Close()
	}
}
