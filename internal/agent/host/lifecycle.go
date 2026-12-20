package host

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// ErrLifecycleUnsupported means the machine's agent can't run a box's hooks or report its application over the session: the session is
// turned off, the agent is older than this (it has no lifecycle/1), or it is a Windows machine.
var ErrLifecycleUnsupported = errors.New("the machine's agent does not support the lifecycle of a box (lifecycle/1)")

// LifecycleStream is what the daemon's follower of a machine needs of a watch stream, which the fake agents of the tests give too.
type LifecycleStream interface {
	// Next reads the next state the agent reported, checked (ValidLifecycleReport). A line that is not valid is an error, which ends
	// the stream: the guest is not trusted.
	Next() (api.LifecycleReport, error)
	Close() error
}

var _ LifecycleStream = (*lifecycleConn)(nil)

type lifecycleConn struct {
	st   net.Conn
	br   *bufio.Reader
	once sync.Once
	c    *Client
}

// LifecycleApply says whether the machine's agent can restart the application, say what is pending a restart and run the configure hook of a
// machine that was set up (lifecycle-apply/1). The same errors as a stream that can't be opened: ErrLifecycleUnsupported for a session that is
// off or an agent older than lifecycle/1; false with no error for an agent that has lifecycle/1 and not this.
func (c *Client) LifecycleApply(ctx context.Context) (bool, error) {
	if c.opts.Mux == MuxOff {
		return false, fmt.Errorf("%w: the session is turned off (WEI_AGENT_MUX)", ErrLifecycleUnsupported)
	}
	sess, err := c.ensureSession(ctx)
	if errors.Is(err, errMuxUnsupported) {
		return false, ErrLifecycleUnsupported
	}
	if err != nil {
		return false, err
	}
	if !api.HasCapability(sess.s.Peer.Features, api.CapLifecycle) {
		return false, fmt.Errorf("%w: the agent in the machine is older than this (it is replaced at the next start of the machine)", ErrLifecycleUnsupported)
	}
	return api.HasCapability(sess.s.Peer.Features, api.CapLifecycleApply), nil
}

// ErrLifecycleApplyUnsupported means the agent has lifecycle/1 and not lifecycle-apply/1: it runs the first start and reports readiness, and it
// can't restart the application or say what is pending.
var ErrLifecycleApplyUnsupported = fmt.Errorf("%w: the agent in the machine can't restart an application or say what waits for a restart (lifecycle-apply/1): update it with `wei agent update`", ErrLifecycleUnsupported)

// openLifecycle opens a stream of the lifecycle target and sends the request.
func (c *Client) openLifecycle(ctx context.Context, req api.LifecycleOpen) (*lifecycleConn, error) {
	if c.opts.Mux == MuxOff {
		return nil, fmt.Errorf("%w: the session is turned off (WEI_AGENT_MUX)", ErrLifecycleUnsupported)
	}
	var st net.Conn
	for try := 0; ; try++ {
		sess, err := c.ensureSession(ctx)
		if errors.Is(err, errMuxUnsupported) {
			return nil, ErrLifecycleUnsupported
		}
		if err != nil {
			return nil, err
		}
		if !api.HasCapability(sess.s.Peer.Features, api.CapLifecycle) {
			return nil, fmt.Errorf("%w: the agent in the machine is older than this (it is replaced at the next start of the machine)", ErrLifecycleUnsupported)
		}
		if (req.Mode == api.LifecycleModeRestart || req.Mode == api.LifecycleModeState) && !api.HasCapability(sess.s.Peer.Features, api.CapLifecycleApply) {
			return nil, ErrLifecycleApplyUnsupported
		}
		st, err = sess.s.Open(ctx, api.MuxTargetLifecycle)
		if err == nil {
			break
		}
		if ctx.Err() != nil || try >= 1 {
			return nil, err
		}
	}
	req.V = api.LifecycleProto
	b, _ := json.Marshal(req)
	if len(b) > api.MaxLifecycleOpen {
		st.Close()
		return nil, fmt.Errorf("the lifecycle request is %d bytes; the most is %d", len(b), api.MaxLifecycleOpen)
	}
	if _, err := st.Write(append(b, '\n')); err != nil {
		st.Close()
		return nil, err
	}
	w := &lifecycleConn{st: st, br: bufio.NewReaderSize(st, 16<<10), c: c}
	c.mu.Lock()
	if c.life == nil {
		c.life = map[*lifecycleConn]struct{}{}
	}
	c.life[w] = struct{}{}
	c.mu.Unlock()
	return w, nil
}

// readEvent reads one line of the agent, limited.
func (w *lifecycleConn) readEvent() (api.LifecycleEvent, error) {
	var line []byte
	for {
		chunk, err := w.br.ReadSlice('\n')
		line = append(line, chunk...)
		if len(line) > api.MaxLifecycleLine {
			return api.LifecycleEvent{}, errors.New("the guest sent a line over the limit")
		}
		if err == nil {
			break
		}
		if err != bufio.ErrBufferFull {
			if err == io.EOF && len(line) > 0 {
				err = io.ErrUnexpectedEOF
			}
			return api.LifecycleEvent{}, err
		}
	}
	var ev api.LifecycleEvent
	if err := json.Unmarshal(line, &ev); err != nil {
		return api.LifecycleEvent{}, fmt.Errorf("the guest sent a line that is not a lifecycle event: %w", err)
	}
	if ev.Unsupported != "" {
		return api.LifecycleEvent{}, fmt.Errorf("%w: %s", ErrLifecycleUnsupported, sanitize(ev.Unsupported, 256))
	}
	return ev, nil
}

// Close ends the stream, and with it the work in the guest (a script that runs is killed).
func (w *lifecycleConn) Close() error {
	w.once.Do(func() {
		w.c.mu.Lock()
		delete(w.c.life, w)
		w.c.mu.Unlock()
	})
	return w.st.Close()
}

// ValidLifecycleReport checks what a guest said of its application: a known state, a detail of plain text cut short.
func ValidLifecycleReport(r api.LifecycleReport) (api.LifecycleReport, error) {
	switch r.State {
	case api.LifecycleStateReady, api.LifecycleStateStarting, api.LifecycleStateFailed:
	default:
		return api.LifecycleReport{}, fmt.Errorf("the guest sent a state that is not one: %q", sanitize(r.State, 32))
	}
	pending, err := validPending(r.Pending)
	if err != nil {
		return api.LifecycleReport{}, err
	}
	return api.LifecycleReport{State: r.State, Detail: sanitize(r.Detail, 300), Pending: pending}, nil
}

// validPending checks the names a guest says are pending a restart: at most MaxPending, each a parameter name, none twice. The daemon takes
// only those the box declared as `restart`; what is checked here is that the guest sent names and nothing else.
func validPending(in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, nil
	}
	if len(in) > api.MaxPending {
		return nil, fmt.Errorf("the guest says %d parameters are pending a restart; a box has at most %d", len(in), api.MaxPending)
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, n := range in {
		if !validParameterName(n) {
			return nil, fmt.Errorf("the guest sent a pending parameter that is not a name (%q)", sanitize(n, 40))
		}
		if seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	return out, nil
}

// validParameterName is the pattern of a parameter's name: a lowercase letter, then lowercase letters, digits and underscores, at most 32.
func validParameterName(n string) bool {
	if n == "" || len(n) > 32 {
		return false
	}
	for i, r := range n {
		switch {
		case r >= 'a' && r <= 'z':
		case i > 0 && (r >= '0' && r <= '9' || r == '_'):
		default:
			return false
		}
	}
	return true
}

// OpenLifecycleWatch opens a stream that reports the machine's application over its session: the state at once, and when it changed.
func (c *Client) OpenLifecycleWatch(ctx context.Context, ready api.LifecycleReady) (LifecycleStream, error) {
	w, err := c.openLifecycle(ctx, api.LifecycleOpen{Mode: api.LifecycleModeWatch, Ready: &ready})
	if err != nil {
		return nil, err
	}
	return w, nil
}

// Next implements LifecycleStream.
func (w *lifecycleConn) Next() (api.LifecycleReport, error) {
	ev, err := w.readEvent()
	if err != nil {
		return api.LifecycleReport{}, err
	}
	if ev.State == nil {
		return api.LifecycleReport{}, errors.New("the guest sent a line that is not a state")
	}
	return ValidLifecycleReport(*ev.State)
}

// RestartApp restarts the application's launcher in the machine and waits until it answers again, calling out with each line of progress. It
// returns how the restart ended: Done.OK, or Done.Error, with Done.Pending the parameters still waiting (none after a restart that worked).
func (c *Client) RestartApp(ctx context.Context, r api.LifecycleRestart, out func(line string)) (api.LifecycleDone, error) {
	return c.runRestartMode(ctx, api.LifecycleModeRestart, r, out)
}

// RecordParameters tells the agent that the parameter files in the machine are what the application's next launch reads (a box that has
// parameters that need a restart and no configure hook), and returns what is pending.
func (c *Client) RecordParameters(ctx context.Context, r api.LifecycleRestart) (api.LifecycleDone, error) {
	return c.runRestartMode(ctx, api.LifecycleModeState, r, func(string) {})
}

func (c *Client) runRestartMode(ctx context.Context, mode string, r api.LifecycleRestart, out func(line string)) (api.LifecycleDone, error) {
	if !validHostUnit(r.Unit) {
		return api.LifecycleDone{}, fmt.Errorf("%q is not a unit name the daemon sends", r.Unit)
	}
	w, err := c.openLifecycle(ctx, api.LifecycleOpen{Mode: mode, Restart: &r})
	if err != nil {
		return api.LifecycleDone{}, err
	}
	return w.runHook(ctx, out, nil)
}

// validHostUnit is the pattern of a systemd service unit's name.
func validHostUnit(u string) bool {
	if !strings.HasSuffix(u, ".service") || len(u) > 128+len(".service") {
		return false
	}
	for _, r := range strings.TrimSuffix(u, ".service") {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '@', r == ':', r == '.', r == '_', r == '-':
		default:
			return false
		}
	}
	return len(u) > len(".service")
}

// maxHookOutput bounds what a hook may send in all: the guest is not trusted.
const maxHookOutput = 16 << 20

// RunHook runs a hook of the box in the machine and waits for it, calling out with each line of output (cleaned of control
// characters and cut short). A guest that sends more than maxHookOutput bytes, or a line that is not valid, ends it with an error.
// Cancelling ctx closes the stream, and the agent kills the hook. The request names the script and carries no text.
func (c *Client) RunHook(ctx context.Context, h api.LifecycleHook, out func(line string)) (api.LifecycleDone, error) {
	if !validHookRequest(h) {
		return api.LifecycleDone{}, fmt.Errorf("the hook %q or its script %q is not a name the daemon sends", h.Name, h.Script)
	}
	w, err := c.openLifecycle(ctx, api.LifecycleOpen{Mode: api.LifecycleModeHook, Hook: &h})
	if err != nil {
		return api.LifecycleDone{}, err
	}
	return w.runHook(ctx, out, h.Publish)
}

// validHookRequest is the host's own check of what it is about to send: a hook name of the box's declaration and a script name, so that
// a request can't carry a path.
func validHookRequest(h api.LifecycleHook) bool {
	switch h.Name {
	case api.HookFirstStart, api.HookConfigure, api.HookBackup, api.HookRestore, api.HookUpgrade:
	default:
		return false
	}
	return ValidHookScriptName(h.Script)
}

// ValidHookScriptName says whether a name is a file of the hooks directory the agent will open: letters, digits, dot, underscore and
// hyphen, beginning with a letter or a digit, at most 64 characters (a name is never a path).
func ValidHookScriptName(n string) bool {
	if n == "" || len(n) > 64 {
		return false
	}
	for i, r := range n {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case i > 0 && (r == '.' || r == '_' || r == '-'):
		default:
			return false
		}
	}
	return true
}

// runHook reads a hook's events until it ends.
func (w *lifecycleConn) runHook(ctx context.Context, out func(line string), publish []string) (api.LifecycleDone, error) {
	defer func() { _ = w.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = w.Close() })
	defer stop()
	total := 0
	for {
		ev, err := w.readEvent()
		if err != nil {
			if ctx.Err() != nil {
				return api.LifecycleDone{}, context.Cause(ctx)
			}
			return api.LifecycleDone{}, err
		}
		total += len(ev.Out) + 1
		if total > maxHookOutput {
			return api.LifecycleDone{}, errors.New("the guest sent more output than a hook may")
		}
		if ev.Out != "" {
			out(sanitize(ev.Out, 4096))
		}
		if ev.Done != nil {
			d := *ev.Done
			d.Error = sanitize(strings.TrimSpace(d.Error), 400)
			if d.Exit != nil && (*d.Exit < 0 || *d.Exit > 255) {
				d.Exit = nil
			}
			if d.Refused && (d.OK || d.Exit == nil || *d.Exit != api.HookRefused) {
				return api.LifecycleDone{}, errors.New("the guest said a hook was refused without the exit status that means so")
			}
			files, err := ValidPublished(publish, d.Files)
			if err != nil {
				return api.LifecycleDone{}, err
			}
			if d.OK && len(files) != len(publish) {
				return api.LifecycleDone{}, fmt.Errorf("the guest's hook ended without the files it should publish (%s)", strings.Join(publish, ", "))
			}
			d.Files = files
			if d.Pending, err = validPending(d.Pending); err != nil {
				return api.LifecycleDone{}, err
			}
			return d, nil
		}
	}
}

// closeLifecycle closes every service stream (the session ends or is replaced; the follower opens a new one).
func (c *Client) closeLifecycle() {
	c.mu.Lock()
	ls := make([]*lifecycleConn, 0, len(c.life))
	for l := range c.life {
		ls = append(ls, l)
	}
	c.mu.Unlock()
	for _, l := range ls {
		_ = l.Close()
	}
}

// ValidPublished checks the files a guest sent as a hook's published ones: only the names the entry listed, each a plain text
// of at most MaxPublishedFile bytes (valid UTF-8, no control character but newline and tab), at most MaxPublishedTotal bytes in all. The
// guest is not trusted: a name that is not on the list, or a file that is not text, ends the hook with an error and nothing is
// taken from it.
func ValidPublished(want []string, got map[string]string) (map[string]string, error) {
	if len(got) == 0 {
		return nil, nil
	}
	if len(got) > api.MaxPublishedFiles {
		return nil, errors.New("the guest published more files than a hook may")
	}
	out := map[string]string{}
	total := 0
	for k, v := range got {
		ok := false
		for _, w := range want {
			if w == k {
				ok = true
			}
		}
		if !ok {
			return nil, fmt.Errorf("the guest published a file the entry did not list (%q)", sanitize(k, 64))
		}
		if len(v) == 0 || len(v) > api.MaxPublishedFile {
			return nil, fmt.Errorf("the guest published %s with %d bytes; a file is 1 to %d", k, len(v), api.MaxPublishedFile)
		}
		if !utf8.ValidString(v) {
			return nil, fmt.Errorf("the guest's published file %s is not UTF-8 text", k)
		}
		for _, r := range v {
			if r < 0x20 && r != '\n' && r != '\t' || r == 0x7f {
				return nil, fmt.Errorf("the guest's published file %s has a control character", k)
			}
		}
		total += len(v)
		out[k] = v
	}
	if total > api.MaxPublishedTotal {
		return nil, errors.New("the guest's published files are over the limit")
	}
	return out, nil
}
