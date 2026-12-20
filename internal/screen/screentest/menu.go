package screentest

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// A Menu is the application menu of a fake guest, and what the guest agent
// does with it on a Display: it lists the applications and the windows tied to
// them, starts applications and commands, and switches and closes windows. The
// real agent's rules are kept where a test could tell the difference: a link
// between a window and a menu entry is never made up, an application that has
// a window is shown rather than started twice, running ones are listed first.
// The fake's search is the plain part of the guest's (the guest also folds
// width and kana, and knows every language of an entry).
type Menu struct {
	Apps []api.DesktopApp
}

// ErrNoApp is what Open returns for an application the menu does not have.
var ErrNoApp = errors.New("no such application")

// Programs of the fake that have no window, or end at once: what a command
// does is its name's to say.
const (
	CommandNoWindow = "sleep" // runs, shows nothing
	CommandEnds     = "true"  // ends at once, with status 0
	CommandFails    = "false" // ends at once, with status 1 and a line of output
)

// FailsOutput is what CommandFails prints.
const FailsOutput = "false: it was told to fail\n"

// DefaultMenu is a small menu: a terminal and a browser, with the texts that a
// search looks into (in two languages).
func DefaultMenu() *Menu {
	return &Menu{Apps: []api.DesktopApp{
		{ID: "foot", Name: "Terminal", Comment: "A terminal emulator", GenericName: "Terminal Emulator",
			Categories: []string{"System", "TerminalEmulator"}, Keywords: []string{"console", "shell", "ターミナル"}},
		{ID: "org.mozilla.firefox", Name: "Firefox", Comment: "Web browser", GenericName: "Web Browser",
			Categories: []string{"Network", "WebBrowser"}, Keywords: []string{"internet", "www", "ブラウザ"}},
	}}
}

// programOf is the program a window with this application id is of: the last
// part of a reverse-DNS id ("org.mozilla.firefox" is firefox). Every window of
// a Display is drawn by the test's own process, so the process is told this way.
func programOf(appID string) string {
	if i := strings.LastIndexByte(appID, '.'); i >= 0 {
		return appID[i+1:]
	}
	return appID
}

// Link fills in what the agent adds to a window: its program, and the menu
// entry it belongs to when its application id is the entry's.
func (m *Menu) Link(w *api.DesktopWindow) {
	w.Process, w.PID = programOf(w.AppID), 0
	w.App, w.AppMatch = "", ""
	for _, a := range m.Apps {
		if a.ID != "" && a.ID == w.AppID {
			w.App, w.AppMatch = a.ID, api.MatchID
		}
	}
}

func (m *Menu) linkAll(ws []api.DesktopWindow) {
	for i := range ws {
		m.Link(&ws[i])
	}
}

// revs is the list revision of each display: it grows when what a person could
// see of the list changes.
var revs sync.Map // *Display -> *revState

type revState struct {
	mu   sync.Mutex
	n    uint64
	last string
}

func signature(ws *api.DesktopWindows) string {
	var b strings.Builder
	for _, w := range ws.Windows {
		fmt.Fprintf(&b, "%d/%d/%s/%s/%d,%d,%d,%d/%v/%v/%s/%d;", w.ID, w.ParentID, w.Title, w.AppID, w.X, w.Y, w.Width, w.Height, w.Focused, w.Maximized, w.App, w.LastUse)
	}
	return b.String()
}

// Windows lists the windows with their applications and a revision.
func (m *Menu) Windows(d *Display) *api.DesktopWindows {
	ws := d.Windows()
	m.linkAll(ws.Windows)
	v, _ := revs.LoadOrStore(d, &revState{})
	rs := v.(*revState)
	rs.mu.Lock()
	if sig := signature(ws); rs.n == 0 || sig != rs.last {
		rs.n++
		rs.last = sig
	}
	ws.Revision = rs.n
	rs.mu.Unlock()
	return ws
}

// Watch is Windows held until the list is no longer the revision w.After, for
// at most w.WaitMS.
func (m *Menu) Watch(ctx context.Context, d *Display, w api.WindowsWatch) (*api.DesktopWindows, error) {
	if err := w.Validate(); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(time.Duration(w.WaitMS) * time.Millisecond)
	for {
		ws := m.Windows(d)
		if w.After == 0 || ws.Revision != w.After || !time.Now().Before(deadline) {
			return ws, nil
		}
		select {
		case <-ctx.Done():
			return ws, nil
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func matches(a api.DesktopApp, query string) bool {
	hay := strings.ToLower(strings.Join(append([]string{a.ID, a.Name, a.Comment, a.GenericName, a.Process}, append(append([]string(nil), a.Categories...), a.Keywords...)...), "\n"))
	for _, word := range strings.Fields(strings.ToLower(query)) {
		if !strings.Contains(hay, word) {
			return false
		}
	}
	return true
}

// Find lists the menu's applications that match the query, with their windows;
// running ones first, then programs that have windows and are not in the menu
// (listed by process), then the rest in the menu's order. d may be nil: a
// machine with no desktop yet has a menu and no windows.
func (m *Menu) Find(d *Display, q api.DesktopAppsQuery) (*api.DesktopApps, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	var ws []api.DesktopWindow
	if d != nil {
		ws = m.Windows(d).Windows
	}
	var running, idle []api.DesktopApp
	for _, a := range m.Apps {
		ga := a
		ga.Running, ga.Windows = false, nil
		for _, w := range ws {
			if w.App == a.ID && w.ParentID == 0 {
				ga.Running = true
				ga.Windows = append(ga.Windows, w.ID)
			}
		}
		if !matches(ga, q.Query) {
			continue
		}
		if ga.Running {
			running = append(running, ga)
		} else if !q.Running {
			idle = append(idle, ga)
		}
	}
	var unlisted []api.DesktopApp
	byProc := map[string]int{}
	for _, w := range ws {
		if w.App != "" || w.ParentID != 0 || w.Process == "" {
			continue
		}
		if i, ok := byProc[w.Process]; ok {
			unlisted[i].Windows = append(unlisted[i].Windows, w.ID)
			continue
		}
		byProc[w.Process] = len(unlisted)
		unlisted = append(unlisted, api.DesktopApp{Name: w.Process, Process: w.Process, Running: true, Unlisted: true, Windows: []uint32{w.ID}})
	}
	for _, u := range unlisted {
		if matches(u, q.Query) {
			running = append(running, u)
		}
	}
	all := append(running, idle...)
	limit := q.Limit
	if limit == 0 {
		limit = api.DefaultAppsLimit
	}
	out := &api.DesktopApps{Searched: true, Total: len(all), Apps: all}
	if len(all) > limit {
		out.Apps = all[:limit]
	}
	if out.Apps == nil {
		out.Apps = []api.DesktopApp{}
	}
	return out, nil
}

func colourOf(s string) uint32 {
	h := uint32(2166136261)
	for _, c := range []byte(s) {
		h = (h ^ uint32(c)) * 16777619
	}
	return 0x303030 | h&0x7f7f7f
}

// Open starts an application, or a command, as the agent does. An application
// that has a window shows it (outcome existing) instead of starting a second
// one; a new one gets a window titled with its name. A command opens a window
// titled with its program's name, except CommandNoWindow, CommandEnds and
// CommandFails. Errors: ErrNoApp.
func (m *Menu) Open(d *Display, req api.DesktopOpen) (*api.DesktopOpened, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	title, appID := "", ""
	if req.App != "" {
		var app *api.DesktopApp
		for i := range m.Apps {
			if m.Apps[i].ID == req.App {
				app = &m.Apps[i]
			}
		}
		if app == nil {
			return nil, fmt.Errorf("%w %q", ErrNoApp, req.App)
		}
		for _, w := range m.Windows(d).Windows {
			if w.App == app.ID && w.ParentID == 0 {
				sw, err := m.Switch(d, w.ID)
				if err != nil {
					return nil, err
				}
				return &api.DesktopOpened{Outcome: api.OpenExisting, Window: &sw.Window, Via: api.ViaApp, Running: true}, nil
			}
		}
		title, appID = app.Name, app.ID
	} else {
		process := filepath.Base(req.Command[0])
		title, appID = process, process
		switch process {
		case CommandNoWindow:
			return &api.DesktopOpened{Outcome: api.OpenNothing, Via: api.ViaProcess, PID: 4242, Running: true}, nil
		case CommandEnds:
			return &api.DesktopOpened{Outcome: api.OpenExited, Via: api.ViaProcess, PID: 4243, Exited: true}, nil
		case CommandFails:
			return &api.DesktopOpened{Outcome: api.OpenExited, Via: api.ViaProcess, PID: 4244, Exited: true, ExitCode: 1, Output: FailsOutput}, nil
		}
	}
	id, err := d.OpenWindowWith(title, appID, 400, 300, colourOf(title), WindowOptions{})
	if err != nil {
		return nil, err
	}
	for _, w := range m.Windows(d).Windows {
		if w.ID == id {
			via := api.ViaProcess
			if req.App != "" {
				via = api.ViaApp
			}
			return &api.DesktopOpened{Outcome: api.OpenWindow, Window: &w, Windows: []api.DesktopWindow{w}, Via: via, PID: 4300 + int(id), Running: true}, nil
		}
	}
	return nil, errors.New("the new window is gone")
}

// Switch is Display.Switch with the windows tied to the menu.
func (m *Menu) Switch(d *Display, id uint32) (*api.DesktopSwitched, error) {
	r, err := d.Switch(id)
	if err != nil {
		return nil, err
	}
	m.Link(&r.Window)
	m.Link(&r.Focus)
	m.linkAll(r.Children)
	return r, nil
}

// Close is Display.CloseWindow with the windows tied to the menu.
func (m *Menu) Close(d *Display, id uint32, wait time.Duration) (*api.DesktopClosed, error) {
	r, err := d.CloseWindow(id, wait)
	if err != nil {
		return nil, err
	}
	if r.Window != nil {
		m.Link(r.Window)
	}
	m.linkAll(r.Dialogs)
	return r, nil
}
