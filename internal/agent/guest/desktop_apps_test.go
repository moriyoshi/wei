//go:build !windows

package guest

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/screen/compositor/wltest"
)

func writeEntry(t *testing.T, base, id, body string) {
	t.Helper()
	dir := filepath.Join(base, "data", "applications")
	os.MkdirAll(dir, 0o755)
	if err := os.WriteFile(filepath.Join(dir, id+".desktop"), []byte(strings.ReplaceAll(body, "@BASE@", base)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Searching works without a desktop, in the language of the entry, and nothing runs.
func TestFindAppsWithoutADesktop(t *testing.T) {
	name := me(t)
	m, base := deskManager(t, sleeperEntry)
	writeEntry(t, base, "browser", "[Desktop Entry]\nType=Application\nName=Browser\nName[ja]=ブラウザ\nGenericName=Web Browser\nKeywords=internet;web;\nCategories=Network;WebBrowser;\nExec=sleep 60\n")
	m.rememberUser(name)
	ctx := context.Background()
	res, err := m.find(ctx, api.DesktopAppsQuery{Query: "インターネット ウェブ"})
	if err != nil || !res.Searched || len(res.Apps) != 0 {
		t.Fatalf("%v %+v", err, res)
	}
	res, err = m.find(ctx, api.DesktopAppsQuery{Query: "ぶらうざ"})
	if err != nil || !res.Searched || len(res.Apps) != 1 || res.Apps[0].ID != "browser" || res.Total != 1 || res.Apps[0].Running {
		t.Fatalf("%v %+v", err, res)
	}
	if a := res.Apps[0]; a.GenericName != "Web Browser" || len(a.Categories) != 2 || len(a.Keywords) != 2 || a.Name != "ブラウザ" {
		t.Fatalf("%+v", a)
	}
	res, err = m.find(ctx, api.DesktopAppsQuery{Limit: 1})
	if err != nil || len(res.Apps) != 1 || res.Total != 2 {
		t.Fatalf("%v %+v", err, res)
	}
	if res, err = m.find(ctx, api.DesktopAppsQuery{Running: true}); err != nil || len(res.Apps) != 0 || !res.Searched {
		t.Fatalf("%v %+v", err, res)
	}
	if _, err = m.find(ctx, api.DesktopAppsQuery{Limit: api.MaxAppsLimit + 1}); !errors.As(err, new(badInput)) {
		t.Fatalf("%v", err)
	}
	// the plain list is what it always was
	apps, err := m.apps(ctx)
	if err != nil || len(apps) != 2 || apps[0].GenericName != "" || len(apps[0].Categories) != 0 {
		t.Fatalf("%v %+v", err, apps)
	}
}

// The whole way, with the real desktop process: start an application and get
// its window, find it among the running ones, switch to it and close it.
func TestDesktopOpenSwitchClose(t *testing.T) {
	name := me(t)
	m, base := deskManager(t, sleeperEntry)
	writeEntry(t, base, "org.test.Writer", "[Desktop Entry]\nType=Application\nName=Writer\nComment=Writes things\nKeywords=prose;\nExec=sh -c \"echo $XDG_ACTIVATION_TOKEN > @BASE@/writer.tok; sleep 30\"\n")
	ctx := context.Background()
	if _, err := m.open(ctx, api.DesktopOpen{App: "org.test.Writer"}); !errors.As(err, new(errCoded)) {
		t.Fatalf("without a desktop: %v", err)
	}
	st, err := m.start(ctx, api.DesktopRequest{User: name, Width: 800, Height: 600})
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(st.RuntimeDir, st.WaylandDisplay)

	// something that is already open, and not ours
	other, err := wltest.Dial(sock)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err := other.OpenWindow("Other", "unknown.app", 200, 150, 0x888888); err != nil {
		t.Fatal(err)
	}

	// the program of the start passes its token, as a toolkit does
	go func() {
		var tok string
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end) && !strings.HasSuffix(tok, "\n"); time.Sleep(10 * time.Millisecond) {
			b, _ := os.ReadFile(filepath.Join(base, "writer.tok"))
			tok = string(b)
		}
		cl, err := wltest.Dial(sock)
		if err != nil {
			return
		}
		t.Cleanup(cl.Close)
		cl.Keyboard()
		win, err := cl.OpenWindow("Untitled", "something-else", 300, 200, 0xffffff)
		if err == nil {
			win.Activate(strings.TrimSpace(tok))
			go func() { // closes itself when asked
				for win.CloseRequests() == 0 {
					time.Sleep(5 * time.Millisecond)
				}
				win.Destroy()
			}()
		}
	}()
	o, err := m.open(ctx, api.DesktopOpen{App: "org.test.Writer", WaitMS: 10000})
	if err != nil {
		t.Fatal(err)
	}
	if o.Outcome != api.OpenWindow || o.Via != api.ViaToken || o.Window == nil || o.Window.Title != "Untitled" || o.Window.App != "org.test.Writer" ||
		o.Window.AppMatch != api.MatchLaunch || !o.Running || o.PID == 0 {
		t.Fatalf("%+v", o)
	}

	// finding it: running, with its window, and the other program by its process name
	res, err := m.find(ctx, api.DesktopAppsQuery{Running: true})
	if err != nil || len(res.Apps) != 2 {
		t.Fatalf("%v %+v", err, res)
	}
	if a := res.Apps[0]; a.ID != "org.test.Writer" || !a.Running || len(a.Windows) != 1 || a.Windows[0] != o.Window.ID {
		t.Fatalf("%+v", res.Apps)
	}
	if a := res.Apps[1]; !a.Unlisted || a.ID != "" || a.Process == "" || len(a.Windows) != 1 {
		t.Fatalf("%+v", res.Apps)
	}
	res, err = m.find(ctx, api.DesktopAppsQuery{Query: "prose"})
	if err != nil || len(res.Apps) != 1 || !res.Apps[0].Running {
		t.Fatalf("%v %+v", err, res)
	}

	// switching, and the revision of the list
	ws, err := m.windows(ctx)
	if err != nil || len(ws.Windows) != 2 || ws.Revision == 0 {
		t.Fatalf("%v %+v", err, ws)
	}
	var otherID uint32
	for _, w := range ws.Windows {
		if w.ID != o.Window.ID {
			otherID = w.ID
		}
	}
	sw, err := m.switchWindow(ctx, api.WindowSwitch{ID: otherID})
	if err != nil || sw.Focus.ID != otherID || !sw.Focus.Focused {
		t.Fatalf("%v %+v", err, sw)
	}
	ws2, err := m.watchWindows(ctx, api.WindowsWatch{After: ws.Revision, WaitMS: 100})
	if err != nil || ws2.Revision == ws.Revision {
		t.Fatalf("the revision should change with the switch: %v %+v", err, ws2)
	}
	if _, err := m.switchWindow(ctx, api.WindowSwitch{ID: 4242}); !errors.As(err, new(errCoded)) {
		t.Fatalf("%v", err)
	}
	if _, err := m.switchWindow(ctx, api.WindowSwitch{}); !errors.As(err, new(badInput)) {
		t.Fatalf("%v", err)
	}

	// closing: this program closes itself; the other does not answer
	c, err := m.closeWindow(ctx, api.WindowClose{ID: o.Window.ID})
	if err != nil || c.Outcome != api.CloseClosed {
		t.Fatalf("%v %+v", err, c)
	}
	c, err = m.closeWindow(ctx, api.WindowClose{ID: otherID, WaitMS: 300})
	if err != nil || c.Outcome != api.CloseNothing || c.Window == nil || c.Window.ID != otherID {
		t.Fatalf("%v %+v", err, c)
	}
	var coded errCoded
	if _, err := m.closeWindow(ctx, api.WindowClose{ID: o.Window.ID}); !errors.As(err, &coded) || coded.code != api.CodeNoWindow {
		t.Fatalf("%v", err)
	}
}

// The query strings of the HTTP API are parsed strictly.
func TestAppsAndWindowsQueryStrings(t *testing.T) {
	good, ok, err := api.ParseAppsQuery(api.DesktopAppsQuery{Query: "ブラウザ  x", Running: true, Limit: 7}.Values())
	if err != nil || !ok || good.Query != "ブラウザ  x" || !good.Running || good.Limit != 7 {
		t.Fatalf("%+v %v %v", good, ok, err)
	}
	if _, ok, err := api.ParseAppsQuery(url.Values{}); ok || err != nil {
		t.Fatal("a plain list is not a search")
	}
	for _, v := range []url.Values{{"search": {"1"}, "limit": {"x"}}, {"search": {"1"}, "limit": {"-1"}}, {"search": {"1"}, "limit": {"501"}},
		{"search": {"1"}, "query": {strings.Repeat("a", 201)}}, {"search": {"1"}, "query": {"\xff"}}, {"search": {"1"}, "query": {"a\x00"}}} {
		if _, _, err := api.ParseAppsQuery(v); err == nil {
			t.Errorf("%v accepted", v)
		}
	}
	w, err := api.ParseWindowsWatch(api.WindowsWatch{After: 5, WaitMS: 100}.Values())
	if err != nil || w.After != 5 || w.WaitMS != 100 {
		t.Fatalf("%+v %v", w, err)
	}
	for _, v := range []url.Values{{"after": {"x"}}, {"after": {"-1"}}, {"after": {"1"}, "wait_ms": {"-1"}}, {"after": {"1"}, "wait_ms": {"15001"}}, {"wait_ms": {"100"}}} {
		if _, err := api.ParseWindowsWatch(v); err == nil {
			t.Errorf("%v accepted", v)
		}
	}
}
