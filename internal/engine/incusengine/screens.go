package incusengine

import (
	"context"
	"io"
	"strings"
	"sync"
	"sync/atomic"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
)

// consoleUnavailable says why a machine has no console now, or "" if it has.
// The words are for a person: the web UI shows them where the button would be.
func consoleUnavailable(m api.Machine) string {
	switch {
	case m.Type != api.MachineVM:
		return "A container has no display of its own: open its desktop instead."
	case m.State == api.StateRunning:
		return ""
	case m.State == api.StateSaved:
		return "The machine is suspended: resume it to see its screen."
	case m.State == api.StateNotCreated:
		return "The machine has not been created yet: bring it up first."
	case m.State == api.StatePoweroff:
		return "The machine is stopped: bring it up to see its screen."
	default:
		return "The machine is not running (" + string(m.State) + ")."
	}
}

// ScreenInfos implements engine.Engine.
func (e *Engine) ScreenInfos(ctx context.Context, env, name string) ([]api.ScreenInfo, error) {
	m, err := e.machineRef(env, name)
	if err != nil {
		return nil, err
	}
	console := api.ScreenInfo{Kind: api.ScreenConsole, Available: true}
	if r := consoleUnavailable(m); r != "" {
		console.Available, console.Reason = false, r
	} else if err := e.requireReady(); err != nil {
		console.Available, console.Reason = false, err.Error()
	}
	return []api.ScreenInfo{console, e.desktopInfo(ctx, env, m)}, nil
}

// OpenScreen implements engine.Engine.
func (e *Engine) OpenScreen(ctx context.Context, env, name string, req api.ScreenRequest) (engine.Screen, error) {
	m, err := e.machineRef(env, name)
	if err != nil {
		return nil, err
	}
	switch req.Kind {
	case api.ScreenConsole:
		return e.openConsole(ctx, m, req)
	case api.ScreenDesktop:
		return e.openDesktop(ctx, env, m, req)
	}
	return nil, engine.Invalid(api.FieldErrors{{Pointer: "/kind", Reason: "must be console or desktop"}}, "unknown screen kind %q", req.Kind)
}

func (e *Engine) openConsole(ctx context.Context, m api.Machine, req api.ScreenRequest) (engine.Screen, error) {
	if r := consoleUnavailable(m); r != "" {
		return nil, engine.ConflictCode(api.CodeScreenUnavailable, "%s", r)
	}
	if err := e.requireReady(); err != nil {
		return nil, err
	}
	c, err := e.o.Incus.OpenVGAConsole(ctx, m.Instance, req.TakeOver)
	if err != nil {
		return nil, consoleError(m, err)
	}
	s := &consoleScreen{c: c, done: make(chan struct{})}
	go func() {
		select {
		case <-c.Done():
			// Incus ended it: another client took the console over, or the
			// machine went away. Closing it ourselves comes through Close.
			s.end("the console was closed by Incus: the machine stopped or another viewer took it over")
		case <-e.ctx.Done():
			s.Close()
			s.end("the daemon is shutting down")
		}
	}()
	return s, nil
}

// consoleError turns Incus's refusal of a console into one a person can
// act on. Incus gives most of them as a plain message with no code.
func consoleError(m api.Machine, err error) error {
	msg := err.Error()
	switch {
	case incus.IsUnavailable(err):
		// Incus being down is an outage, not a refusal of this console: its
		// message may contain "not running" too.
		return wrap(err)
	case incus.IsConsoleInUse(err):
		return engine.ConflictCode(api.CodeScreenInUse, "The console of %q is open in another session (another viewer here, or `incus console --type vga`). Take it over to use it here.", m.Name)
	case strings.Contains(msg, "SPICE is not supported"):
		return engine.ConflictCode(api.CodeScreenUnavailable, "This host's Incus can't show a virtual machine's screen: its QEMU has no SPICE support. (%s)", msg)
	case strings.Contains(msg, "not running"), strings.Contains(msg, "is frozen"), strings.Contains(msg, "only supported by virtual machines"):
		return engine.ConflictCode(api.CodeScreenUnavailable, "Incus says the console can't be opened now: %s.", strings.TrimSuffix(msg, "."))
	case incus.IsNotFound(err):
		return engine.NotFound("the instance of machine %q no longer exists", m.Name)
	case iapi.StatusErrorCheck(err, 403), strings.Contains(strings.ToLower(msg), "restricted"):
		// A restricted project or an instance setting forbids it; Incus's
		// message names which, so it is passed on as it is.
		return engine.ConflictCode(api.CodeScreenUnavailable, "Incus does not allow the console of %q: %s", m.Name, msg)
	}
	return wrap(err)
}

// consoleScreen is a vga console as an engine.Screen.
type consoleScreen struct {
	c    incus.Console
	once sync.Once
	done chan struct{}
	why  atomic.Value // string
}

func (s *consoleScreen) end(reason string) {
	s.once.Do(func() { s.why.Store(reason); close(s.done) })
}

func (s *consoleScreen) Kind() api.ScreenKind { return api.ScreenConsole }

// HasWindows: the console of a virtual machine is pixels only, until a guest
// agent that lists windows (a Windows guest's) says otherwise.
func (s *consoleScreen) HasWindows() bool { return false }

func (s *consoleScreen) Password() string      { return "" } // Incus's console has no password: its socket is the credential
func (s *consoleScreen) Done() <-chan struct{} { return s.done }
func (s *consoleScreen) Reason() string {
	r, _ := s.why.Load().(string)
	return r
}
func (s *consoleScreen) Close() { s.c.Close() }

func (s *consoleScreen) Channel(ctx context.Context, rw io.ReadWriteCloser) error {
	return s.c.Channel(ctx, rw)
}
