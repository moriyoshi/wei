package provision_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/rest/provision"
	"github.com/moriyoshi/wei/internal/screen/screentest"
)

const deskBase = "/environments/shop/machines/web/desktop"

// desktopEnv has a running desktop on the container "web".
func desktopEnv(t *testing.T) *env {
	t.Helper()
	e := screenEnv(t, provision.Socket)
	if r := e.do("POST", "/environments/shop/machines/web/screens", map[string]any{"kind": "desktop", "width": 800, "height": 600}); r.status != 201 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	return e
}

func windowsOf(t *testing.T, e *env, query string) map[string]any {
	t.Helper()
	r := e.do("GET", deskBase+"/windows"+query, nil)
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	return r.meta()
}

func idsOf(m map[string]any) []int {
	var out []int
	for _, w := range m["windows"].([]any) {
		out = append(out, int(w.(map[string]any)["id"].(float64)))
	}
	return out
}

func TestSearchingTheDesktopsApplications(t *testing.T) {
	e := screenEnv(t, provision.Socket)
	names := func(query string) []string {
		t.Helper()
		r := e.do("GET", deskBase+"/apps"+query, nil)
		if r.status != 200 {
			t.Fatalf("%s: %d %s", query, r.status, r.raw)
		}
		var out []string
		for _, a := range r.meta()["apps"].([]any) {
			out = append(out, a.(map[string]any)["name"].(string))
		}
		return out
	}
	if got := names(""); len(got) != 2 {
		t.Fatalf("every application: %v", got)
	}
	// Words match names, descriptions, generic names, keywords and categories,
	// in the language the entry gives them.
	for q, want := range map[string]string{"?q=browser": "Firefox", "?q=ブラウザ": "Firefox", "?q=web+browser": "Firefox", "?q=shell": "Terminal", "?q=TerminalEmulator": "Terminal"} {
		if got := names(q); len(got) != 1 || got[0] != want {
			t.Errorf("%s: %v, want only %s", q, got, want)
		}
	}
	if got := names("?q=browser+shell"); len(got) != 0 {
		t.Errorf("every word must match: %v", got)
	}
	if r := e.do("GET", deskBase+"/apps?q=browser", nil); r.meta()["total"] != float64(1) {
		t.Errorf("total: %s", r.raw)
	}
	if got := names("?running=true"); len(got) != 0 {
		t.Errorf("no window, nothing runs: %v", got)
	}
	if got := names("?limit=1"); len(got) != 1 {
		t.Errorf("limit: %v", got)
	}
	for q, ptr := range map[string]string{"?limit=0": "/limit", "?limit=501": "/limit", "?limit=x": "/limit", "?running=maybe": "/running", "?q=" + string(bytes.Repeat([]byte("a"), 201)): "/q"} {
		r := e.do("GET", deskBase+"/apps"+q, nil)
		found := false
		for _, f := range r.fields() {
			found = found || f["pointer"] == ptr
		}
		if r.status != 400 || !found {
			t.Errorf("%.20s: %d %s", q, r.status, r.raw)
		}
	}
}

func TestWindowsCarryTheirApplicationAndOrderOfUse(t *testing.T) {
	e := desktopEnv(t)
	a, err := e.fake.OpenDesktopWindow("shop", "web", "Docs", "org.mozilla.firefox", 300, 200, 0x3366cc)
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.fake.OpenDesktopWindow("shop", "web", "Notes", "org.example.Unlisted", 300, 200, 0xcc6633)
	if err != nil {
		t.Fatal(err)
	}
	m := windowsOf(t, e, "")
	if len(idsOf(m)) != 2 || m["revision"] == nil {
		t.Fatalf("%v", m)
	}
	byID := map[int]map[string]any{}
	for _, w := range m["windows"].([]any) {
		w := w.(map[string]any)
		byID[int(w["id"].(float64))] = w
	}
	if w := byID[int(a)]; w["app"] != "org.mozilla.firefox" || w["app_match"] != "id" {
		t.Errorf("a window of a menu entry is tied to it: %v", w)
	}
	if w := byID[int(b)]; w["app"] != nil {
		t.Errorf("a link is never made up: %v", w)
	}
	// A program that has windows and is not in the menu is listed by its process.
	r := e.do("GET", deskBase+"/apps?running=true", nil)
	var unlisted, firefox map[string]any
	for _, x := range r.meta()["apps"].([]any) {
		x := x.(map[string]any)
		if x["unlisted"] == true {
			unlisted = x
		}
		if x["id"] == "org.mozilla.firefox" {
			firefox = x
		}
	}
	if firefox == nil || firefox["running"] != true || len(firefox["windows"].([]any)) != 1 {
		t.Errorf("firefox runs: %s", r.raw)
	}
	if unlisted == nil || unlisted["id"] != "" && unlisted["id"] != nil {
		t.Errorf("an unlisted program has no id: %s", r.raw)
	}

	// Using a window is what orders the windows: last_use of the switched one
	// is the largest.
	if r := e.do("POST", deskBase+"/:switch", map[string]any{"window": a}); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	m = windowsOf(t, e, "")
	best, bestID := 0.0, 0
	for _, w := range m["windows"].([]any) {
		w := w.(map[string]any)
		if lu, _ := w["last_use"].(float64); lu > best {
			best, bestID = lu, int(w["id"].(float64))
		}
	}
	if bestID != int(a) {
		t.Errorf("the window switched to was used last: %v", m)
	}
}

func TestWatchingTheWindowsHoldsTheCallUntilTheyChange(t *testing.T) {
	e := desktopEnv(t)
	m := windowsOf(t, e, "")
	rev := m["revision"].(float64)
	if rev == 0 {
		t.Fatal("no revision")
	}
	// Nothing changes: the call is held for wait_ms and the list is the same.
	start := time.Now()
	same := windowsOf(t, e, fmt.Sprintf("?after=%d&wait_ms=300", int(rev)))
	if took := time.Since(start); took < 250*time.Millisecond || same["revision"] != rev {
		t.Errorf("held %s, revision %v -> %v", took, rev, same["revision"])
	}
	// A window appears: the call returns long before its wait is over.
	go func() {
		time.Sleep(150 * time.Millisecond)
		_, _ = e.fake.OpenDesktopWindow("shop", "web", "New", "x.New", 200, 100, 0x00aa00)
	}()
	start = time.Now()
	changed := windowsOf(t, e, fmt.Sprintf("?after=%d&wait_ms=10000", int(rev)))
	if took := time.Since(start); took > 5*time.Second || changed["revision"] == rev || len(idsOf(changed)) != 1 {
		t.Errorf("returned after %s: %v", took, changed)
	}
	for q, ptr := range map[string]string{"?wait_ms=100": "/wait_ms", "?after=0": "/after", "?after=1&wait_ms=15001": "/wait_ms", "?after=x": "/after"} {
		r := e.do("GET", deskBase+"/windows"+q, nil)
		found := false
		for _, f := range r.fields() {
			found = found || f["pointer"] == ptr
		}
		if r.status != 400 || !found {
			t.Errorf("%s: %d %s", q, r.status, r.raw)
		}
	}
}

func TestLaunchingAnApplicationReturnsItsWindow(t *testing.T) {
	e := desktopEnv(t)
	launch := func(body any) reply {
		return e.do("POST", deskBase+"/:launch", body)
	}
	r := launch(map[string]any{"app": "org.mozilla.firefox"})
	if r.status != 200 || r.meta()["outcome"] != "window" || r.meta()["window"].(map[string]any)["title"] != "Firefox" || r.meta()["window"].(map[string]any)["app"] != "org.mozilla.firefox" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	first := r.meta()["window"].(map[string]any)["id"]
	// A second start shows the window that is there.
	r = launch(map[string]any{"app": "org.mozilla.firefox"})
	if r.meta()["outcome"] != "existing" || r.meta()["window"].(map[string]any)["id"] != first {
		t.Fatalf("%s", r.raw)
	}
	// Any command, as the person at the web UI may.
	if r := launch(map[string]any{"command": []string{"xterm", "-e", "top"}}); r.meta()["outcome"] != "window" || r.meta()["via"] != "process" {
		t.Fatalf("%s", r.raw)
	}
	if r := launch(map[string]any{"command": []string{"sleep", "100"}}); r.meta()["outcome"] != "nothing" || r.meta()["running"] != true {
		t.Fatalf("a program without a window: %s", r.raw)
	}
	if r := launch(map[string]any{"command": []string{"false"}}); r.meta()["outcome"] != "exited" || r.meta()["exit_code"] != float64(1) || r.meta()["output"] == "" {
		t.Fatalf("a program that fails: %s", r.raw)
	}
	for name, tc := range map[string]struct {
		body   any
		status int
		ptr    string
	}{
		"unknown":        {map[string]any{"app": "nope"}, 404, ""},
		"waits too long": {map[string]any{"app": "foot", "wait_ms": 30001}, 400, "/wait_ms"},
		"both":           {map[string]any{"app": "foot", "command": []string{"x"}}, 400, "/command"},
	} {
		r := launch(tc.body)
		if r.status != tc.status {
			t.Errorf("%s: %d %s", name, r.status, r.raw)
		}
	}
	// No desktop, no launch.
	if r := e.do("POST", "/environments/shop/machines/vm/desktop/:launch", map[string]any{"app": "foot"}); r.status != 409 {
		t.Errorf("a VM has no desktop here: %d %s", r.status, r.raw)
	}
}

func TestSwitchingAndClosingWindows(t *testing.T) {
	e := desktopEnv(t)
	editor, _ := e.fake.OpenDesktopWindow("shop", "web", "Editor", "x.Editor", 300, 200, 0x3366cc)
	asks, _ := e.fake.OpenDesktopWindowWith("shop", "web", "Draft", "x.Draft", 300, 200, 0xaa3333, screentest.WindowOptions{OnClose: screentest.CloseAsks})
	stuck, _ := e.fake.OpenDesktopWindowWith("shop", "web", "Busy", "x.Busy", 300, 200, 0x33aa33, screentest.WindowOptions{OnClose: screentest.CloseIgnores})

	r := e.do("POST", deskBase+"/:switch", map[string]any{"window": editor})
	if r.status != 200 || r.meta()["focus"].(map[string]any)["id"] != float64(editor) || r.meta()["focus"].(map[string]any)["focused"] != true {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("POST", deskBase+"/:switch", map[string]any{"window": 99999}); r.status != 404 {
		t.Errorf("a window that is not there: %d %s", r.status, r.raw)
	}
	for name, body := range map[string]any{"none": map[string]any{}, "zero": map[string]any{"window": 0}, "unknown": map[string]any{"window": 1, "force": true}} {
		if r := e.do("POST", deskBase+"/:switch", body); r.status != 400 {
			t.Errorf("%s: %d %s", name, r.status, r.raw)
		}
	}

	// A window that asks "Save changes?" has the keyboard for the dialog.
	r = e.do("POST", deskBase+"/:close", map[string]any{"window": asks})
	if r.status != 200 || r.meta()["outcome"] != "dialog" || r.meta()["dialogs"].([]any)[0].(map[string]any)["title"] != "Save changes?" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	dlg := r.meta()["dialogs"].([]any)[0].(map[string]any)
	r = e.do("POST", deskBase+"/:switch", map[string]any{"window": asks})
	if r.status != 200 || r.meta()["focus"].(map[string]any)["id"] != dlg["id"] {
		t.Errorf("the dialog gets the keyboard instead of its parent: %s", r.raw)
	}
	// A window that does nothing: still there after the time given.
	if r := e.do("POST", deskBase+"/:close", map[string]any{"window": stuck, "wait_ms": 200}); r.meta()["outcome"] != "nothing" || r.meta()["window"] == nil {
		t.Errorf("%s", r.raw)
	}
	// A window with nothing to save closes.
	if r := e.do("POST", deskBase+"/:close", map[string]any{"window": editor}); r.status != 200 || r.meta()["outcome"] != "closed" {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r := e.do("POST", deskBase+"/:close", map[string]any{"window": editor}); r.status != 404 {
		t.Errorf("closing it again: %d %s", r.status, r.raw)
	}
	if r := e.do("POST", deskBase+"/:close", map[string]any{"window": 1, "wait_ms": 20000}); r.status != 400 {
		t.Errorf("%d %s", r.status, r.raw)
	}
	// Without a desktop there is nothing to switch.
	if r := e.do("POST", "/environments/shop/machines/vm/desktop/:switch", map[string]any{"window": 1}); r.status != 409 {
		t.Errorf("%d %s", r.status, r.raw)
	}
}

// What the guest's agent reports is what the API says: a field the guest has
// that the API's types lack would be dropped on the way, silently.
func TestTheAPIsDesktopTypesKeepEverythingTheGuestReports(t *testing.T) {
	win := agentapi.DesktopWindow{ID: 3, ParentID: 2, Modal: true, Title: "t", AppID: "a", X: 1, Y: 2, Width: 3, Height: 4, Focused: true, Maximized: true, Fullscreen: true,
		LastUse: 9, Process: "p", PID: 7, App: "x", AppMatch: agentapi.MatchID, AppAlso: []string{"y"}, Pending: true}
	for name, tc := range map[string]struct {
		guest any
		ours  any
	}{
		"window":   {win, &api.DesktopWindow{}},
		"windows":  {agentapi.DesktopWindows{Width: 1, Height: 2, Revision: 5, Windows: []agentapi.DesktopWindow{win}, Truncated: true}, &api.DesktopWindows{}},
		"opened":   {agentapi.DesktopOpened{Outcome: "window", Window: &win, Windows: []agentapi.DesktopWindow{win}, Via: "token", PID: 1, Running: true, Exited: true, ExitCode: 2, Signal: "KILL", Output: "o"}, &api.DesktopOpened{}},
		"switched": {agentapi.DesktopSwitched{Window: win, Focus: win, Raised: []uint32{1}, Children: []agentapi.DesktopWindow{win}, Popups: 2}, &api.DesktopSwitched{}},
		"closed":   {agentapi.DesktopClosed{Outcome: "dialog", Window: &win, Dialogs: []agentapi.DesktopWindow{win}}, &api.DesktopClosed{}},
		"app": {agentapi.DesktopApp{ID: "i", Name: "n", Comment: "c", GenericName: "g", Categories: []string{"c"}, Keywords: []string{"k"}, Running: true,
			Windows: []uint32{1}, Unlisted: true, Process: "p"}, &api.DesktopApp{}},
	} {
		t.Run(name, func(t *testing.T) {
			b, _ := json.Marshal(tc.guest)
			dec := json.NewDecoder(bytes.NewReader(b))
			dec.DisallowUnknownFields()
			if err := dec.Decode(tc.ours); err != nil {
				t.Fatalf("%v\n%s", err, b)
			}
			back, _ := json.Marshal(tc.ours)
			if !bytes.Equal(b, back) {
				t.Fatalf("something was lost:\n%s\n%s", b, back)
			}
		})
	}
}

// A page asks the screen list whether windows can be listed, and is not left to
// decide by kind: the answer is the engine's own, the same as that of an open
// screen's HasWindows.
func TestTheScreenListSaysWhichScreensHaveWindows(t *testing.T) {
	e := screenEnv(t, provision.Socket)
	windows := func(machine string) map[string]any {
		t.Helper()
		r := e.do("GET", "/environments/shop/machines/"+machine+"/screens", nil)
		if r.status != 200 {
			t.Fatalf("%d %s", r.status, r.raw)
		}
		out := map[string]any{}
		for _, s := range r.meta()["screens"].([]any) {
			s := s.(map[string]any)
			v, ok := s["windows"]
			if !ok {
				t.Fatalf("a screen without `windows`: %v", s)
			}
			out[s["kind"].(string)] = v
		}
		return out
	}
	if got := windows("vm"); got["console"] != false || got["desktop"] != false {
		t.Errorf("a VM (no desktop, and its console says it has no windows): %v", got)
	}
	if got := windows("web"); got["console"] != false || got["desktop"] != true {
		t.Errorf("a container (its console is not available): %v", got)
	}
	e.fake.SetConsoleWindows(true)
	if got := windows("vm"); got["console"] != true {
		t.Errorf("a console of a guest that reports windows: %v", got)
	}
	if got := windows("web"); got["console"] != false {
		t.Errorf("a console that can't be opened has no windows: %v", got)
	}
}
