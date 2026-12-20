// Package vagrantcli is the Vagrant-compatible command-line client of
// wei: the same commands, options and conventions as Vagrant, on
// top of the provisioning API.
//
// The CLI reads the Vagrantfile (internal/vagrantfile runs it with Ruby), maps
// it to an api.EnvironmentSpec, sends it to the daemon and follows the
// operations that the daemon starts. The daemon never reads a Vagrantfile.
// What only the CLI can do (triggers, Ansible on the host, ssh) happens here,
// between the daemon's calls.
//
// Everything was written from Vagrant's public documentation. Don't copy code
// or message texts from Vagrant: since version 2.4 its licence doesn't allow
// this use.
package vagrantcli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/alecthomas/kong"
	"golang.org/x/term"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
	"github.com/moriyoshi/wei/internal/product"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

// Loader evaluates a Vagrantfile. vagrantfile.Load is the real one.
type Loader func(ctx context.Context, o vagrantfile.Options) (*vagrantfile.Config, error)

// App is the command-line client with everything it takes from the process
// around it, so that tests can replace each piece.
type App struct {
	// Prog is the name the program was started as. Messages that show a
	// command use it, because users may link the program as `vagrant`.
	Prog    string
	Version string

	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer

	Getenv func(string) string
	Getwd  func() (string, error)
	Now    func() time.Time
	// Loader evaluates Vagrantfiles.
	Loader Loader
	// IsTerminal says whether a stream (an *os.File) is a terminal.
	IsTerminal func(any) bool
	// ReadSecret reads a line from a terminal without echoing it (the stream
	// is a *os.File), for the product key.
	ReadSecret func(any) (string, error)
	LookPath   func(string) (string, error)
	// Command makes a host command. Tests replace it to see what would run.
	Command func(ctx context.Context, name string, args ...string) *exec.Cmd
	// HTTP fetches remote scripts and boxes.
	HTTP *http.Client
	// Signals delivers interrupts; nil installs the process's own.
	Signals chan os.Signal
	// Geteuid, Getegid and Home describe the user.
	Geteuid func() int
	Getegid func() int
	Home    func() (string, error)
}

// New returns an App for the running process.
func New(prog string) *App {
	if prog == "" {
		prog = product.CLIName
	}
	return &App{
		Prog: prog, Version: product.Version,
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
		Getenv: os.Getenv, Getwd: os.Getwd, Now: time.Now,
		Loader: vagrantfile.Load,
		IsTerminal: func(v any) bool {
			f, ok := v.(*os.File)
			return ok && term.IsTerminal(int(f.Fd()))
		},
		ReadSecret: func(v any) (string, error) {
			f, ok := v.(*os.File)
			if !ok {
				return "", errors.New("no terminal to read from")
			}
			b, err := term.ReadPassword(int(f.Fd()))
			return string(b), err
		},
		LookPath: exec.LookPath,
		Command: func(ctx context.Context, name string, args ...string) *exec.Cmd {
			return exec.CommandContext(ctx, name, args...)
		},
		HTTP:    &http.Client{Timeout: 5 * time.Minute},
		Geteuid: os.Geteuid, Getegid: os.Getegid, Home: os.UserHomeDir,
	}
}

// exitError ends a command with a given status; Msg, if any, is printed first.
type exitError struct {
	Code int
	Msg  string
}

func (e *exitError) Error() string { return e.Msg }

// failure is an error whose message is meant for the user as it stands.
type failure struct{ msg string }

func (e *failure) Error() string { return e.msg }

func failf(format string, a ...any) error { return &failure{fmt.Sprintf(format, a...)} }

// session is one run of the program.
type session struct {
	a      *App
	ctx    context.Context
	cancel context.CancelFunc
	ui     *ui
	kctx   *kong.Context
	g      *Globals // the options every command takes
	rest   []string // what followed `--`
	args   []string // the whole command line, as the Vagrantfile sees it as ARGV

	cl     *client.Client
	socket string
	server api.Server

	proj    *project
	projErr error
	projSet bool

	cfg    *vagrantfile.Config
	cfgErr error
	loaded bool

	noTTY bool

	// lastMap is the Vagrantfile as last mapped, for translating the
	// daemon's complaints about the spec.
	lastMap *mapped

	sig *sigState
}

// Run runs the program with its arguments (without the program name) and
// returns the exit status.
func (a *App) Run(ctx context.Context, args []string) int {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s := &session{a: a, ctx: ctx, cancel: cancel, args: args}
	return s.run(args)
}

func (s *session) run(args []string) int {
	a := s.a
	cli := &CLI{}
	k, err := s.newParser(cli)
	if err != nil {
		fmt.Fprintf(a.Stderr, "%s: %v\n", a.Prog, err)
		return 1
	}
	if len(args) == 0 {
		s.setupUI(nil)
		s.parse(k, []string{"--help"})
		return 1
	}
	kargs, rest := splitArgs(k, args)
	ctx, code, done := s.parse(k, kargs)
	if done {
		return code
	}
	s.kctx, s.g, s.rest = ctx, &cli.Globals, rest
	s.setupUI(s.g)
	if n := ctx.Selected(); n != nil && !n.Passthrough {
		if prov := a.Getenv("VAGRANT_DEFAULT_PROVIDER"); prov != "" && prov != "incus" {
			s.ui.Warn("", fmt.Sprintf("VAGRANT_DEFAULT_PROVIDER is %q; the only provider here is \"incus\", which is used.", prov))
		}
	}
	s.installSignals()
	defer s.sig.stop()
	if err := ctx.Run(); err != nil {
		return s.report(err)
	}
	return 0
}

// setupUI builds the printer from the global options and the environment.
func (s *session) setupUI(g *Globals) {
	a := s.a
	if s.ui != nil {
		return
	}
	mr, stamp, noTTY := false, false, false
	var colorOpt *bool
	if g != nil {
		mr, stamp, noTTY, colorOpt = g.MachineReadable, g.Timestamp, g.NoTTY, g.Color
	}
	color := false
	if colorOpt != nil {
		color = *colorOpt
	} else {
		switch {
		case a.Getenv("NO_COLOR") != "" || a.Getenv("VAGRANT_NO_COLOR") != "":
			color = false
		case a.Getenv("VAGRANT_FORCE_COLOR") != "":
			color = true
		default:
			color = a.IsTerminal(a.Stdout) && a.Getenv("TERM") != "dumb"
		}
	}
	if mr {
		color = false
	}
	s.noTTY = noTTY
	s.ui = newUI(a.Stdout, a.Stderr, color, mr, stamp, a.Now)
}

// cmdName is the command that runs, as the first word typed (`box` for `box add`).
func (s *session) cmdName() string {
	if s.kctx == nil {
		return ""
	}
	name, _, _ := strings.Cut(s.kctx.Command(), " ")
	return name
}

// interactive says whether we may ask questions and draw on a terminal.
func (s *session) interactive() bool {
	return !s.noTTY && s.a.IsTerminal(s.a.Stdin)
}

// report prints an error and returns the exit status.
func (s *session) report(err error) int {
	var ee *exitError
	if errors.As(err, &ee) {
		if ee.Msg != "" {
			s.ui.Error(ee.Msg)
		}
		return ee.Code
	}
	var ue *usageError
	if errors.As(err, &ue) {
		s.usageTo(s.a.Stderr, s.kctx)
		fmt.Fprintf(s.a.Stderr, "%s: error: %s\n", s.a.Prog, ue.msg)
		return 1
	}
	if errors.Is(err, context.Canceled) && s.ctx.Err() != nil {
		return 1 // interrupted: the message was printed
	}
	s.ui.Error(s.explain(err))
	return 1
}

// --- The daemon -----------------------------------------------------------

func (s *session) socketPath() string {
	if v := s.g.Socket; v != "" {
		return v
	}
	if v := s.a.Getenv(product.SocketEnv); v != "" {
		return v
	}
	return product.SocketPath
}

// daemon connects to the provisioning daemon and checks that it is the right
// version. With needIncus, an Incus that isn't ready is an error; without, a
// warning.
func (s *session) daemon(needIncus bool) error {
	if s.cl == nil {
		s.socket = s.socketPath()
		s.cl = client.NewUnix(s.socket)
		ctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
		defer cancel()
		srv, err := s.cl.Server(ctx)
		if err != nil {
			s.cl = nil
			return err
		}
		if srv.APIVersion != api.Version {
			s.cl = nil
			return failf("the daemon speaks version %s of the API; this program speaks %s. Install matching versions of %s and %s.",
				srv.APIVersion, api.Version, product.DaemonName, s.a.Prog)
		}
		s.server = srv
	}
	if !s.server.Host.IncusReady {
		why := s.server.Host.IncusError
		if why == "" {
			why = "it is still starting or being set up"
		}
		if needIncus {
			return failf("Incus isn't ready yet: %s. Wait a moment and try again.", why)
		}
		s.ui.WarnOnce("incus-not-ready", "", "Incus isn't ready yet ("+why+"); the information may be incomplete.")
	}
	return nil
}

// explain turns an error into a message that says what to do.
func (s *session) explain(err error) string {
	var f *failure
	var ce *client.Error
	var fe *client.FailedError
	switch {
	case errors.As(err, &f):
		return f.msg
	case errors.Is(err, os.ErrPermission):
		return fmt.Sprintf("Permission denied on %s. Access is by file permissions: add yourself to the %s group (`sudo usermod -aG %s $USER`), then log in again.",
			s.socketPath(), product.SocketGroup, product.SocketGroup)
	case client.IsUnavailable(err):
		return fmt.Sprintf("%s isn't running: nothing is listening on %s. Start it with `sudo systemctl start %s`.", product.DaemonName, s.socketPath(), product.DaemonName)
	case errors.As(err, &fe):
		if fe.Operation.Error != "" {
			return fe.Operation.Error
		}
		return fe.Error()
	case errors.As(err, &ce):
		switch ce.StatusCode {
		case http.StatusServiceUnavailable:
			return fmt.Sprintf("The daemon isn't ready: %s. Wait a moment and try again.", ce.Message)
		case http.StatusUnauthorized, http.StatusForbidden:
			return fmt.Sprintf("The daemon refused the request: %s. Is your user in the %s group?", ce.Message, product.SocketGroup)
		case http.StatusConflict:
			if id, ok := client.BusyOperation(err); ok {
				return s.busyMessage(id, ce.Message)
			}
		}
		if len(ce.Fields) > 0 {
			return s.fieldMessage(ce)
		}
		return ce.Message
	}
	var ne interface{ Timeout() bool }
	if errors.As(err, &ne) && ne.Timeout() {
		return "The daemon didn't answer in time."
	}
	return err.Error()
}

func (s *session) busyMessage(id, msg string) string {
	what := ""
	if s.cl != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), 5*time.Second)
		defer cancel()
		if op, err := s.cl.GetOperation(ctx, id); err == nil {
			what = fmt.Sprintf(" (%s, started %s ago)", op.Action, time.Since(op.CreatedAt).Round(time.Second))
		}
	}
	return fmt.Sprintf("%s\nThe machine is busy with operation %s%s. Wait for it, watch it with `%s operation %s`, or stop it with `%s operation --cancel %s`.",
		msg, id, what, s.a.Prog, id, s.a.Prog, id)
}

// --- Interrupts -----------------------------------------------------------

// sigState decides what an interrupt means. While operations run, the first
// one asks the daemon to cancel them, and the second stops waiting. While a
// child such as ssh owns the terminal, interrupts are left to it. Otherwise
// the program ends.
//
// A request that starts an operation is in flight before the program knows the
// operation's id (starting counts those). An interrupt in that time is not
// lost and does not abandon the operation, which the daemon is making: the
// first one is remembered (early) and cancels the operation as soon as its id
// is known.
type sigState struct {
	mu       sync.Mutex
	ch       chan os.Signal
	done     chan struct{}
	ops      map[string]bool
	children int
	starting int
	early    bool
	presses  int
	s        *session
}

func (s *session) installSignals() {
	st := &sigState{ops: map[string]bool{}, done: make(chan struct{}), s: s}
	st.ch = s.a.Signals
	if st.ch == nil {
		st.ch = make(chan os.Signal, 4)
		signal.Notify(st.ch, os.Interrupt, syscall.SIGTERM)
	}
	s.sig = st
	go func() {
		for {
			select {
			case <-st.done:
				return
			case <-st.ch:
				st.press()
			}
		}
	}()
}

func (st *sigState) stop() {
	if st == nil {
		return
	}
	select {
	case <-st.done:
	default:
		close(st.done)
	}
	if st.s.a.Signals == nil {
		signal.Stop(st.ch)
	}
}

func (st *sigState) press() {
	st.mu.Lock()
	var ids []string
	for id := range st.ops {
		ids = append(ids, id)
	}
	children := st.children
	st.presses++
	n := st.presses
	inFlight := st.starting > 0 && len(ids) == 0
	starting := inFlight && n == 1
	if starting {
		st.early = true
	}
	st.mu.Unlock()
	s := st.s
	switch {
	case starting:
		s.ui.Say("Cancelling... (press Ctrl-C again to stop waiting; the daemon then finishes cancelling by itself)")
	case len(ids) > 0 && n == 1:
		s.ui.Say("Cancelling... (press Ctrl-C again to stop waiting; the daemon then finishes cancelling by itself)")
		go func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), 15*time.Second)
			defer cancel()
			for _, id := range ids {
				_ = s.cl.CancelOperation(ctx, id)
			}
		}()
	case inFlight:
		s.ui.Warn("", fmt.Sprintf("Stopped waiting before the daemon named the operation. It may still be running there; `%s operation --cancel ID` cancels one that you find.", s.a.Prog))
		s.cancel()
	case len(ids) > 0:
		sortStrings(ids)
		s.ui.Warn("", fmt.Sprintf("Stopped waiting. The operation(s) %s may still be running on the daemon. Look at one again with `%s operation ID`, or cancel it with `%s operation --cancel ID`.",
			strings.Join(ids, ", "), s.a.Prog, s.a.Prog))
		s.cancel()
	case children > 0:
		// ssh and friends get the interrupt themselves.
	default:
		s.cancel()
	}
}

// begin and ended bracket a request that starts an operation. ended says what the request made (id "": nothing), and tracks it in the same
// step, so that no interrupt falls between the two.
func (st *sigState) begin() { st.mu.Lock(); st.starting++; st.mu.Unlock() }
func (st *sigState) ended(id string) {
	st.mu.Lock()
	st.starting--
	st.mu.Unlock()
	if id != "" {
		st.track(id)
	} else {
		st.mu.Lock()
		st.early = false
		st.mu.Unlock()
	}
}

// track starts watching an operation. An interrupt that came before its id was known cancels it now.
func (st *sigState) track(id string) {
	st.mu.Lock()
	_, known := st.ops[id]
	st.ops[id] = true
	early := st.early
	st.early = false
	if early {
		st.presses = 1 // the first press is spent; the next one stops waiting
	} else if !known {
		st.presses = 0
	}
	st.mu.Unlock()
	if early {
		s := st.s
		go func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), 15*time.Second)
			defer cancel()
			_ = s.cl.CancelOperation(ctx, id)
		}()
	}
}
func (st *sigState) untrack(id string) { st.mu.Lock(); delete(st.ops, id); st.mu.Unlock() }
func (st *sigState) child(delta int) {
	st.mu.Lock()
	st.children += delta
	st.mu.Unlock()
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// abbreviate shortens a path under the home folder, for messages.
func (s *session) display(path string) string {
	if wd, err := s.a.Getwd(); err == nil {
		if rel, err := filepath.Rel(wd, path); err == nil && !strings.HasPrefix(rel, "..") {
			return rel
		}
	}
	return path
}
