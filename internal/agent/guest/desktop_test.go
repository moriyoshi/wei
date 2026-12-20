//go:build !windows

package guest

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/screen/spiceserver/probe"
)

func deskManager(t *testing.T, apps string) (*desktopManager, string) {
	t.Helper()
	// Unix socket paths are short: keep the directories short too.
	base, err := os.MkdirTemp("", "dk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	// Whatever the test leaves running under base (a session bus of a desktop
	// that was killed, a program) ends with it, whether the test passed, failed
	// halfway, or killed the desktop on purpose. It runs after the stop below
	// and before the directory is removed.
	t.Cleanup(func() { killStrays(base) })
	data := filepath.Join(base, "data")
	if apps != "" {
		os.MkdirAll(filepath.Join(data, "applications"), 0o755)
		os.WriteFile(filepath.Join(data, "applications", "sleeper.desktop"), []byte(apps), 0o644)
	}
	m := newDesktopManager(filepath.Join(base, "state"), filepath.Join(base, "run"), selfCmd, testLogger{t})
	m.etc = filepath.Join(base, "etc") // never the real /etc
	m.extraEnv = []string{"XDG_DATA_DIRS=" + data, "XDG_DATA_HOME=" + filepath.Join(base, "nohome"), "LANG=ja_JP.UTF-8"}
	t.Cleanup(func() { m.stop(context.Background()) })
	return m, base
}

// killStrays kills every process that has dir in its command line or its
// environment (the desktop gives all of its processes XDG_RUNTIME_DIR below
// its directory), and returns how many it killed. It looks until none is left.
func killStrays(dir string) int {
	killed := 0
	for round := 0; round < 20; round++ {
		n := 0
		ents, _ := os.ReadDir("/proc")
		for _, e := range ents {
			pid, err := strconv.Atoi(e.Name())
			if err != nil || pid == os.Getpid() || !alive(pid) {
				continue
			}
			cl, _ := os.ReadFile("/proc/" + e.Name() + "/cmdline")
			env, _ := os.ReadFile("/proc/" + e.Name() + "/environ")
			if bytes.Contains(cl, []byte(dir+"/")) || bytes.Contains(env, []byte("="+dir+"/")) {
				syscall.Kill(pid, syscall.SIGKILL)
				n++
			}
		}
		killed += n
		if n == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	return killed
}

type testLogger struct{ t *testing.T }

func (l testLogger) Printf(f string, a ...any) { l.t.Logf(f, a...) }

func me(t *testing.T) string {
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	if !api.ValidUserName(u.Username) || u.Uid == "0" {
		t.Skip("test needs an ordinary user, have " + u.Username)
	}
	return u.Username
}

const sleeperEntry = "[Desktop Entry]\nType=Application\nName=Sleeper\nName[ja]=スリーパー\nExec=sleep 60\n"

func TestDesktopLifecycle(t *testing.T) {
	name := me(t)
	m, _ := deskManager(t, sleeperEntry)
	ctx := context.Background()
	if st := m.status(ctx); st.Running || st.Error != "" {
		t.Fatalf("%+v", st)
	}
	st, err := m.start(ctx, api.DesktopRequest{User: name, Width: 800, Height: 600, Keymap: "jp", Locale: "ja_JP.UTF-8"})
	if err != nil {
		t.Fatal(err)
	}
	if !st.Running || st.User != name || st.Width != 800 || st.Height != 600 || st.Keymap != "jp" || st.WaylandDisplay != "wayland-0" {
		t.Fatalf("%+v", st)
	}
	for _, n := range []string{"wayland-0", "spice.sock", "ctl.sock"} {
		fi, err := os.Stat(filepath.Join(st.RuntimeDir, n))
		if err != nil || fi.Mode().Perm()&0o077 != 0 {
			t.Fatalf("%s: %v %v", n, err, fi)
		}
	}
	if fi, _ := os.Stat(st.RuntimeDir); fi.Mode().Perm() != 0o700 {
		t.Fatalf("runtime dir mode %v", fi.Mode())
	}
	// the same request again returns the running desktop; a new size is applied
	st2, err := m.start(ctx, api.DesktopRequest{User: name, Width: 1024, Height: 768, Keymap: "us"})
	if err != nil || st2.Width != 1024 || st2.Height != 768 || st2.Keymap != "us" {
		t.Fatalf("%v %+v", err, st2)
	}
	// applications come from the desktop files, in the locale of the process
	apps, err := m.apps(ctx)
	if err != nil || len(apps) != 1 || apps[0].ID != "sleeper" || apps[0].Name != "スリーパー" {
		t.Fatalf("%v %+v", err, apps)
	}
	if err := m.launch(ctx, api.DesktopLaunch{App: "sleeper"}); err != nil {
		t.Fatal(err)
	}
	if err := m.launch(ctx, api.DesktopLaunch{Command: []string{"sleep", "60"}}); err != nil {
		t.Fatal(err)
	}
	err = m.launch(ctx, api.DesktopLaunch{Command: []string{"/nonexistent/prog"}})
	if err == nil || !strings.Contains(err.Error(), "prog") {
		t.Fatalf("launch of a missing program: %v", err)
	}
	err = m.launch(ctx, api.DesktopLaunch{Command: []string{"sh", "-c", "echo boom >&2; exit 3"}})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("a program that fails at once must say why: %v", err)
	}
	if err := m.launch(ctx, api.DesktopLaunch{App: "nope"}); err == nil {
		t.Fatal("unknown app accepted")
	}

	// "agent restart": a fresh manager over the same state sees the same desktop
	m2 := newDesktopManager(m.dir[:len(m.dir)-len("/desktop")], m.base, selfCmd, testLogger{t})
	if s := m2.status(ctx); !s.Running || s.Width != 1024 {
		t.Fatalf("after agent restart: %+v", s)
	}
	// what program the desktop runs is told, and survives the agent's restart
	if want := selfSHA256(); len(want) != 64 || m.status(ctx).ExeSHA256 != want || m2.status(ctx).ExeSHA256 != want {
		t.Fatalf("the desktop's program: %q %q, want %q", m.status(ctx).ExeSHA256, m2.status(ctx).ExeSHA256, want)
	}
	// a state file from an agent that did not record it says nothing (not "stale")
	old := m.loadState()
	old.ExeSHA256 = ""
	if err := writeJSONFile(m.path("state.json"), old, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := newDesktopManager(m.dir[:len(m.dir)-len("/desktop")], m.base, selfCmd, testLogger{t}).status(ctx); !got.Running || got.ExeSHA256 != "" {
		t.Fatalf("an old state file: %+v", got)
	}
	if err := m2.stop(ctx); err != nil {
		t.Fatal(err)
	}
	if s := m.status(ctx); s.Running || s.Error != "" {
		t.Fatalf("after stop: %+v", s)
	}
	if _, err := os.Stat(filepath.Join(st.RuntimeDir, "ctl.sock")); err == nil {
		t.Fatal("control socket left behind")
	}
}

func TestDesktopCrashIsReported(t *testing.T) {
	name := me(t)
	m, _ := deskManager(t, "")
	ctx := context.Background()
	if _, err := m.start(ctx, api.DesktopRequest{User: name}); err != nil {
		t.Fatal(err)
	}
	st := m.loadState()
	syscall.Kill(st.PID, syscall.SIGKILL)
	deadline := time.Now().Add(5 * time.Second)
	var got *api.DesktopStatus
	for time.Now().Before(deadline) {
		got = m.status(ctx)
		if !got.Running {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if got.Running || !strings.Contains(got.Error, "ended unexpectedly") || !strings.Contains(got.Error, "ready") {
		t.Fatalf("%+v", got)
	}
	// a new start clears the report
	if _, err := m.start(ctx, api.DesktopRequest{User: name}); err != nil {
		t.Fatal(err)
	}
	if s := m.status(ctx); !s.Running || s.Error != "" {
		t.Fatalf("%+v", s)
	}
}

// childrenOf lists the processes whose parent is pid.
func childrenOf(pid int) []int {
	var out []int
	ents, _ := os.ReadDir("/proc")
	for _, e := range ents {
		n, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		f := strings.Fields(string(b[bytes.LastIndexByte(b, ')')+2:]))
		if len(f) > 1 && f[1] == strconv.Itoa(pid) {
			out = append(out, n)
		}
	}
	return out
}

func alive(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	f := strings.Fields(string(b[bytes.LastIndexByte(b, ')')+2:]))
	return len(f) > 0 && f[0] != "Z" && f[0] != "X"
}

// A desktop that is killed leaves its session bus and programs; they are ended
// with it (found as stray dbus-daemon processes that kept the test runner's
// lock for good).
func TestCrashedDesktopLeavesNothingBehind(t *testing.T) {
	name := me(t)
	if _, err := exec.LookPath("dbus-daemon"); err != nil {
		t.Skip("no dbus-daemon: the desktop starts none, nothing to leak")
	}
	m, _ := deskManager(t, sleeperEntry)
	ctx := context.Background()
	if _, err := m.start(ctx, api.DesktopRequest{User: name}); err != nil {
		t.Fatal(err)
	}
	if err := m.launch(ctx, api.DesktopLaunch{App: "sleeper"}); err != nil {
		t.Fatal(err)
	}
	pid := m.loadState().PID
	kids := childrenOf(pid)
	if len(kids) < 2 {
		t.Fatalf("expected the session bus and a program below the desktop, found %v", kids)
	}
	syscall.Kill(pid, syscall.SIGKILL)
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) && m.status(ctx).Running {
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	for _, k := range kids {
		if alive(k) {
			b, _ := os.ReadFile("/proc/" + strconv.Itoa(k) + "/cmdline")
			t.Errorf("process %d (%q) outlived its crashed desktop", k, b)
			syscall.Kill(k, syscall.SIGKILL)
		}
	}
}

func TestDesktopOnePerMachine(t *testing.T) {
	name := me(t)
	m, _ := deskManager(t, "")
	ctx := context.Background()
	if _, err := m.start(ctx, api.DesktopRequest{User: name}); err != nil {
		t.Fatal(err)
	}
	st := m.loadState()
	st.User = "somebody-else"
	writeJSONFile(m.path("state.json"), st, 0o600)
	_, err := m.start(ctx, api.DesktopRequest{User: name})
	if err == nil || !strings.Contains(err.Error(), "already runs for user somebody-else") {
		t.Fatalf("%v", err)
	}
	st.User = name
	writeJSONFile(m.path("state.json"), st, 0o600)
}

func TestDesktopRefusals(t *testing.T) {
	m, _ := deskManager(t, "")
	ctx := context.Background()
	for _, r := range []api.DesktopRequest{
		{User: "root"}, {User: ""}, {User: "Bad Name"}, {User: "nosuchuserhere"},
		{User: "x", Width: 100}, {User: "x", Keymap: "dvorak"}, {User: "x", Width: 7680, Height: 4320},
	} {
		if _, err := m.start(ctx, r); err == nil {
			t.Errorf("accepted %+v", r)
		}
	}
	if err := m.launch(ctx, api.DesktopLaunch{Command: []string{"true"}}); err == nil || !strings.Contains(err.Error(), "no desktop is running") {
		t.Fatalf("%v", err)
	}
	if _, err := m.apps(ctx); err == nil {
		t.Fatal("apps without a known user")
	}
}

// pipeDial runs `desktop connect` in this process on one end of a pipe, as the
// supervisor does through exec.
func pipeDial(rd string, stderr *bytes.Buffer) func() (net.Conn, error) {
	return func() (net.Conn, error) {
		a, b := net.Pipe()
		go func() {
			DesktopConnect(b, b, stderr, rd)
			b.Close()
		}()
		return a, nil
	}
}

func TestDesktopConnectCarriesSpice(t *testing.T) {
	name := me(t)
	m, _ := deskManager(t, sleeperEntry)
	ctx := context.Background()
	st, err := m.start(ctx, api.DesktopRequest{User: name, Width: 640, Height: 480, Locale: "ja_JP.UTF-8"})
	if err != nil {
		t.Fatal(err)
	}
	var errb bytes.Buffer
	c := &probe.Client{Dial: pipeDial(st.RuntimeDir, &errb)}
	if err := c.Connect(); err != nil {
		t.Fatalf("%v\n%s", err, errb.String())
	}
	defer c.Close()
	if w, h := c.Size(); w != 640 || h != 480 {
		t.Fatalf("%dx%d", w, h)
	}
	deadline := time.Now().Add(5 * time.Second)
	var ink int
	for time.Now().Before(deadline) {
		ink = 0
		img := c.Image()
		for y := 0; y < 480; y++ {
			for x := 0; x < 640; x++ {
				if o := (y*640 + x) * 4; img.Pix[o] > 0xb0 && img.Pix[o+1] > 0xb0 {
					ink++
				}
			}
		}
		if ink > 300 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if ink <= 300 {
		t.Fatalf("the empty desktop does not say anything on screen (%d bright pixels)", ink)
	}
	// a second viewer takes over; the first is gone
	c2 := &probe.Client{Dial: pipeDial(st.RuntimeDir, &errb)}
	if err := c2.Connect(); err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	select {
	case <-c.Errs:
	case <-time.After(5 * time.Second):
		t.Fatal("the first viewer was not replaced")
	}
	if s := m.status(ctx); !s.Running {
		t.Fatalf("the desktop ended with its viewers: %+v", s)
	}
	// no desktop, no connection
	if err := m.stop(ctx); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code := DesktopConnect(strings.NewReader(""), &out, &errb, st.RuntimeDir); code != ConnectNoDesktop {
		t.Fatalf("exit code %d after the desktop ended", code)
	}
}

// An agent that predates the desktop answers its endpoints like any other
// unknown path: 404 with code not_found. host.Client turns exactly that into
// ErrAgentTooOld (see TestDesktopOldAgent), so the answer is pinned here.
func TestUnknownEndpointAnswerIsWhatHostsTakeForAnOldAgent(t *testing.T) {
	s, err := NewServer(Options{StateDir: t.TempDir(), SocketPath: t.TempDir() + "/r/a.sock", SelfCmd: selfCmd})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/v1/not-a-thing", nil))
	var e api.Error
	if rec.Code != 404 || json.Unmarshal(rec.Body.Bytes(), &e) != nil || e.Code != api.CodeNotFound {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	// and a desktop that does not exist is not a 404: it is a normal status
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", api.PathDesktop, nil))
	if rec.Code != 200 {
		t.Fatalf("GET %s: %d %s", api.PathDesktop, rec.Code, rec.Body.String())
	}
}

// A descriptor that the agent's parent passed down (a test runner's lock held
// by a leaked dbus-daemon blocked everything once) must not reach the programs
// of the desktop.
func TestProgramsDoNotInheritDescriptors(t *testing.T) {
	name := me(t)
	m, base := deskManager(t, "")
	ctx := context.Background()
	// open it without close-on-exec, so that it is inherited by whatever this process starts
	fd, err := syscall.Open("/dev/null", syscall.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	if _, _, e := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_SETFD, 0); e != 0 {
		t.Fatal(e)
	}
	if _, err := m.start(ctx, api.DesktopRequest{User: name}); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(base, "fds")
	if err := m.launch(ctx, api.DesktopLaunch{Command: []string{"sh", "-c", "ls /proc/self/fd > " + out}}); err != nil {
		t.Fatal(err)
	}
	var got []byte
	for i := 0; i < 50 && len(got) == 0; i++ {
		got, _ = os.ReadFile(out)
		time.Sleep(50 * time.Millisecond)
	}
	for _, f := range strings.Fields(string(got)) {
		if n, _ := strconv.Atoi(f); n > 3 {
			t.Fatalf("the program has descriptor %s (all: %q); the one passed down was %d", f, got, fd)
		}
	}
	if len(got) == 0 {
		t.Fatal("the program wrote nothing")
	}
}

// A desktop with no layout asked for takes the one of its locale; every layout
// of xkb's list can be asked for, and a request that names none leaves the
// layout of the desktop that runs alone.
func TestDesktopKeymapFollowsLocaleAndRequest(t *testing.T) {
	name := me(t)
	m, _ := deskManager(t, sleeperEntry)
	ctx := context.Background()
	st, err := m.start(ctx, api.DesktopRequest{User: name, Width: 800, Height: 600, Locale: "de_CH.UTF-8"})
	if err != nil {
		t.Fatal(err)
	}
	if st.Keymap != "ch" {
		t.Fatalf("a Swiss locale gave %q", st.Keymap)
	}
	st, err = m.start(ctx, api.DesktopRequest{User: name, Keymap: "de(nodeadkeys)"})
	if err != nil || st.Keymap != "de(nodeadkeys)" {
		t.Fatalf("%v %+v", err, st)
	}
	st, err = m.start(ctx, api.DesktopRequest{User: name, Width: 1024, Height: 768})
	if err != nil || st.Keymap != "de(nodeadkeys)" || st.Width != 1024 {
		t.Fatalf("a request without a layout changed it: %v %+v", err, st)
	}
	if _, err := m.start(ctx, api.DesktopRequest{User: name, Keymap: "de(nodeadkey)"}); err == nil {
		t.Fatal("a name that is no layout was taken")
	}
	if st := m.status(ctx); st.Keymap != "de(nodeadkeys)" {
		t.Fatalf("%+v", st)
	}
	// The order of preference for a desktop that is started again after it was
	// stopped: the layout it had, then the locale of the request, then the machine's.
	if err := m.stop(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.status(ctx); got.Running || got.LastKeymap != "de(nodeadkeys)" || got.Keymap != "" {
		t.Fatalf("a stopped desktop does not say its last layout: %+v", got)
	}
	st, err = m.start(ctx, api.DesktopRequest{User: name, Width: 800, Height: 600, Locale: "ja_JP.UTF-8"})
	if err != nil || st.Keymap != "de(nodeadkeys)" {
		t.Fatalf("a machine that had a desktop lost its layout to the locale: %v %+v", err, st)
	}
	if err := m.stop(ctx); err != nil {
		t.Fatal(err)
	}
	// ... and one that never had one takes the locale's
	m2, _ := deskManager(t, sleeperEntry)
	st, err = m2.start(ctx, api.DesktopRequest{User: name, Width: 800, Height: 600, Locale: "ja_JP.UTF-8"})
	if err != nil || st.Keymap != "jp" {
		t.Fatalf("a Japanese locale gave %q: %v", st.Keymap, err)
	}
}

// A test that ends early (here: after a failure halfway) leaves no process of
// its desktop behind: the helper's cleanup ends what is left under its directory.
func TestDeskManagerCleanupEndsStrayProcesses(t *testing.T) {
	var base string
	var stray *exec.Cmd
	t.Run("fails halfway", func(t *testing.T) {
		_, dir := deskManager(t, "")
		base = dir
		stray = exec.Command("/bin/sleep", "60")
		stray.Env = []string{"XDG_RUNTIME_DIR=" + filepath.Join(dir, "run", "1000")}
		stray.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := stray.Start(); err != nil {
			t.Fatal(err)
		}
		// as a session bus of a killed desktop: the stray is no child of the desktop
		t.SkipNow() // leaves the subtest early; the cleanups run
	})
	if stray == nil {
		t.Fatal("the subtest did not get to start the stray process")
	}
	defer stray.Process.Kill()
	go stray.Wait()
	time.Sleep(200 * time.Millisecond)
	if alive(stray.Process.Pid) {
		t.Errorf("a process under %s outlived the test that made it", base)
	}
}
