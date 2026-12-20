//go:build podman

package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// consoleBox is a container with systemd and the agent, the machine's own user
// signed in on the "screen" (an X session on :9 that the agent finds as seat0's
// active session) and what is needed to look at it.
type consoleBox struct {
	name, uid, sid string
	ctx            context.Context
	cl             *Client
	asUser         func(script string) (string, bool)
	windowNamed    func(title string) bool
	open           func(o api.DesktopOpen) (*api.DesktopOpened, error)
}

func newConsoleBox(t *testing.T) *consoleBox {
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skip("podman not available")
	}
	const base = "localhost/wei-agent-test-systemd"
	if err := exec.Command("podman", "image", "exists", base).Run(); err != nil {
		if out, err := exec.Command("podman", "build", "-q", "-t", base, "-f", "testdata/systemd.Containerfile", "testdata").CombinedOutput(); err != nil {
			t.Fatalf("building the test image: %v\n%s", err, out)
		}
	}
	sd := ensureImage(t, "localhost/wei-agent-test-systemd-desktop", "testdata/systemd-desktop.Containerfile")
	image := ensureImage(t, "localhost/wei-agent-test-console", "testdata/console.Containerfile", "BASE="+sd)
	buildAgents(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	t.Cleanup(cancel)
	name := containerPrefix + "console-" + rnd()
	podman(t, "run", "-d", "--name", name, "--systemd=always", "--cap-add", "NET_ADMIN", "--cap-add", "SYS_ADMIN", "--cap-add", "SYS_PTRACE", image)
	t.Cleanup(func() { exec.Command("podman", "rm", "-f", "-t", "0", name).Run() })
	for i := 0; i < 60; i++ {
		if out, _ := shOK(name, "systemctl is-system-running"); out == "running" || out == "degraded" {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	mgr := NewManager(podmanExec{}, WithClientOptions(Options{CallTimeout: 20 * time.Second}), WithBinary(func() ([]byte, error) { return binV1, nil }))
	cl, res, err := mgr.Ensure(ctx, name)
	if err != nil || res.Info.Init != "systemd" {
		t.Fatalf("%v %+v", err, res)
	}
	if !api.HasCapability(res.Info.Capabilities, api.CapConsoleLaunch) {
		t.Fatalf("capabilities %v", res.Info.Capabilities)
	}
	if _, err := cl.SetUser(ctx, api.UserRequest{Name: "vagrant"}); err != nil {
		t.Fatal(err)
	}
	uid := sh(t, name, "id -u vagrant")
	sh(t, name, "loginctl enable-linger vagrant")
	for i := 0; i < 50; i++ {
		if _, ok := shOK(name, "test -S /run/user/"+uid+"/systemd/private"); ok {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}

	// The user's session on the screen: a login session of class user and type
	// x11 (so that logind lets it have a lock hint), with an X server in it.
	podman(t, "exec", "-d", name, "sh", "-c", `XDG_SESSION_TYPE=x11 XDG_SESSION_CLASS=user su -l vagrant -c 'export XDG_CURRENT_DESKTOP=TestWM LANG=C.UTF-8 DISPLAY=:9; Xvfb :9 -screen 0 800x600x24 -nolisten tcp -ac & exec sleep 3600' >/tmp/session.log 2>&1`)
	for i := 0; i < 100; i++ {
		if _, ok := shOK(name, "test -S /tmp/.X11-unix/X9"); ok {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if _, ok := shOK(name, "test -S /tmp/.X11-unix/X9"); !ok {
		t.Fatalf("no X server: %s", sh(t, name, "cat /tmp/session.log"))
	}
	sid := sh(t, name, `loginctl list-sessions --no-legend | awk '$3=="vagrant" && $6=="user" {print $1; exit}'`)
	if sid == "" {
		t.Fatalf("no session: %s", sh(t, name, "loginctl list-sessions"))
	}
	asUser := func(script string) (string, bool) {
		return shOK(name, "runuser -u vagrant -- env DISPLAY=:9 sh -c '"+script+"'")
	}
	windowNamed := func(title string) bool {
		out, _ := asUser("xwininfo -root -tree")
		return strings.Contains(out, `"`+title+`"`)
	}

	// The seat: the real session file with SEAT=seat0, and the seat's file.
	sh(t, name, fmt.Sprintf(`set -e
mkdir -p /var/lib/fakelogind/seats /var/lib/fakelogind/sessions
cp /run/systemd/sessions/%[1]s /var/lib/fakelogind/sessions/%[1]s
echo SEAT=seat0 >> /var/lib/fakelogind/sessions/%[1]s
printf 'IS_SEAT0=1\nACTIVE=%[1]s\nSESSIONS=%[1]s\n' > /var/lib/fakelogind/seats/seat0
mkdir -p /etc/systemd/system/wei-agent.service.d
printf '[Service]\nBindReadOnlyPaths=/var/lib/fakelogind/seats:/run/systemd/seats /var/lib/fakelogind/sessions:/run/systemd/sessions\n' > /etc/systemd/system/wei-agent.service.d/seat.conf
systemctl daemon-reload
systemctl restart wei-agent`, sid))
	for i := 0; i < 50; i++ {
		if _, err := cl.Info(ctx); err == nil {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if out, ok := shOK(name, "pid=$(systemctl show -p MainPID --value wei-agent); ls /proc/$pid/root/run/systemd/sessions"); !ok || !strings.Contains(out, sid) {
		t.Skipf("the agent's unit does not see the seat (this container can't bind mounts for services): %s", out)
	}

	open := func(o api.DesktopOpen) (*api.DesktopOpened, error) {
		o.Target = api.TargetConsole
		return cl.OpenDesktopApp(ctx, o)
	}
	return &consoleBox{name: name, uid: uid, sid: sid, ctx: ctx, cl: cl, asUser: asUser, windowNamed: windowNamed, open: open}
}

// TestPodmanConsoleLaunch starts programs in the graphical session of a
// user's own screen, through the real agent in a container that runs systemd:
// the real logind (the lock), the real user manager (where the programs go),
// real processes and cgroups, and an X server that is the "screen" (Xvfb,
// :9, a session of the user). Only one thing is made up: a container has no
// seat, so logind's files of the seat are a copy of the real ones with seat0
// written in, which the agent's unit sees in place of the real directories.
// The container gets CAP_SYS_PTRACE because a VM's root has it: the agent reads the
// environment of the session's programs, and a root without it is refused (the
// agent says so). What a real VM adds (a seat with a VT, a desktop that tells logind about its
// lock) is for e2e/scenarios/vm_console_launch.star.
func TestPodmanConsoleLaunch(t *testing.T) {
	box := newConsoleBox(t)
	name, uid, sid, ctx, cl, asUser, windowNamed, open := box.name, box.uid, box.sid, box.ctx, box.cl, box.asUser, box.windowNamed, box.open
	// --- the menu of the session's user, with no windows ---
	apps, err := cl.FindApps(ctx, api.DesktopAppsQuery{Target: api.TargetConsole, Query: "xterm"})
	if err != nil || len(apps.Apps) == 0 {
		t.Fatalf("%v %+v", err, apps)
	}
	var xterm string
	for _, a := range apps.Apps {
		if a.ID == "debian-xterm" {
			xterm = a.ID
		}
		if a.Running || len(a.Windows) != 0 {
			t.Errorf("an application of a console with windows: %+v", a)
		}
	}
	if xterm == "" {
		t.Fatalf("xterm is not in the menu: %+v", apps.Apps)
	}

	// --- an application of the menu starts in the user's manager, on the screen's display ---
	o, err := open(api.DesktopOpen{App: xterm, WaitMS: 2500})
	if err != nil || o.Outcome != api.OpenStarted || o.User != "vagrant" || !o.Running || o.PID <= 0 {
		t.Fatalf("%v %+v", err, o)
	}
	pid := strconv.Itoa(o.PID)
	cg := sh(t, name, "cat /proc/"+pid+"/cgroup")
	if !strings.Contains(cg, "user@"+uid+".service/app.slice/") {
		t.Errorf("the program is not in the user's manager: %s", cg)
	}
	env := sh(t, name, "tr '\\0' '\\n' < /proc/"+pid+"/environ")
	for _, want := range []string{"DISPLAY=:9", "XDG_CURRENT_DESKTOP=TestWM", "XDG_RUNTIME_DIR=/run/user/" + uid, "HOME=/home/vagrant", "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/" + uid + "/bus"} {
		if !strings.Contains("\n"+env+"\n", "\n"+want+"\n") {
			t.Errorf("%s is not in the environment of the program:\n%s", want, env)
		}
	}
	if strings.Contains(env, "WAYLAND_DISPLAY") || strings.Contains(env, "INVOCATION_ID=") && strings.Contains(env, "wei-agent") {
		t.Errorf("the agent's own desktop or unit leaked into the program:\n%s", env)
	}
	if u := sh(t, name, "ps -o user= -p "+pid); u != "vagrant" {
		t.Errorf("the program runs as %q", u)
	}
	deadline := time.Now().Add(15 * time.Second)
	for !windowNamed("xterm") && time.Now().Before(deadline) {
		time.Sleep(300 * time.Millisecond)
	}
	if !windowNamed("xterm") {
		out, _ := asUser("xwininfo -root -tree")
		t.Fatalf("no window of xterm on the screen:\n%s", out)
	}

	// --- the agent restarting leaves it running ---
	sh(t, name, "systemctl restart wei-agent")
	time.Sleep(time.Second)
	if _, ok := shOK(name, "kill -0 "+pid); !ok {
		t.Fatal("the program ended with the agent's restart")
	}
	for i := 0; i < 50; i++ {
		if _, err := cl.Info(ctx); err == nil {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}

	// --- a command, for the machine's own user ---
	o, err = open(api.DesktopOpen{Command: []string{"xterm", "-T", "cmdterm", "-e", "sleep", "600"}, CommandUser: "vagrant", WaitMS: 2500})
	if err != nil || o.Outcome != api.OpenStarted {
		t.Fatalf("%v %+v", err, o)
	}
	deadline = time.Now().Add(15 * time.Second)
	for !windowNamed("cmdterm") && time.Now().Before(deadline) {
		time.Sleep(300 * time.Millisecond)
	}
	if !windowNamed("cmdterm") {
		tree, _ := asUser("xwininfo -root -tree")
		ps, _ := shOK(name, "ps -eo user,pid,args | grep -E 'xterm|Xvfb' | grep -v grep; cat /proc/$(pgrep -f 'cmdterm' | head -1)/cgroup; tr '\\0' '\\n' < /proc/$(pgrep -f 'xterm -T cmdterm' | head -1)/environ | grep -E 'DISPLAY|XAUTH|HOME|USER'")
		t.Fatalf("no window of the command\n%s\n%s", tree, ps)
	}
	for _, cu := range []string{"", "somebody"} {
		if _, err := open(api.DesktopOpen{Command: []string{"xterm"}, CommandUser: cu}); !errors.Is(err, ErrOtherUser) {
			t.Errorf("command for %q: %v", cu, err)
		}
	}

	// --- a program that fails says why ---
	o, err = open(api.DesktopOpen{Command: []string{"sh", "-c", "echo oops from the program; exit 3"}, CommandUser: "vagrant", WaitMS: 5000})
	if err != nil || o.Outcome != api.OpenExited || o.ExitCode != 3 || !strings.Contains(o.Output, "oops from the program") {
		t.Fatalf("%v %+v", err, o)
	}
	if _, err := open(api.DesktopOpen{App: "no-such-application"}); err == nil || !strings.Contains(err.Error(), "no application") {
		t.Fatalf("an unknown application: %v", err)
	}

	// --- a lock logind knows of: nothing starts behind it; the menu is still listed ---
	lock := func(on bool) {
		sh(t, name, fmt.Sprintf("busctl call org.freedesktop.login1 /org/freedesktop/login1/session/%s org.freedesktop.login1.Session SetLockedHint b %v", sid, on))
	}
	lock(true)
	if _, err := open(api.DesktopOpen{App: xterm, WaitMS: 500}); !errors.Is(err, ErrSecureDesktop) {
		t.Fatalf("behind the lock: %v", err)
	}
	if _, err := cl.FindApps(ctx, api.DesktopAppsQuery{Target: api.TargetConsole}); err != nil {
		t.Fatalf("the menu behind the lock: %v", err)
	}
	lock(false)
	if o, err = open(api.DesktopOpen{App: xterm, WaitMS: 500}); err != nil || o.Outcome != api.OpenStarted {
		t.Fatalf("after the unlock: %v %+v", err, o)
	}

	// --- nobody on the screen ---
	sh(t, name, "printf 'IS_SEAT0=1\\n' > /var/lib/fakelogind/seats/seat0")
	if _, err := open(api.DesktopOpen{App: xterm}); !errors.Is(err, ErrNoSession) {
		t.Fatalf("nobody signed in: %v", err)
	}
	sh(t, name, fmt.Sprintf("printf 'IS_SEAT0=1\\nACTIVE=%[1]s\\nSESSIONS=%[1]s\\n' > /var/lib/fakelogind/seats/seat0", sid))

	// --- a text login on the screen (the session's type says so) ---
	sh(t, name, fmt.Sprintf("sed -i 's/^TYPE=x11/TYPE=tty/' /var/lib/fakelogind/sessions/%s", sid))
	if _, err := open(api.DesktopOpen{App: xterm}); !errors.Is(err, ErrNoGraphicalSession) {
		t.Fatalf("a text console: %v", err)
	}
	sh(t, name, fmt.Sprintf("sed -i 's/^TYPE=tty/TYPE=x11/' /var/lib/fakelogind/sessions/%s", sid))

	// --- without a manager of the user's own: a process in the session's scope ---
	sh(t, name, "systemctl stop user@"+uid+".service")
	for i := 0; i < 25; i++ {
		if _, ok := shOK(name, "test -S /run/user/"+uid+"/systemd/private"); !ok {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	o, err = open(api.DesktopOpen{Command: []string{"xterm", "-T", "inscope", "-e", "sleep", "600"}, CommandUser: "vagrant", WaitMS: 2500})
	if err != nil || o.Outcome != api.OpenStarted {
		t.Fatalf("without a manager: %v %+v", err, o)
	}
	cg = sh(t, name, "cat /proc/"+strconv.Itoa(o.PID)+"/cgroup")
	if !strings.Contains(cg, "session-"+sid+".scope") {
		t.Errorf("the program is not in the session's scope: %s", cg)
	}
	deadline = time.Now().Add(15 * time.Second)
	for !windowNamed("inscope") && time.Now().Before(deadline) {
		time.Sleep(300 * time.Millisecond)
	}
	if !windowNamed("inscope") {
		t.Fatal("no window of the program started in the scope")
	}
	sh(t, name, "systemctl restart wei-agent")
	time.Sleep(time.Second)
	if _, ok := shOK(name, "kill -0 "+strconv.Itoa(o.PID)); !ok {
		t.Fatal("the program in the session's scope ended with the agent's restart")
	}
	for i := 0; i < 50; i++ { // the agent is back
		if _, err := cl.Info(ctx); err == nil {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}

	// --- the same answer for a program that ends, with no manager of the user: its status and what it printed ---
	o, err = open(api.DesktopOpen{Command: []string{"sh", "-c", "echo oops from the fallback; exit 4"}, CommandUser: "vagrant", WaitMS: 5000})
	if err != nil || o.Outcome != api.OpenExited || o.ExitCode != 4 || !strings.Contains(o.Output, "oops from the fallback") {
		t.Fatalf("an ending program in the session's scope: %v %+v", err, o)
	}
}

// TestPodmanConsoleBesideOurDesktop has our own desktop (a Wayland compositor
// of the agent, with a private bus of its own) and the console's session (an X
// display, the user's own bus) of the same user at once, and starts a program
// that runs once per bus. The answer for each screen must be true for that
// screen: the copy started on the console is not found by the copy started on
// the desktop (different bus: it opens its own window there), and a second start
// on the console meets the console's copy and ends at once, which the reply
// says (exited, status 0), with no new window on either screen.
func TestPodmanConsoleBesideOurDesktop(t *testing.T) {
	box := newConsoleBox(t)
	name, ctx, cl, windowNamed := box.name, box.ctx, box.cl, box.windowNamed

	bin := filepath.Join(scratch(t), "singleton")
	cmd := exec.Command("go", "build", "-trimpath", "-o", bin, "./testdata/singleton")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the test program: %v\n%s", err, out)
	}
	podman(t, "cp", bin, name+":/usr/local/bin/singleton")
	sh(t, name, `chmod 755 /usr/local/bin/singleton
printf '[Desktop Entry]\nType=Application\nName=Singleton\nExec=/usr/local/bin/singleton\n' > /usr/share/applications/singleton.desktop`)

	st, err := cl.StartDesktop(ctx, api.DesktopRequest{User: "vagrant", Width: 1024, Height: 768})
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(st.RuntimeDir, "/run/user/") {
		t.Fatalf("our desktop uses the user's own runtime directory: %s", st.RuntimeDir)
	}
	onX := func() int {
		out, _ := box.asUser("xwininfo -root -tree")
		return strings.Count(out, `"singleton-x11"`)
	}
	onDesktop := func() int {
		w, err := cl.DesktopWindows(ctx)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, win := range w.Windows {
			if win.Title == "singleton-wayland" {
				n++
			}
		}
		return n
	}
	waitFor := func(what string, f func() bool) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for !f() && time.Now().Before(deadline) {
			time.Sleep(300 * time.Millisecond)
		}
		if !f() {
			t.Fatalf("%s", what)
		}
	}

	// 1. On the console: started, and its window is on the X display only.
	o, err := box.open(api.DesktopOpen{App: "singleton", WaitMS: 3000})
	if err != nil || o.Outcome != api.OpenStarted || !o.Running {
		t.Fatalf("%v %+v", err, o)
	}
	waitFor("no window of the console's copy on the X display", func() bool { return onX() == 1 })
	if n := onDesktop(); n != 0 {
		t.Fatalf("the console's program opened %d windows on our desktop", n)
	}

	// 2. On our desktop: the console's copy owns its name on another bus, so
	// this one opens its own window, on the desktop and not on the X display.
	d, err := cl.OpenDesktopApp(ctx, api.DesktopOpen{App: "singleton", WaitMS: 15000})
	if err != nil {
		t.Fatal(err)
	}
	if d.Outcome != api.OpenWindow || d.Window == nil || d.Window.Title != "singleton-wayland" {
		t.Fatalf("our desktop was answered with %+v", d)
	}
	if onX() != 1 || onDesktop() != 1 {
		t.Fatalf("windows: X %d, desktop %d", onX(), onDesktop())
	}

	// 3. On the console again: it meets the console's copy (not the desktop's)
	// and ends at once; the answer says so and nothing new is on any screen.
	o, err = box.open(api.DesktopOpen{App: "singleton", WaitMS: 5000})
	if err != nil || o.Outcome != api.OpenExited || o.ExitCode != 0 || o.Running {
		t.Fatalf("the second start on the console: %v %+v", err, o)
	}
	time.Sleep(time.Second)
	if onX() != 1 || onDesktop() != 1 {
		t.Fatalf("windows after the second console start: X %d, desktop %d", onX(), onDesktop())
	}

	// 4. On our desktop again: its own copy is found; nothing new on either screen.
	if _, err := cl.OpenDesktopApp(ctx, api.DesktopOpen{App: "singleton", WaitMS: 5000}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	if onX() != 1 || onDesktop() != 1 {
		t.Fatalf("windows after the second desktop start: X %d, desktop %d", onX(), onDesktop())
	}
	_ = windowNamed
}
