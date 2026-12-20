//go:build podman

package host

import (
	"context"
	"errors"
	"net"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/screen/spiceserver/probe"
)

// Real programs: starting applications and getting their windows, finding
// them, switching between them and closing them.
func TestPodmanDesktopWindows(t *testing.T) {
	base := appsImage(t)
	browsers := ensureImage(t, "localhost/wei-agent-test-browsers", "testdata/browsers.Containerfile", "BASE="+base)
	img := ensureImage(t, "localhost/wei-agent-test-windows", "testdata/windows.Containerfile", "BASE="+browsers)
	buildAgents(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	name := containerPrefix + "windows-" + rnd()
	podman(t, "run", "-d", "--init", "--name", name, "--shm-size=512m", img, "sleep", "86400")
	t.Cleanup(func() { exec.Command("podman", "rm", "-f", "-t", "0", name).Run() })
	cl, _, err := NewManager(podmanExec{}, WithClientOptions(Options{CallTimeout: 15 * time.Second}), WithBinary(func() ([]byte, error) { return binV2, nil })).Ensure(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cl.SetUser(ctx, api.UserRequest{Name: "vagrant"}); err != nil {
		t.Fatal(err)
	}
	// browsers in a container: no sandbox, no GPU, no first-run pages
	sh(t, name, "mkdir -p /etc/chromium.d && echo 'export CHROMIUM_FLAGS=\"$CHROMIUM_FLAGS --no-sandbox --disable-gpu --no-first-run --user-data-dir=/tmp/chr\"' > /etc/chromium.d/test && "+
		"mkdir -p /usr/lib/firefox-esr/distribution && echo '{\"policies\":{\"DontCheckDefaultBrowser\":true,\"OverrideFirstRunPage\":\"\",\"OverridePostUpdatePage\":\"\",\"DisableTelemetry\":true}}' > /usr/lib/firefox-esr/distribution/policies.json")
	if _, err := cl.StartDesktop(ctx, api.DesktopRequest{User: "vagrant", Width: 1280, Height: 800}); err != nil {
		t.Fatal(err)
	}

	open := func(t *testing.T, o api.DesktopOpen) *api.DesktopOpened {
		t.Helper()
		start := time.Now()
		res, err := cl.OpenDesktopApp(ctx, o)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("open %v: %s via %q after %v (pid %d, running %v, exited %v %d %q)", o.App+strings.Join(o.Command, " "), res.Outcome, res.Via,
			time.Since(start).Round(time.Millisecond), res.PID, res.Running, res.Exited, res.ExitCode, res.Output)
		if res.Window != nil {
			w := res.Window
			t.Logf("  window %d %q app_id %q: app %q (%s) also %v process %s pid %d", w.ID, w.Title, w.AppID, w.App, w.AppMatch, w.AppAlso, w.Process, w.PID)
		}
		return res
	}
	windows := func(t *testing.T) *api.DesktopWindows {
		t.Helper()
		ws, err := cl.DesktopWindows(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return ws
	}
	closeAll := func(prog string) {
		exec.Command("podman", "exec", name, "pkill", "-u", "vagrant", "-f", prog).Run()
		time.Sleep(time.Second)
	}
	lastUsed := func(ws *api.DesktopWindows) uint32 {
		var best api.DesktopWindow
		for _, w := range ws.Windows {
			if w.LastUse > best.LastUse {
				best = w
			}
		}
		return best.ID
	}

	t.Run("foot twice", func(t *testing.T) {
		defer closeAll("foot")
		a := open(t, api.DesktopOpen{App: "foot", WaitMS: 20000})
		if a.Outcome != api.OpenWindow || a.Window.App != "foot" || a.Window.AppMatch != api.MatchID {
			t.Fatalf("%+v", a)
		}
		b := open(t, api.DesktopOpen{App: "foot", WaitMS: 20000})
		if b.Outcome != api.OpenWindow || b.Window.ID == a.Window.ID || b.Window.App != "foot" {
			t.Fatalf("a second foot is a second window of its own: %+v", b)
		}
		// found: running, both windows
		res, err := cl.FindApps(ctx, api.DesktopAppsQuery{Query: "terminal"})
		if err != nil || len(res.Apps) == 0 || res.Apps[0].ID != "foot" || !res.Apps[0].Running || len(res.Apps[0].Windows) != 2 {
			t.Fatalf("%v %+v", err, res)
		}
		// the order of use: the second one was used last
		ws := windows(t)
		if lastUsed(ws) != b.Window.ID {
			t.Fatalf("the window used last should be %d: %+v", b.Window.ID, ws.Windows)
		}
		sw, err := cl.SwitchWindow(ctx, api.WindowSwitch{ID: a.Window.ID})
		if err != nil || sw.Focus.ID != a.Window.ID || !sw.Focus.Focused || len(sw.Children) != 0 {
			t.Fatalf("%v %+v", err, sw)
		}
		ws = windows(t)
		if lastUsed(ws) != a.Window.ID || ws.Windows[len(ws.Windows)-1].ID != a.Window.ID {
			t.Fatalf("after the switch %d should be on top and used last: %+v", a.Window.ID, ws.Windows)
		}
		// the list can be waited on
		rev := ws.Revision
		done := make(chan *api.DesktopWindows, 1)
		go func() {
			w, _ := cl.WatchWindows(ctx, api.WindowsWatch{After: rev, WaitMS: 10000})
			done <- w
		}()
		time.Sleep(300 * time.Millisecond)
		if _, err := cl.SwitchWindow(ctx, api.WindowSwitch{ID: b.Window.ID}); err != nil {
			t.Fatal(err)
		}
		select {
		case w := <-done:
			if w == nil || w.Revision == rev {
				t.Fatalf("%+v", w)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the watch did not return when the windows changed")
		}
		for _, id := range []uint32{a.Window.ID, b.Window.ID} {
			c, err := cl.CloseWindow(ctx, api.WindowClose{ID: id, WaitMS: 5000})
			if err != nil || c.Outcome != api.CloseClosed {
				t.Fatalf("%v %+v", err, c)
			}
		}
		if _, err := cl.CloseWindow(ctx, api.WindowClose{ID: a.Window.ID}); !errors.Is(err, ErrNoWindow) {
			t.Fatalf("%v", err)
		}
	})

	// libadwaita (GNOME Text Editor) asks "Save changes?" inside the window, as
	// a part of it: there is no second window, and the answer says so.
	t.Run("gtk4 text editor with unsaved text", func(t *testing.T) {
		defer closeAll("gnome-text-editor")
		o := open(t, api.DesktopOpen{App: "org.gnome.TextEditor", WaitMS: 30000})
		if o.Outcome != api.OpenWindow || o.Window.App != "org.gnome.TextEditor" {
			t.Fatalf("%+v", o)
		}
		time.Sleep(2 * time.Second)
		viewer := &probe.Client{Dial: func() (net.Conn, error) { return cl.DialDesktop(ctx) }}
		if err := viewer.Connect(); err != nil {
			t.Fatal(err)
		}
		defer viewer.Close()
		typeKeys(viewer, "some unsaved text")
		time.Sleep(time.Second)
		c, err := cl.CloseWindow(ctx, api.WindowClose{ID: o.Window.ID, WaitMS: 4000})
		if err != nil {
			t.Fatal(err)
		}
		if c.Outcome != api.CloseNothing || c.Window == nil || c.Window.ID != o.Window.ID || len(c.Dialogs) != 0 {
			t.Fatalf("a dialog inside the window is not a window: %+v", c)
		}
		// the dialog is there to see: the window is still open, and a picture of it shows
		pic, err := cl.CaptureDesktop(ctx, api.DesktopCaptureRequest{Window: o.Window.ID})
		if err != nil || pic.Width < 100 {
			t.Fatalf("%v %+v", err, pic)
		}
	})

	// A GTK 4 alert dialog is a window of its own: transient for the window,
	// and modal.
	t.Run("gtk4 dialog window", func(t *testing.T) {
		defer closeAll("unsaved.py")
		if out, err := exec.Command("podman", "cp", "testdata/unsaved.py", name+":/tmp/unsaved.py").CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		sh(t, name, "chmod 644 /tmp/unsaved.py")
		o := open(t, api.DesktopOpen{Command: []string{"python3", "/tmp/unsaved.py", "--find"}, WaitMS: 30000})
		if o.Outcome != api.OpenWindow {
			t.Fatalf("%+v", o)
		}
		// the program has a window "Unsaved text" and a child "Find"
		var main, find api.DesktopWindow
		for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
			main, find = api.DesktopWindow{}, api.DesktopWindow{}
			for _, w := range windows(t).Windows {
				switch {
				case w.Title == "Unsaved text":
					main = w
				case w.Title == "Find":
					find = w
				}
			}
			if main.ID != 0 && find.ID != 0 {
				break
			}
		}
		if main.ID == 0 || find.ID == 0 || find.ParentID != main.ID {
			t.Fatalf("main %+v find %+v", main, find)
		}
		t.Logf("window %d (app %q %s, process %s), child %d (modal %v)", main.ID, main.App, main.AppMatch, main.Process, find.ID, find.Modal)
		if find.Modal {
			t.Errorf("a window that does not block its parent says it is modal: %+v", find)
		}
		// a switch to the window gives it the keyboard, and lists the child
		sw, err := cl.SwitchWindow(ctx, api.WindowSwitch{ID: main.ID})
		if err != nil || sw.Focus.ID != main.ID || len(sw.Children) != 1 || sw.Children[0].ID != find.ID {
			t.Fatalf("%v %+v", err, sw)
		}
		// closing it asks a question in a window of its own
		c, err := cl.CloseWindow(ctx, api.WindowClose{ID: main.ID, WaitMS: 8000})
		if err != nil {
			t.Fatal(err)
		}
		if c.Outcome != api.CloseDialog || len(c.Dialogs) != 1 || c.Dialogs[0].ParentID == 0 {
			t.Fatalf("%+v", c)
		}
		d := c.Dialogs[0]
		t.Logf("the dialog is %d %q, child of %d, modal %v", d.ID, d.Title, d.ParentID, d.Modal)
		if !d.Modal {
			t.Errorf("GTK 4 says its alert dialog is not modal: %+v", d)
		}
		sw, err = cl.SwitchWindow(ctx, api.WindowSwitch{ID: main.ID})
		if err != nil {
			t.Fatal(err)
		}
		if d.Modal && sw.Focus.ID != d.ID {
			t.Errorf("the modal dialog has the keyboard: %+v", sw)
		}
		// Cancel closes it again: the window stays
		if c, err = cl.CloseWindow(ctx, api.WindowClose{ID: d.ID, WaitMS: 5000}); err != nil || c.Outcome != api.CloseClosed {
			t.Fatalf("%v %+v", err, c)
		}
		if windowByID(t, ctx, cl, main.ID).ID == 0 {
			t.Fatal("the window is gone")
		}
	})

	t.Run("qt6 without a desktop entry", func(t *testing.T) {
		qt := "/usr/lib/x86_64-linux-gnu/qt6/examples/widgets/widgets/lineedits/bin/lineedits"
		defer closeAll("lineedits")
		o := open(t, api.DesktopOpen{Command: []string{qt}, WaitMS: 30000})
		if o.Outcome != api.OpenWindow || o.Window.App != "" || o.Window.AppMatch != "" || o.Window.Process != "lineedits" || o.Via == "" {
			t.Fatalf("a program that is not in the menu has no application: %+v", o)
		}
		res, err := cl.FindApps(ctx, api.DesktopAppsQuery{Running: true})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, a := range res.Apps {
			if a.Unlisted && a.Process == "lineedits" && len(a.Windows) == 1 && a.Windows[0] == o.Window.ID {
				found = true
			}
		}
		if !found {
			t.Fatalf("%+v", res.Apps)
		}
		if res, err = cl.FindApps(ctx, api.DesktopAppsQuery{Query: "lineedit"}); err != nil || len(res.Apps) != 1 || !res.Apps[0].Unlisted {
			t.Fatalf("%v %+v", err, res)
		}
	})

	for _, br := range []struct{ label, app, kill string }{{"firefox", "firefox-esr", "firefox"}, {"chromium", "chromium", "chromium"}} {
		br := br
		t.Run(br.label+" started twice", func(t *testing.T) {
			defer closeAll(br.kill)
			a := open(t, api.DesktopOpen{App: br.app, WaitMS: 30000})
			if a.Outcome != api.OpenWindow || a.Window == nil {
				t.Fatalf("%+v", a)
			}
			if a.Window.App != br.app {
				t.Errorf("the window should belong to %s: %+v", br.app, a.Window)
			}
			time.Sleep(3 * time.Second)
			b := open(t, api.DesktopOpen{App: br.app, WaitMS: 30000})
			switch b.Outcome {
			case api.OpenWindow:
				if b.Window.ID == a.Window.ID {
					t.Errorf("a new window with the id of the old one: %+v", b)
				}
			case api.OpenExisting:
				if b.Window.ID != a.Window.ID {
					t.Logf("the window that was shown is another old one: %d", b.Window.ID)
				}
			default:
				t.Errorf("a second start of a running browser ends in %s: %+v", b.Outcome, b)
			}
			// several processes, one application
			res, err := cl.FindApps(ctx, api.DesktopAppsQuery{Query: br.label})
			if err != nil || len(res.Apps) == 0 || !res.Apps[0].Running {
				t.Fatalf("%v %+v", err, res)
			}
			t.Logf("%s runs with windows %v", br.label, res.Apps[0].Windows)
		})
	}
}
