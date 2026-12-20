// Package worker is the script process: the daemon's own program, started
// again to run one script (see the package above). It is the only place that
// links the mruby engine into the daemon's program, and it is the only code
// that runs in the process that a script can crash.
package worker

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime/debug"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/mcpscript"
	"github.com/moriyoshi/wei/internal/mruby"
)

//go:embed prelude_common.rb
var preludeCommon string

//go:embed prelude_term.rb
var preludeTerm string

//go:embed prelude_screen.rb
var preludeScreen string

//go:embed prelude_cut.rb
var preludeCut string

// Prelude is the text that runs before a script of this mode ("terminal" or
// "screen"): the door to the host, the object the script gets, and the cut of
// everything else.
func Prelude(mode string) string {
	part := preludeTerm
	if mode == "screen" {
		part = preludeScreen
	}
	return preludeCommon + part + preludeCut
}

// Env is the environment variable that makes a program act as the worker.
const Env = "WEI_SCRIPT_WORKER"

// Main runs one script: it reads the run message from standard input, writes
// the protocol to standard output, and returns the process's exit status.
func Main() int {
	// Before anything else, and before the runtime has started its threads:
	// the filter that takes away sockets and programs.
	confined, err := confine()
	if err != nil {
		fmt.Fprintln(os.Stderr, "script worker: not confined:", err)
		return 2
	}
	in, out := os.Stdin, os.Stdout
	// The daemon holds the other end of a pipe at fd 3: when it closes, the
	// daemon is gone (or has let go), and so is this process.
	if lf := os.NewFile(3, "lifeline"); lf != nil {
		if _, err := lf.Stat(); err == nil {
			go func() {
				_, _ = io.Copy(io.Discard, lf)
				os.Exit(3)
			}()
		}
	}
	// Nothing else may write to the protocol's pipe.
	os.Stdout = os.Stderr
	wire := mcpscript.NewWire(in, out)

	m, err := wire.Receive()
	if err != nil || m.Kind != mcpscript.KindRun {
		fmt.Fprintln(os.Stderr, "script worker: no run message:", err)
		return 2
	}
	debug.SetMemoryLimit(768 << 20)
	// The translated engine recurses on the Go stack: a runaway recursion that
	// the step budget does not catch first ends this process, not the daemon.
	debug.SetMaxStack(256 << 20)

	w := &conn{wire: wire}
	status, text, used := run(w, m)
	w.flush()
	if err := w.send(mcpscript.Message{Kind: mcpscript.KindDone, Status: status, Err: text, Used: used, Conf: confined}); err != nil {
		return 2
	}
	return 0
}

// conn is the worker's side of the pipe: calls, and output in pieces.
type conn struct {
	wire *mcpscript.Wire
	mu   sync.Mutex // the wire's writes
	next uint64

	omu sync.Mutex
	out bytes.Buffer
}

func (c *conn) send(m mcpscript.Message) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.wire.Send(m)
}

// Write is the script's standard output and error.
func (c *conn) Write(p []byte) (int, error) {
	c.omu.Lock()
	c.out.Write(p)
	big := c.out.Len() >= 16<<10
	c.omu.Unlock()
	if big {
		c.flush()
	}
	return len(p), nil
}

func (c *conn) flush() {
	c.omu.Lock()
	b := append([]byte(nil), c.out.Bytes()...)
	c.out.Reset()
	c.omu.Unlock()
	for len(b) > 0 {
		n := min(len(b), 1<<20)
		if err := c.send(mcpscript.Message{Kind: mcpscript.KindOut, Data: b[:n]}); err != nil {
			return
		}
		b = b[n:]
	}
}

// call asks the daemon and waits for its answer.
func (c *conn) call(op string, in []byte) ([]byte, error) {
	c.flush()
	c.next++
	id := c.next
	if err := c.send(mcpscript.Message{Kind: mcpscript.KindCall, ID: id, Op: op, Data: in}); err != nil {
		return nil, err
	}
	m, err := c.wire.Receive()
	if err != nil {
		return nil, err
	}
	if m.Kind != mcpscript.KindReply || m.ID != id {
		return nil, fmt.Errorf("unexpected %q message", m.Kind)
	}
	if m.Err != "" {
		return nil, errors.New(m.Err)
	}
	return m.Data, nil
}

// run executes the script and says how it ended.
func run(c *conn, m mcpscript.Message) (status, text string, used uint64) {
	// The output of the script is flushed now and then, so that a script that
	// is killed leaves what it printed.
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		t := time.NewTicker(100 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				c.flush()
			case <-stop:
				return
			}
		}
	}()

	var host mruby.HostFunc = func(op string, in []byte) ([]byte, error) {
		// Standard output and error go through conn; this is the only door.
		return c.call(op, in)
	}
	vm, err := mruby.New(mruby.Config{
		Units:       []mruby.Unit{{Name: "prelude.rb", Source: Prelude(m.Mode)}, {Name: "script", Source: m.Source}},
		Host:        host,
		Stdout:      c,
		Stderr:      c,
		Stdin:       nil,
		MemoryLimit: m.Memory,
		StepLimit:   m.Steps,
	})
	if err != nil {
		if errors.Is(err, mruby.ErrUnavailable) {
			return mcpscript.StatusUnavailable, "", 0
		}
		return mcpscript.StatusEngine, err.Error(), 0
	}
	err = vm.Run(context.Background())
	used = vm.Steps()
	var fatal *mruby.FatalError
	var exit *mruby.ExitError
	switch {
	case err == nil:
		return mcpscript.StatusOK, "", used
	case errors.Is(err, mruby.ErrStepLimit):
		return mcpscript.StatusSteps, "", used
	case errors.Is(err, mruby.ErrInterrupted):
		return mcpscript.StatusInterrupted, "", used
	case errors.Is(err, mruby.ErrUnavailable):
		return mcpscript.StatusUnavailable, "", used
	case errors.As(err, &fatal):
		return mcpscript.StatusError, fatal.Message, used
	case errors.As(err, &exit):
		return mcpscript.StatusExit, fmt.Sprint(exit.Code), used
	}
	return mcpscript.StatusEngine, err.Error(), used
}

var _ io.Writer = (*conn)(nil)

// Command is the command that starts a worker: this program again.
func Command() *exec.Cmd {
	exe, err := os.Executable()
	if err != nil {
		return nil
	}
	cmd := exec.Command(exe, "script-worker")
	cmd.Env = []string{Env + "=1"}
	return cmd
}
