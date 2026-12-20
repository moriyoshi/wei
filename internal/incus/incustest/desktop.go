package incustest

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lxc/incus/v7/shared/api"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/kblayouts"
	"github.com/moriyoshi/wei/internal/screen/screentest"
)

// The fake guest's desktop: a headless Wayland compositor and SPICE server
// (screentest) behind the same rules as the real agent's: it runs as one
// user, ends with the machine's run, has a fixed set of applications, and
// takes one SPICE connection per channel.

type desktopState struct {
	user     string
	w, h     int
	keymap   string
	locale   string
	display  *screentest.Display
	launched []agentapi.DesktopLaunch
	// exe is the hash of the agent program the desktop process was started
	// from: an upgrade of the agent doesn't replace a desktop that runs.
	exe string
}

func (g *guest) endDesktop() {
	if g.desktop != nil {
		g.lastKeymap = g.desktop.keymap
		go g.desktop.display.Close()
		g.desktop = nil
	}
}

// menu is the fake guest's application menu.
var menu = screentest.DefaultMenu()

var fakeApps = menu.Apps

// DesktopChannels counts the SPICE connections open to this world's desktops.
func (w *World) DesktopChannels() int { return int(w.deskConns.Load()) }

// Desktops counts the desktops that run: one of a machine that stopped or
// rebooted is gone with it.
func (w *World) Desktops() int {
	w.mu.Lock()
	var names []string
	for name, g := range w.guests {
		if g.desktop != nil {
			names = append(names, name)
		}
	}
	w.mu.Unlock()
	n := 0
	for _, name := range names {
		if _, err := w.guestFor(name); err != nil {
			// Stopped: its processes are gone.
			w.mu.Lock()
			w.guests[name].endDesktop()
			w.mu.Unlock()
			continue
		}
		w.mu.Lock()
		if w.guests[name].desktop != nil {
			n++
		}
		w.mu.Unlock()
	}
	return n
}

// DesktopLocale is the locale the instance's desktop was started with.
func (w *World) DesktopLocale(instance string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g := w.guests[instance]; g != nil && g.desktop != nil {
		return g.desktop.locale
	}
	return ""
}

// DesktopLaunches returns what was launched on an instance's desktop.
func (w *World) DesktopLaunches(instance string) []agentapi.DesktopLaunch {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g := w.guests[instance]; g != nil && g.desktop != nil {
		return append([]agentapi.DesktopLaunch(nil), g.desktop.launched...)
	}
	return nil
}

// LackDBus makes an instance's guest an image without a D-Bus daemon, as a
// bare Debian is: its desktop says "dbus" is missing until
// InstallDesktopDeps.
func (w *World) LackDBus(instance string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g := w.guests[instance]; g != nil {
		g.noDBus = true
	}
}

// DesktopEnabled says whether the instance's desktop is enabled (it runs, or
// is started again when the machine boots).
func (w *World) DesktopEnabled(instance string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	g := w.guests[instance]
	return g != nil && g.deskOn
}

// The variables every terminal of the machine's user gets, as the real agent
// gives them: the display as an absolute path, the bus if there is one, and
// toolkit hints.
func desktopEnv(rd, display string, bus string) map[string]string {
	env := map[string]string{
		"WAYLAND_DISPLAY": rd + "/" + display,
		"GDK_BACKEND":     "wayland", "QT_QPA_PLATFORM": "wayland", "MOZ_ENABLE_WAYLAND": "1",
		"PULSE_SERVER": "unix:" + rd + "/pulse/native",
	}
	if bus != "" {
		env["DBUS_SESSION_BUS_ADDRESS"] = bus
	}
	return env
}

func (a *agentConn) status(g *guest) *agentapi.DesktopStatus {
	// Enabled desktops start again after a boot; the first question after it
	// is where the fake notices.
	if g.desktop == nil && g.deskOn {
		d := g.last
		d.display = screentest.New(d.w, d.h)
		d.exe = g.hash // a start after a boot runs the file that is there
		g.desktop = &d
	}
	var missing []string
	if g.noDBus {
		missing = []string{agentapi.DesktopDepDBus}
	}
	st := &agentapi.DesktopStatus{Enabled: g.deskOn, Missing: missing}
	d := g.desktop
	if d == nil {
		st.LastKeymap = g.lastKeymap
		return st
	}
	rd := agentapi.DesktopRunBase + "/" + d.user
	st.ExeSHA256 = d.exe
	st.Running, st.User, st.Width, st.Height, st.Keymap = true, d.user, d.w, d.h, d.keymap
	st.WaylandDisplay, st.RuntimeDir = "wayland-1", rd
	if !g.noDBus {
		st.DBusAddress = "unix:path=" + rd + "/bus"
	}
	st.Env = desktopEnv(rd, "wayland-1", st.DBusAddress)
	st.ProfileScript = "/etc/profile.d/wei-desktop.sh"
	return st
}

// InstallDesktopDeps implements incus.DesktopAgent.
func (a *agentConn) InstallDesktopDeps(ctx context.Context) (*agentapi.DesktopInstall, error) {
	g, err := a.guest()
	if err != nil {
		return nil, err
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	if !g.noDBus {
		return &agentapi.DesktopInstall{}, nil
	}
	g.noDBus = false
	return &agentapi.DesktopInstall{Installed: []string{agentapi.DesktopDepDBus}, Manager: "apt"}, nil
}

// Desktop implements incus.DesktopAgent.
func (a *agentConn) Desktop(ctx context.Context) (*agentapi.DesktopStatus, error) {
	g, err := a.guest()
	if err != nil {
		return nil, err
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	return a.status(g), nil
}

// StartDesktop implements incus.DesktopAgent.
func (a *agentConn) StartDesktop(ctx context.Context, req agentapi.DesktopRequest) (*agentapi.DesktopStatus, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	g, err := a.guest()
	if err != nil {
		return nil, err
	}
	if req.User == "" || req.User == "root" {
		return nil, &host.RemoteError{Status: 400, Code: "invalid", Message: "the desktop runs as an ordinary user"}
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	if a.w.oldKeymaps && req.Keymap != "" && req.Keymap != "us" && req.Keymap != "jp" {
		return nil, &host.RemoteError{Status: 400, Code: "bad_request", Message: "unsupported keymap \"" + req.Keymap + "\" (use us or jp)"}
	}
	if d := g.desktop; d != nil {
		if d.user != req.User {
			return nil, &host.RemoteError{Status: 409, Code: "conflict", Message: "a desktop is running for " + d.user}
		}
		// What changed is applied; the desktop is not restarted. (The real
		// agent does the same; an empty keymap leaves the layout as it is.)
		if req.Keymap != "" {
			d.keymap = req.Keymap
		}
		return a.status(g), nil
	}
	w, h := req.Size()
	km := req.Keymap
	if km == "" {
		// the layout the machine's desktop had last, else the locale's (the real
		// agent also reads the machine's own locale)
		if km = g.lastKeymap; km == "" {
			km = kblayouts.ForLocale(req.Locale)
		}
	}
	g.desktop = &desktopState{user: req.User, w: w, h: h, keymap: km, locale: req.Locale, display: screentest.New(w, h), exe: g.hash}
	g.deskOn, g.last = true, *g.desktop
	return a.status(g), nil
}

// StopDesktop implements incus.DesktopAgent.
func (a *agentConn) StopDesktop(ctx context.Context) error {
	g, err := a.guest()
	if err != nil {
		return err
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	g.deskOn = false // stopping turns it off: it does not come back at boot
	g.endDesktop()
	return nil
}

// DesktopApps implements incus.DesktopAgent.
func (a *agentConn) DesktopApps(ctx context.Context) ([]agentapi.DesktopApp, error) {
	if _, err := a.guest(); err != nil {
		return nil, err
	}
	return append([]agentapi.DesktopApp(nil), fakeApps...), nil
}

// LaunchDesktopApp implements incus.DesktopAgent.
func (a *agentConn) LaunchDesktopApp(ctx context.Context, l agentapi.DesktopLaunch) error {
	if err := l.Validate(); err != nil {
		return err
	}
	g, err := a.guest()
	if err != nil {
		return err
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	if g.desktop == nil {
		return &host.RemoteError{Status: 409, Code: "no_desktop", Message: "no desktop is running"}
	}
	if l.App != "" {
		known := false
		for _, app := range fakeApps {
			known = known || app.ID == l.App
		}
		if !known {
			return &host.RemoteError{Status: 404, Code: "not_found", Message: fmt.Sprintf("no application %q", l.App)}
		}
	}
	g.desktop.launched = append(g.desktop.launched, l)
	return nil
}

// DesktopWindows implements incus.DesktopAgent.
func (a *agentConn) DesktopWindows(ctx context.Context) (*agentapi.DesktopWindows, error) {
	if a.isWindows() {
		if g, err := a.guest(); err == nil {
			a.w.mu.Lock()
			none := g.desktop == nil && !g.signedIn
			a.w.mu.Unlock()
			if none {
				return nil, fmt.Errorf("%w: %w", host.ErrNoSession, &host.RemoteError{Status: 409, Code: agentapi.CodeNoSession, Message: "nobody is signed in"})
			}
		}
	}
	d, err := a.runningDesktop()
	if err != nil {
		return nil, err
	}
	return menu.Windows(d.display), nil
}

// CaptureDesktop implements incus.DesktopAgent.
func (a *agentConn) CaptureDesktop(ctx context.Context, req agentapi.DesktopCaptureRequest) (*agentapi.DesktopCapture, error) {
	d, err := a.runningDesktop()
	if err != nil {
		return nil, err
	}
	c, err := d.display.Capture(req)
	switch {
	case errors.Is(err, screentest.ErrNoWindow):
		return nil, fmt.Errorf("%w: %w", host.ErrNoWindow, err)
	case err != nil:
		return nil, &host.RemoteError{Status: 400, Code: "invalid", Message: err.Error()}
	}
	return c, nil
}

func (a *agentConn) runningDesktop() (*desktopState, error) {
	g, err := a.guest()
	if err != nil {
		return nil, err
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	if g.desktop == nil {
		return nil, host.ErrNoDesktop
	}
	return g.desktop, nil
}

// The five calls of incus.DesktopWindowAgent, answered as the real agent does
// (screentest.Menu has its rules), with the errors the host client gives.

func (a *agentConn) windowDisplay() (*screentest.Display, error) {
	d, err := a.runningDesktop()
	if err != nil {
		return nil, err
	}
	return d.display, nil
}

// consoleCallError is what the client makes of the agent's refusals of a
// start on the console (RemoteError with the code, wrapped as the client does).
func consoleCallError(err error) error {
	var cr *screentest.ConsoleRefusal
	if !errors.As(err, &cr) {
		return windowCallError(err)
	}
	re := func(code, msg string) *host.RemoteError {
		return &host.RemoteError{Status: 409, Code: code, Message: msg}
	}
	switch cr.Reason {
	case screentest.ConsoleNoSession:
		return fmt.Errorf("%w: %w", host.ErrNoSession, re("no_session", "nobody is signed in"))
	case screentest.ConsoleLocked:
		return fmt.Errorf("%w: %w", host.ErrSecureDesktop, re("secure_desktop", "locked"))
	case screentest.ConsoleNoGraphicalSession:
		return fmt.Errorf("%w: %w", host.ErrNoGraphicalSession, re("no_graphical_session", "text console"))
	case screentest.ConsoleOtherUser:
		return fmt.Errorf("%w: %w", host.ErrOtherUser, re("other_user", "another user"))
	}
	return err
}

func windowCallError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, screentest.ErrNoWindow):
		return fmt.Errorf("%w: %w", host.ErrNoWindow, err)
	case errors.Is(err, screentest.ErrUserBusy):
		return fmt.Errorf("%w: %w", host.ErrWindowBusy, err)
	case errors.Is(err, screentest.ErrNoApp):
		return &host.RemoteError{Status: 404, Code: "not_found", Message: err.Error()}
	}
	return &host.RemoteError{Status: 400, Code: "invalid", Message: err.Error()}
}

// FindApps implements incus.DesktopWindowAgent. The menu is there before the
// desktop runs; it has no windows then.
func (a *agentConn) FindApps(ctx context.Context, q agentapi.DesktopAppsQuery) (*agentapi.DesktopApps, error) {
	if _, err := a.guest(); err != nil {
		return nil, err
	}
	if q.Target == agentapi.TargetConsole {
		a.w.mu.Lock()
		seat := a.w.seats[a.name]
		a.w.mu.Unlock()
		r, err := menu.FindConsole(seat, q)
		return r, consoleCallError(err)
	}
	var disp *screentest.Display
	if d, err := a.windowDisplay(); err == nil {
		disp = d
	}
	r, err := menu.Find(disp, q)
	return r, windowCallError(err)
}

// WatchWindows implements incus.DesktopWindowAgent.
func (a *agentConn) WatchWindows(ctx context.Context, w agentapi.WindowsWatch) (*agentapi.DesktopWindows, error) {
	d, err := a.windowDisplay()
	if err != nil {
		return nil, err
	}
	// The request is open over the agent's connection to the guest, which a
	// halt, a restart or a destroy cuts: on a real Incus the caller gets a
	// read error that says nothing of why (EOF, a closed pipe, the exit of
	// `incus-agent connect` with the status of the TERM it was sent), after
	// the stop was asked for and before the instance reads as stopped.
	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	boots := a.w.inc.Boots(a.name)
	var cut atomic.Bool
	go func() {
		for wctx.Err() == nil {
			if inst, ok := a.w.inc.Instance(a.name); !ok || inst.StatusCode != api.Running || a.w.inc.Boots(a.name) != boots {
				cut.Store(true)
				cancel()
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()
	r, err := menu.Watch(wctx, d, w)
	if cut.Load() && ctx.Err() == nil {
		return nil, fmt.Errorf("%w: Get \"http://agent/v1/desktop/windows?after=%d&wait_ms=%d\": EOF (agent connect exited with status 143)", host.ErrUnreachable, w.After, w.WaitMS)
	}
	return r, windowCallError(err)
}

// OpenDesktopApp implements incus.DesktopWindowAgent.
func (a *agentConn) OpenDesktopApp(ctx context.Context, o agentapi.DesktopOpen) (*agentapi.DesktopOpened, error) {
	if err := o.Validate(); err != nil { // the client checks before it sends
		return nil, err
	}
	if o.Target == agentapi.TargetConsole {
		if _, err := a.guest(); err != nil {
			return nil, err
		}
		a.w.mu.Lock()
		seat := a.w.seats[a.name]
		a.w.mu.Unlock()
		r, err := menu.OpenConsole(seat, o)
		if err != nil {
			return nil, consoleCallError(err)
		}
		a.w.mu.Lock()
		if a.w.launched == nil {
			a.w.launched = map[string][]agentapi.DesktopOpen{}
		}
		a.w.launched[a.name] = append(a.w.launched[a.name], o)
		a.w.mu.Unlock()
		return r, nil
	}
	if err := a.windowsCommandRule(o); err != nil {
		return nil, err
	}
	d, err := a.windowDisplay()
	if err != nil {
		return nil, err
	}
	r, err := menu.Open(d, o)
	if err != nil {
		return nil, windowCallError(err)
	}
	g, _ := a.guest()
	a.w.mu.Lock()
	if a.w.desktopOpens == nil {
		a.w.desktopOpens = map[string][]agentapi.DesktopOpen{}
	}
	a.w.desktopOpens[a.name] = append(a.w.desktopOpens[a.name], o)
	if g != nil && g.desktop != nil {
		g.desktop.launched = append(g.desktop.launched, agentapi.DesktopLaunch{App: o.App, Command: o.Command})
	}
	a.w.mu.Unlock()
	return r, nil
}

// windowsCommandRule is what the Windows agent does for a free command on its
// desktop when it can tell whose it is (CapCommandUser): it starts only in the
// session of the user it is told, which must be the one signed in; a command
// with no user named is refused. Linux agents and old Windows agents don't ask.
func (a *agentConn) windowsCommandRule(o agentapi.DesktopOpen) error {
	if len(o.Command) == 0 || !a.isWindows() {
		return nil
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	if a.w.oldWinCommand {
		return nil
	}
	seat, set := a.w.seats[a.name] // without a seat the machine's own user is signed in
	signed := seat.User
	if signed == "" {
		signed = screentest.DefaultConsoleUser
	}
	if o.CommandUser == "" || set && o.CommandUser != signed {
		return consoleCallError(&screentest.ConsoleRefusal{Reason: screentest.ConsoleOtherUser})
	}
	return nil
}

// SwitchWindow implements incus.DesktopWindowAgent.
func (a *agentConn) SwitchWindow(ctx context.Context, s agentapi.WindowSwitch) (*agentapi.DesktopSwitched, error) {
	d, err := a.windowDisplay()
	if err != nil {
		return nil, err
	}
	r, err := menu.Switch(d, s.ID)
	return r, windowCallError(err)
}

// CloseWindow implements incus.DesktopWindowAgent.
func (a *agentConn) CloseWindow(ctx context.Context, c agentapi.WindowClose) (*agentapi.DesktopClosed, error) {
	d, err := a.windowDisplay()
	if err != nil {
		return nil, err
	}
	r, err := menu.Close(d, c.ID, time.Duration(c.WaitMS)*time.Millisecond)
	return r, windowCallError(err)
}

var _ incus.DesktopWindowAgent = (*agentConn)(nil)

// OpenDesktopWindow shows a window of an application on the instance's
// desktop, filled with one colour, and returns its id.
func (w *World) OpenDesktopWindow(instance, title, appID string, width, height int, rgb uint32) (uint32, error) {
	w.mu.Lock()
	g := w.guests[instance]
	var d *desktopState
	if g != nil {
		d = g.desktop
	}
	w.mu.Unlock()
	if d == nil {
		return 0, host.ErrNoDesktop
	}
	return d.display.OpenWindow(title, appID, width, height, rgb)
}

// OpenDesktopWindowWith is OpenDesktopWindow for an application that snaps or
// limits its size.
func (w *World) OpenDesktopWindowWith(instance, title, appID string, width, height int, rgb uint32, o screentest.WindowOptions) (uint32, error) {
	w.mu.Lock()
	g := w.guests[instance]
	var d *desktopState
	if g != nil {
		d = g.desktop
	}
	w.mu.Unlock()
	if d == nil {
		return 0, host.ErrNoDesktop
	}
	return d.display.OpenWindowWith(title, appID, width, height, rgb, o)
}

// ArrangeWindow implements incus.DesktopAgent.
func (a *agentConn) ArrangeWindow(ctx context.Context, req agentapi.WindowArrange) (*agentapi.DesktopWindow, error) {
	d, err := a.runningDesktop()
	if err != nil {
		return nil, err
	}
	if a.isWindows() {
		// A locked screen or a consent prompt is the secure desktop: no window can be moved.
		a.w.mu.Lock()
		seat, set := a.w.seats[a.name]
		a.w.mu.Unlock()
		if set && seat.Refuse == screentest.ConsoleLocked {
			return nil, consoleCallError(&screentest.ConsoleRefusal{Reason: screentest.ConsoleLocked})
		}
	}
	if a.isWindows() && a.elevatedWindow(d.display, req.ID) {
		return nil, fmt.Errorf("%w: %w", host.ErrWindowElevated, &host.RemoteError{Status: 409, Code: agentapi.CodeElevatedWindow, Message: "the window belongs to a program that runs with more rights"})
	}
	win, err := d.display.Arrange(req)
	switch {
	case errors.Is(err, screentest.ErrNoWindow):
		return nil, fmt.Errorf("%w: %w", host.ErrNoWindow, err)
	case errors.Is(err, screentest.ErrFixedSize):
		return nil, fmt.Errorf("%w: %w", host.ErrWindowFixed, err)
	case errors.Is(err, screentest.ErrUserBusy):
		return nil, fmt.Errorf("%w: %w", host.ErrWindowBusy, err)
	case err != nil:
		return nil, &host.RemoteError{Status: 400, Code: "invalid", Message: err.Error()}
	}
	return win, nil
}

// elevatedWindow says whether window id belongs to an application that the
// test made elevated (see World.ElevateWindows).
func (a *agentConn) elevatedWindow(d *screentest.Display, id uint32) bool {
	a.w.mu.Lock()
	ids := a.w.elevated[a.name]
	a.w.mu.Unlock()
	for _, w := range d.Windows().Windows {
		if w.ID != id {
			continue
		}
		for _, x := range ids {
			if x == w.AppID {
				return true
			}
		}
	}
	return false
}

// DialDesktop implements incus.DesktopAgent.
func (a *agentConn) DialDesktop(ctx context.Context) (net.Conn, error) {
	g, err := a.guest()
	if err != nil {
		return nil, err
	}
	a.w.mu.Lock()
	d := g.desktop
	a.w.mu.Unlock()
	if d == nil {
		return nil, host.ErrNoDesktop
	}
	c, s := net.Pipe()
	a.w.deskConns.Add(1)
	go d.display.ServeConn(s)
	return &countedConn{Conn: c, n: &a.w.deskConns}, nil
}

type countedConn struct {
	net.Conn
	n    *atomic.Int64
	once sync.Once
}

func (c *countedConn) Close() error {
	c.once.Do(func() { c.n.Add(-1) })
	return c.Conn.Close()
}

var _ incus.DesktopAgent = (*agentConn)(nil)
