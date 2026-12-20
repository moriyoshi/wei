package guest

import (
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// The service's side of the input process (windesk_pointer.go says what it is): one process at a time, in the active
// console session, started when the first pointer message needs it. It is started again when the console session is
// another one (a sign-in or sign-out that made a new session, a switch) and when it died, and then not before a
// waiting time that grows while starts fail or the process keeps dying; it ends when the agent ends.

var errNoConsoleSession = errors.New("there is no console session to move the pointer in")

const noSession = 0xFFFFFFFF // WTSGetActiveConsoleSessionId's "none"

// inputProc is a running input process.
type inputProc interface {
	// send gives it one message and waits for its answer.
	send(m pointerMsg) error
	alive() bool
	close()
}

type inputManager struct {
	session func() uint32                       // the active console session, or noSession
	start   func(sid uint32) (inputProc, error) // a process in that session
	now     func() time.Time

	mu       sync.Mutex
	proc     inputProc
	sid      uint32
	failures int       // starts that failed or processes that died without doing a thing
	notUntil time.Time // no new start before
	closed   bool
}

const (
	inputBackoffMin = time.Second
	inputBackoffMax = 30 * time.Second
)

var errInputBackoff = errors.New("the input process is not running (it will be tried again shortly)")

func newInputManager(session func() uint32, start func(sid uint32) (inputProc, error)) *inputManager {
	return &inputManager{session: session, start: start, now: time.Now}
}

func (m *inputManager) backoff() time.Duration {
	d := inputBackoffMin << min(max(m.failures-1, 0), 5)
	return min(d, inputBackoffMax)
}

// Pointer is the pointer of the console (vdagent.Backend).
func (m *inputManager) Pointer(x, y int, buttons uint32) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return io.ErrClosedPipe
	}
	sid := m.session()
	if sid == noSession {
		m.dropLocked()
		return errNoConsoleSession
	}
	if m.proc != nil && (m.sid != sid || !m.proc.alive()) {
		if m.sid == sid { // it died on its own
			m.failures++
			m.notUntil = m.now().Add(m.backoff())
		}
		m.dropLocked()
	}
	if m.proc == nil {
		if m.now().Before(m.notUntil) {
			return errInputBackoff
		}
		p, err := m.start(sid)
		if err != nil {
			m.failures++
			m.notUntil = m.now().Add(m.backoff())
			return fmt.Errorf("start the input process: %w", err)
		}
		m.proc, m.sid = p, sid
	}
	if err := m.proc.send(pointerMsg{X: x, Y: y, Buttons: buttons}); err != nil {
		var refused inputRefused
		if errors.As(err, &refused) { // it works and said no: that is not a reason to start another
			return err
		}
		m.dropLocked()
		m.failures++
		m.notUntil = m.now().Add(m.backoff())
		return fmt.Errorf("the input process: %w", err)
	}
	m.failures = 0
	return nil
}

// inputRefused is the input process saying it could not do what was asked.
type inputRefused struct{ status uint32 }

func (e inputRefused) Error() string {
	if e.status == statusRefused {
		return "the input was refused"
	}
	return fmt.Sprintf("the input was refused (Windows error %d)", e.status)
}

func (m *inputManager) dropLocked() {
	if m.proc != nil {
		m.proc.close()
		m.proc = nil
	}
}

// Close ends the process; the manager does nothing after it.
func (m *inputManager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	m.dropLocked()
}

// ---- over a pair of pipes ----

// pipeProc talks to an input process over its standard input and output.
type pipeProc struct {
	w       io.Writer
	acks    chan ackOrErr
	done    func() // what ends the process and closes the pipes
	timeout time.Duration

	mu   sync.Mutex
	dead bool
}

type ackOrErr struct {
	status uint32
	err    error
}

func newPipeProc(r io.Reader, w io.Writer, timeout time.Duration, done func()) *pipeProc {
	p := &pipeProc{w: w, acks: make(chan ackOrErr, 1), done: done, timeout: timeout}
	go func() {
		buf := make([]byte, pointerAckSize)
		for {
			if _, err := io.ReadFull(r, buf); err != nil {
				p.acks <- ackOrErr{err: err}
				return
			}
			st, err := decodeAck(buf)
			p.acks <- ackOrErr{st, err}
			if err != nil {
				return
			}
		}
	}()
	return p
}

func (p *pipeProc) send(m pointerMsg) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.dead {
		return io.ErrClosedPipe
	}
	fail := func(err error) error { p.dead = true; return err }
	if _, err := p.w.Write(encodePointer(m)); err != nil {
		return fail(err)
	}
	t := time.NewTimer(p.timeout)
	defer t.Stop()
	select {
	case a := <-p.acks:
		if a.err != nil {
			return fail(a.err)
		}
		if a.status != 0 {
			return inputRefused{a.status}
		}
		return nil
	case <-t.C:
		return fail(errors.New("it did not answer"))
	}
}

func (p *pipeProc) alive() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.dead
}

func (p *pipeProc) close() {
	p.mu.Lock()
	p.dead = true
	p.mu.Unlock()
	if p.done != nil {
		p.done()
	}
}
