//go:build !windows

package desktop

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/screen/compositor"
	"github.com/moriyoshi/wei/internal/screen/compositor/wltest"
)

// A desktop with a real compositor, and programs that are test goroutines
// with Wayland connections of their own.
type testDesk struct {
	d    *state
	path string
	dir  string
}

func newTestDesk(t *testing.T, entries map[string]string) *testDesk {
	t.Helper()
	dir := t.TempDir()
	data := filepath.Join(dir, "share")
	if err := os.MkdirAll(filepath.Join(data, "applications"), 0o755); err != nil {
		t.Fatal(err)
	}
	for id, body := range entries {
		if err := os.WriteFile(filepath.Join(data, "applications", id+".desktop"), []byte(strings.ReplaceAll(body, "@DIR@", dir)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("XDG_DATA_HOME", data)
	t.Setenv("XDG_DATA_DIRS", filepath.Join(dir, "none"))
	t.Setenv("LANG", "C")
	comp := compositor.New(compositor.Config{Width: 800, Height: 600, Fonts: []string{}}, nil)
	sock := filepath.Join(dir, "wl")
	if err := comp.Listen(sock); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { comp.Run(ctx); close(done) }()
	l := &Launcher{Env: func() []string { return os.Environ() }, Home: dir}
	d := &state{comp: comp, launcher: l, home: dir, cctx: ctx, cancel: cancel}
	t.Cleanup(func() { l.Shutdown(time.Second); cancel(); <-done })
	return &testDesk{d: d, path: sock, dir: dir}
}

// program connects as a program does, and opens a window.
func (td *testDesk) program(t *testing.T, title, appID string) (*wltest.Client, *wltest.Window) {
	t.Helper()
	cl, err := wltest.Dial(td.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cl.Close)
	if err := cl.Keyboard(); err != nil {
		t.Fatal(err)
	}
	win, err := cl.OpenWindow(title, appID, 300, 200, 0x336699)
	if err != nil {
		t.Fatal(err)
	}
	return cl, win
}

// readToken waits for the start script to write the token it was given.
func readToken(t *testing.T, path string) string {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if b, err := os.ReadFile(path); err == nil && strings.HasSuffix(string(b), "\n") {
			return strings.TrimSpace(string(b))
		}
	}
	t.Fatal("the program never wrote its token")
	return ""
}

func script(name, display, tail string) string {
	return "[Desktop Entry]\nType=Application\nName=" + display +
		"\nExec=sh -c \"echo $XDG_ACTIVATION_TOKEN > @DIR@/" + name + ".tok; echo $DESKTOP_STARTUP_ID > @DIR@/" + name + ".sid; " + tail + "\"\n"
}

func open(t *testing.T, d *state, o api.DesktopOpen) *api.DesktopOpened {
	t.Helper()
	rep := d.handle(CtlRequest{Op: "open", Open: &o})
	if !rep.OK || rep.Opened == nil {
		t.Fatalf("open: %+v", rep)
	}
	return rep.Opened
}

// A program that passes the token it was given: its window is found, and the
// answer says it came by the token, however the process tree looks.
func TestOpenFindsTheWindowByToken(t *testing.T) {
	td := newTestDesk(t, map[string]string{"newone": script("newone", "New One", "sleep 5")})
	go func() {
		tok := readToken(t, filepath.Join(td.dir, "newone.tok"))
		_, win := td.program(t, "Hello", "something.else")
		win.Activate(tok)
	}()
	o := open(t, td.d, api.DesktopOpen{App: "newone", WaitMS: 5000})
	if o.Outcome != api.OpenWindow || o.Via != api.ViaToken || o.Window == nil || o.Window.Title != "Hello" || !o.Running || o.PID == 0 {
		t.Fatalf("%+v", o)
	}
	if o.Window.App != "newone" || o.Window.AppMatch != api.MatchLaunch {
		t.Fatalf("the window should belong to the application we started: %+v", o.Window)
	}
	if b, _ := os.ReadFile(filepath.Join(td.dir, "newone.sid")); strings.TrimSpace(string(b)) == "" {
		t.Fatal("DESKTOP_STARTUP_ID was not set")
	}
}

// A program that does not pass the token: the window is found by its
// application.
func TestOpenFindsTheWindowByApplication(t *testing.T) {
	td := newTestDesk(t, map[string]string{"plain": script("plain", "Plain", "sleep 5")})
	go func() {
		readToken(t, filepath.Join(td.dir, "plain.tok"))
		td.program(t, "Plain window", "plain")
	}()
	o := open(t, td.d, api.DesktopOpen{App: "plain", WaitMS: 5000})
	if o.Outcome != api.OpenWindow || o.Via != api.ViaApp || o.Window == nil || o.Window.AppMatch != api.MatchID {
		t.Fatalf("%+v", o)
	}
	// a window of another program that appears meanwhile is not taken
	td2 := newTestDesk(t, map[string]string{"quiet": script("quiet", "Quiet", "sleep 5")})
	go func() {
		readToken(t, filepath.Join(td2.dir, "quiet.tok"))
		td2.program(t, "Somebody else", "other.app")
	}()
	o = open(t, td2.d, api.DesktopOpen{App: "quiet", WaitMS: 600})
	if o.Outcome != api.OpenNothing || o.Window != nil || !o.Running {
		t.Fatalf("%+v", o)
	}
}

// A running single-instance program that handles the start by showing its
// window: the token names the old window.
func TestOpenSeesAnExistingWindowShown(t *testing.T) {
	td := newTestDesk(t, map[string]string{"single": script("single", "Single", "exit 0")})
	_, old := td.program(t, "Already open", "single")
	other, _ := td.program(t, "On top", "another")
	_ = other
	go func() {
		tok := readToken(t, filepath.Join(td.dir, "single.tok"))
		old.Activate(tok) // what the running instance does when the new one hands over
	}()
	o := open(t, td.d, api.DesktopOpen{App: "single", WaitMS: 5000})
	if o.Outcome != api.OpenExisting || o.Via != api.ViaToken || o.Window == nil || o.Window.Title != "Already open" || !o.Window.Focused {
		t.Fatalf("%+v", o)
	}
	if !o.Exited {
		t.Fatalf("the new process ended: %+v", o)
	}
}

// A program that ends without a window says how, with what it printed.
func TestOpenSaysHowTheProgramEnded(t *testing.T) {
	td := newTestDesk(t, map[string]string{
		"fails":  script("fails", "Fails", "echo oops >&2; exit 3"),
		"killed": script("killed", "Killed", "kill -9 $$"),
		"quits":  script("quits", "Quits", "exit 0"),
	})
	o := open(t, td.d, api.DesktopOpen{App: "fails", WaitMS: 8000})
	if o.Outcome != api.OpenExited || !o.Exited || o.Running || o.ExitCode != 3 || !strings.Contains(o.Output, "oops") {
		t.Fatalf("%+v", o)
	}
	o = open(t, td.d, api.DesktopOpen{App: "killed", WaitMS: 8000})
	if o.Outcome != api.OpenExited || o.Signal != "killed" || o.ExitCode != -1 {
		t.Fatalf("%+v", o)
	}
	t0 := time.Now()
	o = open(t, td.d, api.DesktopOpen{App: "quits", WaitMS: 8000})
	if o.Outcome != api.OpenExited || o.ExitCode != 0 || o.Signal != "" || time.Since(t0) > 5*time.Second {
		t.Fatalf("%+v after %v", o, time.Since(t0))
	}
}

func TestOpenRefusesWhatCannotStart(t *testing.T) {
	td := newTestDesk(t, map[string]string{"hid": "[Desktop Entry]\nType=Application\nName=Hid\nNoDisplay=true\nExec=sh\n"})
	for _, o := range []api.DesktopOpen{{App: "nope"}, {App: "hid"}, {}, {App: "a", Command: []string{"x"}}, {App: "x", WaitMS: -1}, {App: "x", WaitMS: api.MaxOpenWaitMS + 1}} {
		if rep := td.d.handle(CtlRequest{Op: "open", Open: &o}); rep.OK || rep.Error == "" {
			t.Errorf("%+v: %+v", o, rep)
		}
	}
	if rep := td.d.handle(CtlRequest{Op: "open"}); rep.OK {
		t.Fatal("no request")
	}
	// a command that is not there
	if rep := td.d.handle(CtlRequest{Op: "open", Open: &api.DesktopOpen{Command: []string{"/nonexistent/program"}}}); rep.OK {
		t.Fatalf("%+v", rep)
	}
}

func TestSwitchAndCloseThroughTheControlSocketOps(t *testing.T) {
	td := newTestDesk(t, nil)
	a, wa := td.program(t, "A", "a.app")
	_, _ = td.program(t, "B", "b.app")
	_ = a
	ws := td.d.windows()
	if len(ws.Windows) != 2 || ws.Revision == 0 {
		t.Fatalf("%+v", ws)
	}
	first, second := ws.Windows[0], ws.Windows[1]
	if !second.Focused || second.LastUse <= first.LastUse || first.Process == "" || first.PID != os.Getpid() {
		t.Fatalf("%+v", ws.Windows)
	}
	rep := td.d.handle(CtlRequest{Op: "switch", Switch: &api.WindowSwitch{ID: first.ID}})
	if !rep.OK || rep.Switched.Focus.ID != first.ID || !rep.Switched.Focus.Focused || rep.Switched.Window.ID != first.ID {
		t.Fatalf("%+v", rep)
	}
	if after := td.d.windows(); after.Revision == ws.Revision || !after.Windows[1].Focused || after.Windows[1].ID != first.ID {
		t.Fatalf("revision %d then %d: %+v", ws.Revision, after.Revision, after.Windows)
	}
	rep = td.d.handle(CtlRequest{Op: "switch", Switch: &api.WindowSwitch{ID: 999}})
	if rep.OK || rep.Code != api.CodeNoWindow {
		t.Fatalf("%+v", rep)
	}
	rep = td.d.handle(CtlRequest{Op: "switch", Switch: &api.WindowSwitch{}})
	if rep.OK || rep.Code != "" {
		t.Fatalf("%+v", rep)
	}
	// close: a program that does not answer
	rep = td.d.handle(CtlRequest{Op: "close", Close: &api.WindowClose{ID: first.ID, WaitMS: 200}})
	if !rep.OK || rep.Closed.Outcome != api.CloseNothing || rep.Closed.Window == nil || rep.Closed.Window.ID != first.ID || wa.CloseRequests() != 1 {
		t.Fatalf("%+v", rep)
	}
	// ... and one that does
	go func() {
		for wa.CloseRequests() < 2 {
			time.Sleep(2 * time.Millisecond)
		}
		wa.Destroy()
	}()
	rep = td.d.handle(CtlRequest{Op: "close", Close: &api.WindowClose{ID: first.ID, WaitMS: 3000}})
	if !rep.OK || rep.Closed.Outcome != api.CloseClosed || rep.Closed.Window != nil {
		t.Fatalf("%+v", rep)
	}
	rep = td.d.handle(CtlRequest{Op: "close", Close: &api.WindowClose{ID: first.ID}})
	if rep.OK || rep.Code != api.CodeNoWindow {
		t.Fatalf("%+v", rep)
	}
	if rep = td.d.handle(CtlRequest{Op: "close", Close: &api.WindowClose{ID: 1, WaitMS: api.MaxCloseWaitMS + 1}}); rep.OK {
		t.Fatal("too long a wait")
	}
}

func TestWatchAnswersWhenTheListChanges(t *testing.T) {
	td := newTestDesk(t, nil)
	td.program(t, "A", "a.app")
	ws := td.d.windows()
	// the same revision: held, then answered unchanged
	t0 := time.Now()
	rep := td.d.handle(CtlRequest{Op: "windows", Watch: &api.WindowsWatch{After: ws.Revision, WaitMS: 300}})
	if !rep.OK || rep.Windows.Revision != ws.Revision || time.Since(t0) < 250*time.Millisecond {
		t.Fatalf("%+v after %v", rep, time.Since(t0))
	}
	// another revision: at once
	t0 = time.Now()
	rep = td.d.handle(CtlRequest{Op: "windows", Watch: &api.WindowsWatch{After: ws.Revision + 7, WaitMS: 5000}})
	if !rep.OK || time.Since(t0) > time.Second {
		t.Fatalf("%+v after %v", rep, time.Since(t0))
	}
	// a change while held: answered at once with the new list
	done := make(chan *api.DesktopWindows, 1)
	go func() {
		r := td.d.handle(CtlRequest{Op: "windows", Watch: &api.WindowsWatch{After: ws.Revision, WaitMS: 10000}})
		done <- r.Windows
	}()
	time.Sleep(100 * time.Millisecond)
	t0 = time.Now()
	td.program(t, "B", "b.app")
	select {
	case got := <-done:
		if got.Revision == ws.Revision || len(got.Windows) != 2 || time.Since(t0) > 2*time.Second {
			t.Fatalf("%+v after %v", got, time.Since(t0))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the watch did not end")
	}
	if rep = td.d.handle(CtlRequest{Op: "windows", Watch: &api.WindowsWatch{WaitMS: 100}}); rep.OK {
		t.Fatal("a wait without a revision should be refused")
	}
}

func TestAppsSearchSaysWhichRunAndListsOtherPrograms(t *testing.T) {
	td := newTestDesk(t, map[string]string{
		"org.example.Editor": "[Desktop Entry]\nType=Application\nName=Editor\nComment=Edits\nExec=sh\nKeywords=text;\n",
		"org.example.Viewer": "[Desktop Entry]\nType=Application\nName=Viewer\nName[ja]=ビューア\nExec=sh\n",
	})
	td.program(t, "doc.txt", "org.example.Editor")
	td.program(t, "doc2.txt", "editor") // near
	td.program(t, "Mystery", "no.entry.for.this")
	rep := td.d.handle(CtlRequest{Op: "apps", Find: &api.DesktopAppsQuery{}})
	if !rep.OK || rep.Found == nil || !rep.Found.Searched {
		t.Fatalf("%+v", rep)
	}
	apps := rep.Found.Apps
	if len(apps) != 3 || apps[0].ID != "org.example.Editor" || !apps[0].Running || len(apps[0].Windows) != 2 ||
		!apps[1].Unlisted || apps[1].ID != "" || apps[1].Process == "" || len(apps[1].Windows) != 1 ||
		apps[2].ID != "org.example.Viewer" || apps[2].Running || rep.Found.Total != 3 {
		t.Fatalf("%+v", rep.Found)
	}
	rep = td.d.handle(CtlRequest{Op: "apps", Find: &api.DesktopAppsQuery{Running: true}})
	if len(rep.Found.Apps) != 2 {
		t.Fatalf("%+v", rep.Found)
	}
	rep = td.d.handle(CtlRequest{Op: "apps", Find: &api.DesktopAppsQuery{Query: "ビューア"}})
	if len(rep.Found.Apps) != 1 || rep.Found.Apps[0].ID != "org.example.Viewer" {
		t.Fatalf("%+v", rep.Found)
	}
	rep = td.d.handle(CtlRequest{Op: "apps", Find: &api.DesktopAppsQuery{Query: strings.Repeat("x", 300)}})
	if rep.OK {
		t.Fatal("an overlong query")
	}
	// the plain list is what it was
	rep = td.d.handle(CtlRequest{Op: "apps"})
	if !rep.OK || len(rep.Apps) != 2 || rep.Apps[0].Running || rep.Found != nil {
		t.Fatalf("%+v", rep)
	}
}
