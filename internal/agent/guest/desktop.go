//go:build !windows

package guest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/console"
	"github.com/moriyoshi/wei/internal/agent/desktop"
	"github.com/moriyoshi/wei/internal/kblayouts"
)

// The desktop is a separate process of this binary (`desktop run`) that runs
// as the machine's user, never as root. This file starts it, notices when it
// ends, and answers the HTTP API about it. The process outlives the agent:
// the agent finds it again by the state file (pid, start time, boot id), the
// way it finds job runners.

const desktopFormat = 1

type desktopState struct {
	Format    int       `json:"format"`
	PID       int       `json:"pid"`
	PIDStart  uint64    `json:"pid_start"`
	BootID    string    `json:"boot_id"`
	User      string    `json:"user"`
	UID       int       `json:"uid"`
	Width     int       `json:"width"`
	Height    int       `json:"height"`
	Keymap    string    `json:"keymap"`
	Locale    string    `json:"locale,omitempty"`
	RuntimeDr string    `json:"runtime_dir"`
	Display   string    `json:"display"`
	Started   time.Time `json:"started"`
	Stopping  bool      `json:"stopping,omitempty"`
	// ExeSHA256 is the hash of the program the desktop process was started
	// from: what its code is, whatever the agent has been replaced by since.
	// An old state file has none (unknown, not stale).
	ExeSHA256 string `json:"exe_sha256,omitempty"`
}

var (
	selfSumOnce sync.Once
	selfSum     string
)

// selfSHA256 is the hash of the program this process runs. The desktop is
// started from it (/proc/self/exe), so it is the desktop's program too.
func selfSHA256() string {
	selfSumOnce.Do(func() {
		f, err := os.Open("/proc/self/exe")
		if err != nil {
			return
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err == nil {
			selfSum = hex.EncodeToString(h.Sum(nil))
		}
	})
	return selfSum
}

// peer is who has to listen on the control socket.
func (st *desktopState) peer() desktop.Peer { return desktop.Peer{UID: st.UID, PID: st.PID} }

type desktopFailure struct {
	At    time.Time `json:"at"`
	Error string    `json:"error"`
}

type desktopManager struct {
	dir  string // state directory
	base string // parent of the per-user runtime directories
	self func(args ...string) *exec.Cmd
	log  logger

	extraEnv []string
	cons     *console.Manager // the machine's screen (tests set their own)
	etc      string           // where /etc is: the shell files go below it

	// restarting an enabled desktop
	rmu      sync.Mutex
	attempts []time.Time
	nextTry  time.Time
	policy   restartPolicy

	noteMu sync.Mutex
	notes  []string

	installMu   sync.Mutex
	findExec    func(string) bool // tests: where dbus-daemon is
	pkgManagers []pkgManager      // tests

	mu    sync.Mutex // serialises start, stop and the watcher's bookkeeping
	exits map[int]string
}

func newDesktopManager(stateDir, base string, self func(args ...string) *exec.Cmd, lg logger) *desktopManager {
	return &desktopManager{dir: filepath.Join(stateDir, "desktop"), base: base, self: self, log: lg, exits: map[int]string{}, etc: "/etc", policy: defaultRestarts}
}

// lastKeymap is the layout the desktop had when it last ran ("" if none, or a
// name this agent doesn't know).
func (m *desktopManager) lastKeymap() string {
	b, err := os.ReadFile(m.path("keymap"))
	if err != nil {
		return ""
	}
	if km := strings.TrimSpace(string(b)); kblayouts.Validate("keymap", km) == nil {
		return km
	}
	return ""
}

func (m *desktopManager) rememberKeymap(km string) {
	if km != "" {
		_ = os.WriteFile(m.path("keymap"), []byte(km+"\n"), 0o600)
	}
}

func (m *desktopManager) path(n string) string { return filepath.Join(m.dir, n) }

func (m *desktopManager) loadState() *desktopState {
	var st desktopState
	if readJSONFile(m.path("state.json"), &st) != nil || st.Format != desktopFormat || st.PID <= 1 {
		return nil
	}
	return &st
}

func (st *desktopState) alive() bool {
	if b := bootID(); b != "" && st.BootID != "" && b != st.BootID {
		return false
	}
	ps, err := readProcStat(st.PID)
	if err != nil || ps.State == 'Z' || ps.State == 'X' {
		return false
	}
	return st.PIDStart == 0 || ps.StartTime == st.PIDStart
}

func (m *desktopManager) ctlPath(st *desktopState) string {
	return filepath.Join(st.RuntimeDr, desktop.CtlSocket)
}

// logTail returns the end of the desktop's log, safe to show.
func (m *desktopManager) logTail(n int) string {
	b, err := os.ReadFile(m.path("desktop.log"))
	if err != nil {
		return ""
	}
	if len(b) > 8192 {
		b = b[len(b)-8192:]
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	out := strings.ToValidUTF8(strings.Join(lines, "\n"), "?")
	out = strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\n' || r == 0x7f {
			return ' '
		}
		return r
	}, out)
	if len(out) > 1500 {
		out = out[len(out)-1500:]
	}
	return strings.ToValidUTF8(out, "?")
}

// finish handles a desktop whose process is gone: a deliberate stop leaves no
// trace, anything else is recorded as a failure with the end of its log.
func (m *desktopManager) finish(st *desktopState) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur := m.loadState()
	if cur == nil || cur.PID != st.PID || cur.PIDStart != st.PIDStart {
		return
	}
	if m.machineRestarted(cur) {
		// The machine was restarted: nothing of that desktop is left, and its
		// pid may be any process now. Not a failure either.
		delete(m.exits, cur.PID)
		_ = os.Remove(m.path("state.json"))
		return
	}
	reused := false
	if ps, err := readProcStat(cur.PID); err == nil && cur.PIDStart != 0 && ps.StartTime != cur.PIDStart {
		reused = true // another process has the pid now: it is not ours to kill
	}
	if !cur.Stopping {
		// what the desktop left behind (its session bus, programs that did not
		// notice) goes with it: nothing can reach them without it
		if !reused {
			m.killSession(cur.PID)
		}
		msg := "the desktop ended unexpectedly"
		if x := m.exits[cur.PID]; x != "" {
			msg += " (" + x + ")"
		}
		if t := m.logTail(12); t != "" {
			msg += "; the end of its log:\n" + t
		}
		_ = writeJSONFile(m.path("last-error.json"), desktopFailure{At: time.Now().UTC(), Error: msg}, 0o600)
		m.log.Printf("%s", msg)
	}
	delete(m.exits, cur.PID)
	_ = os.Remove(m.path("state.json"))
}

// machineRestarted says whether the machine has started again since the
// desktop did. A different boot id tells on a machine of its own; a container
// restarts with the host's boot id, but its /run is empty again: the desktop's
// lock file, which a desktop that got past its start keeps, is gone.
func (m *desktopManager) machineRestarted(st *desktopState) bool {
	if b := bootID(); b != "" && st.BootID != "" && b != st.BootID {
		return true
	}
	if time.Since(st.Started) > 10*time.Second {
		if _, err := os.Stat(filepath.Join(st.RuntimeDr, desktop.LockFile)); errors.Is(err, os.ErrNotExist) {
			return true
		}
	}
	return false
}

// current returns the desktop that is running, or nil.
func (m *desktopManager) current() *desktopState {
	st := m.loadState()
	if st == nil {
		return nil
	}
	if !st.alive() {
		m.finish(st)
		return nil
	}
	return st
}

func (m *desktopManager) lastError() string {
	var f desktopFailure
	if readJSONFile(m.path("last-error.json"), &f) != nil {
		return ""
	}
	return f.Error
}

func (m *desktopManager) status(ctx context.Context) *api.DesktopStatus {
	st := m.current()
	out := &api.DesktopStatus{Enabled: m.loadEnabled() != nil, ProfileScript: m.profileInPlace()}
	m.noteMu.Lock()
	out.Notes = append(out.Notes, m.notes...)
	m.noteMu.Unlock()
	if st == nil {
		out.Error = m.lastError()
		out.Missing = m.missingDeps()
		out.LastKeymap = m.lastKeymap()
		return out
	}
	var rs desktopFailure
	if readJSONFile(m.path("restarted.json"), &rs) == nil && rs.Error != "" {
		out.Notes = append(out.Notes, fmt.Sprintf("the desktop ended before (%s) and was started again at %s", rs.Error, rs.At.Local().Format("15:04:05")))
	}
	out.Running, out.User, out.Width, out.Height, out.Keymap = true, st.User, st.Width, st.Height, st.Keymap
	out.WaylandDisplay, out.RuntimeDir = st.Display, st.RuntimeDr
	out.ExeSHA256 = st.ExeSHA256
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if rep, err := desktop.CtlDo(cctx, m.ctlPath(st), st.peer(), desktop.CtlRequest{Op: "status"}, 2*time.Second); err == nil && rep.OK && rep.Status != nil {
		out.Width, out.Height, out.Keymap = rep.Status.Width, rep.Status.Height, rep.Status.Keymap
		out.DBusAddress = rep.Status.DBus
		out.Missing = rep.Status.Missing
	} else {
		out.Missing = m.missingDeps()
	}
	out.Env = map[string]string{}
	for _, kv := range desktop.ShellEnv(filepath.Join(st.RuntimeDr, st.Display), out.DBusAddress) {
		out.Env[kv[0]] = kv[1]
	}
	return out
}

// ---- user and environment ----

func credentialFor(u *user.User) (*syscall.Credential, error) {
	uid, err1 := strconv.Atoi(u.Uid)
	gid, err2 := strconv.Atoi(u.Gid)
	if err1 != nil || err2 != nil {
		return nil, fmt.Errorf("user %q has non-numeric ids", u.Username)
	}
	if uid == os.Geteuid() && gid == os.Getegid() {
		return nil, nil
	}
	if os.Geteuid() != 0 {
		return nil, fmt.Errorf("cannot run as %q: the agent is not root", u.Username)
	}
	cred := &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}
	if ids, err := u.GroupIds(); err == nil {
		for _, s := range ids {
			if g, err := strconv.Atoi(s); err == nil {
				cred.Groups = append(cred.Groups, uint32(g))
			}
		}
	}
	if len(cred.Groups) == 0 {
		cred.Groups = []uint32{uint32(gid)}
	}
	return cred, nil
}

func lookupDesktopUser(name string) (*user.User, error) {
	u, err := user.Lookup(name)
	if err != nil {
		return nil, badf("no user %q on this machine", name)
	}
	if u.Uid == "0" {
		return nil, badf("the desktop never runs as root")
	}
	return u, nil
}

// guestLocale finds the machine's default locale.
func guestLocale() string {
	for _, p := range []string{"/etc/locale.conf", "/etc/default/locale"} {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		for _, l := range strings.Split(string(b), "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(l), "LANG="); ok {
				v = strings.Trim(v, `"'`)
				if v != "" && api.ValidLocale(v) {
					return v
				}
			}
		}
	}
	if v := os.Getenv("LANG"); v != "" && api.ValidLocale(v) {
		return v
	}
	return ""
}

func baseEnv(u *user.User, locale string) []string {
	shell := userShell(u.Username)
	env := []string{
		"HOME=" + u.HomeDir, "USER=" + u.Username, "LOGNAME=" + u.Username, "SHELL=" + shell,
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/usr/local/games:/usr/games",
	}
	if locale != "" {
		env = append(env, "LANG="+locale)
	}
	return env
}

// ---- start ----

func (m *desktopManager) prepareRuntimeDir(u *user.User) (string, error) {
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	if err := os.MkdirAll(m.base, 0o755); err != nil {
		return "", err
	}
	if os.Geteuid() == 0 {
		_ = os.Chmod(m.base, 0o755)
	}
	dir := filepath.Join(m.base, u.Uid)
	st, err := os.Lstat(dir)
	if err == nil && (!st.IsDir() || st.Mode()&os.ModeSymlink != 0) {
		if err := os.Remove(dir); err != nil {
			return "", err
		}
		err = os.ErrNotExist
	}
	if errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	if os.Geteuid() == 0 {
		if err := os.Chown(dir, uid, gid); err != nil {
			return "", err
		}
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", err
	}
	// Stale sockets of an earlier desktop; the names are ours, nothing else is touched.
	for _, n := range []string{"wayland-0", "wayland-0.lock", desktop.SpiceSocket, desktop.CtlSocket, desktop.DBusSocket} {
		_ = os.Remove(filepath.Join(dir, n))
	}
	return dir, nil
}

func (m *desktopManager) openLog() (*os.File, error) {
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		return nil, err
	}
	p := m.path("desktop.log")
	if st, err := os.Stat(p); err == nil && st.Size() > 1<<20 {
		_ = os.Truncate(p, 0)
	}
	return os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
}

func (m *desktopManager) start(ctx context.Context, req api.DesktopRequest) (*api.DesktopStatus, error) {
	return m.startWith(ctx, req, true)
}

// startWith is start; manual says somebody asked for it (and not the agent
// itself, starting an enabled desktop again), which gives it its tries back.
func (m *desktopManager) startWith(ctx context.Context, req api.DesktopRequest, manual bool) (*api.DesktopStatus, error) {
	if err := req.Validate(); err != nil {
		return nil, badf("%v", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	w, h := req.Size()
	km := req.Keymap
	if st := m.currentLocked(); st != nil {
		if km == "" {
			km = st.Keymap // a request that doesn't name one leaves the layout alone
		}
		if st.User != req.User {
			return nil, fmt.Errorf("%w: a desktop already runs for user %s; stop it first", errConflict, st.User)
		}
		// Same user: apply what changed.
		if st.Width != w || st.Height != h {
			if _, err := m.ctl(ctx, st, desktop.CtlRequest{Op: "resize", Width: w, Height: h}); err != nil {
				return nil, err
			}
			st.Width, st.Height = w, h
		}
		if st.Keymap != km {
			if _, err := m.ctl(ctx, st, desktop.CtlRequest{Op: "keymap", Keymap: km}); err != nil {
				if strings.Contains(err.Error(), "unsupported keymap") {
					// the desktop that runs predates the agent: it was started from
					// an older program, which knows us and jp only
					return nil, badf("the desktop that runs was started by an older agent and knows only the layouts us and jp; stop it and open it again to use %s (the screens that are open end)", km)
				}
				return nil, err
			}
			st.Keymap = km
		}
		_ = writeJSONFile(m.path("state.json"), st, 0o600)
		m.rememberKeymap(st.Keymap)
		m.setEnabled(st)
		return m.status(ctx), nil
	}
	if km == "" {
		// Not asked for. The layout the machine's desktop had last (a person chose
		// it, or it was inferred once) comes before any guess; a machine that never
		// had a desktop gets the one of the request's locale, or else the machine's.
		if km = m.lastKeymap(); km == "" {
			loc := req.Locale
			if loc == "" {
				loc = guestLocale()
			}
			km = kblayouts.ForLocale(loc)
		}
	}
	u, err := lookupDesktopUser(req.User)
	if err != nil {
		return nil, err
	}
	cred, err := credentialFor(u)
	if err != nil {
		return nil, badf("%v", err)
	}
	rd, err := m.prepareRuntimeDir(u)
	if err != nil {
		return nil, fmt.Errorf("preparing the runtime directory: %w", err)
	}
	locale := req.Locale
	if locale == "" {
		locale = guestLocale()
	}
	lf, err := m.openLog()
	if err != nil {
		return nil, err
	}
	defer lf.Close()
	_ = os.Remove(m.path("last-error.json"))
	if manual {
		_ = os.Remove(m.path("restarted.json"))
	}
	args := []string{"desktop", "run", "-runtime-dir", rd, "-size", fmt.Sprintf("%dx%d", w, h), "-keymap", km}
	if locale != "" {
		args = append(args, "-locale", locale)
	}
	cmd := m.self(args...)
	cmd.Env = append(append(baseEnv(u, locale), "XDG_RUNTIME_DIR="+rd), m.extraEnv...)
	cmd.Dir = "/"
	if st, err := os.Stat(u.HomeDir); err == nil && st.IsDir() {
		cmd.Dir = u.HomeDir
	}
	cmd.Stdin = nil
	cmd.Stdout, cmd.Stderr = lf, lf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Credential: cred}
	fmt.Fprintf(lf, "%s agent: starting the desktop for %s\n", time.Now().Format(time.RFC3339), u.Username)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting the desktop: %w", err)
	}
	pid := cmd.Process.Pid
	exited := make(chan struct{})
	go func() {
		err := cmd.Wait()
		m.mu.Lock()
		m.exits[pid] = exitText(err)
		m.mu.Unlock()
		close(exited)
	}()
	st := &desktopState{Format: desktopFormat, PID: pid, BootID: bootID(), User: u.Username, UID: mustAtoi(u.Uid), Width: w, Height: h, Keymap: km,
		Locale: locale, RuntimeDr: rd, Display: desktop.DefaultDisp, Started: time.Now().UTC(), ExeSHA256: selfSHA256()}
	if ps, err := readProcStat(pid); err == nil {
		st.PIDStart = ps.StartTime
	}
	m.rememberKeymap(km)
	if err := writeJSONFile(m.path("state.json"), st, 0o600); err != nil {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		return nil, err
	}
	// Ready when the control socket answers.
	deadline := time.Now().Add(20 * time.Second)
	for {
		cctx, cancel := context.WithTimeout(ctx, time.Second)
		rep, err := desktop.CtlDo(cctx, m.ctlPath(st), st.peer(), desktop.CtlRequest{Op: "status"}, time.Second)
		cancel()
		if err == nil && rep.OK {
			break
		}
		select {
		case <-exited:
			m.finishLocked(st)
			if e := m.lastError(); e != "" {
				return nil, fmt.Errorf("the desktop did not start: %s", e)
			}
			return nil, errors.New("the desktop did not start")
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			m.killSession(pid)
			return nil, errors.New("the desktop did not become ready in 20 s")
		}
	}
	m.log.Printf("desktop started for %s (pid %d, %dx%d, %s)", u.Username, pid, w, h, km)
	m.setEnabled(st)
	if manual {
		m.rmu.Lock()
		m.attempts, m.nextTry = nil, time.Time{}
		m.rmu.Unlock()
	}
	return m.status(ctx), nil
}

func mustAtoi(s string) int { n, _ := strconv.Atoi(s); return n }

func exitText(err error) string {
	if err == nil {
		return "exit status 0"
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return "killed by signal " + ws.Signal().String()
		}
		return fmt.Sprintf("exit status %d", ee.ExitCode())
	}
	return err.Error()
}

// currentLocked is current() for callers that hold m.mu.
func (m *desktopManager) currentLocked() *desktopState {
	st := m.loadState()
	if st == nil {
		return nil
	}
	if st.alive() {
		return st
	}
	m.finishLocked(st)
	return nil
}

// finishLocked is finish for callers that hold m.mu: it lets go of it while
// finish takes it, so state may have changed when it returns (finish itself
// checks that the state it was given is still the current one).
func (m *desktopManager) finishLocked(st *desktopState) {
	m.mu.Unlock()
	m.finish(st)
	m.mu.Lock()
}

func (m *desktopManager) ctl(ctx context.Context, st *desktopState, req desktop.CtlRequest) (*desktop.CtlReply, error) {
	return m.ctlWait(ctx, st, req, 0)
}

// ctlWait is ctl for a request that the desktop answers after up to wait.
func (m *desktopManager) ctlWait(ctx context.Context, st *desktopState, req desktop.CtlRequest, wait time.Duration) (*desktop.CtlReply, error) {
	rep, err := desktop.CtlDo(ctx, m.ctlPath(st), st.peer(), req, 15*time.Second+wait)
	if err != nil {
		return nil, fmt.Errorf("talking to the desktop: %w", err)
	}
	if !rep.OK {
		msg := rep.Error
		if msg == "" {
			msg = "refused"
		}
		switch rep.Code {
		case api.CodeNoWindow, api.CodeFixedSize, api.CodeUserBusy, api.CodeNoSession, api.CodeSecureDesktop:
			return nil, errCoded{http.StatusConflict, rep.Code, msg}
		}
		return nil, badf("%s", msg)
	}
	return rep, nil
}

var errNoDesktop = errCoded{http.StatusConflict, api.CodeNoDesktop, "no desktop is running"}

// windows lists the windows on the desktop.
func (m *desktopManager) windows(ctx context.Context) (*api.DesktopWindows, error) {
	st := m.current()
	if st == nil {
		return nil, errNoDesktop
	}
	rep, err := m.ctl(ctx, st, desktop.CtlRequest{Op: "windows"})
	if err != nil {
		return nil, err
	}
	if rep.Windows == nil {
		return nil, errors.New("the desktop sent no window list")
	}
	return rep.Windows, nil
}

// capture takes a picture of the desktop or of one window.
func (m *desktopManager) capture(ctx context.Context, req api.DesktopCaptureRequest) (*api.DesktopCapture, error) {
	if err := req.Validate(); err != nil {
		return nil, badf("%v", err)
	}
	st := m.current()
	if st == nil {
		return nil, errNoDesktop
	}
	rep, err := m.ctl(ctx, st, desktop.CtlRequest{Op: "capture", Window: req.Window, Region: req.Region})
	if err != nil {
		return nil, err
	}
	if rep.Picture == nil {
		return nil, errors.New("the desktop sent no picture")
	}
	return rep.Picture, nil
}

// arrange resizes, moves, maximizes or restores a window; it returns when the
// window has drawn at its new size, or after api.ArrangeWait.
func (m *desktopManager) arrange(ctx context.Context, req api.WindowArrange) (*api.DesktopWindow, error) {
	if err := req.Validate(); err != nil {
		return nil, badf("%v", err)
	}
	st := m.current()
	if st == nil {
		return nil, errNoDesktop
	}
	rep, err := m.ctl(ctx, st, desktop.CtlRequest{Op: "arrange", Arrange: &req})
	if err != nil {
		return nil, err
	}
	if rep.Window == nil {
		return nil, errors.New("the desktop sent no window")
	}
	return rep.Window, nil
}

// clipboard does one action on the desktop's clipboard (see api.ClipboardRequest).
func (m *desktopManager) clipboard(ctx context.Context, req api.ClipboardRequest) (*api.ClipboardReply, error) {
	if err := req.Validate(); err != nil {
		return nil, badf("%v", err)
	}
	st := m.current()
	if st == nil {
		return nil, errNoDesktop
	}
	rep, err := m.ctl(ctx, st, desktop.CtlRequest{Op: "clipboard", Clipboard: &req})
	if err != nil {
		return nil, err
	}
	if rep.Clipboard == nil {
		return nil, errors.New("the desktop sent no clipboard answer")
	}
	return rep.Clipboard, nil
}

// watchWindows lists the windows; with a watch it waits for the list to change.
func (m *desktopManager) watchWindows(ctx context.Context, wt api.WindowsWatch) (*api.DesktopWindows, error) {
	if err := wt.Validate(); err != nil {
		return nil, badf("%v", err)
	}
	if wt == (api.WindowsWatch{}) {
		return m.windows(ctx)
	}
	st := m.current()
	if st == nil {
		return nil, errNoDesktop
	}
	rep, err := m.ctlWait(ctx, st, desktop.CtlRequest{Op: "windows", Watch: &wt}, time.Duration(wt.WaitMS)*time.Millisecond)
	if err != nil {
		return nil, err
	}
	if rep.Windows == nil {
		return nil, errors.New("the desktop sent no window list")
	}
	return rep.Windows, nil
}

// open starts an application and waits for its window.
func (m *desktopManager) open(ctx context.Context, req api.DesktopOpen) (*api.DesktopOpened, error) {
	if err := req.Validate(); err != nil {
		return nil, badf("%v", err)
	}
	st := m.current()
	if st == nil {
		return nil, errNoDesktop
	}
	wait := time.Duration(req.WaitMS) * time.Millisecond
	if wait == 0 {
		wait = api.DefaultOpenWaitMS * time.Millisecond
	}
	rep, err := m.ctlWait(ctx, st, desktop.CtlRequest{Op: "open", Open: &req}, wait+2*time.Second)
	if err != nil {
		return nil, err
	}
	if rep.Opened == nil {
		return nil, errors.New("the desktop sent no answer")
	}
	return rep.Opened, nil
}

// switchWindow raises a window and gives it the keyboard.
func (m *desktopManager) switchWindow(ctx context.Context, req api.WindowSwitch) (*api.DesktopSwitched, error) {
	if err := req.Validate(); err != nil {
		return nil, badf("%v", err)
	}
	st := m.current()
	if st == nil {
		return nil, errNoDesktop
	}
	rep, err := m.ctlWait(ctx, st, desktop.CtlRequest{Op: "switch", Switch: &req}, 5*time.Second)
	if err != nil {
		return nil, err
	}
	if rep.Switched == nil {
		return nil, errors.New("the desktop sent no answer")
	}
	return rep.Switched, nil
}

// closeWindow asks a window to close and waits for what comes of it.
func (m *desktopManager) closeWindow(ctx context.Context, req api.WindowClose) (*api.DesktopClosed, error) {
	if err := req.Validate(); err != nil {
		return nil, badf("%v", err)
	}
	st := m.current()
	if st == nil {
		return nil, errNoDesktop
	}
	wait := time.Duration(req.WaitMS) * time.Millisecond
	if wait == 0 {
		wait = api.DefaultCloseWaitMS * time.Millisecond
	}
	rep, err := m.ctlWait(ctx, st, desktop.CtlRequest{Op: "close", Close: &req}, wait+2*time.Second)
	if err != nil {
		return nil, err
	}
	if rep.Closed == nil {
		return nil, errors.New("the desktop sent no answer")
	}
	return rep.Closed, nil
}

// ---- stop ----

// killSession ends every process of the desktop's session: the process
// itself and anything it left behind.
func (m *desktopManager) killSession(sid int) {
	_ = syscall.Kill(-sid, syscall.SIGKILL)
	ents, _ := os.ReadDir("/proc")
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		i := bytes.LastIndexByte(b, ')')
		if i < 0 {
			continue
		}
		f := strings.Fields(string(b[i+2:]))
		if len(f) > 3 && f[3] == strconv.Itoa(sid) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

func (m *desktopManager) stop(ctx context.Context) error {
	m.disable() // stopping it on purpose: nothing starts it again
	m.mu.Lock()
	st := m.currentLocked()
	if st == nil {
		m.mu.Unlock()
		_ = os.Remove(m.path("last-error.json"))
		return nil
	}
	st.Stopping = true
	_ = writeJSONFile(m.path("state.json"), st, 0o600)
	m.mu.Unlock()
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	_, err := desktop.CtlDo(cctx, m.ctlPath(st), st.peer(), desktop.CtlRequest{Op: "quit"}, 3*time.Second)
	cancel()
	if err != nil {
		_ = syscall.Kill(st.PID, syscall.SIGTERM)
	}
	deadline := time.Now().Add(10 * time.Second)
	for st.alive() && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	if st.alive() {
		m.log.Printf("the desktop did not end in 10 s; killing its session")
	}
	m.killSession(st.PID)
	for i := 0; i < 40 && st.alive(); i++ {
		time.Sleep(50 * time.Millisecond)
	}
	m.finish(st)
	_ = os.Remove(m.path("last-error.json"))
	return nil
}

// ---- apps and launch ----

func (m *desktopManager) lastUser() string {
	b, err := os.ReadFile(m.path("user"))
	if err != nil {
		return ""
	}
	n := strings.TrimSpace(string(b))
	if !api.ValidUserName(n) {
		return ""
	}
	return n
}

func (m *desktopManager) rememberUser(name string) {
	if !api.ValidUserName(name) || name == "root" {
		return
	}
	_ = os.MkdirAll(m.dir, 0o700)
	_ = writeFileAtomic(m.path("user"), []byte(name+"\n"), 0o600)
}

// find answers a search of the applications. With a desktop running it knows
// which applications have windows; without one nothing runs.
func (m *desktopManager) find(ctx context.Context, q api.DesktopAppsQuery) (*api.DesktopApps, error) {
	if err := q.Validate(); err != nil {
		return nil, badf("%v", err)
	}
	if st := m.current(); st != nil {
		rep, err := m.ctl(ctx, st, desktop.CtlRequest{Op: "apps", Find: &q})
		if err != nil {
			return nil, err
		}
		if rep.Found == nil {
			return nil, errors.New("the desktop sent no answer")
		}
		return rep.Found, nil
	}
	if q.Running {
		return &api.DesktopApps{Apps: []api.DesktopApp{}, Searched: true}, nil
	}
	res, err := m.listApps(ctx, "--search", "--query", q.Query, "--limit", strconv.Itoa(q.Limit))
	if err != nil {
		return nil, err
	}
	return res, nil
}

func (m *desktopManager) apps(ctx context.Context) ([]api.DesktopApp, error) {
	if st := m.current(); st != nil {
		rep, err := m.ctl(ctx, st, desktop.CtlRequest{Op: "apps"})
		if err != nil {
			return nil, err
		}
		return rep.Apps, nil
	}
	res, err := m.listApps(ctx)
	if err != nil {
		return nil, err
	}
	return res.Apps, nil
}

// listApps runs `desktop apps` as the desktop's user, for a machine whose
// desktop is not running.
func (m *desktopManager) listApps(ctx context.Context, args ...string) (*api.DesktopApps, error) {
	name := m.lastUser()
	if name == "" {
		return nil, badf("no desktop user is known yet; start the desktop first")
	}
	u, err := lookupDesktopUser(name)
	if err != nil {
		return nil, err
	}
	out, err := m.runApps(ctx, u, append(baseEnv(u, guestLocale()), m.extraEnv...), append([]string{"desktop", "apps"}, args...)...)
	if err != nil {
		return nil, err
	}
	var res api.DesktopApps
	if err := json.Unmarshal(out, &res); err != nil {
		return nil, fmt.Errorf("listing applications: %w", err)
	}
	return &res, nil
}

// runApps runs this program as u with env and args (`desktop apps ...`) and
// returns what it printed.
func (m *desktopManager) runApps(ctx context.Context, u *user.User, env []string, args ...string) ([]byte, error) {
	cred, err := credentialFor(u)
	if err != nil {
		return nil, badf("%v", err)
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := m.self(args...)
	cmd.Env = env
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Credential: cred}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &deskBuf{b: &out, max: 4 << 20}, &deskBuf{b: &errb, max: 4096}
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			return nil, fmt.Errorf("listing applications: %v: %s", err, strings.TrimSpace(errb.String()))
		}
	case <-cctx.Done():
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done //nolint:errcheck // waits for the goroutine; its error is of no use here
		return nil, errors.New("listing applications timed out")
	}
	return out.Bytes(), nil
}

type deskBuf struct {
	b   *bytes.Buffer
	max int
}

func (l *deskBuf) Write(p []byte) (int, error) {
	if room := l.max - l.b.Len(); room > 0 {
		l.b.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (m *desktopManager) launch(ctx context.Context, l api.DesktopLaunch) error {
	if err := l.Validate(); err != nil {
		return badf("%v", err)
	}
	st := m.current()
	if st == nil {
		return fmt.Errorf("%w: no desktop is running", errConflict)
	}
	_, err := m.ctl(ctx, st, desktop.CtlRequest{Op: "launch", App: l.App, Command: l.Command})
	return err
}

// watch notices a desktop that died, so that its failure is recorded even if
// nobody asks, and keeps its log from growing without bound.
func (m *desktopManager) watch(ctx context.Context) {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		m.current()
		m.reconcile(ctx)
		m.syncEnabled(ctx)
		if st, err := os.Stat(m.path("desktop.log")); err == nil && st.Size() > 4<<20 {
			_ = os.Truncate(m.path("desktop.log"), 0)
		}
	}
}

// ---- HTTP ----

func (s *Server) hDesktopGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.desk.status(r.Context()))
}

func (s *Server) hDesktopStart(w http.ResponseWriter, r *http.Request) {
	var req api.DesktopRequest
	if err := readBody(w, r, &req); err != nil {
		fail(w, err)
		return
	}
	st, err := s.desk.start(r.Context(), req)
	if err != nil {
		fail(w, err)
		return
	}
	s.desk.rememberUser(req.User)
	writeJSON(w, 200, st)
}

func (s *Server) hDesktopStop(w http.ResponseWriter, r *http.Request) {
	if err := s.desk.stop(r.Context()); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, s.desk.status(r.Context()))
}

func (s *Server) hDesktopApps(w http.ResponseWriter, r *http.Request) {
	if q, ok, err := api.ParseAppsQuery(r.URL.Query()); err != nil {
		fail(w, badf("%v", err))
		return
	} else if ok {
		find := s.desk.find
		if q.Target == api.TargetConsole {
			find = s.desk.consoleApps
		}
		res, err := find(r.Context(), q)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, res)
		return
	}
	apps, err := s.desk.apps(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	if apps == nil {
		apps = []api.DesktopApp{}
	}
	writeJSON(w, 200, api.DesktopApps{Apps: apps})
}

func (s *Server) hDesktopWindows(w http.ResponseWriter, r *http.Request) {
	wt, err := api.ParseWindowsWatch(r.URL.Query())
	if err != nil {
		fail(w, badf("%v", err))
		return
	}
	res, err := s.desk.watchWindows(r.Context(), wt)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) hDesktopCapture(w http.ResponseWriter, r *http.Request) {
	var req api.DesktopCaptureRequest
	if err := readBody(w, r, &req); err != nil {
		fail(w, err)
		return
	}
	res, err := s.desk.capture(r.Context(), req)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) hDesktopClipboard(w http.ResponseWriter, r *http.Request) {
	var req api.ClipboardRequest
	if err := readBody(w, r, &req); err != nil {
		fail(w, err)
		return
	}
	res, err := s.desk.clipboard(r.Context(), req)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) hDesktopArrange(w http.ResponseWriter, r *http.Request) {
	var req api.WindowArrange
	if err := readBody(w, r, &req); err != nil {
		fail(w, err)
		return
	}
	res, err := s.desk.arrange(r.Context(), req)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) hDesktopLaunch(w http.ResponseWriter, r *http.Request) {
	var l api.DesktopLaunch
	if err := readBody(w, r, &l); err != nil {
		fail(w, err)
		return
	}
	if err := s.desk.launch(r.Context(), l); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) hDesktopOpen(w http.ResponseWriter, r *http.Request) {
	var req api.DesktopOpen
	if err := readBody(w, r, &req); err != nil {
		fail(w, err)
		return
	}
	open := s.desk.open
	if req.Target == api.TargetConsole {
		open = s.desk.consoleOpen
	}
	res, err := open(r.Context(), req)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) hDesktopSwitch(w http.ResponseWriter, r *http.Request) {
	var req api.WindowSwitch
	if err := readBody(w, r, &req); err != nil {
		fail(w, err)
		return
	}
	res, err := s.desk.switchWindow(r.Context(), req)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) hDesktopClose(w http.ResponseWriter, r *http.Request) {
	var req api.WindowClose
	if err := readBody(w, r, &req); err != nil {
		fail(w, err)
		return
	}
	res, err := s.desk.closeWindow(r.Context(), req)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, res)
}
