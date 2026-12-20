package mcpserver

import (
	"context"
	"errors"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/mcpauth"
	"github.com/moriyoshi/wei/internal/mcpscript"
	"github.com/moriyoshi/wei/internal/termsession"
)

// errOwnerGone is what a script's terminal lookup returns when the client's
// token is no longer valid.
var errOwnerGone = errors.New("the client's token was revoked or has expired")

func (s *Server) registerScript() {
	register(s, &mcp.Tool{
		Name:  "terminal_script",
		Title: "Run a script against a terminal",
		Description: "Runs a short Ruby script (mruby) that types into one of your terminals and reads its output, in one call, so that a task with many steps does not need a call for each. " +
			"The script has no files, no processes, no network and no environment: only the terminal, as `term`, and plain Ruby. " +
			"term.send(text) types (a newline is Enter); term.keys(\"ctrl-c\", \"enter\") presses keys; " +
			"term.wait(/regexp/, timeout: 30) waits for new output to match and returns the MatchData (a String matches as text); " +
			"term.wait_silence(0.5, timeout: 30) waits until the terminal is quiet; term.output is the plain text since the last send or wait; term.screen is the screen; " +
			"term.alive? and term.exit_status tell whether the shell is still there; sleep(seconds); puts and p print; result(value) sets the script's value. " +
			"Waits raise Term::Timeout (or Term::Gone when the shell ended), which a script can rescue. " +
			"A wait only sees output after the last send, so an old prompt does not match. " +
			"The reply has what the script printed and its value, or the error with the script's line number. " +
			"Limits: 64 KiB of script, 64 KiB of output, `timeout_s` (default 60, at most 600) of running time including waits, a share of memory and computing, two scripts at a time per client. " +
			"Cancelling the request stops the script at once. If a person takes over the keyboard from the web UI, the script stops. " +
			"The script runs to the end before the reply: there is no background mode. Example: " +
			"`term.send \"make test\\n\"; m = term.wait(/(\\d+) failures/, timeout: 300); result m[1]`.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(true), OpenWorldHint: ptr(true)},
	}, s.terminalScript)
}

type scriptArgs struct {
	Handle   string `json:"handle" jsonschema:"the terminal's handle (term_...), from terminal_open"`
	Script   string `json:"script" jsonschema:"the Ruby script (at most 64 KiB)"`
	TimeoutS int    `json:"timeout_s,omitempty" jsonschema:"longest run in seconds, waits included (default 60, at most 600)"`
}

func (s *Server) terminalScript(ctx context.Context, c mcpauth.Caller, in scriptArgs, a *call) (string, error) {
	// The same checks as every terminal tool; the script then repeats them
	// for each of its operations (see the Terminal function below).
	if _, err := s.session(c, in.Handle, a); err != nil {
		return "", err
	}
	if s.o.Scripts == nil {
		return "", refuse("unavailable", "This daemon has no script engine, so terminal_script is not available. terminal_send and terminal_read do the same step by step.")
	}
	if in.Script == "" {
		return "", refuse("invalid", "give the script")
	}
	if len(in.Script) > mcpscript.MaxSource {
		return "", refuse("invalid", "the script is too large: at most %d bytes", mcpscript.MaxSource)
	}
	timeout := mcpscript.DefaultTimeout
	if in.TimeoutS != 0 {
		if in.TimeoutS < 1 || time.Duration(in.TimeoutS)*time.Second > mcpscript.MaxTimeout {
			return "", refuse("invalid", "timeout_s must be from 1 to %d", int(mcpscript.MaxTimeout/time.Second))
		}
		timeout = time.Duration(in.TimeoutS) * time.Second
	}
	a.inBytes = len(in.Script) // the script's text is not logged, as what terminal_send types is not

	handle := in.Handle
	res, err := s.o.Scripts.Run(ctx, mcpscript.Request{
		Owner: c.Owner, Source: in.Script, Timeout: timeout, OwnerGone: errOwnerGone,
		Terminal: func() (*termsession.Session, error) {
			// Every call of the script comes back here: the token may have
			// been revoked or expired, its reach may have shrunk, the
			// terminal may be gone or another client's.
			if s.o.OwnerValid != nil && !s.o.OwnerValid(c.Owner) {
				return nil, errOwnerGone
			}
			if err := c.Check(api.AllowTerminal, ""); err != nil {
				return nil, err
			}
			sess, err := s.o.Terminals.Get(c.Owner, handle)
			if err != nil {
				return nil, err
			}
			if env, _ := sess.Machine(); !c.MayUseEnvironment(env) {
				return nil, termsession.ErrNotFound
			}
			return sess, nil
		},
	})
	if err != nil {
		return "", s.explainScript(err)
	}
	a.result = string(res.Status)

	var r reply
	r.line("script: %s", res.Status)
	if res.Reason != "" {
		r.line("reason: %s", res.Reason)
	}
	if res.Line > 0 {
		r.line("line: %d", res.Line)
	}
	r.line("steps: %d, elapsed: %s", res.Steps, res.Elapsed.Round(time.Millisecond))
	if res.Status == mcpscript.Crashed {
		r.line("The script process failed on its own; the daemon is fine. Try a smaller script.")
		if res.Stderr != "" {
			// What the process said as it went, and how it ended: its own
			// words, so they are fenced like anything else it produced.
			r.guest("script process stderr", res.Stderr)
		}
	}
	// All that came from the script, which may hold what the machine wrote,
	// is data and goes into fences; our own lines hold none of it.
	if res.Output != "" {
		r.guest("script output", res.Output)
	}
	if res.HasValue {
		r.guest("script value", res.Value)
	}
	if res.Error != "" {
		r.guest("script error", res.Error)
	}
	if res.Status != mcpscript.Finished {
		r.line("")
		r.line("The terminal is as the script left it: terminal_read(handle, view=\"screen\") shows it.")
	}
	return r.String(), nil
}

func (s *Server) explainScript(err error) error {
	switch {
	case errors.Is(err, mcpscript.ErrOwnerBusy), errors.Is(err, mcpscript.ErrBusy):
		return refuse("busy", "%v. Wait for one to finish, then try again.", err)
	case errors.Is(err, mcpscript.ErrTooLarge), errors.Is(err, mcpscript.ErrBadSource):
		return refuse("invalid", "%v.", err)
	case errors.Is(err, mcpscript.ErrNoEngine):
		return refuse("unavailable", "%v. terminal_send and terminal_read do the same step by step.", err)
	case errors.Is(err, mcpscript.ErrClosed):
		return refuse("unavailable", "%v.", err)
	}
	return s.explain(err)
}
