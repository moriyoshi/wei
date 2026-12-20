//go:build !windows

package guest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/desktop"
)

// The desktop is "enabled" from its first start until it is stopped on purpose.
// While it is, the agent keeps it running (boot, crashes, a few tries) and the
// files that give shells the variables exist. All of it is kept in the guest:
// a machine that restarts finds it the way it was.

const enabledFormat = 1

type enabledState struct {
	Format int    `json:"format"`
	User   string `json:"user"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	Keymap string `json:"keymap"`
	Locale string `json:"locale,omitempty"`
}

func (m *desktopManager) loadEnabled() *enabledState {
	var e enabledState
	if readJSONFile(m.path("enabled.json"), &e) != nil || e.Format != enabledFormat || !api.ValidUserName(e.User) || e.User == "root" {
		return nil
	}
	return &e
}

// setEnabled records the desktop as wanted, with the settings to start it
// with again, and writes the files for shells.
func (m *desktopManager) setEnabled(st *desktopState) {
	e := &enabledState{Format: enabledFormat, User: st.User, Width: st.Width, Height: st.Height, Keymap: st.Keymap, Locale: st.Locale}
	if old := m.loadEnabled(); old == nil || *old != *e {
		_ = os.MkdirAll(m.dir, 0o700)
		if err := writeJSONFile(m.path("enabled.json"), e, 0o600); err != nil {
			m.log.Printf("recording that the desktop is enabled: %v", err)
		}
	}
	m.writeShellFiles(st.UID, st.RuntimeDr, st.Display)
}

// disable ends "enabled": nothing restarts the desktop and the shell files go.
func (m *desktopManager) disable() {
	_ = os.Remove(m.path("enabled.json"))
	_ = os.Remove(m.path("restarted.json"))
	m.removeShellFiles()
	m.rmu.Lock()
	m.attempts, m.nextTry = nil, time.Time{}
	m.rmu.Unlock()
}

// ---- files for login shells ----

const shellMarker = "wei-agent: written while this machine's desktop is enabled"

// legacyShellMarker and the file names are those of before the product was called wei.
const legacyShellMarker = "incus-provision-agent: written while this machine's desktop is enabled"

func (m *desktopManager) legacyShellFiles() []string {
	return []string{filepath.Join(m.etc, "profile.d", "incus-provision-desktop.sh"), filepath.Join(m.etc, "fish", "conf.d", "incus-provision-desktop.fish")}
}

// removeLegacyShellFiles deletes the old name's files when they are ours; the new ones are written by the caller.
func (m *desktopManager) removeLegacyShellFiles() {
	for _, p := range m.legacyShellFiles() {
		if b, err := os.ReadFile(p); err == nil && bytes.Contains(b[:min(len(b), 512)], []byte(legacyShellMarker)) {
			_ = os.Remove(p)
		}
	}
}

func (m *desktopManager) profileFile() string {
	return filepath.Join(m.etc, "profile.d", "wei-desktop.sh")
}
func (m *desktopManager) fishFile() string {
	return filepath.Join(m.etc, "fish", "conf.d", "wei-desktop.fish")
}

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// profileScript is the POSIX sh that gives a login shell the variables. It
// acts only for the desktop's user, when the socket is there and the shell has
// no display yet (ssh -X, a real desktop). Every value is fixed here, except
// whether the bus socket exists, which is looked at when the shell starts.
func profileScript(uid int, rd, display string) string {
	sock := filepath.Join(rd, display)
	bus := filepath.Join(rd, desktop.DBusSocket)
	var b strings.Builder
	fmt.Fprintf(&b, "# %s.\n# It is removed when the desktop is stopped, and written again when it starts. Do not edit it.\n", shellMarker)
	fmt.Fprintf(&b, "if [ -z \"${WAYLAND_DISPLAY-}\" ] && [ -z \"${DISPLAY-}\" ] && [ \"$(id -u 2>/dev/null)\" = %s ] && [ -S %s ]; then\n", shQuote(strconv.Itoa(uid)), shQuote(sock))
	for _, kv := range desktop.ShellEnv(sock, "") {
		fmt.Fprintf(&b, "\texport %s=%s\n", kv[0], shQuote(kv[1]))
	}
	fmt.Fprintf(&b, "\t[ -n \"${XDG_RUNTIME_DIR-}\" ] || export XDG_RUNTIME_DIR=%s\n", shQuote(rd))
	fmt.Fprintf(&b, "\tif [ -S %s ]; then export DBUS_SESSION_BUS_ADDRESS=%s; fi\n", shQuote(bus), shQuote("unix:path="+bus))
	b.WriteString("fi\n")
	return b.String()
}

func fishScript(uid int, rd, display string) string {
	sock := filepath.Join(rd, display)
	bus := filepath.Join(rd, desktop.DBusSocket)
	q := func(s string) string { return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'" }
	var b strings.Builder
	fmt.Fprintf(&b, "# %s.\n# It is removed when the desktop is stopped, and written again when it starts. Do not edit it.\n", shellMarker)
	fmt.Fprintf(&b, "if test -z \"$WAYLAND_DISPLAY\"; and test -z \"$DISPLAY\"; and test (id -u 2>/dev/null) = %d; and test -S %s\n", uid, q(sock))
	for _, kv := range desktop.ShellEnv(sock, "") {
		fmt.Fprintf(&b, "\tset -gx %s %s\n", kv[0], q(kv[1]))
	}
	fmt.Fprintf(&b, "\ttest -n \"$XDG_RUNTIME_DIR\"; or set -gx XDG_RUNTIME_DIR %s\n", q(rd))
	fmt.Fprintf(&b, "\tif test -S %s\n\t\tset -gx DBUS_SESSION_BUS_ADDRESS %s\n\tend\n", q(bus), q("unix:path="+bus))
	b.WriteString("end\n")
	return b.String()
}

// ours reports whether path is a file this agent wrote.
func ours(path string) (exists, mine bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return false, false
	}
	return true, bytes.Contains(b[:min(len(b), 512)], []byte(shellMarker))
}

func (m *desktopManager) addNote(n string) {
	m.noteMu.Lock()
	defer m.noteMu.Unlock()
	for _, o := range m.notes {
		if o == n {
			return
		}
	}
	m.notes = append(m.notes, n)
}

// writeFor writes one of our files, but never over one that is not ours.
func (m *desktopManager) writeFor(path, content string) {
	if b, err := os.ReadFile(path); err == nil && string(b) == content {
		return
	}
	if exists, mine := ours(path); exists && !mine {
		m.addNote(path + " exists and is not ours, so it was left alone: shells will not get the desktop's variables from it")
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		m.addNote("could not write " + path + ": " + err.Error())
		return
	}
	if err := writeFileAtomic(path, []byte(content), 0o644); err != nil {
		m.addNote("could not write " + path + ": " + err.Error())
	}
}

func (m *desktopManager) writeShellFiles(uid int, rd, display string) {
	m.removeLegacyShellFiles()
	m.writeFor(m.profileFile(), profileScript(uid, rd, display))
	if st, err := os.Stat(filepath.Join(m.etc, "fish")); err == nil && st.IsDir() {
		m.writeFor(m.fishFile(), fishScript(uid, rd, display))
	}
}

func (m *desktopManager) removeShellFiles() {
	m.removeLegacyShellFiles()
	for _, p := range []string{m.profileFile(), m.fishFile()} {
		if exists, mine := ours(p); exists && mine {
			_ = os.Remove(p)
		}
	}
}

func (m *desktopManager) profileInPlace() string {
	if _, mine := ours(m.profileFile()); mine {
		return m.profileFile()
	}
	return ""
}

// ---- keeping it running ----

// restart policy: how long to wait before the next try, and how many tries
// within the window before giving up (until somebody starts it again).
type restartPolicy struct {
	delays []time.Duration
	max    int
	window time.Duration
}

var defaultRestarts = restartPolicy{delays: []time.Duration{0, 2 * time.Second, 10 * time.Second, 30 * time.Second, time.Minute}, max: 5, window: 10 * time.Minute}

// reconcile starts the desktop when it is enabled and not running: at boot,
// and after a crash, within the restart policy. The watcher calls it.
func (m *desktopManager) reconcile(ctx context.Context) {
	e := m.loadEnabled()
	if e == nil || m.current() != nil {
		return
	}
	m.rmu.Lock()
	now := time.Now()
	for len(m.attempts) > 0 && now.Sub(m.attempts[0]) > m.policy.window {
		m.attempts = m.attempts[1:]
	}
	if len(m.attempts) >= m.policy.max {
		m.rmu.Unlock()
		if !strings.Contains(m.lastError(), "gave up") {
			m.recordFailure(m.lastError() + fmt.Sprintf("\nThe agent gave up restarting the desktop after %d tries; start it again to retry.", m.policy.max))
		}
		return
	}
	if now.Before(m.nextTry) {
		m.rmu.Unlock()
		return
	}
	n := len(m.attempts)
	m.attempts = append(m.attempts, now)
	m.nextTry = now.Add(m.policy.delays[min(n, len(m.policy.delays)-1)])
	m.rmu.Unlock()

	prev := m.lastError()
	m.log.Printf("starting the desktop for %s again (try %d)", e.User, n+1)
	sctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	_, err := m.startWith(sctx, api.DesktopRequest{User: e.User, Width: e.Width, Height: e.Height, Keymap: e.Keymap, Locale: e.Locale}, false)
	if err == nil {
		if prev != "" {
			// the reason is not lost because the restart worked
			first, _, _ := strings.Cut(prev, "\n")
			_ = writeJSONFile(m.path("restarted.json"), desktopFailure{At: time.Now().UTC(), Error: first}, 0o600)
		}
	} else {
		m.log.Printf("starting the desktop again: %v", err)
		if m.lastError() == "" || !strings.Contains(m.lastError(), err.Error()) {
			m.recordFailure(fmt.Sprintf("starting the desktop again failed: %v", err))
		}
	}
}

func (m *desktopManager) recordFailure(msg string) {
	_ = os.MkdirAll(m.dir, 0o700)
	_ = writeJSONFile(m.path("last-error.json"), desktopFailure{At: time.Now().UTC(), Error: msg}, 0o600)
}

// syncEnabled keeps the recorded size and keymap those of the running
// desktop, which a viewer can resize, and the shell files in place.
func (m *desktopManager) syncEnabled(ctx context.Context) {
	e := m.loadEnabled()
	if e == nil {
		return
	}
	st := m.current()
	if st == nil {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	rep, err := desktop.CtlDo(cctx, m.ctlPath(st), st.peer(), desktop.CtlRequest{Op: "status"}, 2*time.Second)
	if err == nil && rep.OK && rep.Status != nil {
		st.Width, st.Height, st.Keymap = rep.Status.Width, rep.Status.Height, rep.Status.Keymap
	}
	m.setEnabled(st)
}

// ---- what is missing, and installing it ----

var searchPath = []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"}

// findExec looks for a program in the places the desktop's programs look.
func findExec(name string) bool {
	for _, d := range searchPath {
		if st, err := os.Stat(filepath.Join(d, name)); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return true
		}
	}
	return false
}

func (m *desktopManager) missingDeps() []string {
	if !m.hasExec("dbus-daemon") {
		return []string{api.DesktopDepDBus}
	}
	return nil
}

type pkgManager struct {
	name string
	// install returns the commands to try, in order, to install a package set
	candidates [][]string
	prepare    []string // run first; its failure is not fatal
}

// packageManagers lists the managers by what is looked for first. The
// candidates for D-Bus are tried in order: the names changed over the years.
func packageManagers() []pkgManager {
	return []pkgManager{
		{name: "apt", prepare: []string{"apt-get", "update"}, candidates: [][]string{
			{"apt-get", "install", "-y", "--no-install-recommends", "dbus-daemon"}, {"apt-get", "install", "-y", "--no-install-recommends", "dbus"}}},
		{name: "dnf", candidates: [][]string{{"dnf", "install", "-y", "dbus-daemon"}, {"dnf", "install", "-y", "dbus"}}},
		{name: "yum", candidates: [][]string{{"yum", "install", "-y", "dbus-daemon"}, {"yum", "install", "-y", "dbus"}}},
		{name: "apk", prepare: []string{"apk", "update"}, candidates: [][]string{{"apk", "add", "dbus"}}},
		{name: "pacman", prepare: []string{"pacman", "-Sy", "--noconfirm"}, candidates: [][]string{{"pacman", "-S", "--noconfirm", "--needed", "dbus"}}},
		{name: "zypper", candidates: [][]string{{"zypper", "--non-interactive", "install", "dbus-1-daemon"}, {"zypper", "--non-interactive", "install", "dbus-1"}}},
	}
}

// tailBuf keeps the end of what is written to it.
type tailBuf struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (t *tailBuf) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = t.buf[len(t.buf)-t.max:]
	}
	return len(p), nil
}

func (t *tailBuf) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.ToValidUTF8(string(t.buf), "?")
}

func (m *desktopManager) runPkg(ctx context.Context, out *tailBuf, argv []string) error {
	path, err := lookPathIn(argv[0])
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "$ %s\n", strings.Join(argv, " "))
	cmd := exec.CommandContext(ctx, path, argv[1:]...)
	cmd.Env = []string{"PATH=" + strings.Join(searchPath, ":"), "HOME=/root", "LANG=C.UTF-8", "DEBIAN_FRONTEND=noninteractive", "NEEDRESTART_MODE=a"}
	cmd.Stdout, cmd.Stderr = out, out
	cmd.WaitDelay = 5 * time.Second
	return cmd.Run()
}

func lookPathIn(name string) (string, error) {
	for _, d := range searchPath {
		p := filepath.Join(d, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", fmt.Errorf("%s: not found", name)
}

// installDeps installs what is missing, because somebody asked to. It runs the
// machine's package manager as root, for at most api.DesktopInstallTime.
func (m *desktopManager) installDeps(ctx context.Context) (*api.DesktopInstall, error) {
	if !m.installMu.TryLock() {
		return nil, fmt.Errorf("%w: an installation is already running", errConflict)
	}
	defer m.installMu.Unlock()
	if len(m.missingDeps()) == 0 {
		return &api.DesktopInstall{Output: "nothing is missing"}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, api.DesktopInstallTime)
	defer cancel()
	var pm *pkgManager
	for _, c := range m.managers() {
		if _, err := lookPathIn(c.candidates[0][0]); err == nil {
			c := c
			pm = &c
			break
		}
	}
	if pm == nil {
		return nil, errors.New("no known package manager (apt, dnf, yum, apk, pacman, zypper) found: install D-Bus by hand")
	}
	out := &tailBuf{max: 8192}
	m.log.Printf("installing D-Bus with %s", pm.name)
	if len(pm.prepare) > 0 {
		if err := m.runPkg(ctx, out, pm.prepare); err != nil {
			fmt.Fprintf(out, "(%v; going on)\n", err)
		}
	}
	var lastErr error
	for _, argv := range pm.candidates {
		if lastErr = m.runPkg(ctx, out, argv); lastErr == nil && m.hasExec("dbus-daemon") {
			break
		} else if lastErr == nil {
			lastErr = errors.New("dbus-daemon is still not there")
		}
		if ctx.Err() != nil {
			break
		}
	}
	if lastErr != nil || !m.hasExec("dbus-daemon") {
		if ctx.Err() != nil {
			lastErr = fmt.Errorf("stopped after %s: %w", api.DesktopInstallTime, ctx.Err())
		}
		return nil, fmt.Errorf("installing D-Bus with %s failed: %v\n%s", pm.name, lastErr, tailOf(out.String(), 3000))
	}
	res := &api.DesktopInstall{Installed: []string{api.DesktopDepDBus}, Manager: pm.name, Output: tailOf(out.String(), 4000)}
	// the bus starts now, in the desktop that is running
	if st := m.current(); st != nil {
		if _, err := m.ctl(ctx, st, desktop.CtlRequest{Op: "dbus"}); err != nil {
			return res, fmt.Errorf("D-Bus is installed, but the desktop could not start its bus: %w", err)
		}
	}
	return res, nil
}

func tailOf(s string, n int) string {
	if len(s) > n {
		s = s[len(s)-n:]
	}
	return strings.ToValidUTF8(s, "?")
}

func (m *desktopManager) hasExec(name string) bool {
	if m.findExec != nil {
		return m.findExec(name)
	}
	return findExec(name)
}

func (m *desktopManager) managers() []pkgManager {
	if m.pkgManagers != nil {
		return m.pkgManagers
	}
	return packageManagers()
}

func (s *Server) hDesktopInstallDeps(w http.ResponseWriter, r *http.Request) {
	res, err := s.desk.installDeps(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, res)
}
