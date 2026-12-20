package incustest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/moriyoshi/wei/internal/agent/host"
)

// OpenShell implements incus.ShellAgent as the Windows agent does over its
// session: a terminal is no contact with the machine's Incus agent (no exec),
// so WindowsAgentContacts doesn't count it. A Linux machine has none (the engine
// uses an exec there, as before).
//
// The shell is a toy: it echoes what is written to it, tracks the size of the
// window (WindowSizeOf), and ends with status 0 when the input so far ends in
// "exit\r". World.DropShells ends every shell of an instance the way the loss
// of the session does, and Close ends one the way the real one does.
func (a *agentConn) OpenShell(ctx context.Context, spec host.ShellSpec) (host.ShellConn, error) {
	if !a.isWindows() {
		return nil, host.ErrShellUnsupported
	}
	if _, err := a.guest(); err != nil { // the machine isn't running
		return nil, err
	}
	if spec.User == "" {
		return nil, errors.New("the terminal could not be started: no user")
	}
	sh := &fakeShell{w: a.w, name: a.name, out: make(chan []byte, 256), done: make(chan struct{}), cols: spec.Cols, rows: spec.Rows}
	a.w.mu.Lock()
	a.w.shells = append(a.w.shells, sh)
	a.w.mu.Unlock()
	return sh, nil
}

type fakeShell struct {
	w          *World
	name       string
	out        chan []byte
	done       chan struct{}
	once       sync.Once
	mu         sync.Mutex
	in         strings.Builder
	cols, rows int
	exited     bool
	lost       bool
	closed     bool
}

func (s *fakeShell) finish(lost, closed, exited bool) {
	s.once.Do(func() {
		s.mu.Lock()
		s.lost, s.closed, s.exited = lost, closed, exited
		s.mu.Unlock()
		close(s.done)
	})
}

func (s *fakeShell) Read(p []byte) (int, error) {
	select {
	case b := <-s.out:
		return copy(p, b), nil
	case <-s.done:
	}
	select {
	case b := <-s.out:
		return copy(p, b), nil
	default:
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lost {
		return 0, fmt.Errorf("%w: the terminal's session ended", host.ErrUnreachable)
	}
	return 0, io.EOF
}

func (s *fakeShell) Write(p []byte) (int, error) {
	select {
	case <-s.done:
		return 0, io.ErrClosedPipe
	default:
	}
	s.mu.Lock()
	s.in.Write(p)
	exit := strings.HasSuffix(s.in.String(), "exit\r")
	s.mu.Unlock()
	select {
	case s.out <- append([]byte(nil), p...):
	case <-s.done:
		return 0, io.ErrClosedPipe
	}
	if exit {
		s.finish(false, false, true)
	}
	return len(p), nil
}

func (s *fakeShell) Resize(cols, rows int) error {
	select {
	case <-s.done:
		return io.ErrClosedPipe
	default:
	}
	s.mu.Lock()
	s.cols, s.rows = cols, rows
	s.mu.Unlock()
	return nil
}

func (s *fakeShell) Wait() (int, error) {
	<-s.done
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.exited:
		return 0, nil
	case s.lost:
		return -1, fmt.Errorf("%w: the terminal's session ended", host.ErrUnreachable)
	}
	return -1, errors.New("the terminal was closed")
}

func (s *fakeShell) Close() error { s.finish(false, true, false); return nil }

// DropShells ends every terminal of the instance as the loss of the session does.
func (w *World) DropShells(instance string) {
	w.mu.Lock()
	var hit []*fakeShell
	for _, s := range w.shells {
		if s.name == instance {
			hit = append(hit, s)
		}
	}
	w.mu.Unlock()
	for _, s := range hit {
		s.finish(true, false, false)
	}
}

// WindowSizeOf is the size of the window of the instance's newest terminal.
func (w *World) WindowSizeOf(instance string) (cols, rows int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for i := len(w.shells) - 1; i >= 0; i-- {
		if s := w.shells[i]; s.name == instance {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.cols, s.rows
		}
	}
	return 0, 0
}

// ShellsOpen counts the instance's terminals that have not ended.
func (w *World) ShellsOpen(instance string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, s := range w.shells {
		if s.name != instance {
			continue
		}
		select {
		case <-s.done:
		default:
			n++
		}
	}
	return n
}
