//go:build !windows

package desktop

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// maxPrograms bounds the programs one desktop starts and still tracks.
const maxPrograms = 64

// EnvConfig says how to build the environment of programs.
type EnvConfig struct {
	Home, User, Shell string
	RuntimeDir        string
	Display           string // WAYLAND_DISPLAY, a socket name in RuntimeDir
	Locale            string // LANG, empty: leave as the process has it
	DBusAddress       string // empty: none
	Parent            []string
}

// ProgramEnv builds the environment of a program on the desktop. It starts
// from the desktop process's own environment (which the agent made clean),
// then sets what Wayland programs look for. DISPLAY is removed: there is no X.
func ProgramEnv(c EnvConfig) []string {
	m := map[string]string{}
	var order []string
	set := func(k, v string) {
		if _, ok := m[k]; !ok {
			order = append(order, k)
		}
		m[k] = v
	}
	for _, kv := range c.Parent {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
			set(k, v)
		}
	}
	for _, k := range []string{"DISPLAY", "XAUTHORITY", "WAYLAND_SOCKET", "DBUS_SESSION_BUS_ADDRESS", "SESSION_MANAGER", "XDG_SEAT", "XDG_VTNR"} {
		delete(m, k)
	}
	set("HOME", c.Home)
	set("USER", c.User)
	set("LOGNAME", c.User)
	if c.Shell != "" {
		set("SHELL", c.Shell)
	}
	if m["PATH"] == "" {
		set("PATH", "/usr/local/bin:/usr/bin:/bin:/usr/local/games:/usr/games")
	}
	if c.Locale != "" {
		set("LANG", c.Locale)
	}
	set("XDG_RUNTIME_DIR", c.RuntimeDir)
	for _, kv := range ShellEnv(filepath.Join(c.RuntimeDir, c.Display), c.DBusAddress) {
		if _, ok := m[kv[0]]; ok && kv[0] == "CHROMIUM_FLAGS" {
			continue // the machine's own flags win
		}
		set(kv[0], kv[1])
	}
	out := make([]string, 0, len(order))
	for _, k := range order {
		if v, ok := m[k]; ok {
			out = append(out, k+"="+v)
		}
	}
	return out
}

const chromiumFlags = "--ozone-platform-hint=auto --enable-wayland-ime"

// ShellEnv is what a program needs to draw on this desktop, as ordered pairs:
// the same list for programs the desktop starts, for terminals of the machine
// and for login shells (the profile script). waylandSocket is the absolute
// path of the socket: libwayland takes it as it is, so XDG_RUNTIME_DIR can stay
// what the system made it. dbus is the session bus address, or empty. The
// desktop's own sound server (audio.go) listens next to the Wayland socket, and
// PULSE_SERVER names it, again as an absolute path, so that a program started
// from a terminal whose XDG_RUNTIME_DIR is another directory still finds it.
func ShellEnv(waylandSocket, dbus string) [][2]string {
	out := [][2]string{
		{"WAYLAND_DISPLAY", waylandSocket},
		{"XDG_CURRENT_DESKTOP", CurrentDesktop},
		// Chromium chooses X11 without it, even with --ozone-platform-hint=auto and
		// WAYLAND_DISPLAY set (TestPodmanDesktopToolkits).
		{"XDG_SESSION_TYPE", "wayland"},
		{"GDK_BACKEND", "wayland"},
		{"QT_QPA_PLATFORM", "wayland"},
		{"MOZ_ENABLE_WAYLAND", "1"},
		{"ELECTRON_OZONE_PLATFORM_HINT", "wayland"},
		{"SDL_VIDEODRIVER", "wayland"},
		{"CLUTTER_BACKEND", "wayland"},
		{"GSK_RENDERER", "cairo"},
		{"NO_AT_BRIDGE", "1"},
		{"CHROMIUM_FLAGS", chromiumFlags},
		{"PULSE_SERVER", "unix:" + filepath.Join(filepath.Dir(waylandSocket), PulseDir, PulseSocket)},
	}
	if dbus != "" {
		out = append(out, [2]string{"DBUS_SESSION_BUS_ADDRESS", dbus})
	}
	return out
}

// program is a process started on the desktop.
type program struct {
	cmd   *exec.Cmd
	name  string
	app   string // the application's ID, when it was started by ID
	token string // the activation token it was given
	head  *tail  // the start of its output
	done  chan struct{}
	err   error
}

// PID is the process ID.
func (p *program) PID() int { return p.cmd.Process.Pid }

// Done is closed when the process has ended.
func (p *program) Done() <-chan struct{} { return p.done }

// Exit says how a process that ended ended: the exit status (-1 when it was
// killed by a signal) and the name of the signal.
func (p *program) Exit() (code int, signal string) {
	select {
	case <-p.done:
	default:
		return 0, ""
	}
	if p.err == nil {
		return 0, ""
	}
	var ee *exec.ExitError
	if errors.As(p.err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return -1, ws.Signal().String()
		}
		return ee.ExitCode(), ""
	}
	return -1, ""
}

// Output is the start of what the program printed, as text.
func (p *program) Output() string { return p.head.String() }

// StartSpec says what to start.
type StartSpec struct {
	Name string // for the log and error messages
	App  string // the application's ID, when started by ID
	Argv []string
	Dir  string
	// Token is put in the environment as XDG_ACTIVATION_TOKEN and
	// DESKTOP_STARTUP_ID: a program that passes it when it shows its window
	// (or hands over to a running instance, which does) says which window is
	// its own.
	Token string
}

// Starts lists the programs started here that are running, and the last ones
// that ended, the newest last.
func (l *Launcher) Starts() []Start {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Start, 0, len(l.recent))
	for _, p := range l.recent {
		alive := true
		select {
		case <-p.done:
			alive = false
		default:
		}
		out = append(out, Start{PID: p.PID(), App: p.app, Name: p.name, Token: p.token, Alive: alive})
	}
	return out
}

const maxRecentStarts = 64

// Launcher starts programs and keeps track of them.
type Launcher struct {
	Env  func() []string
	Home string
	Log  io.Writer // all program output goes here, prefixed
	Logf func(string, ...any)

	mu     sync.Mutex
	progs  map[int]*program
	recent []*program // started here, the newest last (bounded)
	dead   bool
}

// Running reports how many started programs are still alive.
func (l *Launcher) Running() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.progs)
}

// tail keeps the first bytes of a program's output, for a failed start.
type tail struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	if room := t.max - t.buf.Len(); room > 0 {
		t.buf.Write(p[:min(len(p), room)])
	}
	t.mu.Unlock()
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return cleanText(t.buf.String(), 600)
}

type prefixWriter struct {
	mu     *sync.Mutex
	w      io.Writer
	prefix string
	atBOL  bool
}

func (p *prefixWriter) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := len(b)
	for len(b) > 0 {
		if p.atBOL {
			io.WriteString(p.w, p.prefix)
			p.atBOL = false
		}
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			_, _ = p.w.Write(b)
			break
		}
		_, _ = p.w.Write(b[:i+1])
		p.atBOL = true
		b = b[i+1:]
	}
	return n, nil
}

var logMu sync.Mutex

// Start runs argv in dir (empty: the home directory) without a shell. It
// waits briefly so that a program that dies at once is reported with its
// output rather than silently.
func (l *Launcher) Start(name string, argv []string, dir string, settle time.Duration) error {
	_, err := l.StartProgram(StartSpec{Name: name, Argv: argv, Dir: dir}, settle)
	return err
}

// StartProgram is Start, and returns the program that was started. A settle
// of zero returns at once after the process has started.
func (l *Launcher) StartProgram(sp StartSpec, settle time.Duration) (*program, error) {
	name, argv, dir := sp.Name, sp.Argv, sp.Dir
	if len(argv) == 0 || argv[0] == "" {
		return nil, errors.New("empty command")
	}
	path, err := exec.LookPath(argv[0])
	if err != nil {
		return nil, fmt.Errorf("%s: %w", argv[0], err)
	}
	if dir == "" {
		dir = l.Home
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		dir = l.Home
	}
	l.mu.Lock()
	if l.dead {
		l.mu.Unlock()
		return nil, errors.New("the desktop is shutting down")
	}
	if len(l.progs) >= maxPrograms {
		l.mu.Unlock()
		return nil, fmt.Errorf("too many programs are running (%d)", maxPrograms)
	}
	l.mu.Unlock()

	head := &tail{max: 4096}
	var out io.Writer = head
	if l.Log != nil {
		out = io.MultiWriter(head, &prefixWriter{mu: &logMu, w: l.Log, prefix: cleanText(name, 40) + ": ", atBOL: true})
	}
	env := l.Env()
	if sp.Token != "" {
		env = append(env, "XDG_ACTIVATION_TOKEN="+sp.Token, "DESKTOP_STARTUP_ID="+sp.Token)
	}
	cmd := &exec.Cmd{Path: path, Args: argv, Dir: dir, Env: env, Stdout: out, Stderr: out}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("%s: %w", argv[0], err)
	}
	p := &program{cmd: cmd, name: name, app: sp.App, token: sp.Token, head: head, done: make(chan struct{})}
	pid := cmd.Process.Pid
	l.mu.Lock()
	if l.progs == nil {
		l.progs = map[int]*program{}
	}
	l.progs[pid] = p
	l.recent = append(l.recent, p)
	if len(l.recent) > maxRecentStarts {
		l.recent = l.recent[1:]
	}
	l.mu.Unlock()
	go func() {
		p.err = cmd.Wait()
		l.mu.Lock()
		delete(l.progs, pid)
		l.mu.Unlock()
		close(p.done)
		if l.Logf != nil {
			l.Logf("program %q (pid %d) ended: %v", name, pid, p.err)
		}
	}()
	select {
	case <-p.done:
		if p.err != nil {
			msg := head.String()
			if msg != "" {
				msg = ": " + msg
			}
			return p, fmt.Errorf("%s ended at once: %v%s", name, p.err, msg)
		}
	case <-time.After(settle):
	}
	return p, nil
}

// Shutdown stops every program: SIGTERM to its process group, SIGKILL after
// grace.
func (l *Launcher) Shutdown(grace time.Duration) {
	l.mu.Lock()
	l.dead = true
	var ps []*program
	for _, p := range l.progs {
		ps = append(ps, p)
	}
	l.mu.Unlock()
	for _, p := range ps {
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGTERM)
	}
	deadline := time.After(grace)
	for _, p := range ps {
		select {
		case <-p.done:
		case <-deadline:
			for _, q := range ps {
				_ = syscall.Kill(-q.cmd.Process.Pid, syscall.SIGKILL)
			}
			deadline = nil
			<-p.done
		}
	}
}
