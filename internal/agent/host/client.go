package host

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// Options tune a Client. Zero values select the defaults noted.
type Options struct {
	// CallTimeout bounds every call except uploads and event streams (30s).
	CallTimeout time.Duration
	// UserTimeout bounds PutUser, which may create accounts and start sshd (3m).
	UserTimeout time.Duration
	// HeaderTimeout bounds the wait for response headers (60s).
	HeaderTimeout time.Duration
	// MaxConns limits concurrent exec sessions to one instance (8).
	MaxConns int
	// Mux says when traffic goes over one long session instead of an exec per
	// connection: automatic (Windows machines), always, or never. The zero
	// value reads WEI_AGENT_MUX (on, off; else automatic).
	Mux MuxMode
	// MuxConfig sets the timers of the session (tests); MuxLossDelay is the
	// wait before a new session is tried after one was lost (2s).
	MuxConfig    mux.Config
	MuxLossDelay time.Duration
}

func (o *Options) defaults() {
	if o.CallTimeout <= 0 {
		o.CallTimeout = 30 * time.Second
	}
	if o.UserTimeout <= 0 {
		o.UserTimeout = 3 * time.Minute
	}
	if o.HeaderTimeout <= 0 {
		o.HeaderTimeout = 60 * time.Second
	}
	if o.MaxConns <= 0 {
		o.MaxConns = 8
	}
	if o.Mux == MuxAuto {
		o.Mux = muxModeFromEnv()
	}
}

// Client talks to the agent in one instance. It is safe for concurrent use:
// calls and event streams share a small pool of exec sessions.
type Client struct {
	ex       Executor
	instance string
	opts     Options
	hc       *http.Client
	// guestOS tells which system the machine runs, from what Incus knows of its
	// image (never from the guest). Nil means Linux.
	guestOS func(ctx context.Context) (api.GuestOS, error)

	mu       sync.Mutex
	lastExec string
	layout   *api.Layout                 // set once the system is known
	mx       muxState                    // the long session (session.go)
	logs     map[*LogsConn]struct{}      // open streams of logs (logs.go)
	otlp     map[*OTLPConn]struct{}      // open streams of OTLP (otlp.go)
	obi      map[*OBIConn]struct{}       // open streams of OBI (obi.go)
	sshw     map[*SSHWatchConn]struct{}  // open streams of the SSH watch (sshwatch.go)
	life     map[*lifecycleConn]struct{} // open streams of the lifecycle target (lifecycle.go)
}

// NewClient returns a client for the agent in instance.
func NewClient(ex Executor, instance string, opts Options) *Client {
	opts.defaults()
	c := &Client{ex: ex, instance: instance, opts: opts}
	c.hc = &http.Client{Transport: newTransport(c)}
	return c
}

// Layout returns the paths of the agent in the machine, for its system. It asks
// the machine's system once and remembers the answer; a failure to find out is
// returned and asked again next time.
func (c *Client) Layout(ctx context.Context) (api.Layout, error) {
	c.mu.Lock()
	l := c.layout
	c.mu.Unlock()
	if l != nil {
		return *l, nil
	}
	gos := api.OSLinux
	if c.guestOS != nil {
		var err error
		if gos, err = c.guestOS(ctx); err != nil {
			return api.Layout{}, fmt.Errorf("find out which system %s runs: %w", c.instance, err)
		}
	}
	lay := api.LayoutFor(gos)
	c.mu.Lock()
	c.layout = &lay
	c.mu.Unlock()
	return lay, nil
}

// setLayout replaces the layout the client uses (Ensure does, once it has installed or looked at the agent).
func (c *Client) setLayout(l api.Layout) {
	c.mu.Lock()
	c.layout = &l
	c.mu.Unlock()
}

func (c *Client) forgetLayout() {
	c.mu.Lock()
	c.layout = nil
	c.mu.Unlock()
}

// Instance returns the instance this client talks to.
func (c *Client) Instance() string { return c.instance }

// CloseIdle drops pooled sessions, for example after the agent was replaced.
func (c *Client) CloseIdle() { c.hc.CloseIdleConnections() }

// Close releases the client's sessions. The machine is going away (stopped or
// deleted), and the guest is told so.
func (c *Client) Close() {
	c.closeSession(mux.ByeHalting, "the machine is stopping")
	c.hc.CloseIdleConnections()
}

func (c *Client) wrap(err error) error {
	if err == nil {
		return nil
	}
	c.mu.Lock()
	le := c.lastExec
	c.mu.Unlock()
	if le != "" && !errors.Is(err, ErrInvalidReply) {
		return fmt.Errorf("%w: %w (%s)", ErrUnreachable, err, le)
	}
	return err
}

const maxErrorBody = 64 << 10

func (c *Client) newRequest(ctx context.Context, method, path string, q url.Values, body io.Reader, ctype string) (*http.Request, error) {
	u := "http://agent" + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	return req, nil
}

// remoteError decodes a non-2xx reply.
func remoteError(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	var e api.Error
	_ = json.Unmarshal(b, &e)
	msg := sanitize(e.Message, 512)
	if msg == "" {
		msg = http.StatusText(resp.StatusCode)
	}
	re := &RemoteError{Status: resp.StatusCode, Code: sanitize(e.Code, 32), Message: msg}
	if resp.StatusCode == http.StatusConflict {
		switch e.Code {
		case api.CodeNoDesktop:
			return fmt.Errorf("%w: %w", ErrNoDesktop, re)
		case api.CodeNoSession:
			return fmt.Errorf("%w: %w", ErrNoSession, re)
		case api.CodeSecureDesktop:
			return fmt.Errorf("%w: %w", ErrSecureDesktop, re)
		case api.CodeNoGraphicalSession:
			return fmt.Errorf("%w: %w", ErrNoGraphicalSession, re)
		case api.CodeOtherUser:
			return fmt.Errorf("%w: %w", ErrOtherUser, re)
		case api.CodeNoWindow:
			return fmt.Errorf("%w: %w", ErrNoWindow, re)
		case api.CodeFixedSize:
			return fmt.Errorf("%w: %w", ErrWindowFixed, re)
		case api.CodeUserBusy:
			return fmt.Errorf("%w: %w", ErrWindowBusy, re)
		case api.CodeElevatedWindow:
			return fmt.Errorf("%w: %w", ErrWindowElevated, re)
		case api.CodeUnsupported:
			return fmt.Errorf("%w: %w", ErrLinkUnsupported, re)
		}
	}
	if resp.StatusCode == http.StatusNotFound && e.Code == api.CodeNotFound {
		return fmt.Errorf("%w: %w", ErrJobNotFound, re)
	}
	return re
}

// do performs a bounded JSON call.
func (c *Client) do(ctx context.Context, timeout time.Duration, method, path string, q url.Values, in, out any) error {
	var body io.Reader
	var ctype string
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
		ctype = "application/json"
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := c.newRequest(ctx, method, path, q, body, ctype)
	if err != nil {
		return err
	}
	return c.roundTrip(req, out)
}

func (c *Client) roundTrip(req *http.Request, out any) error {
	return c.roundTripMax(req, out, api.MaxJSONBody)
}

func (c *Client) roundTripMax(req *http.Request, out any, max int) error {
	resp, err := c.hc.Do(req)
	if err != nil {
		return c.wrap(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return remoteError(resp)
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBody))
		return nil
	}
	// One byte over the limit tells an oversized reply from an exact fit.
	b, err := io.ReadAll(io.LimitReader(resp.Body, int64(max)+1))
	if err != nil {
		return c.wrap(err)
	}
	if len(b) > max {
		return invalid("reply exceeds %d bytes", max)
	}
	if err := json.Unmarshal(b, out); err != nil {
		return invalid("malformed JSON: %v", err)
	}
	return nil
}

// Info returns the agent's description of itself and the machine.
func (c *Client) Info(ctx context.Context) (*api.Info, error) {
	var in api.Info
	if err := c.do(ctx, c.opts.CallTimeout, "GET", api.PathInfo, nil, nil, &in); err != nil {
		return nil, err
	}
	info, err := validInfo(&in)
	if err == nil {
		c.noteCapabilities(info.Capabilities)
	}
	return info, err
}

// Ready asks whether the machine is ready, waiting up to q.Timeout for it.
// A machine that is not ready after the wait is a normal result
// (Ready.Ready == false), not an error.
func (c *Client) Ready(ctx context.Context, q api.ReadyQuery) (*api.Ready, error) {
	v := url.Values{}
	if q.Timeout > 0 {
		v.Set("timeout", q.Timeout.String())
	}
	for _, m := range q.Mounts {
		v.Add("mount", m)
	}
	if q.DefaultRoute {
		v.Set("default_route", "1")
	}
	var in api.Ready
	if err := c.do(ctx, c.opts.CallTimeout+q.Timeout, "GET", api.PathReady, v, nil, &in); err != nil {
		return nil, err
	}
	return validReady(&in)
}

// SetNetwork replaces the desired network state: hostname and fixed addresses.
func (c *Client) SetNetwork(ctx context.Context, cfg api.NetworkConfig) (*api.NetworkStatus, error) {
	var in api.NetworkStatus
	if err := c.do(ctx, c.opts.CallTimeout, "PUT", api.PathNetwork, nil, cfg, &in); err != nil {
		return nil, err
	}
	return validNetworkStatus(&in)
}

// SetShares replaces the folders of the host that the agent keeps mounted
// (Windows; the agent of another system refuses). It does not wait for the
// mounts: Ready, asked for the mount points, does.
func (c *Client) SetShares(ctx context.Context, cfg api.ShareConfig) (*api.ShareStatus, error) {
	var in api.ShareStatus
	if err := c.do(ctx, c.opts.CallTimeout, "PUT", api.PathShares, nil, cfg, &in); err != nil {
		return nil, err
	}
	return validShareStatus(&in)
}

// Shares says what became of the shares: why one is not mounted.
func (c *Client) Shares(ctx context.Context) (*api.ShareStatus, error) {
	var in api.ShareStatus
	if err := c.do(ctx, c.opts.CallTimeout, "GET", api.PathShares, nil, nil, &in); err != nil {
		return nil, err
	}
	return validShareStatus(&in)
}

// SetUser creates or updates a user, its sudo drop-in and authorized keys, and
// starts the SSH server if one is installed.
func (c *Client) SetUser(ctx context.Context, req api.UserRequest) (*api.UserStatus, error) {
	var in api.UserStatus
	if err := c.do(ctx, c.opts.UserTimeout, "PUT", api.PathUser, nil, req, &in); err != nil {
		return nil, err
	}
	return validUserStatus(&in, req.Name)
}

// SetSignIn sets the machine's user's password and the console's automatic sign-in (Windows). The request
// holds the password; nothing here logs it, and the reply never holds one.
func (c *Client) SetSignIn(ctx context.Context, req api.SignInRequest) (*api.SignInStatus, error) {
	var in api.SignInStatus
	if err := c.do(ctx, c.opts.UserTimeout, "PUT", api.PathSignIn, nil, req, &in); err != nil {
		return nil, err
	}
	return validSignInStatus(&in, req.Name)
}

// PutFiles uploads a tar archive and has the agent unpack it as described by q.
// There is no overall time limit beyond ctx, and no automatic retry, because
// the stream cannot be replayed.
func (c *Client) PutFiles(ctx context.Context, q api.FilesQuery, tarStream io.Reader) (*api.FilesResult, error) {
	v := url.Values{"dest": {q.Dest}, "kind": {q.Kind}}
	if q.User != "" {
		v.Set("user", q.User)
	}
	if q.Contents {
		v.Set("contents", "1")
	}
	req, err := c.newRequest(ctx, "POST", api.PathFiles, v, tarStream, "application/x-tar")
	if err != nil {
		return nil, err
	}
	var in api.FilesResult
	if err := c.roundTrip(req, &in); err != nil {
		return nil, err
	}
	return validFilesResult(&in)
}

func checkID(id string) error {
	if !api.ValidJobID(id) {
		return fmt.Errorf("invalid job id %q", id)
	}
	return nil
}

// StartJob starts a job with a caller-chosen ID. Starting the same job twice
// with the same spec returns the existing job, so it is retried on transport
// errors. A different spec under an existing ID is a conflict.
func (c *Client) StartJob(ctx context.Context, id string, spec api.JobSpec) (*api.Job, error) {
	if err := checkID(id); err != nil {
		return nil, err
	}
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	var last error
	for attempt := 0; attempt < 4; attempt++ {
		var in api.Job
		err := c.do(ctx, c.opts.CallTimeout, "POST", api.PathJobs, nil, api.JobRequest{ID: id, Spec: spec}, &in)
		if err == nil {
			return validJob(&in, id)
		}
		var re *RemoteError
		if errors.As(err, &re) || errors.Is(err, ErrInvalidReply) || ctx.Err() != nil {
			return nil, err
		}
		last = err
		if !sleep(ctx, time.Duration(attempt+1)*300*time.Millisecond) {
			break
		}
	}
	return nil, last
}

// Job returns a job's status.
func (c *Client) Job(ctx context.Context, id string) (*api.Job, error) {
	if err := checkID(id); err != nil {
		return nil, err
	}
	var in api.Job
	if err := c.do(ctx, c.opts.CallTimeout, "GET", api.JobPath(id), nil, nil, &in); err != nil {
		return nil, err
	}
	return validJob(&in, id)
}

// Jobs lists the agent's jobs.
func (c *Client) Jobs(ctx context.Context) ([]api.Job, error) {
	var in api.JobList
	if err := c.do(ctx, c.opts.CallTimeout, "GET", api.PathJobs, nil, nil, &in); err != nil {
		return nil, err
	}
	if len(in.Jobs) > 10000 {
		return nil, invalid("too many jobs")
	}
	out := make([]api.Job, 0, len(in.Jobs))
	for i := range in.Jobs {
		if !api.ValidJobID(in.Jobs[i].ID) {
			return nil, invalid("bad job id in list")
		}
		j, err := validJob(&in.Jobs[i], in.Jobs[i].ID)
		if err != nil {
			return nil, err
		}
		out = append(out, *j)
	}
	return out, nil
}

// CancelJob stops a running job's whole process tree: SIGTERM, then SIGKILL
// after grace. It waits up to wait for the job to end and returns its state.
func (c *Client) CancelJob(ctx context.Context, id string, grace, wait time.Duration) (*api.Job, error) {
	if err := checkID(id); err != nil {
		return nil, err
	}
	v := url.Values{"grace": {grace.String()}, "wait": {wait.String()}}
	var in api.Job
	if err := c.do(ctx, c.opts.CallTimeout+wait, "DELETE", api.JobPath(id), v, nil, &in); err != nil {
		return nil, err
	}
	return validJob(&in, id)
}

// RemoveJob deletes a finished job and its recorded output.
func (c *Client) RemoveJob(ctx context.Context, id string) error {
	if err := checkID(id); err != nil {
		return err
	}
	return c.do(ctx, c.opts.CallTimeout, "DELETE", api.JobPath(id), url.Values{"remove": {"1"}}, nil, nil)
}

// FollowOptions tune FollowJob.
type FollowOptions struct {
	// From is the last event ID already seen; delivery resumes after it.
	From uint64
	// MaxRetries bounds consecutive failed connection attempts (20).
	MaxRetries int
	// IdleTimeout reconnects a stream that has gone quiet, including pings (45s).
	IdleTimeout time.Duration
	// MaxBytes bounds the output delivered in this call, counting 64 bytes of
	// overhead per event (512 MiB).
	MaxBytes int64
}

// FollowJob delivers a job's output events to fn and returns the final job
// status. Lost connections, including an agent restart, are retried from the
// last delivered event, so fn sees every event exactly once and in order.
// Pings and the terminal event are consumed here; fn gets only output and
// truncation markers. If fn returns an error, FollowJob stops with it.
func (c *Client) FollowJob(ctx context.Context, id string, opts FollowOptions, fn func(api.JobEvent) error) (*api.Job, error) {
	if err := checkID(id); err != nil {
		return nil, err
	}
	if opts.MaxRetries <= 0 {
		opts.MaxRetries = 20
	}
	if opts.IdleTimeout <= 0 {
		opts.IdleTimeout = 3 * api.PingInterval
	}
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = 512 << 20
	}
	last := opts.From
	var total int64
	failures := 0
	backoff := 200 * time.Millisecond
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		job, progressed, err := c.followOnce(ctx, id, &last, &total, opts, fn)
		if job != nil {
			return job, nil
		}
		if err != nil {
			var re *RemoteError
			var cbe *callbackError
			switch {
			case errors.Is(err, ErrInvalidReply), errors.Is(err, ErrJobNotFound), errors.As(err, &re) && re.Status/100 == 4:
				return nil, err
			case errors.As(err, &cbe):
				return nil, cbe.err
			case ctx.Err() != nil:
				return nil, ctx.Err()
			}
		}
		if progressed {
			failures, backoff = 0, 200*time.Millisecond
		}
		failures++
		if failures > opts.MaxRetries {
			if err == nil {
				err = errors.New("event stream ended without a final event")
			}
			return nil, fmt.Errorf("%w: following job %s: %v", ErrUnreachable, id, err)
		}
		if !sleep(ctx, backoff) {
			return nil, ctx.Err()
		}
		backoff = min(backoff*2, 3*time.Second)
	}
}

// callbackError carries the caller's own error out through the retry loop.
type callbackError struct{ err error }

func (e *callbackError) Error() string { return e.err.Error() }

// followOnce runs one connection of a follow. It returns the final job when
// the stream ended properly.
func (c *Client) followOnce(ctx context.Context, id string, last *uint64, total *int64, opts FollowOptions, fn func(api.JobEvent) error) (job *api.Job, progressed bool, err error) {
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	idle := time.AfterFunc(opts.IdleTimeout, cancel)
	defer idle.Stop()

	v := url.Values{"from": {strconv.FormatUint(*last, 10)}, "follow": {"1"}}
	req, err := c.newRequest(sctx, "GET", api.JobEventsPath(id), v, nil, "")
	if err != nil {
		return nil, false, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, false, c.wrap(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, false, remoteError(resp)
	}
	br := bufio.NewReaderSize(resp.Body, 64<<10)
	for {
		line, err := readLimitedLine(br, api.MaxEventLine)
		if err != nil {
			if errors.Is(err, ErrInvalidReply) {
				return nil, progressed, err
			}
			if sctx.Err() != nil && ctx.Err() == nil {
				err = errors.New("stream idle for too long")
			}
			return nil, progressed, c.wrap(err)
		}
		idle.Reset(opts.IdleTimeout)
		progressed = true
		var ev api.JobEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			return nil, progressed, invalid("malformed event: %v", err)
		}
		switch ev.Stream {
		case api.StreamPing:
			continue
		case api.StreamEnd:
			if ev.Job == nil {
				return nil, progressed, invalid("end event without job")
			}
			if ev.ID <= *last {
				return nil, progressed, invalid("event IDs went backwards")
			}
			j, err := validJob(ev.Job, id)
			if err != nil {
				return nil, progressed, err
			}
			if !j.State.Final() {
				return nil, progressed, invalid("end event for a job that is still running")
			}
			return j, progressed, nil
		case api.StreamStdout, api.StreamStderr, api.StreamTruncated:
		default:
			return nil, progressed, invalid("unknown event stream %q", sanitize(ev.Stream, 16))
		}
		if ev.ID <= *last {
			return nil, progressed, invalid("event IDs went backwards")
		}
		if len(ev.Data) > api.MaxEventData {
			return nil, progressed, invalid("event data exceeds %d bytes", api.MaxEventData)
		}
		// Each event costs something even when empty, so a guest cannot keep a
		// follow alive forever with tiny events.
		*total += int64(len(ev.Data)) + 64
		if *total > opts.MaxBytes {
			return nil, progressed, invalid("job output exceeds the %d byte limit of this call", opts.MaxBytes)
		}
		ev.Job = nil
		if err := fn(ev); err != nil {
			return nil, progressed, &callbackError{err}
		}
		*last = ev.ID
	}
}

// readLimitedLine reads one newline-terminated line of at most max bytes.
func readLimitedLine(br *bufio.Reader, max int) ([]byte, error) {
	var buf []byte
	for {
		frag, err := br.ReadSlice('\n')
		buf = append(buf, frag...)
		if len(buf) > max {
			return nil, invalid("event line exceeds %d bytes", max)
		}
		switch {
		case err == nil:
			return buf, nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		default:
			return nil, err
		}
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// ErrAgentTooOld means the guest agent that is running has no desktop API. It
// says nothing against the machine: the agent is replaced at the next upgrade.
var ErrAgentTooOld = errors.New("the guest agent is too old for the desktop")

// desktopTimeout bounds start and stop of the desktop, which start and end
// processes.
const desktopTimeout = 90 * time.Second

// tooOld turns the 404 of an agent without the desktop endpoints into
// ErrAgentTooOld. Agents answer unknown paths with code not_found and the
// text "no such endpoint"; a missing desktop never produces a 404.
func tooOld(err error) error {
	var re *RemoteError
	if errors.As(err, &re) && re.Status == http.StatusNotFound {
		return fmt.Errorf("%w (agent said: %s)", ErrAgentTooOld, re.Message)
	}
	return err
}

// InstallDesktopDeps installs what the desktop wants and the machine lacks
// (DesktopStatus.Missing), with the guest's package manager, as root. It never
// happens by itself: only this call does it. It takes as long as the package
// manager (up to api.DesktopInstallTime); on failure the error carries the end
// of its output. When the desktop runs, its session bus starts without a restart.
func (c *Client) InstallDesktopDeps(ctx context.Context) (*api.DesktopInstall, error) {
	var in api.DesktopInstall
	if err := c.do(ctx, api.DesktopInstallTime+30*time.Second, "POST", api.PathDesktopInstallDeps, nil, nil, &in); err != nil {
		return nil, tooOld(err)
	}
	return validDesktopInstall(&in)
}

// ErrNoWindow means the window asked for is not on the desktop (any more).
var ErrNoWindow = errors.New("no such window")

// DesktopWindows lists the windows that are shown on the desktop, the lowest
// first. Everything in the answer was checked here; titles and application ids
// come from the guest and are only text.
func (c *Client) DesktopWindows(ctx context.Context) (*api.DesktopWindows, error) {
	var in api.DesktopWindows
	if err := c.do(ctx, c.opts.CallTimeout, "GET", api.PathDesktopWindows, nil, nil, &in); err != nil {
		return nil, tooOld(err)
	}
	return validDesktopWindows(&in)
}

// ArrangeWindow resizes or moves a window, or maximizes or restores it (see
// api.WindowArrange). It waits until the application has drawn at its new size
// (up to api.ArrangeWait) and returns the window as it really is then: the
// application may have chosen another size, and a position is moved inwards to
// keep the window reachable. Pending is set when the application did not answer
// in time. Errors: ErrNoWindow, ErrNoDesktop, ErrWindowFixed (a window that
// cannot change size), ErrWindowBusy (a person is dragging it), ErrAgentTooOld.
func (c *Client) ArrangeWindow(ctx context.Context, req api.WindowArrange) (*api.DesktopWindow, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	var in api.DesktopWindow
	if err := c.do(ctx, api.ArrangeWait+c.opts.CallTimeout, "POST", api.PathDesktopArrange, nil, req, &in); err != nil {
		return nil, tooOld(err)
	}
	return validArranged(&in, req)
}

// Clipboard does one action on the desktop's clipboard (see api.ClipboardRequest)
// and returns what the guest answered, after checking it: the guest is
// untrusted. Errors: ErrNoDesktop, ErrAgentTooOld.
func (c *Client) Clipboard(ctx context.Context, req api.ClipboardRequest) (*api.ClipboardReply, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	var in api.ClipboardReply
	if err := c.do(ctx, desktopTimeout+c.opts.CallTimeout, "POST", api.PathDesktopClipboard, nil, req, &in); err != nil {
		return nil, tooOld(err)
	}
	return validClipboard(&in, req)
}

// WatchWindows lists the windows like DesktopWindows. With w.After set to the
// Revision of a list the caller has it waits until the list has changed, or
// w.WaitMS has passed (at most api.MaxWatchWaitMS), and returns the list as it
// is then; a list of another revision is returned at once. An agent that does
// not know watching answers at once with Revision 0: the caller then polls.
func (c *Client) WatchWindows(ctx context.Context, w api.WindowsWatch) (*api.DesktopWindows, error) {
	if err := w.Validate(); err != nil {
		return nil, err
	}
	var in api.DesktopWindows
	if err := c.do(ctx, time.Duration(w.WaitMS)*time.Millisecond+c.opts.CallTimeout, "GET", api.PathDesktopWindows, w.Values(), nil, &in); err != nil {
		return nil, tooOld(err)
	}
	return validDesktopWindows(&in)
}

// FindApps searches the applications of the machine's menu (see
// api.DesktopAppsQuery) and says which of them run, with their windows.
// Programs that are not in the menu but have windows are listed too. An agent
// that predates the search gives ErrAgentTooOld.
func (c *Client) FindApps(ctx context.Context, q api.DesktopAppsQuery) (*api.DesktopApps, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	var in api.DesktopApps
	if err := c.do(ctx, c.opts.CallTimeout, "GET", api.PathDesktopApps, q.Values(), nil, &in); err != nil {
		return nil, tooOld(err)
	}
	if !in.Searched {
		return nil, fmt.Errorf("%w (it answered a search with the whole list)", ErrAgentTooOld)
	}
	return validSearch(&in, q)
}

// OpenDesktopApp starts an application (or a command) and waits for the window
// that belongs to this start, up to o.WaitMS (api.DefaultOpenWaitMS): see
// api.DesktopOpened for the outcomes. Errors: ErrNoDesktop, ErrAgentTooOld; a
// program that cannot be started is a RemoteError that says why.
func (c *Client) OpenDesktopApp(ctx context.Context, o api.DesktopOpen) (*api.DesktopOpened, error) {
	if err := o.Validate(); err != nil {
		return nil, err
	}
	wait := time.Duration(o.WaitMS) * time.Millisecond
	if wait == 0 {
		wait = api.DefaultOpenWaitMS * time.Millisecond
	}
	var in api.DesktopOpened
	if err := c.do(ctx, wait+c.opts.CallTimeout, "POST", api.PathDesktopOpen, nil, o, &in); err != nil {
		return nil, tooOld(err)
	}
	return validOpened(&in, o)
}

// SwitchWindow raises a window with its dialogs and gives it the keyboard (see
// api.DesktopSwitched for who gets it). Errors: ErrNoWindow, ErrNoDesktop,
// ErrWindowBusy (a person is dragging a window), ErrAgentTooOld.
func (c *Client) SwitchWindow(ctx context.Context, s api.WindowSwitch) (*api.DesktopSwitched, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	var in api.DesktopSwitched
	if err := c.do(ctx, c.opts.CallTimeout+5*time.Second, "POST", api.PathDesktopSwitch, nil, s, &in); err != nil {
		return nil, tooOld(err)
	}
	return validSwitched(&in, s)
}

// CloseWindow asks a window to close, as its close button does, and waits up
// to w.WaitMS (api.DefaultCloseWaitMS) for what comes of it: the window is
// gone, or the application opened a window of its own (a question), or
// nothing happened. Nothing is killed. Errors: ErrNoWindow, ErrNoDesktop,
// ErrAgentTooOld.
func (c *Client) CloseWindow(ctx context.Context, w api.WindowClose) (*api.DesktopClosed, error) {
	if err := w.Validate(); err != nil {
		return nil, err
	}
	wait := time.Duration(w.WaitMS) * time.Millisecond
	if wait == 0 {
		wait = api.DefaultCloseWaitMS * time.Millisecond
	}
	var in api.DesktopClosed
	if err := c.do(ctx, wait+c.opts.CallTimeout, "POST", api.PathDesktopClose, nil, w, &in); err != nil {
		return nil, tooOld(err)
	}
	return validClosed(&in, w)
}

// CaptureDesktop returns a PNG of the desktop (all of it, or req.Region), of a
// window (req.Window, even when other windows cover it, with its own popups
// and nothing else) or of a region of a window. The PNG is decoded here, within
// the limits of the request, and encoded again: what the caller gets is a
// plain 8-bit picture of the size the answer says, with no other chunks.
func (c *Client) CaptureDesktop(ctx context.Context, req api.DesktopCaptureRequest) (*api.DesktopCapture, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	b, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, desktopTimeout)
	defer cancel()
	hr, err := c.newRequest(ctx, "POST", api.PathDesktopCapture, nil, bytes.NewReader(b), "application/json")
	if err != nil {
		return nil, err
	}
	var in api.DesktopCapture
	if err := c.roundTripMax(hr, &in, api.MaxCaptureBody); err != nil {
		return nil, tooOld(err)
	}
	return validDesktopCapture(&in, req)
}

// Desktop returns the state of the machine's desktop.
func (c *Client) Desktop(ctx context.Context) (*api.DesktopStatus, error) {
	var in api.DesktopStatus
	if err := c.do(ctx, c.opts.CallTimeout, "GET", api.PathDesktop, nil, nil, &in); err != nil {
		return nil, tooOld(err)
	}
	return validDesktopStatus(&in)
}

// StartDesktop starts the desktop for req.User, or returns the one that is
// running after applying a new size or keymap. A desktop for another user is
// a conflict.
func (c *Client) StartDesktop(ctx context.Context, req api.DesktopRequest) (*api.DesktopStatus, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	var in api.DesktopStatus
	if err := c.do(ctx, desktopTimeout, "POST", api.PathDesktop, nil, req, &in); err != nil {
		return nil, tooOld(err)
	}
	return validDesktopStatus(&in)
}

// StopDesktop ends the desktop and the programs on it. A machine without a
// desktop is not an error.
func (c *Client) StopDesktop(ctx context.Context) error {
	var in api.DesktopStatus
	if err := c.do(ctx, desktopTimeout, "DELETE", api.PathDesktop, nil, nil, &in); err != nil {
		return tooOld(err)
	}
	return nil
}

// DesktopApps lists the applications the desktop can start.
func (c *Client) DesktopApps(ctx context.Context) ([]api.DesktopApp, error) {
	var in api.DesktopApps
	if err := c.do(ctx, c.opts.CallTimeout, "GET", api.PathDesktopApps, nil, nil, &in); err != nil {
		return nil, tooOld(err)
	}
	return validDesktopApps(in.Apps)
}

// LaunchDesktopApp starts an application, or a command, on the running desktop.
func (c *Client) LaunchDesktopApp(ctx context.Context, l api.DesktopLaunch) error {
	if err := l.Validate(); err != nil {
		return err
	}
	if err := c.do(ctx, c.opts.CallTimeout, "POST", api.PathDesktopLaunch, nil, l, nil); err != nil {
		return tooOld(err)
	}
	return nil
}

// DialDesktop opens one SPICE connection to the desktop. The returned conn is
// the stdin and stdout of `wei-agent desktop connect` in the guest.
// Call it once per SPICE channel. It first asks the agent whether a desktop
// runs, so that an old agent or a stopped desktop give a clear error rather
// than a conn that closes at once.
func (c *Client) DialDesktop(ctx context.Context) (net.Conn, error) {
	st, err := c.Desktop(ctx)
	if err != nil {
		return nil, err
	}
	if !st.Running {
		if st.Error != "" {
			return nil, fmt.Errorf("%w: %s", ErrNoDesktop, st.Error)
		}
		return nil, ErrNoDesktop
	}
	lay, err := c.Layout(ctx)
	if err != nil {
		return nil, err
	}
	if lay.OS == api.OSWindows {
		return nil, fmt.Errorf("%w: a Windows machine has no desktop of this kind", ErrNoDesktop)
	}
	return c.dialExecArgs(ctx, []string{lay.InstallPath, "desktop", "connect"})
}
