// Package tstrial is the trial's own scaffolding: an engine that runs a
// machine's shell, commands and ports on this computer (so that OpenSSH and
// Tailscale can be tested against real programs without Incus), and the
// control server of Tailscale's test suite. It is not part of the product.
package tstrial

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/engine"
)

// Local is a one-machine engine on this computer.
type Local struct {
	// Env, Machine, User, Home describe the machine.
	Env, Machine, User, Home string
	// Many: every machine whose name starts with Machine is this machine too (a lab with many members).
	Many bool
	// OnLink, when set, is what OpenLink does: it returns the daemon's end of the
	// link stream (the test holds the other end) and sees the configuration.
	OnLink func(cfg agentapi.LinkConfig) (net.Conn, error)
	// OnUnlink is called by RemoveLink.
	OnUnlink func()
	// Stopped makes the machine refuse sessions as a stopped one does.
	mu      sync.Mutex
	stopped bool
}

// OpenLink implements engine.Linker.
func (l *Local) OpenLink(_ context.Context, env, machine string, cfg agentapi.LinkConfig) (net.Conn, error) {
	if err := l.check(env, machine); err != nil {
		return nil, err
	}
	if l.OnLink == nil {
		return nil, engine.Conflict("the machine has no link in this fixture")
	}
	return l.OnLink(cfg)
}

// RemoveLink implements engine.Linker.
func (l *Local) RemoveLink(_ context.Context, env, machine string) error {
	if l.OnUnlink != nil {
		l.OnUnlink()
	}
	return nil
}

// SetStopped makes the machine stopped or running.
func (l *Local) SetStopped(v bool) {
	l.mu.Lock()
	l.stopped = v
	l.mu.Unlock()
}

func (l *Local) check(env, machine string) error {
	if !l.is(env, machine) {
		return engine.NotFound("no machine named %q in environment %q", machine, env)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped {
		return engine.Conflict("machine %q is not running", machine)
	}
	return nil
}

// GetMachine implements narrow.Engine.
func (l *Local) GetMachine(_ context.Context, env, machine string) (api.Machine, error) {
	if !l.is(env, machine) {
		return api.Machine{}, engine.NotFound("no machine named %q in environment %q", machine, env)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	st := api.StateRunning
	if l.stopped {
		st = api.StatePoweroff
	}
	return api.Machine{Name: api.Name(machine), State: st}, nil
}

// MachineID implements narrow.Engine.
func (l *Local) MachineID(context.Context, string, string) (string, error) { return "local", nil }

// GuestUser implements engine.Narrow.
func (l *Local) GuestUser(_ context.Context, env, machine string) (string, error) {
	if err := l.check(env, machine); err != nil {
		return "", err
	}
	return l.User, nil
}

func (l *Local) environ(term bool) []string {
	e := []string{"HOME=" + l.Home, "USER=" + l.User, "LOGNAME=" + l.User, "SHELL=/bin/bash", "PATH=" + os.Getenv("PATH")}
	if term {
		e = append(e, "TERM=xterm-256color")
	}
	return e
}

// Terminal implements narrow.Engine: bash on a pseudo terminal.
func (l *Local) Terminal(ctx context.Context, env, machine string, size api.TerminalSize, stream io.ReadWriter, resize <-chan api.TerminalSize) (int, error) {
	if err := l.check(env, machine); err != nil {
		return 0, err
	}
	cmd := exec.Command("/bin/bash", "-l")
	cmd.Dir, cmd.Env = l.Home, l.environ(true)
	f, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: uint16(size.Cols), Rows: uint16(size.Rows)})
	if err != nil {
		return 0, err
	}
	defer f.Close()
	stop := context.AfterFunc(ctx, func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); _ = cmd.Process.Kill() })
	defer stop()
	go func() {
		for sz := range resize {
			_ = pty.Setsize(f, &pty.Winsize{Cols: uint16(sz.Cols), Rows: uint16(sz.Rows)})
		}
	}()
	go func() { _, _ = io.Copy(f, stream) }()
	_, _ = io.Copy(stream, f)
	err = cmd.Wait()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	return 0, err
}

// Exec implements engine.Narrow.
func (l *Local) Exec(ctx context.Context, env, machine string, req engine.ExecRequest, s engine.ExecStreams) (int, error) {
	if err := l.check(env, machine); err != nil {
		return 0, err
	}
	cmd := exec.Command("/bin/bash", "-l", "-c", req.Command)
	cmd.Dir, cmd.Env = l.Home, l.environ(false)
	cmd.Stdout, cmd.Stderr = s.Stdout, s.Stderr
	if s.Stdin != nil {
		// Our own copy, so that Wait does not wait for it: a client that keeps its
		// input open must not keep the command's end from being reported.
		w, err := cmd.StdinPipe()
		if err != nil {
			return 0, err
		}
		go func() {
			_, _ = io.Copy(w, s.Stdin)
			_ = w.Close()
		}()
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Without this, Wait would wait for the copy of stdin to end, and a client
	// that keeps its input open would keep the command from being reported.
	cmd.WaitDelay = 100 * time.Millisecond
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			select {
			case sig := <-req.Signals:
				_ = syscall.Kill(-cmd.Process.Pid, syscall.Signal(sig))
			case <-ctx.Done():
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				return
			case <-done:
				return
			}
		}
	}()
	err := cmd.Wait()
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil // the command ended; only the copy of its input was still open
		if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() != 0 {
			return cmd.ProcessState.ExitCode(), nil
		}
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal()), nil
		}
		return ee.ExitCode(), nil
	}
	return 0, err
}

// DialPort implements engine.Narrow.
func (l *Local) DialPort(ctx context.Context, env, machine string, port int) (net.Conn, error) {
	if err := l.check(env, machine); err != nil {
		return nil, err
	}
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if errors.Is(err, syscall.ECONNREFUSED) {
		return nil, engine.ErrPortRefused
	}
	return c, err
}

func (l *Local) is(env, machine string) bool {
	return env == l.Env && (machine == l.Machine || l.Many && strings.HasPrefix(machine, l.Machine))
}
