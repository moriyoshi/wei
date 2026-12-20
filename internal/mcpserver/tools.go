package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/mcpauth"
	"github.com/moriyoshi/wei/internal/termsession"
)

// call is what one tool call records for the audit line: the sizes, never the
// text, because what is typed may be a password and what is printed may hold
// secrets.
type call struct {
	machine  string // "env/machine"
	handle   string
	inBytes  int
	outBytes int
	result   string
	// detail is what the audit line says about the call besides its size: not
	// text from the machine or from the client.
	detail string
	// pictures are PNGs that go after the text, of what a screen shows.
	pictures [][]byte
	// audio are WAV clips of the machine's sound, after the pictures.
	audio [][]byte
}

// toolError is a failure the model should read and act on. It is returned as
// the tool's result with isError set, so the model sees it, not as a protocol
// error.
type toolError struct {
	msg    string
	result string // for the audit line
}

func (e *toolError) Error() string { return e.msg }

func refuse(kind, format string, args ...any) *toolError {
	return &toolError{msg: fmt.Sprintf(format, args...), result: kind}
}

// register adds a tool whose handler returns the text of its answer.
func register[In any](s *Server, t *mcp.Tool, fn func(ctx context.Context, c mcpauth.Caller, in In, a *call) (string, error)) {
	mcp.AddTool(s.srv, t, func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		start := time.Now()
		if rc, ok := ctx.Value(requestKey{}).(context.Context); ok {
			var cancel context.CancelFunc
			ctx, cancel = context.WithCancel(ctx)
			defer cancel()
			defer context.AfterFunc(rc, cancel)()
		}
		a := &call{result: "ok"}
		c, ok := callerFrom(ctx)
		client := clientName(req)
		var text string
		var err error
		if !ok {
			err = refuse("unauthenticated", "the caller is not identified")
		} else {
			s.noteClient(c.Owner, client)
			text, err = fn(ctx, c, in, a)
		}
		res := &mcp.CallToolResult{}
		if err != nil {
			var te *toolError
			if errors.As(err, &te) {
				a.result = te.result
				text = te.msg
			} else {
				a.result = "error"
				s.log.Error("MCP tool failed", "tool", t.Name, "error", err)
				// What went wrong may quote the machine, Incus or a file.
				text = "The tool failed unexpectedly. The error follows.\n" + strings.TrimRight(fence("error message", oneLine(err.Error(), 500)), "\n")
			}
			res.IsError = true
		}
		a.outBytes = len(text)
		res.Content = []mcp.Content{&mcp.TextContent{Text: text}}
		for _, p := range a.pictures {
			a.outBytes += len(p)
			res.Content = append(res.Content, &mcp.ImageContent{Data: p, MIMEType: "image/png"})
		}
		for _, w := range a.audio {
			a.outBytes += len(w)
			res.Content = append(res.Content, &mcp.AudioContent{Data: w, MIMEType: "audio/wav"})
		}
		args := []any{"tool", t.Name, "client", client, "caller", c.Owner, "machine", a.machine, "handle", a.handle,
			"in_bytes", a.inBytes, "out_bytes", a.outBytes, "result", a.result, "ms", time.Since(start).Milliseconds()}
		if a.detail != "" {
			args = append(args, "detail", a.detail)
		}
		s.log.Info("MCP call", args...)
		return res, nil, nil
	})
}

// clientName is what the client calls itself, when it says.
func clientName(req *mcp.CallToolRequest) string {
	if req != nil && req.Session != nil {
		if p := req.Session.InitializeParams(); p != nil && p.ClientInfo != nil && p.ClientInfo.Name != "" {
			return oneLine(p.ClientInfo.Name, 64)
		}
	}
	if req != nil && req.Extra != nil && req.Extra.Header != nil {
		if ua := req.Extra.Header.Get("User-Agent"); ua != "" {
			return oneLine(ua, 64)
		}
	}
	return ""
}

func ptr[T any](v T) *T { return &v }

func (s *Server) addTools() {
	register(s, &mcp.Tool{
		Name:  "machines_list",
		Title: "List machines",
		Description: "Lists the environments and machines this client may use, with whether each machine is running. " +
			"A terminal can only be opened in a running machine. Call this first.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: ptr(false)},
	}, s.machinesList)

	register(s, &mcp.Tool{
		Name:  "terminal_open",
		Title: "Open a terminal",
		Description: "Starts a login shell on a PTY in a running machine, as the machine's normal user, and returns a handle (term_...) " +
			"that works until the terminal is closed, goes unused for 30 minutes, or the machine stops. At most 8 terminals per client. " +
			"The reply shows the first screen. Then use terminal_send and terminal_read.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(false), OpenWorldHint: ptr(true)},
	}, s.terminalOpen)

	register(s, &mcp.Tool{
		Name:        "terminal_list",
		Title:       "List terminals",
		Description: "Lists this client's terminals, including ones that ended in the last 5 minutes (their exit code can still be read).",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: ptr(false)},
	}, s.terminalList)

	register(s, &mcp.Tool{
		Name:        "terminal_close",
		Title:       "Close a terminal",
		Description: "Ends the shell and everything running in it. Closing a terminal that has ended is not an error.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(true), IdempotentHint: true, OpenWorldHint: ptr(false)},
	}, s.terminalClose)

	register(s, &mcp.Tool{
		Name:  "terminal_send",
		Title: "Type into a terminal",
		Description: "Types into the terminal: `text` (a newline is Enter) and/or `keys` (named keys such as enter, ctrl-c, up, tab, escape, f5; " +
			"typed after the text). To run a command, send it with a newline at the end. `paste: true` sends the text as a bracketed paste when the program has asked " +
			"for that (editors), so it isn't auto-indented. The reply gives `position`: the output position now. Pass it as `from` to terminal_read " +
			"to see what the input caused, and nothing older. If a person has taken over the keyboard from the web UI, this is refused until they release it.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(true), OpenWorldHint: ptr(true)},
	}, s.terminalSend)

	register(s, &mcp.Tool{
		Name:  "terminal_read",
		Title: "Read from a terminal",
		Description: "Returns output since a position (`from`; default: where the last read ended), or what the screen shows (`view: \"screen\"`, " +
			"best for full-screen programs such as vim and top; `\"both\"` gives both). It can wait first: until output matches `pattern` (RE2 syntax, matched against the plain text of the " +
			"output after `from`), or until the terminal has been silent for `silence_ms`, or until the shell exits, or until `timeout_s` runs out; " +
			"the reply says which. With none of them it returns at once. Output is plain text: colours and cursor movement are removed. " +
			"The reply is cut at `max_bytes` and says so; read again from `next_position` for the rest. If more than the last 1 MiB was written since `from`, " +
			"the reply says how many bytes were lost.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: ptr(false)},
	}, s.terminalRead)
}

// --- machines_list -----------------------------------------------------------

type noArgs struct{}

func (s *Server) machinesList(ctx context.Context, c mcpauth.Caller, _ noArgs, a *call) (string, error) {
	terminal, screen := c.Check(api.AllowTerminal, "") == nil, c.Check(api.AllowScreen, "") == nil
	observe := c.Check(api.AllowObserve, "") == nil
	if !terminal && !screen && !observe {
		return "", refuse("refused", "%v", c.Check(api.AllowTerminal, ""))
	}
	envs, err := s.o.Engine.ListEnvironments(ctx)
	if err != nil {
		return "", s.explain(err)
	}
	var r reply
	n := 0
	for _, e := range envs {
		if !c.MayUseEnvironment(string(e.Name)) {
			continue
		}
		r.line("environment %s", e.Name)
		for _, m := range e.Machines {
			n++
			var parts []string
			if terminal {
				if m.State == api.StateRunning {
					parts = append(parts, "terminal: available")
				} else {
					parts = append(parts, "terminal: not available (the machine is not running; this server can't start it)")
				}
			}
			if screen {
				parts = append(parts, s.screensOf(ctx, string(e.Name), m))
			}
			if len(parts) == 0 {
				r.line("  %s: %s, %s", m.Name, m.State, m.Type)
				continue
			}
			r.line("  %s: %s, %s, %s", m.Name, m.State, m.Type, strings.Join(parts, "; "))
		}
		if len(e.Machines) == 0 {
			r.line("  (no machines)")
		}
	}
	if n == 0 {
		if c.AllEnvironments {
			r.line("There are no machines yet.")
		} else {
			r.line("This client has no machines: it may use environment(s) %s, and none of them has machines (or they don't exist).", strings.Join(c.Environments, ", "))
		}
	} else {
		r.line("")
		if terminal {
			r.line("Open a terminal with terminal_open(environment, machine).")
		}
		if screen {
			r.line("Open a screen with screen_open(environment, machine, kind).")
		}
		if observe {
			r.line("Read logs, traces, metrics and usage with observe_status, logs_search, traces_search, trace_get, metrics_list, metrics_query and usage_get.")
		}
	}
	return r.String(), nil
}

// --- terminal_open -----------------------------------------------------------

type openArgs struct {
	Environment string `json:"environment" jsonschema:"the environment's name, from machines_list"`
	Machine     string `json:"machine" jsonschema:"the machine's name, from machines_list"`
	Cols        int    `json:"cols,omitempty" jsonschema:"terminal width in characters (20 to 500, default 120)"`
	Rows        int    `json:"rows,omitempty" jsonschema:"terminal height in rows (4 to 200, default 32)"`
}

func (s *Server) terminalOpen(ctx context.Context, c mcpauth.Caller, in openArgs, a *call) (string, error) {
	a.machine = oneLine(in.Environment, 64) + "/" + oneLine(in.Machine, 64)
	if err := c.Check(api.AllowTerminal, in.Environment); err != nil {
		return "", refuse("refused", "%v", err)
	}
	if !api.ValidName(in.Environment) || !api.ValidName(in.Machine) {
		return "", refuse("invalid", "environment and machine must be names as machines_list shows them")
	}
	if in.Cols != 0 && (in.Cols < termsession.MinCols || in.Cols > 500) {
		return "", refuse("invalid", "cols must be from %d to 500", termsession.MinCols)
	}
	if in.Rows != 0 && (in.Rows < termsession.MinRows || in.Rows > 200) {
		return "", refuse("invalid", "rows must be from %d to 200", termsession.MinRows)
	}
	sess, err := s.o.Terminals.Open(ctx, termsession.OpenRequest{
		Owner: c.Owner, Client: s.clientLabel(c), Env: in.Environment, Machine: in.Machine, Cols: in.Cols, Rows: in.Rows,
	})
	if err != nil {
		return "", s.explain(err)
	}
	a.handle = sess.ID()
	info := sess.Info()
	var r reply
	r.line("handle: %s", sess.ID())
	r.line("machine: %s/%s", in.Environment, in.Machine)
	r.line("size: %dx%d", info.Cols, info.Rows)
	r.line("position: %d", info.Position)
	r.line("")
	s.screenBlock(&r, sess.Screen())
	r.line("")
	r.line("Use terminal_send with this handle to type, and terminal_read to look. Close it with terminal_close when done.")
	return r.String(), nil
}

func (s *Server) clientLabel(c mcpauth.Caller) string {
	s.mu.Lock()
	n := s.clients[c.Owner]
	s.mu.Unlock()
	if n != "" && n != c.Name {
		return c.Name + " (" + n + ")"
	}
	return c.Name
}

// --- terminal_list -----------------------------------------------------------

func (s *Server) terminalList(ctx context.Context, c mcpauth.Caller, _ noArgs, a *call) (string, error) {
	if err := c.Check(api.AllowTerminal, ""); err != nil {
		return "", refuse("refused", "%v", err)
	}
	var r reply
	n := 0
	details := map[string]string{}
	for _, i := range s.o.Terminals.List(c.Owner) {
		if !c.MayUseEnvironment(string(i.Environment)) {
			continue
		}
		n++
		line := fmt.Sprintf("%s  %s/%s  %dx%d  %s", i.ID, i.Environment, i.Machine, i.Cols, i.Rows, i.State)
		switch i.State {
		case api.TerminalExited:
			line += fmt.Sprintf(" (exit code %d)", *i.ExitCode)
		case api.TerminalEnded:
			how, detail := describe(i)
			line += " (" + strings.TrimPrefix(how, "it ended: ") + ")"
			if detail != "" {
				details[i.ID] = detail
			}
		default:
			line += fmt.Sprintf(", output position %d, last used %s ago", i.Position, time.Since(i.LastUsedAt).Round(time.Second))
			if i.Controller == api.ControllerPerson {
				line += ", a person has taken over the keyboard"
			}
		}
		r.line("%s", line)
	}
	if n == 0 {
		r.line("No terminals are open. terminal_open starts one.")
	}
	for _, id := range slices.Sorted(maps.Keys(details)) {
		r.guest("reason for "+id, details[id])
	}
	return r.String(), nil
}

// --- terminal_close ----------------------------------------------------------

type handleArgs struct {
	Handle string `json:"handle" jsonschema:"the terminal's handle (term_...), from terminal_open"`
}

// session finds the caller's session. A handle that is malformed, unknown, or
// somebody else's gets one answer.
func (s *Server) session(c mcpauth.Caller, handle string, a *call) (*termsession.Session, error) {
	a.handle = oneLine(handle, 32)
	if err := c.Check(api.AllowTerminal, ""); err != nil {
		return nil, refuse("refused", "%v", err)
	}
	sess, err := s.o.Terminals.Get(c.Owner, handle)
	if err == nil {
		env, machine := sess.Machine()
		if !c.MayUseEnvironment(env) {
			err = termsession.ErrNotFound // the token's reach shrank, or the handle isn't its own
		}
		a.machine = env + "/" + machine
	}
	if err != nil {
		return nil, s.explain(termsession.ErrNotFound)
	}
	return sess, nil
}

func (s *Server) terminalClose(ctx context.Context, c mcpauth.Caller, in handleArgs, a *call) (string, error) {
	sess, err := s.session(c, in.Handle, a)
	if err != nil {
		return "", err
	}
	was := sess.Info()
	_ = s.o.Terminals.Close(c.Owner, sess.ID())
	if was.State == api.TerminalRunning {
		return "The terminal " + sess.ID() + " is closed.", nil
	}
	how, detail := describe(was)
	text := "The terminal " + sess.ID() + " had already ended: " + how + "."
	if detail != "" {
		text += "\n" + strings.TrimRight(fence("reason", detail), "\n")
	}
	return text, nil
}

// describe says how a session stands, in words of ours. The second result is
// what the machine or Incus said about it, when it said something: a caller
// puts that in a fence.
func describe(i api.TerminalSessionInfo) (string, string) {
	switch i.State {
	case api.TerminalExited:
		return fmt.Sprintf("the shell exited with code %d", *i.ExitCode), ""
	case api.TerminalEnded:
		// The reasons are ours but for one: why the terminal failed comes from
		// the engine, and so from the machine.
		if detail, ok := strings.CutPrefix(i.Reason, "the terminal failed: "); ok {
			return "it ended: the terminal failed", oneLine(detail, 300)
		}
		return "it ended: " + oneLine(i.Reason, 100), ""
	}
	return "running", ""
}

// --- terminal_send -----------------------------------------------------------

type sendArgs struct {
	Handle string   `json:"handle" jsonschema:"the terminal's handle"`
	Text   string   `json:"text,omitempty" jsonschema:"text to type; a newline is Enter"`
	Keys   []string `json:"keys,omitempty" jsonschema:"named keys to press after the text, such as enter, tab, escape, ctrl-c, ctrl-d, up, down, left, right, home, end, pageup, pagedown, backspace, delete, f1 to f12, alt-b, ctrl-alt-left"`
	Paste  bool     `json:"paste,omitempty" jsonschema:"send text as a bracketed paste, if the program has asked for pastes to be bracketed"`
}

func (s *Server) terminalSend(ctx context.Context, c mcpauth.Caller, in sendArgs, a *call) (string, error) {
	sess, err := s.session(c, in.Handle, a)
	if err != nil {
		return "", err
	}
	if in.Text == "" && len(in.Keys) == 0 {
		return "", refuse("invalid", "give text, keys, or both")
	}
	if len(in.Text) > maxSendBytes || len(in.Keys) > 256 {
		return "", refuse("invalid", "too much to type at once: at most %d bytes of text and 256 keys; send it in parts", maxSendBytes)
	}
	var data []byte
	bracketed := false
	if in.Text != "" {
		data, bracketed = sess.EncodeText(in.Text, in.Paste)
	}
	if len(in.Keys) > 0 {
		kb, err := sess.EncodeKeys(in.Keys)
		if err != nil {
			return "", refuse("invalid", "%v", err)
		}
		data = append(data, kb...)
	}
	a.inBytes = len(data)
	pos := sess.Position()
	if err := sess.Send(ctx, data); err != nil {
		return "", s.explain(err)
	}
	var r reply
	r.line("sent: %d bytes", len(data))
	r.line("position: %d", pos)
	switch {
	case in.Paste && bracketed:
		r.line("paste: sent as a bracketed paste")
	case in.Paste:
		r.line("paste: the program has not asked for bracketed paste, so the text was typed as it is")
	}
	r.line("Read what it caused with terminal_read(handle, from=%d, ...).", pos)
	return r.String(), nil
}

// --- terminal_read -----------------------------------------------------------

type readArgs struct {
	Handle    string `json:"handle" jsonschema:"the terminal's handle"`
	From      *int64 `json:"from,omitempty" jsonschema:"output position to read from (from terminal_send or an earlier read); default: where the last read ended. A pattern only matches output after it"`
	View      string `json:"view,omitempty" jsonschema:"\"output\" (default): new output as plain text; \"screen\": what the screen shows now; \"both\""`
	Pattern   string `json:"pattern,omitempty" jsonschema:"wait until new output matches this RE2 regular expression, for example \"\\\\$ $\" for a prompt"`
	OnScreen  bool   `json:"pattern_on_screen,omitempty" jsonschema:"match the pattern against the screen instead of the output (for full-screen programs); it only counts once something new was written"`
	SilenceMS int    `json:"silence_ms,omitempty" jsonschema:"wait until the terminal has been silent for this many milliseconds"`
	TimeoutS  int    `json:"timeout_s,omitempty" jsonschema:"longest wait in seconds (up to 300). With neither pattern nor silence_ms it waits for the shell to exit. Default 30 when a pattern or silence_ms is given, else 0 (return at once)"`
	MaxBytes  int    `json:"max_bytes,omitempty" jsonschema:"most output to return (default 16384, at most 49152)"`
}

func (s *Server) terminalRead(ctx context.Context, c mcpauth.Caller, in readArgs, a *call) (string, error) {
	sess, err := s.session(c, in.Handle, a)
	if err != nil {
		return "", err
	}
	view := in.View
	if view == "" {
		view = "output"
	}
	if !slices.Contains([]string{"output", "screen", "both"}, view) {
		return "", refuse("invalid", `view must be "output", "screen" or "both"`)
	}
	if in.TimeoutS < 0 || in.TimeoutS > 300 || in.SilenceMS < 0 || in.SilenceMS > 300000 {
		return "", refuse("invalid", "timeout_s must be from 0 to 300 and silence_ms from 0 to 300000")
	}
	if in.MaxBytes < 0 || in.MaxBytes > maxReadBytes {
		return "", refuse("invalid", "max_bytes must be from 1 to %d", maxReadBytes)
	}
	if in.MaxBytes == 0 {
		in.MaxBytes = defaultReadBytes
	}
	var re *regexp.Regexp
	if in.Pattern != "" {
		if len(in.Pattern) > 1024 {
			return "", refuse("invalid", "the pattern is too long (at most 1024 bytes)")
		}
		if re, err = regexp.Compile(in.Pattern); err != nil {
			return "", refuse("invalid", "the pattern is not valid RE2 syntax: %v", err)
		}
	}
	if in.OnScreen && re == nil {
		return "", refuse("invalid", "pattern_on_screen needs a pattern")
	}
	from := int64(-1)
	if in.From != nil {
		if *in.From < 0 {
			return "", refuse("invalid", "from can't be negative")
		}
		from = *in.From
	}
	if from < 0 {
		from = sess.ReadCursor()
	}

	waitFor := "none"
	if re != nil || in.SilenceMS > 0 || in.TimeoutS > 0 {
		timeout := time.Duration(in.TimeoutS) * time.Second
		if timeout == 0 {
			timeout = 30 * time.Second
		}
		res := sess.Wait(ctx, termsession.WaitOptions{
			From: from, Pattern: re, OnScreen: in.OnScreen, Silence: time.Duration(in.SilenceMS) * time.Millisecond, Timeout: timeout,
		})
		waitFor = res.Reason
		if res.Reason == termsession.WaitCancel {
			return "", refuse("cancelled", "the request was cancelled")
		}
	}

	info := sess.Info()
	var r reply
	how, detail := describe(info)
	r.line("state: %s", how)
	if detail != "" {
		r.guest("reason", detail)
	}
	r.line("wait: %s", waitFor)
	var out termsession.ReadResult
	if view != "screen" {
		out = sess.Read(from, in.MaxBytes)
		text := termsession.Plain(out.Data)
		text, truncated := cut(text, maxReplyBytes)
		r.line("from: %d", out.From)
		r.line("next_position: %d", out.Next)
		if out.Lost > 0 {
			r.line("lost_bytes: %d (older output was dropped: only the last %d KiB is kept)", out.Lost, max(s.o.Terminals.RingSize()>>10, 1))
		}
		if out.More || truncated {
			r.line("more_output: yes (this reply was cut; read again with from=%d)", out.Next)
		}
		if text == "" {
			r.line("output: (none)")
		} else {
			r.guest("guest output", text)
		}
	}
	if view != "output" {
		if view == "both" {
			r.line("")
		}
		r.line("position: %d", sess.Position())
		s.screenBlock(&r, sess.Screen())
	}
	if info.State != api.TerminalRunning {
		r.line("")
		r.line("This terminal has ended. Open a new one with terminal_open.")
	}
	return r.String(), nil
}

// screenBlock writes what the screen shows, with row numbers.
func (s *Server) screenBlock(r *reply, v termsession.View) {
	if !v.Available {
		r.line("screen: not available (the terminal emulator was switched off for this session; read the output instead)")
		return
	}
	r.line("screen: %dx%d, cursor at row %d, column %d%s%s", v.Cols, v.Rows, v.CursorRow, v.CursorCol,
		map[bool]string{true: "", false: " (hidden)"}[v.CursorVisible],
		map[bool]string{true: ", alternate screen (a full-screen program is running)", false: ""}[v.AltScreen])
	if len(v.Lines) == 0 && v.Title == "" {
		r.line("(the screen is empty)")
		return
	}
	var b strings.Builder
	if v.Title != "" {
		// The program sets it, so it is the machine's text like the rest.
		fmt.Fprintf(&b, "title (set by the program): %s\n", oneLine(v.Title, 200))
	}
	for i, l := range v.Lines {
		fmt.Fprintf(&b, "%2d| %s\n", i, l)
	}
	text, truncated := cut(b.String(), maxReplyBytes)
	r.guest("guest screen", text)
	if truncated {
		r.line("The screen was cut at %d bytes.", maxReplyBytes)
	}
}

// --- errors ------------------------------------------------------------------

// explain turns an error into one that tells the model what to do next.
func (s *Server) explain(err error) error {
	var ee *engine.Error
	switch {
	case errors.Is(err, termsession.ErrNotFound):
		return refuse("not_found", "There is no terminal with that handle. It may have been closed, have gone unused for 30 minutes, belong to another client, or its machine may have stopped. terminal_list shows what is open; terminal_open starts a new one.")
	case errors.Is(err, termsession.ErrTooMany):
		return refuse("limit", "This client has the most terminals it may have (%d). Close one with terminal_close; terminal_list shows them.", termsession.DefaultMaxPerOwner)
	case errors.Is(err, termsession.ErrOwnerGone):
		return refuse("refused", "This client's token was revoked or has expired. Ask the user for a new one.")
	case errors.Is(err, termsession.ErrEnded):
		return refuse("ended", "The terminal has ended. terminal_read shows how (state, and the last output); terminal_open starts a new one.")
	case errors.Is(err, termsession.ErrTakenOver):
		return refuse("taken_over", "%v.", err)
	case errors.Is(err, termsession.ErrBusy):
		return refuse("busy", "%v.", err)
	case errors.As(err, &ee):
		switch ee.Kind {
		case engine.KindNotFound:
			return refuse("not_found", "No such environment or machine. machines_list shows the ones this client may use.")
		case engine.KindConflict:
			return refuse("not_running", "The machine is not running, so it has no terminal. This server can't start machines: ask the user to start it, then try again.")
		case engine.KindUnavailable:
			return refuse("unavailable", "The machine can't be reached right now. Try again in a moment. What the engine said:\n%s", strings.TrimRight(fence("engine message", oneLine(ee.Message, 200)), "\n"))
		}
		return refuse("error", "The request failed. What the engine said:\n%s", strings.TrimRight(fence("engine message", oneLine(ee.Message, 200)), "\n"))
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return refuse("cancelled", "the request was cancelled")
	}
	return err
}
