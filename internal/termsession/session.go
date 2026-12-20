package termsession

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/termsession/vt"
)

// Errors that callers act on.
var (
	// ErrNotFound is the answer for a handle that doesn't exist, has been
	// forgotten, or belongs to somebody else: the three look the same.
	ErrNotFound = errors.New("no such terminal session")
	// ErrTooMany is returned by Open at the per-owner limit.
	ErrTooMany = errors.New("too many terminal sessions are open")
	// ErrOwnerGone is returned by Open for an owner that is no longer valid:
	// its token was revoked or has expired.
	ErrOwnerGone = errors.New("the token that opened this was revoked or has expired")
	// ErrTooManyOnMachine is returned by Open at the per-machine limit.
	ErrTooManyOnMachine = errors.New("too many terminal sessions are open on this machine")
	// ErrEnded is returned for input to a session that has ended.
	ErrEnded = errors.New("the terminal session has ended")
	// ErrTakenOver is returned for input from the client while a person has
	// the keyboard.
	ErrTakenOver = errors.New("a person has taken over this terminal and is typing; wait, or ask them to release it")
	// ErrBusy is returned when the shell isn't reading its input.
	ErrBusy = errors.New("the terminal is not accepting input right now (the program is not reading); try again, or press ctrl-c")
)

// Session is one terminal: a login shell on a PTY in a machine, which the
// daemon keeps whether anyone is connected or not.
type Session struct {
	m       *Manager
	id      string
	owner   string
	client  string
	env     string
	machine string
	created time.Time

	ctx    context.Context
	cancel context.CancelCauseFunc
	in     chan []byte
	resize chan api.TerminalSize
	done   chan struct{} // closed when the terminal call has returned

	mu          sync.Mutex
	notify      chan struct{} // closed and replaced when anything changes
	ring        *ring
	emu         *vt.Screen // nil if the emulator failed on some input
	cols        int
	rows        int
	started     bool // the first output has come
	firstOutput chan struct{}

	state    api.TerminalSessionState
	exitCode *int
	reason   string
	keptTill time.Time

	lastUsed   time.Time
	lastOutput time.Time
	waiters    int
	readPos    int64

	controller api.TerminalController
	ctlWatcher *Watcher
	ctlVersion uint64
	watchers   map[*Watcher]struct{}

	// Of a shared session (people's): when its last viewer left, and what
	// the viewers have been told.
	shared        bool
	detachedSince time.Time
	viewerVer     uint64 // counts changes of the viewers
	sizeVer       uint64 // counts changes of the size

	replyAt   time.Time
	replyLeft float64
}

func (s *Session) ID() string { return s.id }

// Owner is the opaque id of the caller that opened the session.
func (s *Session) Owner() string { return s.owner }

// Machine returns the environment and machine the session runs in.
func (s *Session) Machine() (env, machine string) { return s.env, s.machine }

// changed wakes everyone waiting. The caller holds s.mu.
func (s *Session) changed() {
	close(s.notify)
	s.notify = make(chan struct{})
}

func (s *Session) touch() {
	s.lastUsed = s.m.now()
}

// Info describes the session.
func (s *Session) Info() api.TerminalSessionInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.infoLocked()
}

func (s *Session) infoLocked() api.TerminalSessionInfo {
	i := api.TerminalSessionInfo{
		ID: s.id, Environment: api.Name(s.env), Machine: api.Name(s.machine), Owner: s.owner, Client: s.client,
		State: s.state, Reason: s.reason, Cols: s.cols, Rows: s.rows,
		CreatedAt: s.created, LastUsedAt: s.lastUsed, Position: s.ring.end,
		Controller: s.controller, Watchers: len(s.watchers),
	}
	if s.exitCode != nil {
		c := *s.exitCode
		i.ExitCode = &c
	}
	if s.state != api.TerminalRunning {
		k := s.keptTill
		i.KeptUntil = &k
	}
	return i
}

// Running reports whether the shell is still there.
func (s *Session) Running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state == api.TerminalRunning
}

// Done is closed when the session has ended (the shell's exit, a close, the
// machine stopping, ...). The session stays readable afterwards.
func (s *Session) Done() <-chan struct{} { return s.done }

// run is the terminal call. It ends the session when it returns.
func (s *Session) run() {
	defer close(s.done)
	defer s.m.wg.Done()
	var (
		code int
		err  error
	)
	func() {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("terminal failed: %v", r)
			}
		}()
		code, err = s.m.eng.Terminal(s.ctx, s.env, s.machine, api.TerminalSize{Cols: s.cols, Rows: s.rows}, &stream{s: s}, s.resize)
	}()
	// A shell that dies of a signal or a broken connection may have died with
	// its machine, whose stop the engine reports a moment later than the
	// shell's end. Which of the two a person is told matters: "exit 137" says
	// nothing, "the machine stopped" does.
	// (A shell that never said anything failed to start, and says that.)
	var machineGone string
	if s.ctx.Err() == nil && (err != nil || code >= 128) && s.Position() > 0 {
		machineGone = s.waitMachineGone()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != api.TerminalRunning {
		return // ended by a close, which gave the reason
	}
	switch cause := context.Cause(s.ctx); {
	case machineGone != "":
		s.endLocked(machineGone)
	case cause != nil && !errors.Is(cause, context.Canceled):
		s.endLocked(cause.Error())
	case err != nil && s.ctx.Err() == nil:
		s.m.log.Warn("terminal session failed", "session", s.id, "env", s.env, "machine", s.machine, "error", err)
		s.endLocked("the terminal failed: " + err.Error())
	case s.ctx.Err() != nil:
		s.endLocked("closed")
	default:
		s.state = api.TerminalExited
		s.exitCode = &code
		s.finishLocked()
	}
}

// waitMachineGone says why the machine's shells are gone, if it is going
// away: "the machine stopped" once its state says so, as soon as it does. The
// shell's connection ends before the state does, by the grace for a machine
// that nothing is known to take away (a guest that powers itself off), and
// for as long as the stop takes if one was asked for or reported
// (engine.WaitGone). "" if the machine stays.
func (s *Session) waitMachineGone() string {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-s.m.stop:
			cancel()
		case <-ctx.Done():
		}
	}()
	return engine.WaitGone(ctx, s.m.eng, s.env, s.machine, s.m.stopGrace, 100*time.Millisecond)
}

// endLocked ends a running session for a reason other than the shell's exit.
func (s *Session) endLocked(reason string) {
	if s.state != api.TerminalRunning {
		return
	}
	s.state = api.TerminalEnded
	s.reason = reason
	s.finishLocked()
}

func (s *Session) finishLocked() {
	s.keptTill = s.m.now().Add(s.m.keep)
	s.controller, s.ctlWatcher = api.ControllerClient, nil
	if s.shared {
		s.controller = api.ControllerPerson
	}
	s.ctlVersion++
	if !s.started {
		s.started = true
		close(s.firstOutput)
	}
	s.changed()
}

// End ends the session for a reason a person can read; the shell is killed
// (its terminal is closed). It returns at once: the session is then ended.
func (s *Session) End(reason string) {
	s.mu.Lock()
	s.endLocked(reason)
	s.mu.Unlock()
	s.cancel(context.Canceled)
}

// stream is what the engine's Terminal reads and writes: the shell's stdin
// and stdout.
type stream struct {
	s    *Session
	left []byte
}

func (st *stream) Read(p []byte) (int, error) {
	for len(st.left) == 0 {
		select {
		case d := <-st.s.in:
			st.left = d
		case <-st.s.ctx.Done():
			return 0, io.EOF
		}
	}
	n := copy(p, st.left)
	st.left = st.left[n:]
	return n, nil
}

func (st *stream) Write(p []byte) (int, error) {
	st.s.output(p)
	return len(p), nil
}

// output takes what the shell wrote.
func (s *Session) output(p []byte) {
	if len(p) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ring.write(p)
	s.lastOutput = s.m.now()
	if s.emu != nil {
		s.feedEmulator(p)
	}
	if !s.started {
		s.started = true
		close(s.firstOutput)
	}
	s.changed()
}

// feedEmulator gives output to the emulator and passes its answers on. A
// panic in the emulator, which would be a bug, switches it off for this
// session; the session itself carries on.
func (s *Session) feedEmulator(p []byte) {
	defer func() {
		if r := recover(); r != nil {
			s.m.log.Error("terminal emulator failed", "session", s.id, "panic", r)
			s.emu = nil
		}
	}()
	s.emu.Write(p)
	rep := s.emu.Replies()
	if s.shared && len(s.watchers) > 0 {
		// A person's browser answers for itself, as any terminal does; two
		// answers would be typed twice. Only a terminal nobody looks at is
		// answered here, so that the program doesn't wait for nobody.
		rep = nil
	}
	if len(rep) > 0 && s.takeReplyToken() {
		select {
		case s.in <- rep:
		default: // the shell isn't reading: drop it
		}
	}
}

// takeReplyToken limits the answers sent to the program to a few per second,
// so a program that asks all the time can't make the daemon type for it.
func (s *Session) takeReplyToken() bool {
	const rate, burst = 20.0, 10.0
	now := s.m.now()
	if s.replyAt.IsZero() {
		s.replyLeft = burst
	} else {
		s.replyLeft = min(burst, s.replyLeft+now.Sub(s.replyAt).Seconds()*rate)
	}
	s.replyAt = now
	if s.replyLeft < 1 {
		return false
	}
	s.replyLeft--
	return true
}

// sendInput queues bytes for the shell, in pieces.
func (s *Session) sendInput(ctx context.Context, data []byte) error {
	const piece = 4096
	for len(data) > 0 {
		n := min(len(data), piece)
		chunk := append([]byte(nil), data[:n]...)
		data = data[n:]
		t := time.NewTimer(s.m.inputTimeout)
		select {
		case s.in <- chunk:
			t.Stop()
		case <-s.done:
			t.Stop()
			return ErrEnded
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
			return ErrBusy
		}
	}
	return nil
}

// Send types data as the client that owns the session.
func (s *Session) Send(ctx context.Context, data []byte) error {
	s.mu.Lock()
	switch {
	case s.state != api.TerminalRunning:
		s.mu.Unlock()
		return ErrEnded
	case s.controller != api.ControllerClient:
		s.mu.Unlock()
		return ErrTakenOver
	}
	s.touch()
	s.mu.Unlock()
	return s.sendInput(ctx, data)
}

// ReadResult is what Read returns.
type ReadResult struct {
	Data []byte
	// From is where Data starts. It is later than asked for when Lost > 0.
	From int64
	// Next is where to read from next time.
	Next int64
	// Lost is how many bytes before From were gone from the buffer.
	Lost int64
	// More says that there is more output already, beyond max.
	More bool
}

// Read returns output from position from, at most max bytes, without waiting.
// A negative from means where this session's last Read ended, which is the
// start of the session at first.
func (s *Session) Read(from int64, max int) ReadResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.touch()
	return s.readLocked(from, max)
}

// Peek is Read that leaves the read position of terminal_read where it was: a
// script looks at the output without taking it from the tool.
func (s *Session) Peek(from int64, max int) ReadResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.touch()
	saved := s.readPos
	r := s.readLocked(from, max)
	s.readPos = saved
	return r
}

func (s *Session) readLocked(from int64, max int) ReadResult {
	if from < 0 {
		from = s.readPos
	}
	data, lost := s.ring.read(from, max)
	start := max2(from, s.ring.start())
	// Don't end in the middle of an escape sequence or a character: the next
	// read would begin with the rest of it.
	if len(data) == max && start+int64(len(data)) < s.ring.end {
		if c := safeCut(data); c > 0 {
			data = data[:c]
		}
	}
	r := ReadResult{Data: data, From: start, Next: start + int64(len(data)), Lost: lost}
	r.More = r.Next < s.ring.end
	s.readPos = r.Next
	return r
}

func max2(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// Position is where the next byte of output will land: what a reader that is
// caught up has read to.
func (s *Session) Position() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ring.end
}

// View is what the screen shows.
type View struct {
	Cols, Rows int
	// Lines are the rows of text, without trailing spaces; the empty rows at
	// the bottom are left out.
	Lines     []string
	CursorRow int
	CursorCol int
	// CursorVisible is false when the program hid the cursor.
	CursorVisible bool
	Title         string
	AltScreen     bool
	// AppCursorKeys, BracketedPaste: modes the program turned on.
	AppCursorKeys  bool
	BracketedPaste bool
	// Available is false if the emulator was switched off by a failure.
	Available bool
	Position  int64
}

// Screen returns what the terminal shows now.
func (s *Session) Screen() View {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.touch()
	v := View{Cols: s.cols, Rows: s.rows, Position: s.ring.end}
	if s.emu == nil {
		return v
	}
	v.Available = true
	lines := s.emu.Lines()
	n := len(lines)
	for n > 0 && lines[n-1] == "" {
		n--
	}
	v.Lines = lines[:n]
	v.CursorRow, v.CursorCol, v.CursorVisible = s.emu.Cursor()
	v.Title, v.AltScreen = s.emu.Title(), s.emu.AltScreen()
	v.AppCursorKeys, v.BracketedPaste = s.emu.AppCursorKeys(), s.emu.BracketedPaste()
	return v
}

// Resize changes the terminal's size.
func (s *Session) resizeTo(cols, rows int) {
	s.mu.Lock()
	if s.state != api.TerminalRunning || (cols == s.cols && rows == s.rows) {
		s.mu.Unlock()
		return
	}
	s.cols, s.rows = cols, rows
	if s.emu != nil {
		s.emu.Resize(cols, rows)
		s.cols, s.rows = s.emu.Size()
	}
	sz := api.TerminalSize{Cols: s.cols, Rows: s.rows}
	s.sizeVer++
	s.changed()
	s.mu.Unlock()
	select { // only the latest size matters
	case <-s.resize:
	default:
	}
	select {
	case s.resize <- sz:
	default:
	}
}

// ReadCursor is where this session's last Read ended: what a Read without a
// position continues from.
func (s *Session) ReadCursor() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readPos
}
