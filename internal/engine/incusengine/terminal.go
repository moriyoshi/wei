package incusengine

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
)

// Terminal implements engine.Engine: an interactive login shell of the SSH
// user, run through Incus exec so it works even if the guest has no SSH
// server. When the client leaves, the shell is ended in the guest rather than
// left behind.
func (e *Engine) Terminal(ctx context.Context, env, name string, size api.TerminalSize, stream io.ReadWriter, resize <-chan api.TerminalSize) (int, error) {
	m, err := e.machineRef(env, name)
	if err != nil {
		return 0, err
	}
	if m.State != api.StateRunning {
		return 0, engine.Conflict("machine %q is not running", name)
	}
	if err := e.requireReady(); err != nil {
		return 0, err
	}
	inst := e.instanceFor(env, name)
	var g machine.GuestRecord
	if inst == nil || !machine.Decode(inst.Config, machine.KeyGuest, &g) || g.Name == "" {
		return 0, engine.Conflict("machine %q has not finished its setup; run `up` again", name)
	}
	if machine.TraitsOfConfig(inst.ExpandedConfig).OS == agentapi.OSWindows {
		code, err := e.windowsTerminal(ctx, inst.Name, g, size, stream, resize)
		return code, e.terminalEnd(ctx, env, name, err)
	}
	shell := g.Shell
	if shell == "" {
		shell = "/bin/sh"
	}

	tctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// The guest process ends when tctx does. A client that closes its side
	// makes Read fail, which is the signal to end the shell.
	left := make(chan struct{})
	var once sync.Once
	in := readFunc(func(p []byte) (int, error) {
		n, err := stream.Read(p)
		if err != nil {
			once.Do(func() { close(left); cancel() })
		}
		return n, err
	})
	sizes := make(chan [2]int, 8)
	go func() {
		defer close(sizes)
		for {
			select {
			case s, ok := <-resize:
				if !ok {
					return
				}
				select {
				case sizes <- [2]int{s.Cols, s.Rows}:
				case <-tctx.Done():
					return
				}
			case <-tctx.Done():
				return
			}
		}
	}()
	env2 := map[string]string{"HOME": g.Home, "USER": g.Name, "LOGNAME": g.Name, "SHELL": shell, "TERM": "xterm-256color"}
	// With agent forwarding on, the shell gets a socket whose connections go to the daemon, which decides what is signed.
	if sess := e.beginSSHAgent(tctx, env, name, g.Name, ""); sess != nil {
		defer sess.Close()
		for k, v := range sess.Env {
			env2[k] = v
		}
	}
	// While telemetry is on for the machine, so does what the shell starts send it to the guest agent (a login shell: the user's
	// own profile can still change this).
	for k, v := range e.telemetryShellEnv(env, name) {
		env2[k] = v
	}
	// While a desktop runs, a program started from this shell can draw on it.
	// What it needs is the guest agent's to say (the same variables the
	// launcher and the profile script of ssh logins have), so that every way
	// into the machine's shell agrees.
	argv := []string{shell, "-l"}
	if st, ok := e.desktopRunning(tctx, inst.Name, g.Name); ok {
		for k, v := range st.Env {
			if k != "XDG_RUNTIME_DIR" { // see desktopArgv
				env2[k] = v
			}
		}
		argv = desktopArgv(st.RuntimeDir, argv)
	}
	code, err := e.o.Incus.Exec(tctx, inst.Name, incus.ExecSpec{
		Argv: argv, Dir: g.Home,
		Env: env2,
		UID: uint32(g.UID), GID: uint32(g.GID), UserSet: true,
		Interactive: true, Width: size.Cols, Height: size.Rows,
	}, incus.ExecIO{Stdin: in, Stdout: stream, Resize: sizes})
	select {
	case <-left:
		// The client closed the terminal; that is not an error.
		return 0, nil
	default:
	}
	if err != nil {
		if errors.Is(err, context.Canceled) && ctx.Err() == nil {
			return 0, nil
		}
		return 0, e.terminalEnd(ctx, env, name, err)
	}
	return code, nil
}

// terminalEnd is the error of a terminal that failed: the machine's going away
// under it is told as that (and is not a failure of the terminal), anything
// else as it was.
func (e *Engine) terminalEnd(ctx context.Context, env, name string, err error) error {
	if err != nil && ctx.Err() == nil && e.machineLeaving(env, name) {
		return engine.ConflictCode(api.CodeScreenUnavailable, "The machine stopped, is restarting, or its guest agent was just replaced.")
	}
	return wrap(err)
}

type readFunc func(p []byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }

// desktopArgv starts the login shell through a small sh that gives it an
// XDG_RUNTIME_DIR only when it has none: the directory the system made for the
// user (/run/user/UID, where systemctl --user, PipeWire and others live) if
// there is one, else the desktop's own. Incus's exec runs no PAM, so the
// variable is normally unset here, and replacing a real one would break
// everything that depends on it.
func desktopArgv(runtimeDir string, shell []string) []string {
	const script = `if [ -z "$XDG_RUNTIME_DIR" ]; then
  if [ -d "/run/user/$(id -u)" ]; then XDG_RUNTIME_DIR="/run/user/$(id -u)"; else XDG_RUNTIME_DIR="$1"; fi
  export XDG_RUNTIME_DIR
fi
shift
exec "$@"`
	return append([]string{"/bin/sh", "-c", script, "sh", runtimeDir}, shell...)
}

// windowsTerminal is Terminal for a Windows machine. Incus's agent there starts
// every command as SYSTEM and takes no user, so the shell is started by our
// agent's `shell` command inside the console Incus made for it, which runs
// PowerShell as the machine's user.
func (e *Engine) windowsTerminal(ctx context.Context, instance string, g machine.GuestRecord, size api.TerminalSize, stream io.ReadWriter, resize <-chan api.TerminalSize) (int, error) {
	// The agent upgrade of this machine waits until the terminal is closed.
	defer e.windowsTerminalOpen(instance)()
	tctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Over the daemon's one session to the machine when there is one: each
	// terminal through Incus's exec is a new connection to the machine's Incus
	// agent, and that agent stops answering after a few dozen of them.
	if sa, ok := e.o.Agents.Client(instance).(incus.ShellAgent); ok {
		sh, err := sa.OpenShell(tctx, host.ShellSpec{User: g.Name, Cols: size.Cols, Rows: size.Rows})
		if err == nil {
			return e.pumpShell(ctx, tctx, cancel, sh, stream, resize)
		}
		if !errors.Is(err, host.ErrShellUnsupported) {
			// Not the exec below: that is what brings the stall back.
			if ctx.Err() != nil {
				return 0, ctx.Err()
			}
			return 0, wrap(err)
		}
	}
	left := make(chan struct{})
	var once sync.Once
	in := readFunc(func(p []byte) (int, error) {
		n, err := stream.Read(p)
		if err != nil {
			once.Do(func() { close(left); cancel() })
		}
		return n, err
	})
	sizes := make(chan [2]int, 8)
	go func() {
		defer close(sizes)
		for {
			select {
			case s, ok := <-resize:
				if !ok {
					return
				}
				select {
				case sizes <- [2]int{s.Cols, s.Rows}:
				case <-tctx.Done():
					return
				}
			case <-tctx.Done():
				return
			}
		}
	}()
	lay := agentapi.LayoutFor(agentapi.OSWindows)
	if la, ok := e.o.Agents.Client(instance).(interface {
		Layout(context.Context) (agentapi.Layout, error)
	}); ok {
		if l, err := la.Layout(tctx); err == nil {
			lay = l
		}
	}
	code, err := e.o.Incus.Exec(tctx, instance, incus.ExecSpec{
		Argv: []string{lay.InstallPath, "shell", "--user", g.Name}, Dir: `C:\`,
		Interactive: true, Width: size.Cols, Height: size.Rows,
	}, incus.ExecIO{Stdin: in, Stdout: stream, Resize: sizes})
	select {
	case <-left:
		return 0, nil
	default:
	}
	if err != nil {
		if errors.Is(err, context.Canceled) && ctx.Err() == nil {
			return 0, nil
		}
		return 0, wrap(err)
	}
	return code, nil
}

// pumpShell connects a terminal's stream to a shell of the machine's agent
// session: the client's input and sizes go in, the output comes back, and the
// exit status is the shell's. A client that leaves ends the shell; that is not
// an error.
func (e *Engine) pumpShell(ctx, tctx context.Context, cancel context.CancelFunc, sh host.ShellConn, stream io.ReadWriter, resize <-chan api.TerminalSize) (int, error) {
	defer sh.Close()
	var left atomic.Bool
	go func() { // the daemon or the caller ends the terminal
		<-tctx.Done()
		sh.Close()
	}()
	go func() { // keystrokes
		buf := make([]byte, 4096)
		for {
			n, err := stream.Read(buf)
			if n > 0 {
				if _, werr := sh.Write(buf[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				left.Store(true)
				cancel() // ends the shell: the client has gone
				return
			}
		}
	}()
	go func() {
		for {
			select {
			case s, ok := <-resize:
				if !ok {
					return
				}
				_ = sh.Resize(s.Cols, s.Rows)
			case <-tctx.Done():
				return
			}
		}
	}()
	_, copyErr := io.Copy(stream, sh)
	if left.Load() {
		return 0, nil
	}
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	code, err := sh.Wait()
	if left.Load() {
		return 0, nil
	}
	if err != nil {
		return 0, wrap(err)
	}
	if copyErr != nil && !errors.Is(copyErr, io.EOF) {
		return 0, wrap(copyErr)
	}
	return code, nil
}
