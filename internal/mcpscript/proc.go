package mcpscript

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// exec starts the script's process, serves its calls and collects the answer.
// tctx is rctx with the time limit; cancel stops the run from inside with a
// reason (a person took the keyboard).
func (m *Manager) exec(tctx, rctx context.Context, cancel context.CancelCauseFunc, req Request, timeout time.Duration) Result {
	var res Result
	stderr := &limited{max: 2048}
	st, err := m.start(stderr)
	if err != nil {
		m.o.Log.Error("script process did not start", "error", err)
		res.Status, res.Reason = Crashed, "the script process could not be started"
		return res
	}
	cmd, stdin, stdout := st.cmd, st.stdin, st.stdout
	res.Sandbox = st.sandbox
	defer st.lifeline.Close()
	defer stdout.Close()
	pid := cmd.Process.Pid
	killed := make(chan struct{})
	kill := func() {
		select {
		case <-killed:
		default:
			close(killed)
			_ = cmd.Process.Kill()
		}
	}
	// The one Wait on the process: howItEnded reads its outcome, and the end
	// of the call waits for it after the kill.
	waited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(waited) }()
	defer func() {
		kill()
		<-waited
	}()
	limit(pid, timeout)

	wire := NewWire(stdout, stdin)
	steps, memory := m.o.Steps, m.o.Memory
	if err := wire.Send(Message{Kind: KindRun, Source: req.Source, Steps: steps, Memory: memory, Mode: mode(req)}); err != nil {
		res.Status, res.Reason = Crashed, "the script process did not take the script"
		// It is gone already, or it closed its input: say how it ended.
		how := m.howItEnded(cmd, pid, waited) // first: what it said is complete then
		res.Stderr = withEnd(stderr.text(), how)
		return res
	}

	// The worker's messages arrive on a channel so that the time limit and
	// cancellation are seen while a call is waited for.
	type incoming struct {
		m   Message
		err error
	}
	msgs := make(chan incoming)
	go func() {
		for {
			msg, err := wire.Receive()
			select {
			case msgs <- incoming{msg, err}:
			case <-killed:
				return
			}
			if err != nil {
				return
			}
		}
	}()

	out := &limited{max: MaxOutput}
	ops := newOps(req, cancel)
	// died is how the process ended, when it ended by itself: a crash is
	// reported with it, so that "killed by signal 9" (memory) can be told from
	// "exit status 2" (the engine failed) and "signal 31" (the system call
	// filter).
	var died string
	finish := func(r Result) Result {
		kill()
		if r.Sandbox != "" {
			r.Sandbox = res.Sandbox + "; worker: " + r.Sandbox
		} else {
			r.Sandbox = res.Sandbox
		}
		r.Output = validText(out.buf.Bytes())
		if ops.hasValue {
			r.Value, r.HasValue = ops.value, true
		}
		if r.Status == Crashed {
			r.Stderr = withEnd(stderr.text(), died)
		}
		return r
	}
	// stopped says how a run that ctx ended was ended.
	stopped := func() Result {
		cause := context.Cause(rctx)
		switch {
		case errors.Is(cause, errTakenOver):
			return Result{Status: TakenOver, Reason: "a person took over the terminal's keyboard"}
		case errors.Is(cause, errGone):
			return Result{Status: TerminalEnd, Reason: "the terminal or screen is gone: it was closed, ended or taken over, or the machine stopped"}
		case rctx.Err() != nil:
			reason := "the call was cancelled"
			if cause != nil && !errors.Is(cause, context.Canceled) {
				reason = cause.Error()
			}
			return Result{Status: Cancelled, Reason: reason}
		}
		return Result{Status: TimedOut, Reason: "the script ran for the time limit"}
	}
	for {
		select {
		case <-tctx.Done():
			return finish(stopped())
		case in := <-msgs:
			if in.err != nil {
				if tctx.Err() != nil {
					return finish(stopped())
				}
				// The process ended without saying so: it crashed or was
				// killed by the system (memory, a limit).
				if !errors.Is(in.err, io.EOF) {
					m.o.Log.Debug("script process: bad message", "error", in.err)
				}
				died = m.howItEnded(cmd, pid, waited)
				return finish(Result{Status: Crashed, Reason: "the script's process ended unexpectedly (the daemon is not affected)"})
			}
			msg := in.m
			switch msg.Kind {
			case KindOut:
				out.add(msg.Data)
				if out.over {
					return finish(Result{Status: TooMuch, Reason: "the script printed more than the limit"})
				}
			case KindCall:
				ans, err := ops.call(tctx, msg.Op, msg.Data)
				reply := Message{Kind: KindReply, ID: msg.ID, Data: ans}
				if err != nil {
					reply.Err = err.Error()
				}
				if tctx.Err() != nil {
					return finish(stopped())
				}
				if werr := wire.Send(reply); werr != nil {
					died = m.howItEnded(cmd, pid, waited)
					return finish(Result{Status: Crashed, Reason: "the script's process ended unexpectedly (the daemon is not affected)"})
				}
			case KindDone:
				return finish(doneResult(msg))
			}
		}
	}
}

// withEnd adds how the process ended (nothing if that is not known) to what it
// said on its standard error.
func withEnd(stderr, how string) string {
	if how == "" {
		return stderr
	}
	if stderr != "" && !strings.HasSuffix(stderr, "\n") {
		stderr += "\n"
	}
	return stderr + "[the script process " + how + "]"
}

// howItEnded says how the process ended, for a person who reads a crash, and
// logs it. It waits a moment for a process that closed its pipes and is still
// leaving; one that does not leave is said to be still there.
func (m *Manager) howItEnded(cmd *exec.Cmd, pid int, waited <-chan struct{}) string {
	select {
	case <-waited:
	case <-time.After(time.Second):
		m.o.Log.Warn("script process closed its pipes and did not end", "pid", pid)
		return "closed its pipes and did not end"
	}
	how := "ended"
	if ps := cmd.ProcessState; ps != nil {
		if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			how = "was killed by signal " + strconv.Itoa(int(ws.Signal())) + " (" + ws.Signal().String() + ")"
		} else {
			how = "exited with status " + strconv.Itoa(ps.ExitCode())
		}
	}
	m.o.Log.Warn("script process ended by itself", "pid", pid, "how", how)
	return how
}

// doneResult turns the worker's last message into a Result.
func doneResult(msg Message) Result {
	r := Result{Steps: msg.Used, Sandbox: msg.Conf}
	switch msg.Status {
	case StatusOK:
		r.Status = Finished
	case StatusError:
		r.Status, r.Error = Failed, plainError(msg.Err)
		r.Line = lineOf(msg.Err)
	case StatusSteps:
		r.Status, r.Reason = OutOfSteps, "the script used its whole step budget"
	case StatusInterrupted:
		r.Status, r.Reason = Cancelled, "the script was interrupted"
	case StatusExit:
		r.Status, r.Reason = Exited, "the script called exit with status "+msg.Err
	case StatusUnavailable:
		r.Status, r.Reason = Crashed, "this build of the daemon has no script engine"
	default:
		r.Status, r.Reason = Crashed, "the script engine failed: "+oneLineText(msg.Err, 200)
	}
	return r
}

func oneLineText(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = strings.ToValidUTF8(s[:n], "") + "..."
	}
	return s
}

type writerFunc func(p []byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// started is a script process that runs.
type started struct {
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	stdout   io.ReadCloser
	sandbox  string
	lifeline *os.File
}

// start starts the process, as strictly confined as the daemon's own
// privileges allow.
func (m *Manager) start(stderr *limited) (*started, error) {
	var lastErr error
	for level := 0; level < levels; level++ {
		cmd := m.o.Command()
		if cmd == nil {
			return nil, ErrNoEngine
		}
		// Whatever holds the pipes after the kill does not hold up the call.
		cmd.WaitDelay = time.Second
		cmd.Stderr = writerFunc(func(p []byte) (int, error) { stderr.add(p); return len(p), nil })
		stdin, err := cmd.StdinPipe()
		if err != nil {
			return nil, err
		}
		// A pipe of our own, not cmd.StdoutPipe: Wait, which runs from the
		// start, closes that one when the process ends, and what the process
		// said last would be lost if it had not been read yet.
		stdout, outw, err := os.Pipe()
		if err != nil {
			return nil, err
		}
		cmd.Stdout = outw
		// The worker leaves when this pipe closes, which it does when the
		// daemon does, however the daemon ends.
		pr, pw, err := os.Pipe()
		if err != nil {
			stdout.Close()
			outw.Close()
			return nil, err
		}
		cmd.ExtraFiles = []*os.File{pr}
		sandbox := confine(cmd, level)
		err = cmd.Start()
		pr.Close()
		outw.Close()
		if err == nil {
			return &started{cmd: cmd, stdin: stdin, stdout: stdout, sandbox: sandbox, lifeline: pw}, nil
		}
		pw.Close()
		stdout.Close()
		lastErr = err
		if os.Geteuid() != 0 {
			break
		}
		// The service unit may not allow what this level needs (see the
		// levels): the next is tried, and the log says so.
		m.o.Log.Warn("script process: could not start at the strictest confinement, trying a weaker one", "tried", sandbox, "error", err)
	}
	return nil, lastErr
}

// notSupported are the constructs that the engine's compiler does not have.
// What it says ("generator error, Not implemented: PM_FLIP_FLOP_NODE") names
// its own parts; a script's author needs the construct's name. There is no
// other Ruby to turn to, so there is no advice to use one.
var notSupported = map[string]string{
	"PM_FLIP_FLOP_NODE":             "a flip-flop (`if (a)..(b)`)",
	"PM_PRE_EXECUTION_NODE":         "`BEGIN { }`",
	"PM_POST_EXECUTION_NODE":        "`END { }`",
	"PM_ALIAS_GLOBAL_VARIABLE_NODE": "`alias` of global variables",
}

var notImplementedRe = regexp.MustCompile(`generator error, Not implemented: (PM_[A-Z_]+)`)

// plainError makes the engine's report fit a script: the construct is named.
func plainError(report string) string {
	return notImplementedRe.ReplaceAllStringFunc(report, func(m string) string {
		node := notImplementedRe.FindStringSubmatch(m)[1]
		if name, ok := notSupported[node]; ok {
			return "scripts can't use " + name + ": this Ruby does not have it"
		}
		return "scripts can't use a construct that this Ruby does not have (" + node + ")"
	})
}

// mode is which kind of script it is: what object the script gets.
func mode(req Request) string {
	if req.Terminal != nil {
		return "terminal"
	}
	return "screen"
}
