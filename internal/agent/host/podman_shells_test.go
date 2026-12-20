//go:build podman

package host

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// setupSSH makes a key for root in the machine, authorises it for user and
// starts sshd if it does not run (a plain container has no init).
func setupSSH(t *testing.T, ctx context.Context, cl *Client, name, user string, startSSHD bool) {
	t.Helper()
	sh(t, name, "rm -f /root/id /root/id.pub; ssh-keygen -q -t ed25519 -N '' -f /root/id")
	pub := sh(t, name, "cat /root/id.pub")
	if _, err := cl.SetUser(ctx, api.UserRequest{Name: user, AuthorizedKeys: []string{pub}}); err != nil {
		t.Fatal(err)
	}
	if startSSHD {
		sh(t, name, "mkdir -p /run/sshd && ssh-keygen -A >/dev/null && /usr/sbin/sshd")
	}
	for i := 0; i < 50; i++ {
		if _, ok := shOK(name, "ssh-keyscan -T 1 127.0.0.1 >/dev/null 2>&1"); ok {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("sshd does not answer")
}

func sshCmd(name, user string, args ...string) *exec.Cmd {
	a := []string{"exec", "-i", name, "ssh", "-i", "/root/id", "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null",
		"-o", "LogLevel=ERROR", "-o", "BatchMode=yes", user + "@127.0.0.1"}
	return exec.Command("podman", append(a, args...)...)
}

// sshLogin opens the user's login shell, as `ssh machine` does, and runs the
// script in it (read from standard input, so that it is the login shell that
// runs it, and not a command that ssh starts without reading /etc/profile).
func sshLogin(t *testing.T, name, user, script string) string {
	t.Helper()
	cmd := sshCmd(name, user)
	cmd.Stdin = strings.NewReader("echo @@@\n" + script + "\n")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("ssh login %q: %v\n%s", script, err, out.String())
	}
	// a login shell prints the message of the day first
	_, after, _ := strings.Cut(out.String(), "@@@\n")
	return strings.TrimSpace(after)
}

// termExec runs a script in a login shell the way the daemon's terminal does:
// as the user, through exec, with the variables the agent's status lists, and
// XDG_RUNTIME_DIR only because exec has none.
func termExec(t *testing.T, name, user string, st *api.DesktopStatus, script string) string {
	t.Helper()
	args := []string{"exec", "-u", user, "-w", "/home/" + user, "-e", "HOME=/home/" + user, "-e", "XDG_RUNTIME_DIR=" + st.RuntimeDir}
	for k, v := range st.Env {
		args = append(args, "-e", k+"="+v)
	}
	args = append(args, name, "bash", "-lc", script)
	out, err := exec.Command("podman", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("terminal %q: %v\n%s", script, err, out)
	}
	return strings.TrimSpace(string(out))
}

func appIDs(ws *api.DesktopWindows) map[string]int {
	m := map[string]int{}
	for _, w := range ws.Windows {
		m[w.AppID]++
	}
	return m
}

func waitWindows(t *testing.T, ctx context.Context, cl *Client, what string, ok func(map[string]int) bool) *api.DesktopWindows {
	t.Helper()
	var last *api.DesktopWindows
	for end := time.Now().Add(40 * time.Second); time.Now().Before(end); time.Sleep(400 * time.Millisecond) {
		ws, err := cl.DesktopWindows(ctx)
		if err != nil {
			t.Fatal(err)
		}
		last = ws
		if ok(appIDs(ws)) {
			return ws
		}
	}
	t.Fatalf("%s: windows are %+v", what, last)
	return nil
}

// GUI programs typed in any shell of the machine's user open on the desktop:
// in the daemon's terminal (variables from the status), in an ssh login shell
// (the profile script), with the same session bus as the programs the desktop
// starts itself; and none of it is left once the desktop is stopped.
func TestPodmanDesktopShells(t *testing.T) {
	img := appsImage(t)
	buildAgents(t)
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	name := containerPrefix + "shells-" + rnd()
	podman(t, "run", "-d", "--init", "--name", name, img, "sleep", "86400")
	t.Cleanup(func() { exec.Command("podman", "rm", "-f", "-t", "0", name).Run() })
	cl, _, err := NewManager(podmanExec{}, WithClientOptions(Options{CallTimeout: 15 * time.Second}), WithBinary(func() ([]byte, error) { return binV2, nil })).Ensure(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	setupSSH(t, ctx, cl, name, "vagrant", true)
	const profile = "/etc/profile.d/wei-desktop.sh"

	// before the desktop: a login shell has nothing, and there is no file
	if got := sshLogin(t, name, "vagrant", "echo W=[$WAYLAND_DISPLAY] B=[$DBUS_SESSION_BUS_ADDRESS]"); got != "W=[] B=[]" {
		t.Fatalf("before the desktop: %q", got)
	}
	if _, ok := shOK(name, "test -e "+profile); ok {
		t.Fatal("the profile script exists before the desktop was ever started")
	}
	if s, err := cl.Desktop(ctx); err != nil || s.Enabled || s.Running {
		t.Fatalf("%v %+v", err, s)
	}

	st, err := cl.StartDesktop(ctx, api.DesktopRequest{User: "vagrant", Width: 1280, Height: 800})
	if err != nil {
		t.Fatal(err)
	}
	if !st.Enabled || st.ProfileScript != profile || st.DBusAddress == "" || len(st.Missing) != 0 || !strings.HasPrefix(st.Env["WAYLAND_DISPLAY"], "/run/") {
		t.Fatalf("%+v", st)
	}
	bus := st.DBusAddress

	// an ssh login shell has the variables, and nothing that the system set is replaced
	got := sshLogin(t, name, "vagrant", "echo W=$WAYLAND_DISPLAY; echo B=$DBUS_SESSION_BUS_ADDRESS; echo G=$GDK_BACKEND; echo R=$XDG_RUNTIME_DIR; echo D=[$DISPLAY]")
	for _, want := range []string{"W=" + st.Env["WAYLAND_DISPLAY"], "B=" + bus, "G=wayland", "D=[]"} {
		if !strings.Contains(got, want) {
			t.Errorf("ssh login shell lacks %q:\n%s", want, got)
		}
	}
	// a shell that has a display already (ssh -X, a real desktop) is left alone
	if got := sshLogin(t, name, "vagrant", "env -i PATH=/usr/bin:/bin HOME=/home/vagrant DISPLAY=:7 sh -lc 'echo [$WAYLAND_DISPLAY]'"); got != "[]" {
		t.Errorf("a shell with DISPLAY: %q", got)
	}
	if got := sshLogin(t, name, "vagrant", "env -i PATH=/usr/bin:/bin HOME=/home/vagrant sh -lc 'echo [$WAYLAND_DISPLAY]'"); got != "["+st.Env["WAYLAND_DISPLAY"]+"]" {
		t.Errorf("a login shell with a clean environment: %q", got)
	}

	// foot and a GTK program that needs the bus, typed in the ssh shell
	ssh := sshCmd(name, "vagrant")
	ssh.Stdin = strings.NewReader("foot -a from-ssh >/tmp/ssh-foot.log 2>&1 &\ngtk4-demo >/tmp/ssh-gtk.log 2>&1 &\nsleep 60\n")
	if err := ssh.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { ssh.Process.Kill(); ssh.Wait() }()
	ws := waitWindows(t, ctx, cl, "programs started from ssh", func(m map[string]int) bool { return m["from-ssh"] == 1 && m["org.gtk.Demo4"] == 1 })
	t.Logf("from ssh: %+v", ws.Windows)

	// and in the terminal of the daemon
	if got := termExec(t, name, "vagrant", st, "echo $WAYLAND_DISPLAY; echo $XDG_RUNTIME_DIR; echo $DBUS_SESSION_BUS_ADDRESS"); got != st.Env["WAYLAND_DISPLAY"]+"\n"+st.RuntimeDir+"\n"+bus {
		t.Fatalf("terminal variables: %q", got)
	}
	termExec(t, name, "vagrant", st, "foot -a from-terminal >/tmp/term-foot.log 2>&1 & gtk3-demo >/tmp/term-gtk3.log 2>&1 & sleep 1")
	ws = waitWindows(t, ctx, cl, "programs started from the terminal", func(m map[string]int) bool { return m["from-terminal"] == 1 && m["org.gtk.Demo3"]+m["gtk3-demo"] >= 1 })
	t.Logf("from the terminal: %+v", ws.Windows)

	// the launcher and a shell have one session bus: what a program started by
	// the desktop registers is seen from the shell
	if err := cl.LaunchDesktopApp(ctx, api.DesktopLaunch{App: "org.gtk.WidgetFactory4"}); err != nil {
		t.Fatal(err)
	}
	waitWindows(t, ctx, cl, "widget factory", func(m map[string]int) bool { return m["org.gtk.WidgetFactory4"] == 1 })
	// who is on the bus, by program: every connection's process
	who := `for c in 1 2 3 4 5 6 7 8 9; do pid=$(dbus-send --session --dest=org.freedesktop.DBus --print-reply /org/freedesktop/DBus org.freedesktop.DBus.GetConnectionUnixProcessID string:":1.$c" 2>/dev/null | awk '/uint32/{print $2}'); [ -n "$pid" ] && [ -r /proc/$pid/cmdline ] && echo "conn $c: $(tr '\0' ' ' < /proc/$pid/cmdline | cut -c1-80)"; done; true`
	var onBus string
	for i := 0; i < 20; i++ {
		onBus = sshLogin(t, name, "vagrant", who)
		if strings.Contains(onBus, "widget-factory") && strings.Contains(onBus, "gtk4-demo") {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Logf("on the bus, seen from ssh:\n%s", onBus)
	if !strings.Contains(onBus, "widget-factory") || !strings.Contains(onBus, "gtk4-demo") {
		t.Errorf("an ssh shell's bus lacks the program the launcher started, or the one ssh started:\n%s", onBus)
	}
	if fromTerm := termExec(t, name, "vagrant", st, who); !strings.Contains(fromTerm, "widget-factory") || !strings.Contains(fromTerm, "gtk3-demo") || !strings.Contains(fromTerm, "gtk4-demo") {
		t.Errorf("the terminal's bus lacks programs of the launcher, of ssh or of itself:\n%s", fromTerm)
	}
	launched := sshLogin(t, name, "vagrant", "echo $DBUS_SESSION_BUS_ADDRESS")
	if launched != bus {
		t.Errorf("ssh shell has bus %q, the desktop %q", launched, bus)
	}

	// stopping on purpose removes it all
	ssh.Process.Kill()
	ssh.Wait()
	if err := cl.StopDesktop(ctx); err != nil {
		t.Fatal(err)
	}
	if s, err := cl.Desktop(ctx); err != nil || s.Enabled || s.Running || s.ProfileScript != "" {
		t.Fatalf("after the stop: %v %+v", err, s)
	}
	if _, ok := shOK(name, "test -e "+profile); ok {
		t.Error("the profile script is still there after the stop")
	}
	if got := sshLogin(t, name, "vagrant", "echo W=[$WAYLAND_DISPLAY] B=[$DBUS_SESSION_BUS_ADDRESS]"); got != "W=[] B=[]" {
		t.Errorf("a login shell after the stop: %q", got)
	}
	// it stays stopped
	time.Sleep(5 * time.Second)
	if s, _ := cl.Desktop(ctx); s.Running {
		t.Error("a stopped desktop was started again")
	}

	// enabled again, a kill is followed by a start: shells keep working
	if _, err := cl.StartDesktop(ctx, api.DesktopRequest{User: "vagrant", Width: 1280, Height: 800}); err != nil {
		t.Fatal(err)
	}
	if got := sshLogin(t, name, "vagrant", "echo $WAYLAND_DISPLAY"); got != st.Env["WAYLAND_DISPLAY"] {
		t.Fatalf("%q", got)
	}
	sh(t, name, "pkill -9 -f '[d]esktop run'")
	var back *api.DesktopStatus
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(500 * time.Millisecond) {
		if s, err := cl.Desktop(ctx); err == nil && s.Running && len(s.Notes) > 0 {
			back = s
			break
		}
	}
	if back == nil {
		t.Fatal("the desktop did not come back after a kill")
	}
	if got := sshLogin(t, name, "vagrant", "echo $WAYLAND_DISPLAY"); got != st.Env["WAYLAND_DISPLAY"] {
		t.Fatalf("after the restart: %q", got)
	}
}

// A machine without D-Bus says so; nothing installs it by itself; one explicit
// call installs it with the machine's own package manager (apt, dnf, apk here),
// and a failure tells why.
func TestPodmanInstallDesktopDeps(t *testing.T) {
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skip("podman not available")
	}
	buildAgents(t)
	for _, d := range distros {
		d := d
		t.Run(d.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			name := startContainer(t, d)
			if _, ok := shOK(name, "command -v dbus-daemon"); ok {
				t.Skipf("%s already has dbus-daemon", d.image)
			}
			cl, _, err := NewManager(podmanExec{}, WithClientOptions(Options{CallTimeout: 15 * time.Second}), WithBinary(func() ([]byte, error) { return binV2, nil })).Ensure(ctx, name)
			if err != nil {
				t.Fatal(err)
			}
			if s, err := cl.Desktop(ctx); err != nil || len(s.Missing) != 1 || s.Missing[0] != api.DesktopDepDBus {
				t.Fatalf("%v %+v", err, s)
			}
			time.Sleep(3 * time.Second) // the agent's watcher has had its turns: it installs nothing
			if _, ok := shOK(name, "command -v dbus-daemon"); ok {
				t.Fatal("D-Bus was installed without being asked")
			}
			if d.name == "alpine" {
				// a package manager that cannot reach its repositories: the output says so
				sh(t, name, "cp /etc/apk/repositories /tmp/repos; echo http://127.0.0.1:1/none > /etc/apk/repositories")
				_, err := cl.InstallDesktopDeps(ctx)
				var re *RemoteError
				if err == nil || !errors.As(err, &re) || !strings.Contains(re.Message, "apk") || !strings.Contains(re.Message, "127.0.0.1") {
					t.Fatalf("a failing install: %v", err)
				}
				t.Logf("failure: %v", err)
				sh(t, name, "cp /tmp/repos /etc/apk/repositories")
			}
			res, err := cl.InstallDesktopDeps(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%s installed with %s", d.name, res.Manager)
			if len(res.Installed) != 1 || res.Installed[0] != api.DesktopDepDBus || res.Manager == "" {
				t.Fatalf("%+v", res)
			}
			if out, ok := shOK(name, "dbus-daemon --version | head -1"); !ok || !strings.Contains(out, "D-Bus") {
				t.Fatalf("dbus-daemon does not run: %s", out)
			}
			if s, err := cl.Desktop(ctx); err != nil || len(s.Missing) != 0 {
				t.Fatalf("%v %+v", err, s)
			}
			// nothing left to do
			if res, err := cl.InstallDesktopDeps(ctx); err != nil || len(res.Installed) != 0 {
				t.Fatalf("%v %+v", err, res)
			}
		})
	}
}

// Programs of every toolkit draw on the desktop with WAYLAND_DISPLAY as an
// absolute path and an XDG_RUNTIME_DIR that is not the desktop's: the situation
// of a shell on a machine where logind made /run/user/UID. Each program is
// started the way the daemon's terminal starts a shell command.
func TestPodmanDesktopToolkits(t *testing.T) {
	base := appsImage(t)
	img := ensureImage(t, "localhost/wei-agent-test-browsers", "testdata/browsers.Containerfile", "BASE="+base)
	buildAgents(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	name := containerPrefix + "tk-" + rnd()
	podman(t, "run", "-d", "--init", "--name", name, "--shm-size=512m", img, "sleep", "86400")
	t.Cleanup(func() { exec.Command("podman", "rm", "-f", "-t", "0", name).Run() })
	cl, _, err := NewManager(podmanExec{}, WithClientOptions(Options{CallTimeout: 15 * time.Second}), WithBinary(func() ([]byte, error) { return binV2, nil })).Ensure(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cl.SetUser(ctx, api.UserRequest{Name: "vagrant"}); err != nil {
		t.Fatal(err)
	}
	st, err := cl.StartDesktop(ctx, api.DesktopRequest{User: "vagrant", Width: 1280, Height: 800})
	if err != nil {
		t.Fatal(err)
	}
	// a runtime directory that is not ours, as logind's would be
	sh(t, name, "mkdir -p /tmp/xdg-other && chown vagrant:vagrant /tmp/xdg-other && chmod 700 /tmp/xdg-other")
	other := *st
	other.RuntimeDir = "/tmp/xdg-other"
	qt := "/usr/lib/x86_64-linux-gnu/qt6/examples/widgets/widgets/lineedits/bin/lineedits"
	for _, p := range []struct{ label, cmd, kill string }{
		{"foot", "foot", "foot"},
		{"gtk3", "gtk3-demo", "gtk3-demo"},
		{"gtk4", "gtk4-demo", "gtk4-demo"},
		{"qt6", qt, "lineedits"},
		{"firefox", "firefox-esr --no-remote --profile /tmp/ff-profile about:blank", "firefox-esr"},
		{"chromium", "chromium --no-sandbox --disable-gpu --user-data-dir=/tmp/chr-data --no-first-run about:blank", "chromium"},
	} {
		p := p
		t.Run(p.label, func(t *testing.T) {
			before := map[uint32]bool{}
			ws, err := cl.DesktopWindows(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range ws.Windows {
				before[w.ID] = true
			}
			sh(t, name, "rm -rf /tmp/ff-profile /tmp/chr-data; mkdir -p /tmp/ff-profile && chown -R vagrant:vagrant /tmp/ff-profile")
			termExec(t, name, "vagrant", &other, "nohup "+p.cmd+" >/tmp/tk-"+p.label+".log 2>&1 &\nsleep 0.5")
			var got *api.DesktopWindow
			for end := time.Now().Add(75 * time.Second); got == nil && time.Now().Before(end); time.Sleep(500 * time.Millisecond) {
				ws, err := cl.DesktopWindows(ctx)
				if err != nil {
					t.Fatal(err)
				}
				for i, w := range ws.Windows {
					if !before[w.ID] && w.Width > 50 {
						got = &ws.Windows[i]
					}
				}
			}
			log := sh(t, name, "tail -c 1500 /tmp/tk-"+p.label+".log")
			if got == nil {
				t.Errorf("%s did not open a window with an absolute WAYLAND_DISPLAY and XDG_RUNTIME_DIR=/tmp/xdg-other; its output:\n%s", p.label, log)
			} else {
				t.Logf("%s: window %q app id %q %dx%d", p.label, got.Title, got.AppID, got.Width, got.Height)
			}
			shOK(name, "pkill -u vagrant -f "+p.kill)
			for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
				if ws, err := cl.DesktopWindows(ctx); err == nil && len(ws.Windows) == len(before) {
					break
				}
			}
		})
	}
}
