package incusengine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/kblayouts"
	"github.com/moriyoshi/wei/internal/machine"
)

// The desktop is the guest agent's: it runs a Wayland compositor with a
// SPICE server as the machine's user (never root), and the daemon reaches
// the SPICE server through one Incus exec per channel (DialDesktop). Nothing
// the guest returns is trusted: host.Client validates it before it gets here.

const desktopNotRunning = "The machine is not running: bring it up to open its desktop."

// statusTimeout bounds the guest question that ScreenInfos and the terminal
// ask, which must not make a listing wait on a guest that doesn't answer.
const statusTimeout = 3 * time.Second

// desktopTarget is what a desktop call needs of a machine.
type desktopTarget struct {
	inst  string
	guest machine.GuestRecord
}

// desktopTargetOf finds a running machine's instance and SSH user, or says in
// words why it can't have a desktop now.
func (e *Engine) desktopTargetOf(m api.Machine, env string) (desktopTarget, error) {
	if m.State != api.StateRunning {
		return desktopTarget{}, engine.ConflictCode(api.CodeScreenUnavailable, "%s", desktopNotRunning)
	}
	if err := e.requireReady(); err != nil {
		return desktopTarget{}, err
	}
	inst := e.instanceFor(env, string(m.Name))
	var g machine.GuestRecord
	if inst == nil || !machine.Decode(inst.Config, machine.KeyGuest, &g) || g.Name == "" {
		return desktopTarget{}, engine.ConflictCode(api.CodeScreenUnavailable, "The machine %q has not finished its setup: run `up` again.", m.Name)
	}
	return desktopTarget{inst: inst.Name, guest: g}, nil
}

// desktopAgent returns the machine's agent, installed or upgraded if need be
// (an agent from before the desktop has none), as a DesktopAgent.
func (e *Engine) desktopAgent(ctx context.Context, t desktopTarget) (incus.DesktopAgent, error) {
	a, _, err := e.o.Agents.Ensure(ctx, t.inst)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if incus.IsUnavailable(err) {
			return nil, wrap(err)
		}
		return nil, engine.ConflictCode(api.CodeScreenUnavailable, "The guest agent of the machine can't be reached yet: %v", err)
	}
	da, ok := a.(incus.DesktopAgent)
	if !ok {
		return nil, engine.ConflictCode(api.CodeScreenUnavailable, "The guest agent of the machine has no desktop support.")
	}
	return da, nil
}

func isRemote(err error) bool {
	var re *host.RemoteError
	return errors.As(err, &re)
}

// isRequestError tells the host package's own refusal of a request (size,
// keymap, an app and a command together) from a failure to reach the guest.
func isRequestError(err error) bool {
	return !isRemote(err) && !incus.IsUnavailable(err) && !connectionLost(err) &&
		!errors.Is(err, host.ErrInvalidReply) && !errors.Is(err, host.ErrAgentTooOld) && !errors.Is(err, host.ErrNoDesktop) &&
		!errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
}

// desktopError turns what a desktop call returns into an engine error.
func desktopError(err error, field string) error {
	var re *host.RemoteError
	var ee *engine.Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &ee), errors.Is(err, context.Canceled):
		return err // already an answer, or the request was given up
	case errors.Is(err, host.ErrAgentTooOld):
		return engine.ConflictCode(api.CodeScreenUnavailable, "the guest agent is being updated or is too old for the desktop; it works when the update is done (`agent status` says where it stands, `agent update` updates it now)")
	case errors.Is(err, host.ErrNoDesktop):
		return engine.ConflictCode(api.CodeScreenUnavailable, "No desktop is running on the machine: open it first.")
	case errors.Is(err, host.ErrWindowFixed):
		return engine.ErrWindowFixed
	case errors.Is(err, host.ErrWindowBusy):
		return engine.ErrWindowBusy
	case errors.Is(err, host.ErrWindowElevated):
		return engine.ErrWindowElevated
	case errors.Is(err, host.ErrNoWindow):
		return engine.NotFound("no such window: it may have been closed")
	case errors.As(err, &re) && re.Status == http.StatusNotFound:
		return engine.NotFound("%s", re.Message)
	case errors.As(err, &re) && (re.Status == http.StatusConflict || re.Status == http.StatusBadRequest):
		return engine.ConflictCode(api.CodeScreenUnavailable, "The machine's desktop refused: %s", re.Message)
	case isRequestError(err):
		return engine.Invalid(api.FieldErrors{{Pointer: field, Reason: err.Error()}}, "%v", err)
	}
	return wrap(err)
}

// vmDesktopReason is why a virtual machine has no desktop of ours: its screen
// is its console, where its applications and windows are served.
const vmDesktopReason = "A virtual machine's screen is its console: open that. A desktop is for containers."

// desktopRefusal says why a machine can never have a desktop of ours, or ""
// if it can. It is the one place that decides, for the listing, the open and
// every route that would start one.
func (e *Engine) desktopRefusal(m api.Machine) string {
	if m.Type == api.MachineVM {
		return vmDesktopReason
	}
	return ""
}

// requireDesktop refuses, before any agent is asked, a call that would start
// or configure a desktop where one is never offered.
func (e *Engine) requireDesktop(m api.Machine) error {
	if r := e.desktopRefusal(m); r != "" {
		return engine.ConflictCode(api.CodeScreenUnavailable, "%s", r)
	}
	return nil
}

// requireDesktopTarget is requireDesktop for a call that may be a console's:
// a Windows machine's own calls are its console's, served by its agent, and
// stay; a Linux VM's would start a desktop in it, which is refused.
func (e *Engine) requireDesktopTarget(env, name string, console bool) error {
	if console || e.isWindows(env, name) {
		return nil
	}
	m, err := e.machineRef(env, name)
	if err != nil {
		return err
	}
	return e.requireDesktop(m)
}

func (e *Engine) desktopInfo(ctx context.Context, env string, m api.Machine) api.ScreenInfo {
	info := api.ScreenInfo{Kind: api.ScreenDesktop, Available: true}
	if r := e.desktopRefusal(m); r != "" {
		info.Available, info.Reason = false, r
		return info
	}
	t, err := e.desktopTargetOf(m, env)
	if err != nil {
		info.Available, info.Reason = false, err.Error()
		return info
	}
	info.Windows = true // as desktopScreen.HasWindows
	running, enabled := false, false
	info.Running, info.Enabled = &running, &enabled
	// What runs now is the guest's to say; a guest that doesn't answer (a VM
	// still booting, an agent from before the desktop) just has no desktop yet.
	if da, ok := e.o.Agents.Client(t.inst).(incus.DesktopAgent); ok {
		sctx, cancel := context.WithTimeout(ctx, statusTimeout)
		defer cancel()
		if st, err := da.Desktop(sctx); err == nil {
			// "Enabled" says that programs started from a terminal draw on
			// the desktop (a container's only: no VM has one).
			enabled = st.Enabled
			if !st.Running {
				info.LastKeymap = st.LastKeymap
			}
			info.ProfileScript = st.ProfileScript
			info.Missing = append([]string(nil), st.Missing...)
			if st.Running {
				running = true
				info.Size, info.Keymap = &api.ScreenSize{Width: st.Width, Height: st.Height}, st.Keymap
				// An agent upgrade doesn't replace a desktop that runs. Empty
				// means the guest can't tell (an older state file, Windows),
				// which is not stale.
				if st.ExeSHA256 != "" {
					if ai, err := e.o.Agents.Client(t.inst).Info(sctx); err == nil && ai.ExeSHA256 != "" && ai.ExeSHA256 != st.ExeSHA256 {
						info.Outdated = true
					}
				}
			}
		}
	}
	return info
}

func (e *Engine) openDesktop(ctx context.Context, env string, m api.Machine, req api.ScreenRequest) (engine.Screen, error) {
	if err := e.requireDesktop(m); err != nil {
		return nil, err
	}
	t, err := e.desktopTargetOf(m, env)
	if err != nil {
		return nil, err
	}
	da, err := e.desktopAgent(ctx, t)
	if err != nil {
		return nil, err
	}
	if err := e.agentKnowsKeymap(ctx, t.inst, req.Keymap); err != nil {
		return nil, err
	}
	if _, err := da.StartDesktop(ctx, agentapi.DesktopRequest{User: t.guest.Name, Width: req.Width, Height: req.Height, Keymap: req.Keymap, Locale: req.Locale}); err != nil {
		return nil, e.desktopErr(ctx, env, string(m.Name), err, "/width")
	}
	s := &desktopScreen{e: e, inst: t.inst, done: make(chan struct{})}
	go func() {
		select {
		case <-s.done:
		case <-e.ctx.Done():
			s.end("the daemon is shutting down")
		}
	}()
	return s, nil
}

// DesktopApps implements engine.Engine.
func (e *Engine) DesktopApps(ctx context.Context, env, name string) ([]api.DesktopApp, error) {
	m, err := e.machineRef(env, name)
	if err != nil {
		return nil, err
	}
	t, err := e.desktopTargetOf(m, env)
	if err != nil {
		return nil, err
	}
	da, err := e.desktopAgent(ctx, t)
	if err != nil {
		return nil, err
	}
	apps, err := da.DesktopApps(ctx)
	if err != nil {
		return nil, e.desktopErr(ctx, env, name, err, "")
	}
	out := make([]api.DesktopApp, 0, len(apps))
	for _, a := range apps {
		out = append(out, api.DesktopApp{ID: a.ID, Name: a.Name, Comment: a.Comment})
	}
	return out, nil
}

// LaunchDesktopApp implements engine.Engine.
func (e *Engine) LaunchDesktopApp(ctx context.Context, env, name string, req api.DesktopLaunch) error {
	if err := e.requireDesktopTarget(env, name, false); err != nil {
		return err
	}
	m, err := e.machineRef(env, name)
	if err != nil {
		return err
	}
	t, err := e.desktopTargetOf(m, env)
	if err != nil {
		return err
	}
	da, err := e.desktopAgent(ctx, t)
	if err != nil {
		return err
	}
	return e.desktopErr(ctx, env, name, da.LaunchDesktopApp(ctx, agentapi.DesktopLaunch{App: req.App, Command: req.Command}), "/app")
}

// desktopOf finds the agent of a machine whose desktop is wanted.
func (e *Engine) desktopOf(ctx context.Context, env, name string) (incus.DesktopAgent, error) {
	m, err := e.machineRef(env, name)
	if err != nil {
		return nil, err
	}
	t, err := e.desktopTargetOf(m, env)
	if err != nil {
		return nil, err
	}
	return e.desktopAgent(ctx, t)
}

// DesktopWindows implements engine.Engine.
func (e *Engine) DesktopWindows(ctx context.Context, env, name string) (*agentapi.DesktopWindows, error) {
	da, err := e.desktopOf(ctx, env, name)
	if err != nil {
		return nil, err
	}
	w, err := da.DesktopWindows(ctx)
	if err != nil {
		return nil, e.desktopErr(ctx, env, name, err, "")
	}
	return w, nil
}

// CaptureDesktop implements engine.Engine.
func (e *Engine) CaptureDesktop(ctx context.Context, env, name string, req agentapi.DesktopCaptureRequest) (*agentapi.DesktopCapture, error) {
	da, err := e.desktopOf(ctx, env, name)
	if err != nil {
		return nil, err
	}
	c, err := da.CaptureDesktop(ctx, req)
	if err != nil {
		return nil, e.desktopErr(ctx, env, name, err, "/region")
	}
	return c, nil
}

// StopDesktop implements engine.Engine. A machine that doesn't run has no
// desktop to stop.
func (e *Engine) StopDesktop(ctx context.Context, env, name string) error {
	m, err := e.machineRef(env, name)
	if err != nil {
		return err
	}
	if m.State != api.StateRunning {
		return nil
	}
	t, err := e.desktopTargetOf(m, env)
	if err != nil {
		return err
	}
	da, err := e.desktopAgent(ctx, t)
	if err != nil {
		return err
	}
	return e.desktopErr(ctx, env, name, da.StopDesktop(ctx), "")
}

// InstallDesktopDeps implements engine.Engine: it installs what the desktop
// is missing, with the guest's package manager, as an operation. Nothing else
// ever installs anything in a machine for the desktop.
func (e *Engine) InstallDesktopDeps(ctx context.Context, env, name string) (api.Operation, error) {
	m, err := e.machineRef(env, name)
	if err != nil {
		return api.Operation{}, err
	}
	if err := e.requireDesktop(m); err != nil {
		return api.Operation{}, err
	}
	t, err := e.desktopTargetOf(m, env)
	if err != nil {
		return api.Operation{}, err
	}
	return e.startOne(env, name, api.ActionDesktopInstallDeps, nil, func(ctx context.Context, m *mc) error {
		da, err := e.desktopAgent(ctx, t)
		if err != nil {
			return m.errf(err)
		}
		m.step("Installing what the desktop needs, with the machine's package manager")
		res, err := da.InstallDesktopDeps(ctx)
		if err != nil {
			// The error carries the end of the package manager's output.
			return m.errf(desktopError(err, ""))
		}
		if len(res.Installed) == 0 {
			m.step("Nothing was missing")
			return nil
		}
		m.step("Installed %s with %s", strings.Join(res.Installed, ", "), res.Manager)
		return nil
	})
}

// desktopRunning says whether the machine's desktop runs as user, for the
// terminal's environment. It never fails: a guest that doesn't answer in time
// has no desktop as far as a shell is concerned.
func (e *Engine) desktopRunning(ctx context.Context, inst, user string) (agentapi.DesktopStatus, bool) {
	da, ok := e.o.Agents.Client(inst).(incus.DesktopAgent)
	if !ok {
		return agentapi.DesktopStatus{}, false
	}
	sctx, cancel := context.WithTimeout(ctx, statusTimeout)
	defer cancel()
	st, err := da.Desktop(sctx)
	if err != nil || !st.Running || st.User != user {
		return agentapi.DesktopStatus{}, false
	}
	return *st, true
}

// desktopScreen is a machine's desktop as an engine.Screen. Closing it does
// not stop the desktop: it keeps running for the next viewer, until it is
// stopped or the machine is.
type desktopScreen struct {
	e    *Engine
	inst string

	once sync.Once
	done chan struct{}
	mu   sync.Mutex
	why  string
}

func (s *desktopScreen) end(reason string) {
	s.once.Do(func() {
		s.mu.Lock()
		s.why = reason
		s.mu.Unlock()
		close(s.done)
	})
}

func (s *desktopScreen) Kind() api.ScreenKind  { return api.ScreenDesktop }
func (s *desktopScreen) HasWindows() bool      { return true }
func (s *desktopScreen) Password() string      { return "" } // the guest's SPICE socket is reached through exec, not a network port
func (s *desktopScreen) Done() <-chan struct{} { return s.done }
func (s *desktopScreen) Reason() string        { s.mu.Lock(); defer s.mu.Unlock(); return s.why }
func (s *desktopScreen) Close()                { s.end("closed") }

// Channel connects one SPICE channel to the desktop and copies both ways
// until either side ends or ctx does.
func (s *desktopScreen) Channel(ctx context.Context, rw io.ReadWriteCloser) error {
	defer rw.Close()
	da, ok := s.e.o.Agents.Client(s.inst).(incus.DesktopAgent)
	if !ok {
		return errors.New("the guest agent has no desktop support")
	}
	conn, err := da.DialDesktop(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	errc := make(chan error, 2)
	go func() { _, err := io.Copy(conn, rw); errc <- err }()
	go func() { _, err := io.Copy(rw, conn); errc <- err }()
	select {
	case err := <-errc:
		_ = conn.Close()
		_ = rw.Close()
		<-errc //nolint:errcheck // waits for the goroutine; its error is of no use here
		return err
	case <-ctx.Done():
		_ = conn.Close()
		_ = rw.Close()
		<-errc //nolint:errcheck // waits for the goroutine; its error is of no use here
		<-errc //nolint:errcheck // waits for the goroutine; its error is of no use here
		return ctx.Err()
	}
}

// agentKnowsKeymap refuses a layout that the machine's agent can't have: one
// that predates the layouts knows us and jp only, and would otherwise be
// asked for something it can only refuse in its own words (or, worse, give the
// wrong layout).
func (e *Engine) agentKnowsKeymap(ctx context.Context, inst, keymap string) error {
	if keymap == "" || keymap == agentapi.KeymapUS || keymap == agentapi.KeymapJP {
		return nil
	}
	ai, err := e.o.Agents.Client(inst).Info(ctx)
	if err != nil {
		return nil // the call that follows says what is wrong
	}
	if !agentapi.HasCapability(ai.Capabilities, agentapi.CapKeymaps) {
		return engine.Invalid(api.FieldErrors{{Pointer: "/keymap", Reason: fmt.Sprintf("the agent in this machine is older and knows only the layouts us and jp, not %s: it is replaced when the machine is next started or provisioned", keymap)}}, "unsupported keymap")
	}
	return nil
}

// SetDesktopKeymap implements engine.Engine. The guest applies a new keymap
// to the desktop that runs, so the screens that are open stay open.
func (e *Engine) SetDesktopKeymap(ctx context.Context, env, name, keymap string) (api.ScreenInfo, error) {
	if err := kblayouts.Validate("keymap", keymap); err != nil {
		return api.ScreenInfo{}, engine.Invalid(api.FieldErrors{{Pointer: "/keymap", Reason: err.Error()}}, "unsupported keymap")
	}
	m, err := e.machineRef(env, name)
	if err != nil {
		return api.ScreenInfo{}, err
	}
	if err := e.requireDesktop(m); err != nil {
		return api.ScreenInfo{}, err
	}
	t, err := e.desktopTargetOf(m, env)
	if err != nil {
		return api.ScreenInfo{}, err
	}
	da, err := e.desktopAgent(ctx, t)
	if err != nil {
		return api.ScreenInfo{}, err
	}
	if err := e.agentKnowsKeymap(ctx, t.inst, keymap); err != nil {
		return api.ScreenInfo{}, err
	}
	// A request to start would start a desktop that isn't there: this is only
	// for the one that runs.
	st, err := da.Desktop(ctx)
	if err != nil {
		return api.ScreenInfo{}, e.desktopErr(ctx, env, name, err, "/keymap")
	}
	if !st.Running {
		return api.ScreenInfo{}, engine.ConflictCode(api.CodeScreenUnavailable, "No desktop is running on the machine: open it first.")
	}
	// The size stays what it is: the agent keeps a running desktop's size when
	// the request names the same one.
	if _, err := da.StartDesktop(ctx, agentapi.DesktopRequest{User: t.guest.Name, Width: st.Width, Height: st.Height, Keymap: keymap}); err != nil {
		return api.ScreenInfo{}, e.desktopErr(ctx, env, name, err, "/keymap")
	}
	return e.desktopInfo(ctx, env, m), nil
}

// ArrangeDesktopWindow implements engine.Engine.
func (e *Engine) ArrangeDesktopWindow(ctx context.Context, env, name string, req agentapi.WindowArrange) (*agentapi.DesktopWindow, error) {
	da, err := e.desktopOf(ctx, env, name)
	if err != nil {
		return nil, err
	}
	if err := e.arrangeSupported(ctx, env, name); err != nil {
		return nil, err
	}
	w, err := da.ArrangeWindow(ctx, req)
	if err != nil {
		return nil, e.desktopErr(ctx, env, name, err, "/window")
	}
	return w, nil
}

// arrangeSupported refuses to ask a Windows agent that does not say it can
// move and resize windows: its answer would be a refusal in its own words. A
// Linux agent has had the call since it had a desktop.
func (e *Engine) arrangeSupported(ctx context.Context, env, name string) error {
	inst := e.instanceFor(env, name)
	if inst == nil || agentapi.GuestOSOfConfig(inst.ExpandedConfig) != agentapi.OSWindows {
		return nil
	}
	ai, err := e.o.Agents.Client(inst.Name).Info(ctx)
	if err != nil {
		return e.desktopErr(ctx, env, name, err, "")
	}
	if !agentapi.HasCapability(ai.Capabilities, agentapi.CapWindowArrange) {
		return engine.ErrArrangeUnsupported
	}
	return nil
}

// windowAgent is the machine's agent as one that finds applications and
// switches windows; one that doesn't is too old.
func (e *Engine) windowAgent(ctx context.Context, env, name string) (incus.DesktopWindowAgent, error) {
	da, err := e.desktopOf(ctx, env, name)
	if err != nil {
		return nil, err
	}
	wa, ok := da.(incus.DesktopWindowAgent)
	if !ok {
		return nil, desktopError(host.ErrAgentTooOld, "")
	}
	return wa, nil
}

// windowError is desktopError with the refusals of switching and opening that
// have codes of their own.
func windowError(err error, field string) error {
	switch {
	case errors.Is(err, host.ErrWindowBusy):
		return engine.ConflictCode(api.CodeUserBusy, "A person is moving or resizing a window with the pointer: try again in a moment.")
	case errors.Is(err, host.ErrNoSession):
		return engine.ConflictCode(api.CodeNoSession, "The desktop is running but nobody is signed in.")
	case errors.Is(err, host.ErrSecureDesktop):
		return engine.ConflictCode(api.CodeSecureDesktop, "The desktop shows a screen no program may touch, such as a password prompt.")
	}
	return desktopError(err, field)
}

// FindDesktopApps implements engine.Engine. An agent that predates the search
// lists every application: that is what an empty query asks for, and a query
// it can't honour is refused rather than answered with everything.
func (e *Engine) FindDesktopApps(ctx context.Context, env, name string, q agentapi.DesktopAppsQuery) (*agentapi.DesktopApps, error) {
	if err := e.requireDesktopTarget(env, name, q.Target == agentapi.TargetConsole); err != nil {
		return nil, err
	}
	da, err := e.desktopOf(ctx, env, name)
	if err != nil {
		return nil, err
	}
	console := q.Target == agentapi.TargetConsole
	if console {
		if q.Target, err = e.consoleTarget(ctx, env, name); err != nil {
			return nil, err
		}
		if q.Target != "" {
			if q.Running {
				return nil, engine.Invalid(api.FieldErrors{{Pointer: "/running", Reason: "the windows of a console are not known"}}, "the windows of a console are not known")
			}
			return e.consoleApps(ctx, env, name, da, q)
		}
	}
	if wa, ok := da.(incus.DesktopWindowAgent); ok {
		r, err := wa.FindApps(ctx, q)
		if err != nil {
			if console { // a Windows console: its desktop is asked, its refusals are the console's
				return nil, launchError(e.lostAgent(ctx, env, name, err), "")
			}
			return nil, e.windowErr(ctx, env, name, err, "")
		}
		return r, nil
	}
	if q.Query != "" || q.Running {
		return nil, desktopError(host.ErrAgentTooOld, "/q")
	}
	apps, err := da.DesktopApps(ctx)
	if err != nil {
		return nil, e.desktopErr(ctx, env, name, err, "")
	}
	return &agentapi.DesktopApps{Apps: apps}, nil
}

// WatchDesktopWindows implements engine.Engine.
func (e *Engine) WatchDesktopWindows(ctx context.Context, env, name string, w agentapi.WindowsWatch) (*agentapi.DesktopWindows, error) {
	da, err := e.desktopOf(ctx, env, name)
	if err != nil {
		return nil, err
	}
	if wa, ok := da.(incus.DesktopWindowAgent); ok {
		r, err := wa.WatchWindows(ctx, w)
		if err != nil {
			return nil, e.windowErr(ctx, env, name, err, "")
		}
		return r, nil
	}
	r, err := da.DesktopWindows(ctx) // an old agent answers at once, with no revision
	if err != nil {
		return nil, e.desktopErr(ctx, env, name, err, "")
	}
	return r, nil
}

// OpenDesktopApp implements engine.Engine.
func (e *Engine) OpenDesktopApp(ctx context.Context, env, name string, req agentapi.DesktopOpen) (*agentapi.DesktopOpened, error) {
	if err := e.requireDesktopTarget(env, name, req.Target == agentapi.TargetConsole); err != nil {
		return nil, err
	}
	da, err := e.desktopOf(ctx, env, name)
	if err != nil {
		return nil, err
	}
	console := req.Target == agentapi.TargetConsole
	req.CommandUser = "" // only the daemon says whose terminal permission a command is
	if console {
		if req.Target, err = e.consoleTarget(ctx, env, name); err != nil {
			return nil, err
		}
		if req.Target != "" {
			return e.consoleOpen(ctx, env, name, da, req)
		}
		// A Windows console is its desktop: the agent's own calls. A free command
		// there is for the machine's own user only, which the agent checks (it
		// knows who is signed in) when it is told whose that is; an agent that
		// can't is not asked to start one. Menu applications need no such check.
		if len(req.Command) > 0 {
			if req.CommandUser, err = e.commandUser(ctx, env, name, agentapi.CapCommandUser); err != nil {
				return nil, err
			}
		}
	}
	wa, ok := da.(incus.DesktopWindowAgent)
	if !ok {
		// An agent from before windows could be switched: it starts the
		// program and can't wait for a window, which is what the answer says
		// (nothing, and no way of telling how it was tied to the start).
		if err := da.LaunchDesktopApp(ctx, agentapi.DesktopLaunch{App: req.App, Command: req.Command}); err != nil {
			return nil, e.desktopErr(ctx, env, name, err, "/app")
		}
		return &agentapi.DesktopOpened{Outcome: agentapi.OpenNothing, Running: true}, nil
	}
	r, err := wa.OpenDesktopApp(ctx, req)
	if err != nil {
		if console {
			return nil, launchError(e.lostAgent(ctx, env, name, err), "/app")
		}
		return nil, e.windowErr(ctx, env, name, err, "/app")
	}
	return r, nil
}

// SwitchDesktopWindow implements engine.Engine.
func (e *Engine) SwitchDesktopWindow(ctx context.Context, env, name string, req agentapi.WindowSwitch) (*agentapi.DesktopSwitched, error) {
	wa, err := e.windowAgent(ctx, env, name)
	if err != nil {
		return nil, err
	}
	r, err := wa.SwitchWindow(ctx, req)
	if err != nil {
		return nil, e.windowErr(ctx, env, name, err, "/window")
	}
	return r, nil
}

// CloseDesktopWindow implements engine.Engine.
func (e *Engine) CloseDesktopWindow(ctx context.Context, env, name string, req agentapi.WindowClose) (*agentapi.DesktopClosed, error) {
	wa, err := e.windowAgent(ctx, env, name)
	if err != nil {
		return nil, err
	}
	r, err := wa.CloseWindow(ctx, req)
	if err != nil {
		return nil, e.windowErr(ctx, env, name, err, "/window")
	}
	return r, nil
}

// consoleTarget says where a call made for a console goes: "console" for a
// guest whose agent starts programs in the session on the screen, and "" for
// one whose desktop is the screen (a Windows guest: its agent's own calls are
// the console's).
func (e *Engine) consoleTarget(ctx context.Context, env, name string) (string, error) {
	inst := e.instanceFor(env, name)
	if inst != nil && agentapi.GuestOSOfConfig(inst.ExpandedConfig) == agentapi.OSWindows {
		return "", nil
	}
	return agentapi.TargetConsole, nil
}

// consoleAgent is the machine's agent as a DesktopWindowAgent, when it can
// start programs in the session on the machine's screen. An agent that can't
// would answer from its own desktop, so it is not asked.
func (e *Engine) consoleAgent(ctx context.Context, env, name string, da incus.DesktopAgent) (incus.DesktopWindowAgent, error) {
	wa, ok := da.(incus.DesktopWindowAgent)
	if !ok {
		return nil, desktopError(host.ErrAgentTooOld, "")
	}
	m, err := e.machineRef(env, name)
	if err != nil {
		return nil, err
	}
	t, err := e.desktopTargetOf(m, env)
	if err != nil {
		return nil, err
	}
	ai, err := e.o.Agents.Client(t.inst).Info(ctx)
	if err != nil {
		return nil, e.desktopErr(ctx, env, name, err, "")
	}
	if !agentapi.HasCapability(ai.Capabilities, agentapi.CapConsoleLaunch) {
		return nil, desktopError(host.ErrAgentTooOld, "")
	}
	return wa, nil
}

// commandUser is the machine's own user, the one a terminal permission is for
// and the only one whose session a free command may start in, after checking
// that the machine's agent says it can (cap) hold a command to that.
func (e *Engine) commandUser(ctx context.Context, env, name, cap string) (string, error) {
	m, err := e.machineRef(env, name)
	if err != nil {
		return "", err
	}
	t, err := e.desktopTargetOf(m, env)
	if err != nil {
		return "", err
	}
	ai, err := e.o.Agents.Client(t.inst).Info(ctx)
	if err != nil {
		return "", e.desktopErr(ctx, env, name, err, "")
	}
	if !agentapi.HasCapability(ai.Capabilities, cap) {
		return "", desktopError(host.ErrAgentTooOld, "/command")
	}
	return t.guest.Name, nil
}

func (e *Engine) consoleApps(ctx context.Context, env, name string, da incus.DesktopAgent, q agentapi.DesktopAppsQuery) (*agentapi.DesktopApps, error) {
	wa, err := e.consoleAgent(ctx, env, name, da)
	if err != nil {
		return nil, err
	}
	r, err := wa.FindApps(ctx, q)
	if err != nil {
		return nil, launchError(e.lostAgent(ctx, env, name, err), "")
	}
	return r, nil
}

func (e *Engine) consoleOpen(ctx context.Context, env, name string, da incus.DesktopAgent, req agentapi.DesktopOpen) (*agentapi.DesktopOpened, error) {
	wa, err := e.consoleAgent(ctx, env, name, da)
	if err != nil {
		return nil, err
	}
	req.CommandUser = ""
	if len(req.Command) > 0 {
		if req.CommandUser, err = e.commandUser(ctx, env, name, agentapi.CapConsoleLaunch); err != nil {
			return nil, err
		}
	}
	r, err := wa.OpenDesktopApp(ctx, req)
	if err != nil {
		return nil, launchError(e.lostAgent(ctx, env, name, err), "/app")
	}
	return r, nil
}

// launchError turns the refusals of a start on a console into ours. The
// guest's own words are not used.
func launchError(err error, field string) error {
	switch {
	case errors.Is(err, host.ErrNoSession):
		return engine.ConsoleRefused(engine.ConsoleNoSession)
	case errors.Is(err, host.ErrSecureDesktop):
		return engine.ConsoleRefused(engine.ConsoleLocked)
	case errors.Is(err, host.ErrNoGraphicalSession):
		return engine.ConsoleRefused(engine.ConsoleNoGraphicalSession)
	case errors.Is(err, host.ErrOtherUser):
		return engine.ConsoleRefused(engine.ConsoleOtherUser)
	}
	return windowError(err, field)
}

// isWindows says whether the machine's guest is Windows, by what Incus records.
func (e *Engine) isWindows(env, name string) bool {
	inst := e.instanceFor(env, name)
	return inst != nil && agentapi.GuestOSOfConfig(inst.ExpandedConfig) == agentapi.OSWindows
}
