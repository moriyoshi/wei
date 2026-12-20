//go:build !windows

package guest

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/console"
)

// consoleWorld is a fake machine for the console routes: logind's files, one
// graphical session of the test's user with an X display, the menu of its
// XDG_DATA_DIRS, all below a temporary folder. The programs started are real.
func consoleWorld(t *testing.T) (s *Server, root, user string) {
	t.Helper()
	user = me(t)
	root, err := os.MkdirTemp("", "cw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	uid := os.Getuid()
	write := func(rel, c string) {
		p := filepath.Join(root, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cg := "/user.slice/user-" + strconv.Itoa(uid) + ".slice/session-c2.scope"
	write("run/systemd/seats/seat0", "ACTIVE=c2\nSESSIONS=c2\n")
	write("run/systemd/sessions/c2", fmt.Sprintf("UID=%d\nUSER=%s\nACTIVE=1\nSTATE=active\nTYPE=wayland\nCLASS=user\nSEAT=seat0\nLEADER=100\nSCOPE=session-c2.scope\n", uid, user))
	data := filepath.Join(root, "data")
	write("data/applications/sleeper.desktop", "[Desktop Entry]\nType=Application\nName=Sleeper\nExec=sleep 60\n")
	write("data/applications/gnomeonly.desktop", "[Desktop Entry]\nType=Application\nName=GNOME only\nExec=sleep 60\nOnlyShowIn=GNOME;\n")
	write("proc/100/stat", "100 (leader) S 1 1 1 0 -1 4194560 100 0 0 0 0 0 0 0 20 0 1 0 5100 1000 1 0\n")
	write("proc/100/status", fmt.Sprintf("Uid:\t%d\t%d\t%d\t%d\n", uid, uid, uid, uid))
	write("proc/100/environ", "WAYLAND_DISPLAY=wayland-1\x00XDG_CURRENT_DESKTOP=GNOME\x00XDG_DATA_DIRS="+data+"\x00XDG_DATA_HOME="+filepath.Join(root, "nohome")+"\x00LANG=ja_JP.UTF-8\x00")
	write("proc/100/cgroup", "0::"+cg+"\n")
	write("cg"+cg+"/cgroup.procs", "100\n")

	s, err = NewServer(Options{StateDir: t.TempDir(), SocketPath: t.TempDir() + "/r/a.sock", SelfCmd: selfCmd})
	if err != nil {
		t.Fatal(err)
	}
	s.desk.cons = &console.Manager{
		Logind:    console.Logind{Root: root},
		Sys:       console.System{Proc: filepath.Join(root, "proc"), Cgroup: filepath.Join(root, "cg"), Run: filepath.Join(root, "run")},
		SystemBus: filepath.Join(root, "no-bus"),
		UserDir:   filepath.Join(root, "run/user"),
		Logf:      func(f string, a ...any) { t.Logf(f, a...) },
	}
	return s, root, user
}

func consoleDo(s *Server, method, path string, body any) (int, []byte) {
	var rd *strings.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	} else {
		rd = strings.NewReader("")
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(method, path, rd))
	return rec.Code, rec.Body.Bytes()
}

func codeOf(b []byte) string {
	var e api.Error
	json.Unmarshal(b, &e)
	return e.Code
}

func TestTheAgentSaysItCanLaunchOnTheConsole(t *testing.T) {
	found := false
	for _, c := range Capabilities() {
		found = found || c == api.CapConsoleLaunch
	}
	if !found {
		t.Fatalf("%v", Capabilities())
	}
}

func TestTheConsoleMenuIsTheSessionUsersAndOnlyTheirDesktops(t *testing.T) {
	s, _, _ := consoleWorld(t)
	q := api.DesktopAppsQuery{Target: api.TargetConsole}
	code, b := consoleDo(s, "GET", api.PathDesktopApps+"?"+q.Values().Encode(), nil)
	if code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	var res api.DesktopApps
	json.Unmarshal(b, &res)
	// "GNOME only" shows in a GNOME session, which XDG_CURRENT_DESKTOP of the session says
	if !res.Searched || len(res.Apps) != 2 {
		t.Fatalf("%+v", res)
	}
	for _, a := range res.Apps {
		if a.Running || len(a.Windows) != 0 {
			t.Errorf("a console's application with windows: %+v", a)
		}
	}
	// a search
	q.Query = "sleep"
	_, b = consoleDo(s, "GET", api.PathDesktopApps+"?"+q.Values().Encode(), nil)
	json.Unmarshal(b, &res)
	if len(res.Apps) != 1 || res.Apps[0].ID != "sleeper" {
		t.Fatalf("%+v", res)
	}
	// windows are not known
	v := url.Values{"search": {"1"}, "target": {"console"}, "running": {"1"}}
	if code, _ := consoleDo(s, "GET", api.PathDesktopApps+"?"+v.Encode(), nil); code != 400 {
		t.Errorf("running on a console: %d", code)
	}
	v.Set("target", "elsewhere")
	if code, _ := consoleDo(s, "GET", api.PathDesktopApps+"?"+v.Encode(), nil); code != 400 {
		t.Errorf("another target: %d", code)
	}
}

func TestAnApplicationStartsInTheSessionAndKeepsRunning(t *testing.T) {
	s, _, user := consoleWorld(t)
	code, b := consoleDo(s, "POST", api.PathDesktopOpen, api.DesktopOpen{App: "sleeper", Target: api.TargetConsole, WaitMS: 500})
	if code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	var o api.DesktopOpened
	json.Unmarshal(b, &o)
	if o.Outcome != api.OpenStarted || !o.Running || o.PID <= 0 || o.User != user {
		t.Fatalf("%+v", o)
	}
	t.Cleanup(func() { syscall.Kill(o.PID, syscall.SIGKILL) })
	if err := syscall.Kill(o.PID, 0); err != nil {
		t.Fatalf("it is not running: %v", err)
	}
	// the desktop of the agent was never involved
	if s.desk.current() != nil {
		t.Error("the agent's own desktop started")
	}
}

func TestAProgramThatEndsAtOnceIsToldAsExited(t *testing.T) {
	s, _, _ := consoleWorld(t)
	cmd := me2(t)
	code, b := consoleDo(s, "POST", api.PathDesktopOpen, api.DesktopOpen{Command: []string{"sh", "-c", "echo boom >&2; exit 3"}, Target: api.TargetConsole, CommandUser: cmd, WaitMS: 5000})
	if code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	var o api.DesktopOpened
	json.Unmarshal(b, &o)
	if o.Outcome != api.OpenExited || !o.Exited || o.ExitCode != 3 || !strings.Contains(o.Output, "boom") {
		t.Fatalf("%+v", o)
	}
}

func me2(t *testing.T) string { return me(t) }

func TestACommandNeedsTheMachinesOwnUserAndAnApplicationDoesNot(t *testing.T) {
	s, _, _ := consoleWorld(t)
	for _, cu := range []string{"", "somebodyelse"} {
		code, b := consoleDo(s, "POST", api.PathDesktopOpen, api.DesktopOpen{Command: []string{"sleep", "60"}, Target: api.TargetConsole, CommandUser: cu})
		if code != 409 || codeOf(b) != api.CodeOtherUser {
			t.Errorf("command user %q: %d %s", cu, code, b)
		}
	}
	code, b := consoleDo(s, "POST", api.PathDesktopOpen, api.DesktopOpen{App: "sleeper", Target: api.TargetConsole, CommandUser: "somebodyelse", WaitMS: 200})
	var o api.DesktopOpened
	json.Unmarshal(b, &o)
	if code != 200 || o.Outcome != api.OpenStarted {
		t.Fatalf("%d %s", code, b)
	}
	syscall.Kill(o.PID, syscall.SIGKILL)
}

func TestTheRefusalsOfTheConsoleHaveTheirOwnCodes(t *testing.T) {
	s, root, _ := consoleWorld(t)
	open := func(o api.DesktopOpen) (int, []byte) {
		o.Target = api.TargetConsole
		return consoleDo(s, "POST", api.PathDesktopOpen, o)
	}
	if code, b := open(api.DesktopOpen{App: "nope"}); code != 404 || codeOf(b) != api.CodeNotFound {
		t.Errorf("unknown application: %d %s", code, b)
	}
	if code, b := open(api.DesktopOpen{App: "gnomeonly", WaitMS: 100}); code != 200 {
		t.Errorf("an application of the session's own desktop: %d %s", code, b)
	}
	// the greeter
	os.WriteFile(filepath.Join(root, "run/systemd/sessions/c2"), []byte("UID=1\nSTATE=active\nACTIVE=1\nTYPE=wayland\nCLASS=greeter\nSEAT=seat0\n"), 0o644)
	if code, b := open(api.DesktopOpen{App: "sleeper"}); code != 409 || codeOf(b) != api.CodeNoSession {
		t.Errorf("nobody signed in: %d %s", code, b)
	}
	// a text login
	os.WriteFile(filepath.Join(root, "run/systemd/sessions/c2"), []byte(fmt.Sprintf("UID=%d\nSTATE=active\nACTIVE=1\nTYPE=tty\nCLASS=user\nSEAT=seat0\n", os.Getuid())), 0o644)
	if code, b := open(api.DesktopOpen{App: "sleeper"}); code != 409 || codeOf(b) != api.CodeNoGraphicalSession {
		t.Errorf("a text console: %d %s", code, b)
	}
	// the listing says the same
	q := api.DesktopAppsQuery{Target: api.TargetConsole}
	if code, b := consoleDo(s, "GET", api.PathDesktopApps+"?"+q.Values().Encode(), nil); code != 409 || codeOf(b) != api.CodeNoGraphicalSession {
		t.Errorf("listing on a text console: %d %s", code, b)
	}
	time.Sleep(0)
}

func TestWithoutTargetTheAgentsOwnDesktopIsAsked(t *testing.T) {
	s, _, _ := consoleWorld(t)
	code, b := consoleDo(s, "POST", api.PathDesktopOpen, api.DesktopOpen{App: "sleeper"})
	if code != 409 || codeOf(b) != api.CodeNoDesktop {
		t.Fatalf("%d %s", code, b)
	}
}

// What a program did within the wait is answered the same whichever way it was
// started: still there is started; ended is exited with its status, the signal
// and what it printed (the ways differ only in Where, which is not told).
func TestAnEndedProgramIsExitedWithItsOutputWhicheverWayItWasStarted(t *testing.T) {
	for _, where := range []string{"unit", "session"} {
		st := console.Status{PID: 77, Exited: true, ExitCode: 3, Output: "  oops from the program\n", Where: where}
		o := consoleOpened("vagrant", st)
		if o.Outcome != api.OpenExited || !o.Exited || o.Running || o.ExitCode != 3 || o.Output != "oops from the program" || o.User != "vagrant" {
			t.Errorf("%s: %+v", where, o)
		}
		st = console.Status{PID: 77, Exited: true, ExitCode: -1, Signal: "killed", Where: where}
		if o := consoleOpened("vagrant", st); o.Outcome != api.OpenExited || o.Signal != "killed" || o.Running {
			t.Errorf("%s: %+v", where, o)
		}
		st = console.Status{PID: 77, Running: true, Where: where}
		if o := consoleOpened("vagrant", st); o.Outcome != api.OpenStarted || !o.Running || o.Exited || o.PID != 77 {
			t.Errorf("%s: %+v", where, o)
		}
		long := console.Status{Exited: true, Output: strings.Repeat("x", api.MaxOpenOutput+500), Where: where}
		if o := consoleOpened("vagrant", long); len(o.Output) != api.MaxOpenOutput {
			t.Errorf("%s: the output is %d bytes", where, len(o.Output))
		}
	}
}
