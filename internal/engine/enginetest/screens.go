package enginetest

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/kblayouts"
	"github.com/moriyoshi/wei/internal/operation"
	"github.com/moriyoshi/wei/internal/screen/screentest"
)

// The fake's screens are real SPICE: a headless compositor and server
// (screentest) behind the same rules as Incus's vga console, so that the
// daemon's session handling, the harness and the browser client can be tried
// without a VM.

type fakeDesktop struct {
	display *screentest.Display
	size    api.ScreenSize
	keymap  string
	launch  []api.DesktopLaunch
}

type fakeScreen struct {
	f    *Fake
	kind api.ScreenKind
	key  string // env/machine
	disp *screentest.Display
	// windows is the console's display seen as a desktop, once something asks
	// for its windows (guarded by Fake.mu).
	windows *fakeDesktop

	mu       sync.Mutex
	ended    bool
	done     chan struct{}
	why      string
	channels map[net.Conn]struct{}
}

// menu is the fake guest's application menu.
var menu = screentest.DefaultMenu()

// desktopApps is the menu as the API lists it.
var desktopApps = func() []api.DesktopApp {
	var out []api.DesktopApp
	for _, a := range menu.Apps {
		out = append(out, api.DesktopApp{ID: a.ID, Name: a.Name, Comment: a.Comment, GenericName: a.GenericName, Categories: a.Categories, Keywords: a.Keywords})
	}
	return out
}()

func consoleReason(m api.Machine) string {
	switch {
	case m.Type != api.MachineVM:
		return "A container has no display of its own: open its desktop instead."
	case m.State == api.StateRunning:
		return ""
	case m.State == api.StateSaved:
		return "The machine is suspended: resume it to see its screen."
	case m.State == api.StateNotCreated:
		return "The machine has not been created yet: bring it up first."
	default:
		return "The machine is stopped: bring it up to see its screen."
	}
}

// screenDesktopReason is desktopReason and, as the real engine's, the refusal
// of a desktop for a VM: its screen is its console. The calls that a console
// makes too (applications, windows) only need the machine to run.
func screenDesktopReason(m api.Machine) string {
	if m.Type == api.MachineVM {
		return "A virtual machine's screen is its console: open that. A desktop is for containers."
	}
	return desktopReason(m)
}

func desktopReason(m api.Machine) string {
	if m.State == api.StateRunning {
		return ""
	}
	return "The machine is not running: bring it up to open its desktop."
}

// ScreenInfos implements engine.Engine.
func (f *Fake) ScreenInfos(ctx context.Context, env, machine string) ([]api.ScreenInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, _, err := f.machine(env, machine)
	if err != nil {
		return nil, err
	}
	m := f.machineView(env, e, machine)
	console := api.ScreenInfo{Kind: api.ScreenConsole, Available: true}
	if r := consoleReason(m); r != "" {
		console.Available, console.Reason = false, r
	}
	running := f.desktops[env+"/"+machine] != nil
	desktop := api.ScreenInfo{Kind: api.ScreenDesktop, Available: true, Running: &running}
	if r := screenDesktopReason(m); r != "" {
		desktop.Available, desktop.Reason = false, r
	}
	if d := f.desktops[env+"/"+machine]; d != nil {
		desktop.Size, desktop.Keymap = &d.size, d.keymap
	} else {
		desktop.LastKeymap = f.lastKeymap[env+"/"+machine]
	}
	on := f.desktopOn[env+"/"+machine]
	desktop.Enabled = &on
	if on {
		desktop.ProfileScript = "/etc/profile.d/wei-desktop.sh"
	}
	desktop.Missing = append([]string(nil), f.lacking[env+"/"+machine]...)
	// What a screen of each kind would answer to HasWindows.
	console.Windows = console.Available && f.consoleWindows
	desktop.Windows = desktop.Available
	return []api.ScreenInfo{console, desktop}, nil
}

// OpenScreen implements engine.Engine.
func (f *Fake) OpenScreen(ctx context.Context, env, machine string, req api.ScreenRequest) (engine.Screen, error) {
	key := env + "/" + machine
	f.mu.Lock()
	defer f.mu.Unlock()
	e, _, err := f.machine(env, machine)
	if err != nil {
		return nil, err
	}
	m := f.machineView(env, e, machine)
	s := &fakeScreen{f: f, kind: req.Kind, key: key, done: make(chan struct{}), channels: map[net.Conn]struct{}{}}
	switch req.Kind {
	case api.ScreenConsole:
		if r := consoleReason(m); r != "" {
			return nil, engine.ConflictCode(api.CodeScreenUnavailable, "%s", r)
		}
		if old := f.consoles[key]; old != nil {
			if !req.TakeOver {
				return nil, engine.ConflictCode(api.CodeScreenInUse, "The console of %q is open in another session. Take it over to use it here.", machine)
			}
			old.endLocked("the console was taken over by another viewer")
		}
		s.disp = screentest.New(1024, 768)
		f.consoles[key] = s
	case api.ScreenDesktop:
		if r := screenDesktopReason(m); r != "" {
			return nil, engine.ConflictCode(api.CodeScreenUnavailable, "%s", r)
		}
		d := f.desktops[key]
		if d == nil {
			size := api.ScreenSize{Width: 1280, Height: 720}
			if req.Width > 0 {
				size = api.ScreenSize{Width: req.Width, Height: req.Height}
			}
			km := req.Keymap
			if km == "" {
				if km = f.lastKeymap[key]; km == "" {
					km = kblayouts.ForLocale(req.Locale)
				}
			}
			d = &fakeDesktop{display: screentest.New(size.Width, size.Height), size: size, keymap: km}
			f.desktops[key] = d
			if f.desktopOn == nil {
				f.desktopOn = map[string]bool{}
			}
			f.desktopOn[key] = true
		}
		s.disp = d.display
	default:
		return nil, engine.Invalid(api.FieldErrors{{Pointer: "/kind", Reason: "must be console or desktop"}}, "unknown screen kind %q", req.Kind)
	}
	f.screens++
	f.openScreens[s] = struct{}{}
	return s, nil
}

// OpenScreens counts the screens that are open (opened and not closed): a
// leak shows as a number that doesn't go back to zero.
func (f *Fake) OpenScreens() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.openScreens)
}

// ScreenChannels counts the open SPICE connections.
func (f *Fake) ScreenChannels() int { return int(f.screenConns.Load()) }

// LaunchedApps returns what was launched on a machine's desktop.
func (f *Fake) LaunchedApps(env, machine string) []api.DesktopLaunch {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d := f.desktops[env+"/"+machine]; d != nil {
		return append([]api.DesktopLaunch(nil), d.launch...)
	}
	return nil
}

// endLocked ends a screen (f.mu held): Done closes with the reason, the
// connections end, and for a console the display goes with it.
func (s *fakeScreen) endLocked(reason string) {
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	s.ended = true
	s.why = reason
	conns := make([]net.Conn, 0, len(s.channels))
	for c := range s.channels {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	close(s.done)
	delete(s.f.openScreens, s)
	if s.kind == api.ScreenConsole {
		if s.f.consoles[s.key] == s {
			delete(s.f.consoles, s.key)
		}
		go s.disp.Close()
	}
	for _, c := range conns {
		_ = c.Close()
	}
}

// Kind implements engine.Screen.
func (s *fakeScreen) Kind() api.ScreenKind { return s.kind }

// Password implements engine.Screen.
func (s *fakeScreen) Password() string { return "" }

// HasWindows implements engine.Screen: a desktop does, a console does not.
func (s *fakeScreen) HasWindows() bool {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	return s.kind == api.ScreenDesktop || s.f.consoleWindows
}

// Done implements engine.Screen.
func (s *fakeScreen) Done() <-chan struct{} { return s.done }

// Reason implements engine.Screen.
func (s *fakeScreen) Reason() string { s.mu.Lock(); defer s.mu.Unlock(); return s.why }

// Close implements engine.Screen. A closed console frees the machine's
// console for another session; a desktop keeps running.
func (s *fakeScreen) Close() {
	s.f.mu.Lock()
	s.endLocked("")
	s.f.mu.Unlock()
}

// Channel implements engine.Screen.
func (s *fakeScreen) Channel(ctx context.Context, rw io.ReadWriteCloser) error {
	defer rw.Close()
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return io.ErrClosedPipe
	}
	a, b := net.Pipe()
	s.channels[a] = struct{}{}
	s.mu.Unlock()
	s.f.screenConns.Add(1)
	defer func() {
		s.mu.Lock()
		delete(s.channels, a)
		s.mu.Unlock()
		_ = a.Close()
		s.f.screenConns.Add(-1)
	}()
	go s.disp.ServeConn(b)
	errc := make(chan error, 2)
	go func() { _, err := io.Copy(a, rw); errc <- err }()
	go func() { _, err := io.Copy(rw, a); errc <- err }()
	select {
	case err := <-errc:
		_ = a.Close()
		_ = rw.Close()
		<-errc //nolint:errcheck // waits for the goroutine; its error is of no use here
		if err == io.ErrClosedPipe {
			return nil
		}
		return err
	case <-s.done:
		// A copy may be blocked writing to rw, which closing a doesn't wake.
		_ = a.Close()
		_ = rw.Close()
		<-errc //nolint:errcheck // waits for the goroutine; its error is of no use here
		<-errc //nolint:errcheck // waits for the goroutine; its error is of no use here
		return nil
	case <-ctx.Done():
		_ = a.Close()
		_ = rw.Close()
		<-errc //nolint:errcheck // waits for the goroutine; its error is of no use here
		<-errc //nolint:errcheck // waits for the goroutine; its error is of no use here
		return ctx.Err()
	}
}

// DesktopApps implements engine.Engine.
func (f *Fake) DesktopApps(ctx context.Context, env, machine string) ([]api.DesktopApp, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, _, err := f.machine(env, machine)
	if err != nil {
		return nil, err
	}
	if r := desktopReason(f.machineView(env, e, machine)); r != "" {
		return nil, engine.ConflictCode(api.CodeScreenUnavailable, "%s", r)
	}
	return append([]api.DesktopApp(nil), desktopApps...), nil
}

// LaunchDesktopApp implements engine.Engine.
func (f *Fake) LaunchDesktopApp(ctx context.Context, env, machine string, req api.DesktopLaunch) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, _, err := f.machine(env, machine); err != nil {
		return err
	}
	d := f.desktops[env+"/"+machine]
	if d == nil {
		return engine.ConflictCode(api.CodeScreenUnavailable, "The desktop of %q isn't running: open it first.", machine)
	}
	if req.App != "" {
		known := false
		for _, a := range desktopApps {
			known = known || a.ID == req.App
		}
		if !known {
			return engine.NotFound("the desktop has no application %q", req.App)
		}
	}
	d.launch = append(d.launch, req)
	return nil
}

func (f *Fake) runningDesktop(env, machine string) (*fakeDesktop, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, _, err := f.machine(env, machine); err != nil {
		return nil, err
	}
	d := f.windowSourceLocked(env, machine)
	if d == nil {
		return nil, engine.ConflictCode(api.CodeScreenUnavailable, "No desktop is running on the machine: open it first.")
	}
	return d, nil
}

// windowSourceLocked is what a machine's window calls act on (f.mu held): its
// desktop, or when consoles report windows (a Windows guest's), its console.
func (f *Fake) windowSourceLocked(env, machine string) *fakeDesktop {
	key := env + "/" + machine
	if d := f.desktops[key]; d != nil {
		return d
	}
	if c := f.consoles[key]; c != nil && f.consoleWindows && c.disp != nil {
		if c.windows == nil {
			c.windows = &fakeDesktop{display: c.disp}
		}
		return c.windows
	}
	return nil
}

// SetConsoleWindows makes the consoles of the fake's machines report windows,
// as the console of a guest with an agent that lists them does (a Windows
// VM's): the window calls then work on a console too.
func (f *Fake) SetConsoleWindows(on bool) {
	f.mu.Lock()
	f.consoleWindows = on
	f.mu.Unlock()
}

// DesktopWindows implements engine.Engine.
func (f *Fake) DesktopWindows(ctx context.Context, env, machine string) (*agentapi.DesktopWindows, error) {
	d, err := f.runningDesktop(env, machine)
	if err != nil {
		return nil, err
	}
	return menu.Windows(d.display), nil
}

// ArrangeAnswers makes ArrangeDesktopWindow of a machine answer err (the
// refusals of a machine whose agent can't, or may not, move a window), or
// work as usual again when err is nil.
func (f *Fake) ArrangeAnswers(env, machine string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.arrangeErr == nil {
		f.arrangeErr = map[string]error{}
	}
	f.arrangeErr[env+"/"+machine] = err
}

// ArrangeDesktopWindow implements engine.Engine.
func (f *Fake) ArrangeDesktopWindow(ctx context.Context, env, machine string, req agentapi.WindowArrange) (*agentapi.DesktopWindow, error) {
	d, err := f.runningDesktop(env, machine)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	forced := f.arrangeErr[env+"/"+machine]
	f.mu.Unlock()
	if forced != nil {
		return nil, forced
	}
	w, err := d.display.Arrange(req)
	switch {
	case errors.Is(err, screentest.ErrNoWindow):
		return nil, engine.NotFound("no such window: it may have been closed")
	case errors.Is(err, screentest.ErrFixedSize):
		return nil, engine.ErrWindowFixed
	case errors.Is(err, screentest.ErrUserBusy):
		return nil, engine.ErrWindowBusy
	case err != nil:
		return nil, engine.Invalid(api.FieldErrors{{Pointer: "/window", Reason: err.Error()}}, "%v", err)
	}
	return w, nil
}

// CaptureDesktop implements engine.Engine.
func (f *Fake) CaptureDesktop(ctx context.Context, env, machine string, req agentapi.DesktopCaptureRequest) (*agentapi.DesktopCapture, error) {
	d, err := f.runningDesktop(env, machine)
	if err != nil {
		return nil, err
	}
	c, err := d.display.Capture(req)
	switch {
	case errors.Is(err, screentest.ErrNoWindow):
		return nil, engine.NotFound("no such window: it may have been closed")
	case err != nil:
		return nil, engine.Invalid(api.FieldErrors{{Pointer: "/region", Reason: err.Error()}}, "%v", err)
	}
	return c, nil
}

// OpenDesktopWindow shows a window of an application on a machine's desktop,
// filled with one colour, and returns its id.
func (f *Fake) OpenDesktopWindow(env, machine, title, appID string, w, h int, rgb uint32) (uint32, error) {
	d, err := f.runningDesktop(env, machine)
	if err != nil {
		return 0, err
	}
	return d.display.OpenWindow(title, appID, w, h, rgb)
}

// OpenDesktopWindowWith is OpenDesktopWindow for an application that snaps or
// limits its size.
func (f *Fake) OpenDesktopWindowWith(env, machine, title, appID string, w, h int, rgb uint32, o screentest.WindowOptions) (uint32, error) {
	d, err := f.runningDesktop(env, machine)
	if err != nil {
		return 0, err
	}
	return d.display.OpenWindowWith(title, appID, w, h, rgb, o)
}

// StopDesktop implements engine.Engine.
func (f *Fake) StopDesktop(ctx context.Context, env, machine string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, _, err := f.machine(env, machine); err != nil {
		return err
	}
	delete(f.desktopOn, env+"/"+machine) // stopping is also turning it off
	f.stopDesktopLocked(env+"/"+machine, "the desktop was stopped")
	return nil
}

// LackDesktopDeps makes a machine miss what its desktop needs (for example
// "dbus"), as a bare image does; InstallDesktopDeps supplies it.
func (f *Fake) LackDesktopDeps(env, machine string, what ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lacking == nil {
		f.lacking = map[string][]string{}
	}
	f.lacking[env+"/"+machine] = what
}

// InstallDesktopDeps implements engine.Engine.
func (f *Fake) InstallDesktopDeps(ctx context.Context, env, machine string) (api.Operation, error) {
	if err := f.requireMachine(env, machine, func(m *fakeMachine) error {
		if m.state != api.StateRunning {
			return engine.ConflictCode(api.CodeScreenUnavailable, "%s", desktopReason(api.Machine{State: m.state}))
		}
		return nil
	}); err != nil {
		return api.Operation{}, err
	}
	return f.startOne(env, machine, api.ActionDesktopInstallDeps, nil, func(ctx context.Context, op *operation.Op) error {
		if err := f.step(ctx, op, api.ActionDesktopInstallDeps, machine, "Installing what the desktop needs"); err != nil {
			return err
		}
		f.mu.Lock()
		delete(f.lacking, env+"/"+machine)
		f.mu.Unlock()
		return nil
	})
}

// SetDesktopKeymap implements engine.Engine.
func (f *Fake) SetDesktopKeymap(ctx context.Context, env, machine, keymap string) (api.ScreenInfo, error) {
	if err := kblayouts.Validate("keymap", keymap); err != nil {
		return api.ScreenInfo{}, engine.Invalid(api.FieldErrors{{Pointer: "/keymap", Reason: err.Error()}}, "unsupported keymap")
	}
	f.mu.Lock()
	if _, _, err := f.machine(env, machine); err != nil {
		f.mu.Unlock()
		return api.ScreenInfo{}, err
	}
	d := f.desktops[env+"/"+machine]
	if d == nil {
		f.mu.Unlock()
		return api.ScreenInfo{}, engine.ConflictCode(api.CodeScreenUnavailable, "No desktop is running on the machine: open it first.")
	}
	d.keymap = keymap
	f.mu.Unlock()
	infos, err := f.ScreenInfos(ctx, env, machine)
	if err != nil {
		return api.ScreenInfo{}, err
	}
	return infos[1], nil
}

// stopDesktopLocked ends the desktop and its screens, saying why: "the
// desktop was stopped" when somebody stopped it, "the machine stopped" when
// the machine did (the words the real engine's watcher uses).
func (f *Fake) stopDesktopLocked(key, reason string) {
	d := f.desktops[key]
	if d == nil {
		return
	}
	if f.lastKeymap == nil {
		f.lastKeymap = map[string]string{}
	}
	f.lastKeymap[key] = d.keymap
	delete(f.desktops, key)
	for s := range f.openScreens {
		if s.key == key && s.kind == api.ScreenDesktop {
			s.endLocked(reason)
		}
	}
	go d.display.Close()
}

// endScreensOfStoppedLocked ends the screens of env's machines that don't run
// (or are gone): a console is the machine's QEMU, a desktop its processes,
// and neither outlives a run.
func (f *Fake) endScreensOfStoppedLocked(env string) {
	prefix := env + "/"
	runs := func(key string) bool {
		e, ok := f.envs[env]
		if !ok {
			return false
		}
		m, ok := e.machines[strings.TrimPrefix(key, prefix)]
		return ok && m.state == api.StateRunning
	}
	for key, c := range f.consoles {
		if strings.HasPrefix(key, prefix) && !runs(key) {
			c.endLocked("the machine stopped")
		}
	}
	for key := range f.desktops {
		if strings.HasPrefix(key, prefix) && !runs(key) {
			f.stopDesktopLocked(key, "the machine stopped")
		}
	}
}
