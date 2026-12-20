package sshagent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// SocketUpstream is an agent that listens on a Unix socket.
type SocketUpstream struct{ Path string }

// Open connects to the socket.
func (u SocketUpstream) Open(ctx context.Context) (io.ReadWriteCloser, error) {
	var d net.Dialer
	return d.DialContext(ctx, "unix", u.Path)
}

func (u SocketUpstream) String() string { return "socket " + u.Path }

// CommandUpstream is an agent that a program speaks for on its standard input and output (a relay to a Windows named pipe, say).
// Each connection starts its own copy.
type CommandUpstream struct{ Argv []string }

func (u CommandUpstream) String() string { return fmt.Sprintf("command %v", u.Argv) }

// Open starts the program.
func (u CommandUpstream) Open(ctx context.Context) (io.ReadWriteCloser, error) {
	if len(u.Argv) == 0 {
		return nil, errors.New("no command")
	}
	cmd := exec.Command(u.Argv[0], u.Argv[1:]...) //nolint:gosec // the daemon's own configuration names it
	// The program gets what the daemon has, except an agent's address: the daemon never goes by it, and nor may its helpers.
	for _, e := range os.Environ() {
		if len(e) >= 13 && e[:13] == "SSH_AUTH_SOCK" {
			continue
		}
		cmd.Env = append(cmd.Env, e)
	}
	// What the program says on its standard error is why it failed (a relay to a Windows service says that the service is not
	// running); keep the last of it for the error that the caller gets and shows.
	errText := &tailBuffer{max: 512}
	cmd.Stderr = errText
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	c := &cmdConn{cmd: cmd, in: in, out: out, errText: errText, exited: make(chan struct{})}
	go func() { // the open's own context only bounds the start
		<-ctx.Done()
		if ctx.Err() == context.DeadlineExceeded && !c.started() {
			_ = c.Close()
		}
	}()
	return c, nil
}

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	mu  sync.Mutex
	max int
	b   []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = append([]byte(nil), t.b[len(t.b)-t.max:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.b))
}

type cmdConn struct {
	cmd     *exec.Cmd
	in      io.WriteCloser
	out     io.ReadCloser
	errText *tailBuffer
	once    sync.Once
	waitO   sync.Once
	exited  chan struct{}
	mu      sync.Mutex
	used    bool
}

func (c *cmdConn) started() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.used }

// wait reaps the program (once), after its output has been read to the end or it has been told to stop.
func (c *cmdConn) wait() {
	c.waitO.Do(func() { _ = c.cmd.Wait(); close(c.exited) })
	<-c.exited
}

// failure says why the program is gone: what it printed, with the error that the caller saw as the cause.
func (c *cmdConn) failure(err error) error {
	if err == nil {
		return nil
	}
	done := make(chan struct{})
	go func() { c.wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
	}
	if msg := c.errText.String(); msg != "" {
		return &programError{msg: msg, err: err}
	}
	return err
}

// programError is what the program said as its error, with the read or write error that told us it was gone as the cause.
type programError struct {
	msg string
	err error
}

func (e *programError) Error() string { return e.msg }
func (e *programError) Unwrap() error { return e.err }

func (c *cmdConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	c.used = true
	c.mu.Unlock()
	n, err := c.out.Read(p)
	if err != nil && n == 0 {
		err = c.failure(err)
	}
	return n, err
}

func (c *cmdConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.used = true
	c.mu.Unlock()
	n, err := c.in.Write(p)
	if err != nil {
		err = c.failure(err)
	}
	return n, err
}

func (c *cmdConn) Close() error {
	c.once.Do(func() {
		_ = c.in.Close()
		done := make(chan struct{})
		go func() { c.wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			_ = c.cmd.Process.Kill()
			<-done
		}
	})
	return nil
}

// Probe asks an upstream for its identities and reports whether it answered like an agent.
func Probe(ctx context.Context, u Upstream) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c, err := u.Open(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	done := make(chan error, 1)
	go func() {
		if err := WriteMessage(c, []byte{msgRequestIdentities}); err != nil {
			done <- err
			return
		}
		b, err := ReadMessage(c, MaxAnswer)
		if err == nil && (len(b) == 0 || b[0] != msgIdentitiesAnswer) {
			err = errors.New("it does not answer as an ssh-agent does")
		}
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		_ = c.Close()
		return errors.New("it did not answer in time")
	}
}
