package mcpscript

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/moriyoshi/wei/internal/termsession"
)

// The limits of a script. Each is a number that a test holds to.
const (
	// MaxSource is the size of a script's text.
	MaxSource = 64 << 10
	// MaxOutput is how much a script may print, and how long its answer
	// may be; a script that prints more is stopped.
	MaxOutput = 64 << 10
	// DefaultTimeout and MaxTimeout bound the time a script runs, waiting
	// included.
	DefaultTimeout = 60 * time.Second
	MaxTimeout     = 10 * time.Minute
	// DefaultSteps is the step budget of the engine (see mruby.Config).
	// About 600 million steps run in a second, so this is some seconds of
	// computing: waiting in the terminal costs none.
	DefaultSteps = 4_000_000_000
	// DefaultMemory is the memory a script's engine may use.
	DefaultMemory = 64 << 20
	// PerOwner and Total are how many scripts run at once for one client and
	// in all.
	PerOwner = 2
	Total    = 4
)

// Errors of Run that mean it did not start.
var (
	ErrTooLarge  = errors.New("the script is too large")
	ErrBadSource = errors.New("the script is not valid text")
	ErrOwnerBusy = errors.New("this client already runs the most scripts it may")
	ErrBusy      = errors.New("the daemon already runs the most scripts it may")
	ErrClosed    = errors.New("the daemon is stopping")
	ErrNoEngine  = errors.New("this build of the daemon has no script engine")
)

// ErrGone is what Request.Screen returns when the screen is no longer there
// (it was closed, ended, or a person took it over): the script ends.
var ErrGone = errors.New("the screen is gone")

// Why a script was stopped from outside.
var (
	errTakenOver = errors.New("a person took over the terminal's keyboard")
	errGone      = errors.New("the terminal is gone")
)

// Status is how a run ended.
type Status string

const (
	Finished    Status = "finished"
	Failed      Status = "failed"    // the script raised
	TimedOut    Status = "timed_out" // the time limit
	Cancelled   Status = "cancelled" // the call was cancelled, or the client's token went
	OutOfSteps  Status = "out_of_steps"
	TooMuch     Status = "too_much_output"
	Exited      Status = "exited"
	TakenOver   Status = "taken_over" // a person took the keyboard
	TerminalEnd Status = "terminal_gone"
	Crashed     Status = "crashed" // the script's process died by itself
)

// Request is one script to run.
type Request struct {
	// Owner is the client, for the limits and for CancelOwner.
	Owner  string
	Source string
	// Timeout is the longest the script may run (0: DefaultTimeout).
	Timeout time.Duration
	// Terminal returns the terminal session. It is called again for every
	// operation of the script, and is where the owner, the token and the
	// environment are checked each time; an error ends the script.
	Terminal func() (*termsession.Session, error)
	// Screen is the script's screen, for a screen script (Terminal is nil
	// then). Every operation of the script on it ("screen.*" and "shot.*")
	// calls it, with the operation and its input; "check" is called for
	// sleeps. It is where the owner, the token, the environment and the
	// screen's lookup are checked each time. It returns OwnerGone's error for
	// a revoked token and ErrGone for a screen that ended; any other error is
	// the script's to see. What it returns never has text from the machine
	// that the script would not see anyway: the script's data is fenced by
	// whoever shows it.
	Screen func(ctx context.Context, op string, in []byte) ([]byte, error)
	// OwnerGone is the error Terminal returns when the client's token is no
	// longer valid, so that the script is told that and not that the
	// terminal is gone.
	OwnerGone error
}

// Result says what happened.
type Result struct {
	Status Status
	// Output is what the script printed (up to MaxOutput). Value is what it
	// gave to result, if it did.
	Output   string
	Value    string
	HasValue bool
	// Error is Ruby's report for a failed script, Line the script's line it
	// was raised at (0 when unknown).
	Error string
	Line  int
	// Reason is the plain-text reason for a stop from outside; it never has
	// text from the machine.
	Reason string
	Steps  uint64
	// Elapsed is how long it ran.
	Elapsed time.Duration
	// Sandbox says how the process was confined, for the log.
	Sandbox string
	// Stderr is what the process said on its own standard error, if it crashed.
	Stderr string
}

// Options configures a Manager.
type Options struct {
	// Command returns the command that runs the script process: the daemon's
	// own program, with the variable that makes it a worker.
	Command func() *exec.Cmd
	Log     *slog.Logger
	// The limits; zero means the constants above.
	PerOwner, Total int
	Steps, Memory   uint64
}

// Manager runs scripts and keeps their limits.
type Manager struct {
	o Options

	mu     sync.Mutex
	closed bool
	byOwn  map[string]int
	runs   map[*run]struct{}
	wg     sync.WaitGroup
}

// New makes a Manager.
func New(o Options) *Manager {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.PerOwner <= 0 {
		o.PerOwner = PerOwner
	}
	if o.Total <= 0 {
		o.Total = Total
	}
	if o.Steps == 0 {
		o.Steps = DefaultSteps
	}
	if o.Memory == 0 {
		o.Memory = DefaultMemory
	}
	return &Manager{o: o, byOwn: map[string]int{}, runs: map[*run]struct{}{}}
}

// run is a script that is running.
type run struct {
	owner  string
	cancel context.CancelCauseFunc
}

// Running is how many scripts run now.
func (m *Manager) Running() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.runs)
}

// CancelOwner stops the scripts of a client at once (its token was revoked).
func (m *Manager) CancelOwner(owner, reason string) int {
	m.mu.Lock()
	var rs []*run
	for r := range m.runs {
		if r.owner == owner {
			rs = append(rs, r)
		}
	}
	m.mu.Unlock()
	for _, r := range rs {
		r.cancel(errors.New(reason))
	}
	return len(rs)
}

// Shutdown stops every script and refuses new ones.
func (m *Manager) Shutdown(ctx context.Context) {
	m.mu.Lock()
	m.closed = true
	var rs []*run
	for r := range m.runs {
		rs = append(rs, r)
	}
	m.mu.Unlock()
	for _, r := range rs {
		r.cancel(ErrClosed)
	}
	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

func (m *Manager) admit(owner string, r *run) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case m.closed:
		return ErrClosed
	case m.byOwn[owner] >= m.o.PerOwner:
		return ErrOwnerBusy
	case len(m.runs) >= m.o.Total:
		return ErrBusy
	}
	m.byOwn[owner]++
	m.runs[r] = struct{}{}
	m.wg.Add(1)
	return nil
}

func (m *Manager) leave(owner string, r *run) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.byOwn[owner]--
	if m.byOwn[owner] <= 0 {
		delete(m.byOwn, owner)
	}
	delete(m.runs, r)
	m.wg.Done()
}

// Run runs a script and returns when it has ended, for whatever reason:
// finished, failed, out of time, out of steps, cancelled with ctx, or stopped
// because the client's token went or a person took the keyboard. The process
// is gone when it returns.
func (m *Manager) Run(ctx context.Context, req Request) (Result, error) {
	switch {
	case req.Terminal == nil && req.Screen == nil:
		return Result{}, errors.New("the script has neither a terminal nor a screen")
	case len(req.Source) > MaxSource:
		return Result{}, fmt.Errorf("%w: at most %d bytes", ErrTooLarge, MaxSource)
	case !utf8.ValidString(req.Source) || strings.ContainsRune(req.Source, 0):
		return Result{}, fmt.Errorf("%w: it has bytes that are not UTF-8 text, or a NUL", ErrBadSource)
	case strings.TrimSpace(req.Source) == "":
		return Result{}, fmt.Errorf("%w: it is empty", ErrBadSource)
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	timeout = min(timeout, MaxTimeout)

	rctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	r := &run{owner: req.Owner, cancel: cancel}
	if err := m.admit(req.Owner, r); err != nil {
		return Result{}, err
	}
	defer m.leave(req.Owner, r)

	start := time.Now()
	tctx, tcancel := context.WithTimeout(rctx, timeout)
	defer tcancel()
	res := m.exec(tctx, rctx, cancel, req, timeout)
	res.Elapsed = time.Since(start)
	// Never the script's text, its output or its error: what a script says may
	// be what the machine wrote, or a password.
	m.o.Log.Info("script ended", "owner", req.Owner, "status", res.Status, "steps", res.Steps, "elapsed", res.Elapsed.Round(time.Millisecond),
		"sandbox", res.Sandbox, "source_bytes", len(req.Source), "output_bytes", len(res.Output))
	return res, nil
}

var lineRe = regexp.MustCompile(`\bscript:(\d+)`)

// lineOf finds the script's line in Ruby's report.
func lineOf(report string) int {
	if m := lineRe.FindStringSubmatch(report); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	return 0
}

// limited keeps the first max bytes of what it is given and says whether
// more came.
type limited struct {
	mu   sync.Mutex // the process may still write while the call reads
	buf  bytes.Buffer
	max  int
	over bool
}

func (l *limited) add(p []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	room := l.max - l.buf.Len()
	if len(p) > room {
		l.over = true
		p = p[:max(room, 0)]
	}
	l.buf.Write(p)
}

func (l *limited) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// validText cuts s to valid UTF-8, for text that goes to the client.
func validText(b []byte) string { return strings.ToValidUTF8(string(b), "�") }
