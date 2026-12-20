//go:build !windows

package guest

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// enabledManager is deskManager with a private /etc and quick restarts.
func enabledManager(t *testing.T) (*desktopManager, string) {
	m, base := deskManager(t, "")
	m.policy = restartPolicy{delays: []time.Duration{0}, max: 3, window: time.Minute}
	return m, base
}

// runProfile runs the profile script the way a login shell does and prints the variables.
func runProfile(t *testing.T, script string, env ...string) map[string]string {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", ". "+script+"; env")
	cmd.Env = append([]string{"PATH=/usr/bin:/bin"}, env...)
	b, err := cmd.Output()
	if err != nil {
		t.Fatalf("%v", err)
	}
	out := map[string]string{}
	for _, l := range strings.Split(string(b), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			out[k] = v
		}
	}
	return out
}

func TestEnabledFromFirstStartUntilStop(t *testing.T) {
	name := me(t)
	m, _ := enabledManager(t)
	ctx := context.Background()
	if s := m.status(ctx); s.Enabled || s.ProfileScript != "" {
		t.Fatalf("%+v", s)
	}
	st, err := m.start(ctx, api.DesktopRequest{User: name, Width: 800, Height: 600, Keymap: "fr(bepo)", Locale: "ja_JP.UTF-8"})
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(st.RuntimeDir, "wayland-0")
	if !st.Enabled || st.ProfileScript != m.profileFile() || st.Env["WAYLAND_DISPLAY"] != sock || st.Env["GDK_BACKEND"] != "wayland" {
		t.Fatalf("%+v", st)
	}
	if _, ok := st.Env["XDG_RUNTIME_DIR"]; ok {
		t.Fatal("the variables must not replace XDG_RUNTIME_DIR")
	}
	if e := m.loadEnabled(); e == nil || e.User != name || e.Width != 800 || e.Keymap != "fr(bepo)" || e.Locale != "ja_JP.UTF-8" {
		t.Fatalf("%+v", e)
	}
	if fi, err := os.Stat(m.profileFile()); err != nil || fi.Mode().Perm() != 0o644 {
		t.Fatalf("%v %v", err, fi)
	}

	// a login shell of the desktop's user gets the variables, with the bus if there is one
	env := runProfile(t, m.profileFile(), "HOME=/tmp")
	if env["WAYLAND_DISPLAY"] != sock || env["GDK_BACKEND"] != "wayland" || env["XDG_RUNTIME_DIR"] != st.RuntimeDir {
		t.Fatalf("%v", env)
	}
	if st.DBusAddress != "" && env["DBUS_SESSION_BUS_ADDRESS"] != st.DBusAddress {
		t.Fatalf("bus %q in the shell, %q in the status", env["DBUS_SESSION_BUS_ADDRESS"], st.DBusAddress)
	}
	// but it does not replace what the system made, nor act where there already is a display
	env = runProfile(t, m.profileFile(), "XDG_RUNTIME_DIR=/run/user/1000")
	if env["XDG_RUNTIME_DIR"] != "/run/user/1000" || env["WAYLAND_DISPLAY"] != sock {
		t.Fatalf("%v", env)
	}
	for _, e := range []string{"DISPLAY=:0", "WAYLAND_DISPLAY=wayland-9"} {
		env = runProfile(t, m.profileFile(), e)
		if _, ok := env["GDK_BACKEND"]; ok || strings.HasPrefix(e, "WAYLAND") && env["WAYLAND_DISPLAY"] != "wayland-9" {
			t.Fatalf("with %s: %v", e, env)
		}
	}
	// and not for another user
	other := filepath.Join(t.TempDir(), "p.sh")
	os.WriteFile(other, []byte(profileScript(os.Getuid()+1, st.RuntimeDir, "wayland-0")), 0o644)
	if env := runProfile(t, other); env["GDK_BACKEND"] != "" {
		t.Fatalf("another user's shell got %v", env)
	}
	// or when the socket is not there
	os.WriteFile(other, []byte(profileScript(os.Getuid(), st.RuntimeDir, "nowhere")), 0o644)
	if env := runProfile(t, other); env["GDK_BACKEND"] != "" {
		t.Fatalf("without a socket the shell got %v", env)
	}

	// a stop on purpose ends it all
	if err := m.stop(ctx); err != nil {
		t.Fatal(err)
	}
	if s := m.status(ctx); s.Enabled || s.Running || s.ProfileScript != "" {
		t.Fatalf("%+v", s)
	}
	if _, err := os.Stat(m.profileFile()); err == nil {
		t.Fatal("the profile script is still there after the stop")
	}
	if m.loadEnabled() != nil {
		t.Fatal("still enabled")
	}
	m.reconcile(ctx)
	if m.status(ctx).Running {
		t.Fatal("a stopped desktop was started again")
	}
}

func TestShellFilesAreNeverWrittenOverForeignFiles(t *testing.T) {
	name := me(t)
	m, _ := enabledManager(t)
	ctx := context.Background()
	os.MkdirAll(filepath.Dir(m.profileFile()), 0o755)
	os.MkdirAll(filepath.Dir(m.fishFile()), 0o755)
	os.WriteFile(m.profileFile(), []byte("# somebody else's\n"), 0o644)
	os.WriteFile(m.fishFile(), []byte("# also somebody else's\n"), 0o644)
	st, err := m.start(ctx, api.DesktopRequest{User: name})
	if err != nil {
		t.Fatal(err)
	}
	if st.ProfileScript != "" || len(st.Notes) < 1 || !strings.Contains(st.Notes[0], "not ours") {
		t.Fatalf("%+v", st)
	}
	if err := m.stop(ctx); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{m.profileFile(), m.fishFile()} {
		if b, _ := os.ReadFile(p); !strings.Contains(string(b), "somebody else") {
			t.Fatalf("%s was changed or removed: %q", p, b)
		}
	}
}

func TestFishFileOnlyWhereFishIs(t *testing.T) {
	name := me(t)
	m, _ := enabledManager(t)
	ctx := context.Background()
	if _, err := m.start(ctx, api.DesktopRequest{User: name}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(m.fishFile()); err == nil {
		t.Fatal("a fish file without fish")
	}
	m.stop(ctx)
	os.MkdirAll(filepath.Join(m.etc, "fish"), 0o755)
	if _, err := m.start(ctx, api.DesktopRequest{User: name}); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(m.fishFile()); err != nil || !strings.Contains(string(b), "set -gx WAYLAND_DISPLAY") {
		t.Fatalf("%v %s", err, b)
	}
	m.stop(ctx)
	if _, err := os.Stat(m.fishFile()); err == nil {
		t.Fatal("the fish file is still there after the stop")
	}
}

// A crash keeps the desktop enabled and it is started again, a few times; then
// the agent says why it gave up.
func TestEnabledDesktopComesBackAfterACrash(t *testing.T) {
	name := me(t)
	m, _ := enabledManager(t)
	ctx := context.Background()
	if _, err := m.start(ctx, api.DesktopRequest{User: name, Width: 800, Height: 600, Keymap: "de(nodeadkeys)"}); err != nil {
		t.Fatal(err)
	}
	first := m.loadState().PID
	syscall.Kill(first, syscall.SIGKILL)
	waitFor(t, "the desktop to be started again", 20*time.Second, func() bool {
		m.reconcile(ctx)
		st := m.loadState()
		return st != nil && st.PID != first && st.alive()
	})
	s := m.status(ctx)
	if !s.Running || !s.Enabled || s.Width != 800 || s.Keymap != "de(nodeadkeys)" || s.Error != "" {
		t.Fatalf("after the restart: %+v", s)
	}
	if len(s.Notes) != 1 || !strings.Contains(s.Notes[0], "ended") || !strings.Contains(s.Notes[0], "started again") {
		t.Fatalf("the restart leaves no word of the crash: %v", s.Notes)
	}
	// it keeps crashing: three tries (one was used), then it gives up and says so
	for i := 0; i < 6; i++ {
		if st := m.loadState(); st != nil {
			syscall.Kill(st.PID, syscall.SIGKILL)
		}
		time.Sleep(300 * time.Millisecond)
		m.reconcile(ctx)
	}
	for i := 0; i < 3; i++ {
		m.current()
		m.reconcile(ctx)
	}
	s = m.status(ctx)
	if s.Running || !s.Enabled || !strings.Contains(s.Error, "gave up") || !strings.Contains(s.Error, "ended unexpectedly") {
		t.Fatalf("%+v", s)
	}
	// starting it by hand gives the tries back
	if _, err := m.start(ctx, api.DesktopRequest{User: name}); err != nil {
		t.Fatal(err)
	}
	if s := m.status(ctx); !s.Running || s.Error != "" {
		t.Fatalf("%+v", s)
	}
}

func waitFor(t *testing.T, what string, d time.Duration, f func() bool) {
	t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if f() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// After a machine restart: state files of the old boot are there, the desktop
// is not, and its pid belongs to somebody else.
func TestRestartedMachineBringsTheDesktopBackAndKillsNoStranger(t *testing.T) {
	t.Run("another boot id", func(t *testing.T) { restartedMachine(t, false) })
	// a container restarts with the host's boot id, and an empty /run
	t.Run("empty run directory", func(t *testing.T) { restartedMachine(t, true) })
}

func restartedMachine(t *testing.T, containerRestart bool) {
	name := me(t)
	m, base := enabledManager(t)
	ctx := context.Background()
	if _, err := m.start(ctx, api.DesktopRequest{User: name, Width: 800, Height: 600}); err != nil {
		t.Fatal(err)
	}
	old := m.loadState()
	// the machine restarts: the desktop and everything in /run are gone
	syscall.Kill(old.PID, syscall.SIGKILL)
	waitFor(t, "the old desktop to end", 5*time.Second, func() bool { return !old.alive() })
	// a real restart takes the session bus and the programs with it; here they
	// outlive the desktop (the agent does not look for them after a restart, as
	// the pid may belong to anybody): end them, or they stay for good
	for _, p := range busPIDs(old.RuntimeDr) {
		syscall.Kill(p, syscall.SIGKILL)
	}
	waitFor(t, "the old session bus to end", 5*time.Second, func() bool { return len(busPIDs(old.RuntimeDr)) == 0 })
	// a stranger now has the old desktop's pid: here, a session leader of its own
	stranger := exec.Command("sleep", "60")
	stranger.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := stranger.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { stranger.Process.Kill(); stranger.Wait() }()
	old.PID = stranger.Process.Pid // PIDStart stays that of the old desktop: the stranger started later
	if containerRestart {
		old.Started = time.Now().Add(-time.Minute)
		os.Remove(filepath.Join(old.RuntimeDr, "desktop.lock"))
	} else {
		old.PIDStart = 0
		old.BootID = "another-boot"
	}
	writeJSONFile(m.path("state.json"), old, 0o600)

	// a new agent over the same state, as after the restart
	m2 := newDesktopManager(filepath.Dir(m.dir), m.base, selfCmd, testLogger{t})
	m2.etc, m2.policy, m2.extraEnv = m.etc, m.policy, m.extraEnv
	defer m2.stop(ctx)
	_ = base
	m2.reconcile(ctx)
	if !alive(stranger.Process.Pid) {
		t.Fatal("the process that has the old pid was killed")
	}
	s := m2.status(ctx)
	if !s.Running || !s.Enabled || s.Width != 800 || s.Error != "" {
		t.Fatalf("after the restart: %+v", s)
	}
	if m2.loadState().PID == stranger.Process.Pid {
		t.Fatal("the desktop has the stranger's pid")
	}
}

func fakeFind(have *sync.Map) func(string) bool {
	return func(n string) bool { _, ok := have.Load(n); return ok }
}

func TestInstallDepsOnlyWhenAskedAndSaysWhatHappened(t *testing.T) {
	m, base := enabledManager(t)
	ctx := context.Background()
	m.findExec = func(string) bool { _, err := os.Stat(filepath.Join(base, "dbus")); return err == nil }
	if s := m.status(ctx); len(s.Missing) != 1 || s.Missing[0] != api.DesktopDepDBus {
		t.Fatalf("%+v", s)
	}
	// nothing installs by itself: reading the status, or the watcher, run no package manager
	marker := filepath.Join(base, "ran")
	m.pkgManagers = []pkgManager{{name: "apt", candidates: [][]string{
		{"sh", "-c", "echo first >> " + marker + "; echo 'E: Unable to locate package dbus-daemon' >&2; exit 100"},
		{"sh", "-c", "echo second >> " + marker + "; echo installing; touch " + base + "/dbus"},
	}}}
	m.status(ctx)
	m.reconcile(ctx)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a package manager ran without being asked")
	}
	// the package is not installed by the command: an error that carries the output
	_, err := m.installDeps(ctx)
	if err != nil {
		t.Fatalf("the second candidate installs it: %v", err)
	}
	if b, _ := os.ReadFile(marker); string(b) != "first\nsecond\n" {
		t.Fatalf("candidates tried: %q", b)
	}
}

func TestInstallDepsFailureCarriesTheOutput(t *testing.T) {
	m, _ := enabledManager(t)
	var have sync.Map
	m.findExec = fakeFind(&have)
	m.pkgManagers = []pkgManager{{name: "apk", candidates: [][]string{{"sh", "-c", "echo 'ERROR: unable to select packages: dbus' >&2; exit 1"}}}}
	_, err := m.installDeps(context.Background())
	if err == nil || !strings.Contains(err.Error(), "unable to select packages") || !strings.Contains(err.Error(), "apk") {
		t.Fatalf("%v", err)
	}
	// success that leaves no dbus-daemon is a failure too
	m.pkgManagers = []pkgManager{{name: "apk", candidates: [][]string{{"true"}}}}
	if _, err := m.installDeps(context.Background()); err == nil || !strings.Contains(err.Error(), "still not there") {
		t.Fatalf("%v", err)
	}
	// nothing missing: nothing to do
	have.Store("dbus-daemon", true)
	res, err := m.installDeps(context.Background())
	if err != nil || len(res.Installed) != 0 || res.Output != "nothing is missing" {
		t.Fatalf("%v %+v", err, res)
	}
}

func TestInstallDepsRunsOneAtATime(t *testing.T) {
	m, base := enabledManager(t)
	m.findExec = func(n string) bool { _, err := os.Stat(filepath.Join(base, "dbus")); return err == nil }
	m.pkgManagers = []pkgManager{{name: "apt", candidates: [][]string{{"sh", "-c", "sleep 1; touch " + base + "/dbus"}}}}
	done := make(chan error, 1)
	go func() { _, err := m.installDeps(context.Background()); done <- err }()
	time.Sleep(300 * time.Millisecond)
	if _, err := m.installDeps(context.Background()); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("a second installation: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestInstallDepsHTTP(t *testing.T) {
	s, err := NewServer(Options{StateDir: t.TempDir(), SocketPath: t.TempDir() + "/r/a.sock", SelfCmd: selfCmd})
	if err != nil {
		t.Fatal(err)
	}
	s.desk.findExec = func(string) bool { return true }
	s.desk.etc = t.TempDir()
	rec := httpPost(s, api.PathDesktopInstallDeps)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "nothing is missing") {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}

func httpPost(s *Server, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("POST", path, nil))
	return rec
}

func dbusDaemonPath(t *testing.T) string {
	p, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("no dbus-daemon on this machine")
	}
	return p
}

func busPIDs(rd string) []int {
	var out []int
	ents, _ := os.ReadDir("/proc")
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, _ := os.ReadFile("/proc/" + e.Name() + "/cmdline")
		if strings.Contains(string(b), "dbus-daemon") && strings.Contains(string(b), rd) {
			out = append(out, pid)
		}
	}
	return out
}

// A desktop that starts without D-Bus says so; once the package is there the
// bus starts without restarting the desktop, and programs started from then on
// have it, and so has the status that terminals take their variables from.
func TestBusStartsAfterInstallWithoutRestartingTheDesktop(t *testing.T) {
	name := me(t)
	real := dbusDaemonPath(t)
	m, base := enabledManager(t)
	bin := filepath.Join(base, "bin")
	os.MkdirAll(bin, 0o755)
	m.extraEnv = append(m.extraEnv, "PATH="+bin)
	ctx := context.Background()
	st, err := m.start(ctx, api.DesktopRequest{User: name})
	if err != nil {
		t.Fatal(err)
	}
	if st.DBusAddress != "" || len(st.Missing) != 1 || st.Missing[0] != api.DesktopDepDBus {
		t.Fatalf("without dbus-daemon: %+v", st)
	}
	if _, ok := st.Env["DBUS_SESSION_BUS_ADDRESS"]; ok {
		t.Fatalf("no bus, but the shell is told about one: %v", st.Env)
	}
	pid := m.loadState().PID
	// "install" it
	if err := os.Symlink(real, filepath.Join(bin, "dbus-daemon")); err != nil {
		t.Fatal(err)
	}
	flag := filepath.Join(base, "installed")
	m.pkgManagers = []pkgManager{{name: "apt", candidates: [][]string{{"touch", flag}}}}
	m.findExec = func(string) bool { _, err := os.Stat(flag); return err == nil }
	res, err := m.installDeps(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Installed) != 1 || m.loadState().PID != pid {
		t.Fatalf("%+v; the desktop was restarted: %d -> %d", res, pid, m.loadState().PID)
	}
	st = m.status(ctx)
	want := "unix:path=" + filepath.Join(st.RuntimeDir, "bus")
	if st.DBusAddress != want || len(st.Missing) != 0 || st.Env["DBUS_SESSION_BUS_ADDRESS"] != want {
		t.Fatalf("after the install: %+v", st)
	}
	out := filepath.Join(base, "seen")
	if err := m.launch(ctx, api.DesktopLaunch{Command: []string{"/bin/sh", "-c", "echo $DBUS_SESSION_BUS_ADDRESS > " + out}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the program to run", 5*time.Second, func() bool { b, _ := os.ReadFile(out); return len(b) > 0 })
	if b, _ := os.ReadFile(out); strings.TrimSpace(string(b)) != want {
		t.Fatalf("a program sees %q", b)
	}
	// the login shells see the same bus
	env := runProfile(t, m.profileFile())
	if env["DBUS_SESSION_BUS_ADDRESS"] != want {
		t.Fatalf("a login shell sees %q", env["DBUS_SESSION_BUS_ADDRESS"])
	}

	// the bus is not a child of a program: one that crashes does not take it down,
	// and a bus that dies is started again at the same place
	if err := m.launch(ctx, api.DesktopLaunch{Command: []string{"/bin/sleep", "30"}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range childrenOf(pid) {
		if b, _ := os.ReadFile("/proc/" + strconv.Itoa(c) + "/cmdline"); strings.HasPrefix(string(b), "sleep") || strings.Contains(string(b), "sleep\x0030") {
			syscall.Kill(c, syscall.SIGKILL)
		}
	}
	buses := busPIDs(st.RuntimeDir)
	if len(buses) != 1 {
		t.Fatalf("buses: %v", buses)
	}
	syscall.Kill(buses[0], syscall.SIGKILL)
	waitFor(t, "the bus to come back", 10*time.Second, func() bool {
		b := busPIDs(st.RuntimeDir)
		return len(b) == 1 && b[0] != buses[0]
	})
	if s := m.status(ctx); s.DBusAddress != want {
		t.Fatalf("%+v", s)
	}
}
