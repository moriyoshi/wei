package guest

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// The desktop of a Windows machine: applications and windows. A service can't
// see a person's windows (it runs in session 0), so the agent starts a helper
// of itself in the signed-in session, as that user, and asks it. This file is
// the part that needs no Windows: what a window is worth listing, the numbers
// that stand for windows, who owns whom, which dialog gets the keyboard, and
// the helper's protocol. The calls into user32 are behind winSys
// (desktop_helper_windows.go). UNPROVEN: none of it has run on a Windows.

// rawWindow is what the system says of one top-level window.
type rawWindow struct {
	HWND, Owner uint64
	Title       string
	Class       string
	PID         uint32
	Exe         string // the program's file ("" when it can't be read)
	X, Y, W, H  int    // the window as a person sees it; for a minimized one, where it comes back
	Visible     bool
	Cloaked     bool // on another virtual desktop, or hidden by the shell
	ToolWindow  bool
	AppWindow   bool
	Minimized   bool
	Maximized   bool
	Fullscreen  bool
	Disabled    bool // does not take input: its dialog has it
}

// appEntry is one start menu entry.
type appEntry struct {
	ID      string // opaque, no slash (see appID)
	Name    string
	Path    string // the .lnk file
	Target  string // the program it starts, when the link says so
	Comment string
}

// startedProc is a program the helper started.
type startedProc interface {
	PID() int
	// Done reports whether it ended, with its exit code.
	Done() (done bool, code int)
	// Output is the start of what it printed.
	Output() string
}

// winSys is the system as the helper uses it.
type winSys interface {
	Windows() ([]rawWindow, error) // top to bottom
	Foreground() uint64
	ScreenSize() (w, h int)
	SecureDesktop() bool
	Activate(h uint64) error // restore if minimized, raise, give the keyboard
	CloseWindow(h uint64) error
	Apps() ([]appEntry, error)
	StartApp(app appEntry) (startedProc, error)
	StartCommand(argv []string) (startedProc, error)
	// Tree is the process and everything it started.
	Tree(pid uint32) map[uint32]bool

	// For arranging (windesk_arrange.go). Geometry says errNoWindow for a
	// window that is gone; Place and ShowWindow never wait for the program
	// (a window that does not answer must not hold the helper) and say
	// errAccessDenied for a window of a program with more rights.
	VirtualScreen() (x, y, w, h int) // all monitors
	Geometry(h uint64) (geom, error)
	Place(h uint64, outer box) error
	ShowWindow(h uint64, c showCmd) error
	// Responds asks the program of the window whether it takes its messages
	// (a probe that carries nothing, with a time limit).
	Responds(h uint64, within time.Duration) bool

	// ClipboardDo runs f with the clipboard open, as one piece of work with a
	// time limit: it opens it (a program that holds it open is waited for a
	// couple of seconds: errClipBusy), and the owner of the data is given a
	// few seconds to render it (errClipNoReply, from f or from here). It never
	// hangs the helper.
	ClipboardDo(f func(c winClip) error) error

	// The screen size (windesk_display.go). SetMode with test set only asks
	// the driver whether it takes the size; it returns an error that carries
	// no data of the screen. ClipSeq is the number that changes whenever the
	// clipboard does (0 when it can't be read).
	DisplayModes() ([]displayMode, error)
	SetMode(w, h int, test bool) error
	ClipSeq() uint32
}

var (
	errNoWindow = errCoded{http.StatusConflict, api.CodeNoWindow, "no such window: it is gone, or never existed"}
	errSecure   = errCoded{http.StatusConflict, api.CodeSecureDesktop, "a screen that programs can't be driven on is showing (a consent prompt or the lock screen); the windows come back when it is gone"}
)

// refuseConsoleTarget refuses the target of the Linux console: a Windows
// machine's screen is its desktop, so there is no other session to start
// things in, and a program started "in the console" must not silently start
// somewhere else. target is "", "desktop" or anything else.
func refuseConsoleTarget(target string) error {
	if target != "" && target != api.TargetDesktop {
		return badf("target: %q is not supported on Windows (the desktop is the only one)", target)
	}
	return nil
}

// errOtherUser is the refusal of a free command whose user is not the one
// signed in. The text is for logs: the daemon says its own to models.
func errOtherUser(format string, a ...any) error {
	return errCoded{http.StatusConflict, api.CodeOtherUser, fmt.Sprintf(format, a...)}
}

// systemSIDs are the accounts nothing is ever started as through this way.
var systemSIDs = map[string]bool{"S-1-5-18": true, "S-1-5-19": true, "S-1-5-20": true}

// checkCommandUser is the rule "a free command starts only in the session of
// the machine's own user": req.CommandUser, the account the daemon names, must
// be the account that is signed in. sessionSID is the SID of the session the
// command would start in (the user of the helper that starts it); resolve
// turns the name into a SID as Windows does (a local account and a domain
// account of the same name are two accounts, and a name that doesn't resolve
// to a user refuses). A menu application starts for whoever is signed in.
func checkCommandUser(req api.DesktopOpen, sessionSID string, resolve func(name string) (sid string, err error)) error {
	if len(req.Command) == 0 {
		return nil
	}
	if req.CommandUser == "" {
		return errOtherUser("a command needs command_user: whose terminal permission it is is the daemon's to say")
	}
	if systemSIDs[strings.ToUpper(sessionSID)] {
		return errOtherUser("the session is a system account's, and nothing is started as one")
	}
	want, err := resolve(req.CommandUser)
	if err != nil || want == "" {
		return errOtherUser("command_user %q is not an account here", req.CommandUser)
	}
	if systemSIDs[strings.ToUpper(want)] || !strings.EqualFold(want, sessionSID) {
		return errOtherUser("the session is not %q's", req.CommandUser)
	}
	return nil
}

// shellClasses are windows of the shell that are never an application's.
var shellClasses = map[string]bool{
	"Progman": true, "WorkerW": true, "Shell_TrayWnd": true, "Shell_SecondaryTrayWnd": true,
	"Windows.UI.Core.CoreWindow": true, "NotifyIconOverflowWindow": true, "XamlExplorerHostIslandWindow": true,
}

// shown says whether a window is one a person sees as a window of a program.
func shown(w rawWindow) bool {
	switch {
	case !w.Visible || w.Cloaked || shellClasses[w.Class]:
		return false
	case w.ToolWindow && !w.AppWindow:
		return false
	case w.W <= 0 || w.H <= 0:
		return false
	case w.Title == "" && w.Owner == 0:
		return false
	}
	return true
}

// MaxDesktopWindows is limited by the api; a Windows desktop can have more.
const maxShown = api.MaxDesktopWindows

// deskModel gives windows their numbers and keeps what no single look shows:
// who used a window last.
type deskModel struct {
	mu      sync.Mutex
	sys     winSys
	ids     map[uint64]uint32 // window handle to number
	next    uint32
	lastUse map[uint64]uint64
	clock   uint64
	lastFG  uint64
}

func newDeskModel(sys winSys) *deskModel {
	return &deskModel{sys: sys, ids: map[uint64]uint32{}, next: 1, lastUse: map[uint64]uint64{}}
}

// snap is one look at the desktop.
type snap struct {
	list  api.DesktopWindows
	hwnd  map[uint32]uint64 // number to handle
	raw   map[uint32]rawWindow
	order []uint32 // lowest first
}

// idLocked is the number of a handle, made when it is first seen. A number is
// never given twice while the helper runs; the handle of a window that is gone
// is forgotten (Windows reuses handles), its number is not.
func (m *deskModel) idLocked(h uint64) uint32 {
	if id, ok := m.ids[h]; ok {
		return id
	}
	id := m.next
	m.next++
	m.ids[h] = id
	return id
}

func (m *deskModel) look() (*snap, error) {
	if m.sys.SecureDesktop() {
		return nil, errSecure
	}
	raw, err := m.sys.Windows()
	if err != nil {
		return nil, err
	}
	apps, _ := m.sys.Apps()
	m.mu.Lock()
	defer m.mu.Unlock()
	var keep []rawWindow
	for _, w := range raw {
		if shown(w) {
			keep = append(keep, w)
		}
	}
	live := map[uint64]bool{}
	for _, w := range keep {
		live[w.HWND] = true
	}
	for h := range m.ids {
		if !live[h] {
			delete(m.ids, h)
			delete(m.lastUse, h)
		}
	}
	fg := m.sys.Foreground()
	if fg != 0 && fg != m.lastFG && live[fg] {
		m.clock++
		m.lastUse[fg] = m.clock
	}
	if live[fg] || fg == 0 {
		m.lastFG = fg
	}

	byExe := map[string][]string{}
	for _, a := range apps {
		if a.Target != "" {
			k := strings.ToLower(a.Target)
			byExe[k] = append(byExe[k], a.ID)
		}
	}
	s := &snap{hwnd: map[uint32]uint64{}, raw: map[uint32]rawWindow{}}
	s.list.Width, s.list.Height = m.sys.ScreenSize()
	// EnumWindows goes from the top; the list is lowest first.
	for i := len(keep) - 1; i >= 0; i-- {
		w := keep[i]
		id := m.idLocked(w.HWND)
		dw := api.DesktopWindow{
			ID: id, Title: cut(w.Title, 256), X: w.X, Y: w.Y, Width: w.W, Height: w.H,
			Focused: w.HWND == fg, Maximized: w.Maximized, Fullscreen: w.Fullscreen,
			LastUse: m.lastUse[w.HWND], PID: int(w.PID),
		}
		if w.Exe != "" {
			dw.Process = cut(winBase(w.Exe), 128)
			dw.AppID = strings.TrimSuffix(strings.ToLower(dw.Process), ".exe")
			if ids := byExe[strings.ToLower(w.Exe)]; len(ids) == 1 {
				dw.App, dw.AppMatch = ids[0], api.MatchExe
			} else if len(ids) > 1 {
				sort.Strings(ids)
				dw.AppAlso, dw.AppMatch = ids[:min(len(ids), api.MaxAppAlso)], api.MatchExe
			}
		}
		if w.Owner != 0 && live[w.Owner] {
			dw.ParentID = m.idLocked(w.Owner)
			// The owner of a dialog that blocks it does not take input.
			dw.Modal = ownerDisabled(keep, w.Owner)
		}
		s.list.Windows = append(s.list.Windows, dw)
		s.hwnd[id] = w.HWND
		s.raw[id] = w
		s.order = append(s.order, id)
	}
	if len(s.list.Windows) > maxShown {
		s.list.Truncated = true
		s.list.Windows = s.list.Windows[len(s.list.Windows)-maxShown:]
	}
	return s, nil
}

func ownerDisabled(ws []rawWindow, h uint64) bool {
	for _, w := range ws {
		if w.HWND == h {
			return w.Disabled
		}
	}
	return false
}

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && s[len(s)-1]&0xC0 == 0x80 {
		s = s[:len(s)-1]
	}
	return s
}

// winBase is the file name of a Windows path, whichever slashes it has.
func winBase(p string) string {
	if i := strings.LastIndexAny(p, `\/`); i >= 0 {
		return p[i+1:]
	}
	return p
}

// family is a window and everything it owns, below it first by the system's
// own order (a dialog of a dialog is listed too), at most api.MaxSwitchChildren.
func (s *snap) family(id uint32) []uint32 {
	var out []uint32
	seen := map[uint32]bool{id: true}
	queue := []uint32{id}
	for len(queue) > 0 && len(out) < api.MaxSwitchChildren {
		p := queue[0]
		queue = queue[1:]
		for _, c := range s.order {
			w := s.byID(c)
			if w != nil && w.ParentID == p && !seen[c] {
				seen[c] = true
				out = append(out, c)
				queue = append(queue, c)
			}
		}
	}
	return out
}

// switchWindow gives the keyboard to the window asked for, or to the topmost
// dialog that blocks it, as the contract of DesktopSwitched says.
func (m *deskModel) switchWindow(req api.WindowSwitch) (*api.DesktopSwitched, error) {
	s, err := m.look()
	if err != nil {
		return nil, err
	}
	if _, ok := s.hwnd[req.ID]; !ok {
		return nil, errNoWindow
	}
	kids := s.family(req.ID)
	focus := req.ID
	for _, k := range kids {
		// The last of the order is the topmost.
		if s.byID(k).Modal && s.rank(k) > s.rank(focus) {
			focus = k
		}
	}
	if err := m.sys.Activate(s.hwnd[focus]); err != nil {
		return nil, fmt.Errorf("raise the window: %w", err)
	}
	after, err := m.look()
	if err != nil {
		return nil, err
	}
	if after.hwnd[req.ID] == 0 {
		return nil, errNoWindow
	}
	res := &api.DesktopSwitched{Window: *after.byID(req.ID)}
	fw := after.byID(focus)
	if fw == nil || !fw.Focused {
		// Windows lets a program take the keyboard only when it is the one
		// that has it, or was started by it; the helper tries what is known.
		return nil, errCoded{http.StatusConflict, api.CodeConflict, "the system did not give the window the keyboard: another program holds it (the window was raised)"}
	}
	res.Focus = *fw
	res.Raised = append(res.Raised, req.ID)
	for _, k := range after.family(req.ID) {
		res.Raised = append(res.Raised, k)
		if w := after.byID(k); w != nil {
			res.Children = append(res.Children, *w)
		}
	}
	return res, nil
}

func (s *snap) byID(id uint32) *api.DesktopWindow {
	for i := range s.list.Windows {
		if s.list.Windows[i].ID == id {
			return &s.list.Windows[i]
		}
	}
	return nil
}

// rank is the place of a window in the order, the topmost last.
func (s *snap) rank(id uint32) int {
	for i, o := range s.order {
		if o == id {
			return i
		}
	}
	return -1
}
