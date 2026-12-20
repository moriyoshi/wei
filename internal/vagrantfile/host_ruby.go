package vagrantfile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// This file runs a Vagrantfile with the Ruby that is installed on the computer. It is
// the second choice: see Load and loadBuiltin in load.go for when it is used.

// MinRuby is the oldest Ruby that the loader supports.
const MinRuby = "2.7"

// bootstrap is what "ruby -e" runs: it checks the version, then evaluates
// the loader that Go sent on file descriptor 4. The result comes back on file
// descriptor 3, so that the Vagrantfile's own output can't corrupt it. The
// loader is not written to a file.
const bootstrap = `if (RUBY_VERSION.split(".").map { |x| x.to_i } <=> [2, 7]) < 0 then ` +
	`IO.for_fd(3, "w").write(RUBY_VERSION); exit 87 end; ` +
	`io = IO.for_fd(4); src = io.read; io.close; ` +
	`eval(src, TOPLEVEL_BINDING, "<wei loader>", 1)`

// exitTooOld is the exit status of the bootstrap when Ruby is older than MinRuby.
const exitTooOld = 87

// ErrNoRuby means that no usable Ruby was found.
var ErrNoRuby = errors.New("no usable Ruby found")

func hostRubyName(o Options) string {
	if o.Ruby != "" {
		return o.Ruby
	}
	return "ruby"
}

// loadHost evaluates a Vagrantfile with the computer's Ruby.
func loadHost(ctx context.Context, o Options, path string) (*Config, error) {
	ruby := o.Ruby
	if ruby == "" {
		ruby = "ruby"
	}
	exe, err := exec.LookPath(ruby)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNoRuby, err)
	}

	// fd 3: the result. fd 4: the loader, so that no file is needed for it.
	resR, resW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer resR.Close()
	srcR, srcW, err := os.Pipe()
	if err != nil {
		resW.Close()
		return nil, err
	}
	defer srcW.Close()

	args := append([]string{"-E", "UTF-8", "-e", bootstrap, "--", path}, o.Args...)
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir = filepath.Dir(path)
	cmd.Env = o.Env
	if cmd.Env == nil {
		cmd.Env = os.Environ()
	}
	cmd.Stdin = o.Stdin
	out := o.Out
	if out == nil {
		out = io.Discard
	}
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.ExtraFiles = []*os.File{resW, srcR}
	cmd.WaitDelay = 3 * time.Second
	err = cmd.Start()
	resW.Close()
	srcR.Close()
	if err != nil {
		return nil, fmt.Errorf("start %s: %w", exe, err)
	}

	go func() {
		// Ignore errors: if Ruby has gone, the exit status tells.
		_, _ = io.WriteString(srcW, loaderRB)
		srcW.Close()
	}()
	type readResult struct {
		data []byte
		err  error
	}
	done := make(chan readResult, 1)
	go func() {
		data, err := io.ReadAll(io.LimitReader(resR, maxResult))
		done <- readResult{data, err}
	}()

	waitErr := cmd.Wait()
	var res readResult
	select {
	case res = <-done:
	case <-time.After(2 * time.Second):
		// A process that the Vagrantfile started holds the pipe open.
		resR.Close()
		res = <-done
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var ee *exec.ExitError
	if errors.As(waitErr, &ee) && ee.ExitCode() == exitTooOld {
		return nil, fmt.Errorf("%w: Ruby %s is older than %s",
			ErrNoRuby, strings.TrimSpace(string(res.data)), MinRuby)
	}
	if len(bytes.TrimSpace(res.data)) == 0 {
		if waitErr != nil {
			return nil, fmt.Errorf("%s ended without a result: %w", exe, waitErr)
		}
		return nil, fmt.Errorf("%s ended without a result", exe)
	}
	var env envelope
	dec := json.NewDecoder(bytes.NewReader(res.data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&env); err != nil {
		return nil, fmt.Errorf("reading the result of the Vagrantfile loader: %w", err)
	}
	if !env.OK {
		if env.Error == nil {
			return nil, errors.New("the Vagrantfile loader failed without saying why")
		}
		return nil, env.Error
	}
	if env.Config == nil {
		return nil, errors.New("the Vagrantfile loader returned no configuration")
	}
	return env.Config, nil
}
