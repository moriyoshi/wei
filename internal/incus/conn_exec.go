package incus

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	client "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"
)

// execDrainWait bounds how long output may keep arriving after the process
// has exited.
const execDrainWait = 15 * time.Second

// ctlWriter serialises writes to an exec control websocket.
type ctlWriter struct {
	mu   sync.Mutex
	conn *websocket.Conn
}

func (w *ctlWriter) send(v any) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.conn.WriteJSON(v)
}

// Exec implements API.
func (c *Conn) Exec(ctx context.Context, name string, spec ExecSpec, eio ExecIO) (code int, err error) {
	if len(spec.Argv) == 0 {
		return -1, errors.New("exec: empty command")
	}
	err = c.call(func(s client.InstanceServer) error {
		var cerr error
		code, cerr = execOn(ctx, s, name, spec, eio)
		return cerr
	})
	return code, err
}

func execOn(ctx context.Context, s client.InstanceServer, name string, spec ExecSpec, eio ExecIO) (int, error) {
	post := api.InstanceExecPost{
		Command: spec.Argv, WaitForWS: true, Environment: spec.Env, Cwd: spec.Dir,
		Interactive: spec.Interactive, Width: spec.Width, Height: spec.Height,
	}
	if spec.UserSet {
		post.User, post.Group = spec.UID, spec.GID
	}

	// The client's stdin goroutine blocks reading its source until the source
	// ends, and nothing else ends it once the process has exited. A pipe that
	// we close lets it finish; the goroutine feeding the pipe is the caller's
	// reader, which the caller is responsible for unblocking.
	args := &client.InstanceExecArgs{Stdout: eio.Stdout, Stderr: eio.Stderr, DataDone: make(chan bool)}
	var pr *io.PipeReader
	if eio.Stdin != nil {
		var pw *io.PipeWriter
		pr, pw = io.Pipe()
		go func() {
			_, err := io.Copy(pw, eio.Stdin)
			pw.CloseWithError(err) // io.EOF when err is nil, which is the half-close
		}()
		args.Stdin = pr
		defer func() { _ = pr.Close() }()
	}

	// Resizes and the kill signal both go to the control socket, and a
	// websocket allows one writer at a time; two writers can panic.
	ctlCh := make(chan *ctlWriter, 1)
	stopCtl := make(chan struct{})
	defer close(stopCtl)
	args.Control = func(conn *websocket.Conn) {
		w := &ctlWriter{conn: conn}
		ctlCh <- w
		for {
			select {
			case sz, ok := <-eio.Resize:
				if !ok {
					return
				}
				_ = w.send(api.InstanceExecControl{Command: "window-resize", Args: map[string]string{
					"width": strconv.Itoa(sz[0]), "height": strconv.Itoa(sz[1]),
				}})
			case sig, ok := <-eio.Signals:
				if !ok {
					eio.Signals = nil // a closed channel would spin; resizes go on
					continue
				}
				_ = w.send(api.InstanceExecControl{Command: "signal", Signal: sig})
			case <-stopCtl:
				return
			}
		}
	}

	op, err := s.ExecInstance(name, post, args)
	if err != nil {
		return -1, execError(err)
	}
	killed := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			// ASSUMPTION: a signal on the control channel and cancelling the
			// operation both end the process; either alone may be enough.
			select {
			case w := <-ctlCh:
				_ = w.send(api.InstanceExecControl{Command: "signal", Signal: 9})
			default:
			}
			_ = op.Cancel()
		case <-killed:
		}
	}()
	defer close(killed)

	if err := op.WaitContext(ctx); err != nil {
		if ctx.Err() != nil {
			return -1, ctx.Err()
		}
		// Incus fails the operation for a command it could not run, with the
		// shell's status in the metadata. Callers see the status, as they
		// would from a shell, and not an error: "not installed yet" is an
		// answer, not a failure.
		if code, ok := execNotRun(err.Error(), op.Get().Metadata); ok {
			return code, nil
		}
		return -1, execError(err)
	}
	select {
	case <-args.DataDone:
	case <-time.After(execDrainWait):
	case <-ctx.Done():
		return -1, ctx.Err()
	}
	if args.DataErr != nil && eio.Stdout != nil && !errors.Is(args.DataErr, io.EOF) {
		return -1, fmt.Errorf("receiving output: %w", args.DataErr)
	}
	ret, ok := op.Get().Metadata["return"].(float64)
	if !ok {
		return -1, errors.New("the Incus server didn't report an exit status")
	}
	return int(ret), nil
}

// Incus's wording for the two commands it can't run (drivers.ErrExecCommand*).
const (
	msgCommandNotFound      = "Command not found"
	msgCommandNotExecutable = "Command not executable"
)

// execNotRun maps a failed exec operation to the exit status a shell would
// give when the command was not found (127) or not executable (126).
func execNotRun(msg string, md map[string]any) (int, bool) {
	ret, _ := md["return"].(float64)
	switch {
	case msg == msgCommandNotFound && (ret == 127 || md["return"] == nil):
		return 127, true
	case msg == msgCommandNotExecutable && (ret == 126 || md["return"] == nil):
		return 126, true
	}
	return 0, false
}

// execError tells a failed exec that can never succeed on retry from one that
// may once the machine is further along.
func execError(err error) error {
	var se api.StatusError
	if errors.As(err, &se) {
		switch se.Status() {
		case http.StatusBadRequest:
			// "Instance is not running" and "frozen" change with the state;
			// other bad requests (a user that doesn't exist, for one) don't.
			msg := err.Error()
			if strings.Contains(msg, "is not running") || strings.Contains(msg, "is frozen") {
				return err
			}
			return &PermanentError{Err: err}
		case http.StatusForbidden, http.StatusNotFound, http.StatusNotImplemented:
			return &PermanentError{Err: err}
		}
	}
	return err
}

// PermanentError wraps a failure that retrying can't fix: the request itself
// is refused.
type PermanentError struct{ Err error }

func (e *PermanentError) Error() string { return e.Err.Error() }
func (e *PermanentError) Unwrap() error { return e.Err }

// IsPermanent reports whether err, or something it wraps, can't be fixed by
// waiting and trying again.
func IsPermanent(err error) bool {
	var pe *PermanentError
	return errors.As(err, &pe)
}

// WriteFile implements API.
func (c *Conn) WriteFile(ctx context.Context, name, p string, r io.Reader, meta FileMeta) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	return c.call(func(s client.InstanceServer) error {
		write := func() error {
			return s.CreateInstanceFile(name, p, client.InstanceFileArgs{
				Content: bytes.NewReader(data), UID: meta.UID, GID: meta.GID, Mode: int(meta.Mode), Type: "file", WriteMode: "overwrite",
			})
		}
		err := write()
		if err == nil {
			return nil
		}
		// The parent directory may be missing. Incus answers 404 without
		// reading the body and drops the connection, so a large upload
		// usually fails as a broken pipe before the answer is read: that,
		// too, means "try again after making the directories". If Incus is
		// really gone, the directory request and the retry fail the same way
		// and the error is reported as that.
		var se api.StatusError
		if isConnErr(err) && errors.As(err, &se) {
			return err // Incus said it is unavailable (503)
		}
		// The chain is created and the write retried.
		var dirs []string
		for d := path.Dir(p); d != "/" && d != "."; d = path.Dir(d) {
			dirs = append([]string{d}, dirs...)
		}
		for _, d := range dirs {
			_ = s.CreateInstanceFile(name, d, client.InstanceFileArgs{Type: "directory", Mode: 0o755})
		}
		if err2 := write(); err2 != nil {
			return err2
		}
		return nil
	})
}

// ReadFile implements API.
func (c *Conn) ReadFile(ctx context.Context, name, p string, max int64) (out []byte, err error) {
	err = c.call(func(s client.InstanceServer) error {
		rc, _, err := s.GetInstanceFile(name, p)
		if err != nil {
			return err
		}
		defer rc.Close()
		out, err = io.ReadAll(io.LimitReader(rc, max))
		return err
	})
	return out, err
}
