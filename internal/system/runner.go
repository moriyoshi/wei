// Package system reads facts about the host for the IncusOS-compatible API.
//
// Nothing here runs a shell. Every command is an argument list resolved
// against a fixed PATH, so neither the daemon's own environment nor a request
// parameter can change which program runs or how its arguments are split.
package system

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Runner runs one program with an argument list and returns its standard
// output. It exists so tests and callers can replace real commands.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// ErrOutputTruncated is returned together with the output that did fit, when
// a command printed more than the Runner allows.
var ErrOutputTruncated = errors.New("command output truncated")

// CommandError is a command that ran and failed.
type CommandError struct {
	Name     string
	ExitCode int
	Stderr   string
	Err      error
}

func (e *CommandError) Error() string {
	msg := strings.TrimSpace(e.Stderr)
	if msg == "" {
		return fmt.Sprintf("%s: %v", e.Name, e.Err)
	}
	return fmt.Sprintf("%s: %v: %s", e.Name, e.Err, msg)
}

func (e *CommandError) Unwrap() error { return e.Err }

// safePath is where programs are looked up. It is fixed, not inherited, so a
// hostile environment can't redirect journalctl or systemctl.
var safePath = []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"}

// ExecRunner runs real programs.
type ExecRunner struct {
	// Timeout bounds one command (default 30 s). Context deadlines still apply.
	Timeout time.Duration
	// MaxOutput caps captured stdout in bytes (default 8 MiB).
	MaxOutput int
	// Dirs overrides the lookup directories (tests).
	Dirs []string
}

type cappedBuffer struct {
	buf       bytes.Buffer
	max       int
	truncated bool
}

// Write always reports success and discards the excess. Failing the write would
// stop exec from draining the pipe and leave the child blocked on a full one.
func (c *cappedBuffer) Write(p []byte) (int, error) {
	if room := c.max - c.buf.Len(); room < len(p) {
		c.truncated = true
		if room > 0 {
			c.buf.Write(p[:room])
		}
		return len(p), nil
	}
	return c.buf.Write(p)
}

func (r ExecRunner) lookup(name string) (string, error) {
	if name == "" || strings.ContainsRune(name, '/') {
		return "", fmt.Errorf("refusing to run %q: only bare program names are allowed", name)
	}
	dirs := r.Dirs
	if dirs == nil {
		dirs = safePath
	}
	for _, d := range dirs {
		p := filepath.Join(d, name)
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0 {
			return p, nil
		}
	}
	return "", fmt.Errorf("%s: not found", name)
}

// Run implements Runner.
func (r ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	path, err := r.lookup(name)
	if err != nil {
		return nil, err
	}
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	max := r.MaxOutput
	if max <= 0 {
		max = 8 << 20
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, path, args...)
	// C locale keeps parsed output stable; NO_COLOR and SYSTEMD_* keep systemd
	// tools from decorating it.
	cmd.Env = []string{"PATH=" + strings.Join(safePath, ":"), "LC_ALL=C", "LANG=C", "SYSTEMD_COLORS=0", "SYSTEMD_PAGER="}
	cmd.WaitDelay = 2 * time.Second
	out := &cappedBuffer{max: max}
	var stderr cappedBuffer
	stderr.max = 4 << 10
	cmd.Stdout = out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		ce := &CommandError{Name: name, Stderr: stderr.buf.String(), Err: err, ExitCode: -1}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			ce.ExitCode = ee.ExitCode()
		}
		if ctx.Err() != nil {
			ce.Err = ctx.Err()
		}
		return out.buf.Bytes(), ce
	}
	if out.truncated {
		return out.buf.Bytes(), ErrOutputTruncated
	}
	return out.buf.Bytes(), nil
}
