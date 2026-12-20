package guest

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// fakeSys is a Windows desktop in memory.
type fakeSys struct {
	mu     sync.Mutex
	wins   []rawWindow // top to bottom
	fg     uint64
	secure bool
	// the pointer (windesk_pointer.go)
	pointerAt    [2]int
	pointerSteps []pointerStep
	pointerErr   error
	apps         []appEntry
	closed       []uint64
	activate     func(h uint64) // what the system does when asked to raise a window
	start        func(argv []string) startedProc
	startApp     func(a appEntry) startedProc
	trees        map[uint32]map[uint32]bool
	arr          *arrangeWorld // the geometry of the windows (windesk_arrange_test.go)
	clip         *fakeClip     // the clipboard (windesk_clipboard_test.go)
	disp         *fakeDisplay  // the screen size (windesk_display_test.go)
}

func (f *fakeSys) Windows() ([]rawWindow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]rawWindow(nil), f.wins...), nil
}
func (f *fakeSys) Foreground() uint64 { f.mu.Lock(); defer f.mu.Unlock(); return f.fg }
func (f *fakeSys) ScreenSize() (int, int) {
	if f.disp != nil {
		return f.disp.size()
	}
	return 1920, 1080
}
func (f *fakeSys) SecureDesktop() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.secure }
func (f *fakeSys) Apps() ([]appEntry, error) {
	return f.apps, nil
}
func (f *fakeSys) Activate(h uint64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.activate != nil {
		f.activate(h)
		return nil
	}
	f.fg = h
	for i, w := range f.wins {
		if w.HWND == h {
			f.wins = append([]rawWindow{w}, append(append([]rawWindow{}, f.wins[:i]...), f.wins[i+1:]...)...)
			break
		}
	}
	return nil
}
func (f *fakeSys) CloseWindow(h uint64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = append(f.closed, h)
	return nil
}
func (f *fakeSys) StartApp(a appEntry) (startedProc, error) { return f.startApp(a), nil }
func (f *fakeSys) StartCommand(argv []string) (startedProc, error) {
	return f.start(argv), nil
}
func (f *fakeSys) Tree(pid uint32) map[uint32]bool {
	if t := f.trees[pid]; t != nil {
		return t
	}
	return map[uint32]bool{pid: true}
}
func (f *fakeSys) set(ws ...rawWindow) { f.mu.Lock(); f.wins = ws; f.mu.Unlock() }

type fakeStarted struct {
	pid  int
	done bool
	code int
	out  string
}

func (p *fakeStarted) PID() int          { return p.pid }
func (p *fakeStarted) Done() (bool, int) { return p.done, p.code }
func (p *fakeStarted) Output() string    { return p.out }

func win(h uint64, title string, pid uint32, exe string) rawWindow {
	return rawWindow{HWND: h, Title: title, Class: "Win32", PID: pid, Exe: exe, X: 10, Y: 10, W: 800, H: 600, Visible: true}
}

func TestWindowsListingRules(t *testing.T) {
	f := &fakeSys{}
	dlg := win(5, "Save as", 10, `C:\x\notepad.exe`)
	dlg.Owner = 1
	f.set(
		dlg, // top
		win(2, "Hidden", 11, "").hide(),
		win(3, "", 12, `C:\x\a.exe`), // no title, no owner
		rawWindow{HWND: 4, Class: "Shell_TrayWnd", Visible: true, W: 1920, H: 40, Title: "x"},
		func() rawWindow { w := win(6, "tool", 13, ""); w.ToolWindow = true; return w }(),
		func() rawWindow { w := win(7, "other desktop", 14, ""); w.Cloaked = true; return w }(),
		win(1, "Untitled - Notepad", 10, `C:\x\notepad.exe`),
	)
	f.apps = []appEntry{{ID: "lnk.aa", Name: "Notepad", Target: `c:\X\Notepad.exe`}}
	f.fg = 5
	m := newDeskModel(f)
	s, err := m.look()
	if err != nil {
		t.Fatal(err)
	}
	if len(s.list.Windows) != 2 {
		t.Fatalf("%+v", s.list.Windows)
	}
	low, top := s.list.Windows[0], s.list.Windows[1]
	if low.Title != "Untitled - Notepad" || top.Title != "Save as" {
		t.Errorf("order: lowest first: %q %q", low.Title, top.Title)
	}
	if top.ParentID != low.ID || top.Modal || !top.Focused || low.Process != "notepad.exe" || low.AppID != "notepad" {
		t.Errorf("%+v %+v", low, top)
	}
	if low.App != "lnk.aa" || low.AppMatch != api.MatchExe {
		t.Errorf("app: %+v", low)
	}
	// Two entries that run one program: no link is made up, and the level says which kind of match.
	f.apps = append(f.apps, appEntry{ID: "lnk.bb", Name: "Notepad (copy)", Target: `C:\x\notepad.exe`})
	s, _ = m.look()
	if w := s.list.Windows[0]; w.App != "" || len(w.AppAlso) != 2 || w.AppMatch != api.MatchExe {
		t.Errorf("%+v", w)
	}
	if s.list.Width != 1920 {
		t.Error("size")
	}
}

func (w rawWindow) hide() rawWindow { w.Visible = false; return w }

func TestWindowIDsAreNeverReused(t *testing.T) {
	f := &fakeSys{}
	m := newDeskModel(f)
	f.set(win(100, "a", 1, ""))
	s1, _ := m.look()
	id1 := s1.list.Windows[0].ID
	f.set()
	m.look()
	// The system gives the handle to another window.
	f.set(win(100, "b", 2, ""))
	s2, _ := m.look()
	if id2 := s2.list.Windows[0].ID; id2 == id1 {
		t.Errorf("number %d was given to two windows", id1)
	}
	// A window that stays has the same number.
	s3, _ := m.look()
	if s3.list.Windows[0].ID != s2.list.Windows[0].ID {
		t.Error("the number changed")
	}
}

func TestModalDialogGetsTheKeyboardAndAChildThatIsNotModalDoesNot(t *testing.T) {
	f := &fakeSys{}
	main := win(1, "Doc", 10, `C:\a.exe`)
	main.Disabled = true // the dialog has it
	modal := win(2, "Really close?", 10, `C:\a.exe`)
	modal.Owner = 1
	f.set(modal, main)
	m := newDeskModel(f)
	s, _ := m.look()
	var mainID uint32
	for _, w := range s.list.Windows {
		if w.Title == "Doc" {
			mainID = w.ID
		}
		if w.Title == "Really close?" && !w.Modal {
			t.Fatalf("the dialog of a disabled owner is modal: %+v", w)
		}
	}
	res, err := m.switchWindow(api.WindowSwitch{ID: mainID})
	if err != nil {
		t.Fatal(err)
	}
	if res.Focus.Title != "Really close?" || res.Window.Title != "Doc" || len(res.Children) != 1 {
		t.Errorf("%+v", res)
	}

	// A find bar that doesn't block its parent: the parent gets the keyboard.
	main.Disabled = false
	f.set(main, modal)
	f.mu.Lock()
	f.fg = 0
	f.mu.Unlock()
	res, err = m.switchWindow(api.WindowSwitch{ID: mainID})
	if err != nil {
		t.Fatal(err)
	}
	if res.Focus.Title != "Doc" || len(res.Children) != 1 || res.Children[0].Title != "Really close?" {
		t.Errorf("%+v", res)
	}
}

func TestSwitchRefusedByTheSystemSaysSo(t *testing.T) {
	f := &fakeSys{activate: func(uint64) {}}
	f.set(win(1, "a", 1, ""), win(2, "b", 2, ""))
	f.fg = 2
	m := newDeskModel(f)
	s, _ := m.look()
	var other uint32
	for _, w := range s.list.Windows {
		if !w.Focused {
			other = w.ID
		}
	}
	_, err := m.switchWindow(api.WindowSwitch{ID: other})
	if err == nil || !strings.Contains(err.Error(), "keyboard") {
		t.Errorf("%v", err)
	}
	if _, err := m.switchWindow(api.WindowSwitch{ID: 999}); !isCoded(err, api.CodeNoWindow) {
		t.Errorf("%v", err)
	}
}

func TestSecureDesktopIsTold(t *testing.T) {
	f := &fakeSys{secure: true}
	m := newDeskModel(f)
	if _, err := m.look(); !isCoded(err, api.CodeSecureDesktop) {
		t.Errorf("%v", err)
	}
	if _, err := m.switchWindow(api.WindowSwitch{ID: 1}); !isCoded(err, api.CodeSecureDesktop) {
		t.Errorf("%v", err)
	}
}

func TestOpenTiesTheWindowToTheStart(t *testing.T) {
	pollEvery = 5 * time.Millisecond
	f := &fakeSys{}
	proc := &fakeStarted{pid: 500}
	f.start = func(argv []string) startedProc {
		go func() {
			time.Sleep(30 * time.Millisecond)
			f.mu.Lock()
			f.wins = append([]rawWindow{win(9, "New", 501, `C:\p.exe`)}, f.wins...)
			f.mu.Unlock()
		}()
		return proc
	}
	f.trees = map[uint32]map[uint32]bool{500: {500: true, 501: true}}
	f.set(win(1, "Old", 7, `C:\o.exe`))
	m := newDeskModel(f)
	res, err := m.open(api.DesktopOpen{Command: []string{`C:\p.exe`}, WaitMS: 2000})
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != api.OpenWindow || res.Window == nil || res.Window.Title != "New" || res.Via != api.ViaProcess || res.PID != 500 {
		t.Errorf("%+v", res)
	}
	// Nothing appears, the program stays: nothing.
	f.start = func([]string) startedProc { return &fakeStarted{pid: 600} }
	res, err = m.open(api.DesktopOpen{Command: []string{"x"}, WaitMS: 50})
	if err != nil || res.Outcome != api.OpenNothing || !res.Running {
		t.Errorf("%+v %v", res, err)
	}
	// It ends at once with an error and a message.
	f.start = func([]string) startedProc {
		return &fakeStarted{pid: 700, done: true, code: 3, out: "bad  thing\r\nhappened"}
	}
	res, err = m.open(api.DesktopOpen{Command: []string{"x"}, WaitMS: 3000})
	if err != nil || res.Outcome != api.OpenExited || res.ExitCode != 3 || res.Output != "bad thing happened" {
		t.Errorf("%+v %v", res, err)
	}
}

func TestOpenAnApplicationByItsID(t *testing.T) {
	pollEvery = 5 * time.Millisecond
	f := &fakeSys{apps: []appEntry{{ID: "lnk.1", Name: "Notepad", Target: `C:\w\notepad.exe`}}}
	f.startApp = func(a appEntry) startedProc {
		go func() {
			time.Sleep(20 * time.Millisecond)
			f.mu.Lock()
			f.wins = append(f.wins, win(3, "Untitled", 900, `C:\W\Notepad.exe`)) // another process: it handed over
			f.mu.Unlock()
		}()
		return &fakeStarted{pid: 800, done: true}
	}
	m := newDeskModel(f)
	res, err := m.open(api.DesktopOpen{App: "lnk.1", WaitMS: 2000})
	if err != nil || res.Outcome != api.OpenWindow || res.Via != api.ViaApp {
		t.Errorf("%+v %v", res, err)
	}
	if _, err := m.open(api.DesktopOpen{App: "lnk.zzz"}); err == nil {
		t.Error("an id that no entry has was accepted")
	}
}

func TestCloseSaysWhatHappened(t *testing.T) {
	pollEvery = 5 * time.Millisecond
	f := &fakeSys{}
	f.set(win(1, "Doc", 10, ""))
	m := newDeskModel(f)
	s, _ := m.look()
	id := s.list.Windows[0].ID
	// It closes.
	go func() { time.Sleep(20 * time.Millisecond); f.set() }()
	res, err := m.closeWindow(api.WindowClose{ID: id, WaitMS: 2000})
	if err != nil || res.Outcome != api.CloseClosed {
		t.Errorf("%+v %v", res, err)
	}
	// It asks a question.
	f.set(win(1, "Doc", 10, ""))
	s, _ = m.look()
	id = s.list.Windows[0].ID
	go func() {
		time.Sleep(20 * time.Millisecond)
		f.set(win(4, "Save changes?", 10, ""), win(1, "Doc", 10, ""))
	}()
	res, err = m.closeWindow(api.WindowClose{ID: id, WaitMS: 2000})
	if err != nil || res.Outcome != api.CloseDialog || len(res.Dialogs) != 1 || res.Window == nil {
		t.Errorf("%+v %v", res, err)
	}
	// Nothing happens.
	f.set(win(1, "Doc", 10, ""))
	s, _ = m.look()
	res, err = m.closeWindow(api.WindowClose{ID: s.list.Windows[0].ID, WaitMS: 40})
	if err != nil || res.Outcome != api.CloseNothing {
		t.Errorf("%+v %v", res, err)
	}
}

func TestAppSearch(t *testing.T) {
	apps := []api.DesktopApp{
		{ID: "a", Name: "Notepad"}, {ID: "b", Name: "Paint"}, {ID: "c", Name: "Visual Studio Code", Running: true},
		{ID: "d", Name: "Notes for Notepad users", Comment: "docs"},
	}
	r := searchApps(apps, api.DesktopAppsQuery{Query: "note"})
	if !r.Searched || r.Total != 2 || r.Apps[0].ID != "a" {
		t.Errorf("%+v", r)
	}
	if r := searchApps(apps, api.DesktopAppsQuery{Running: true}); len(r.Apps) != 1 || r.Apps[0].ID != "c" {
		t.Errorf("%+v", r)
	}
	if r := searchApps(apps, api.DesktopAppsQuery{Query: "studio code"}); len(r.Apps) != 1 {
		t.Errorf("%+v", r)
	}
	if r := searchApps(apps, api.DesktopAppsQuery{Limit: 1}); len(r.Apps) != 1 || r.Total != 4 || r.Apps[0].ID != "c" {
		t.Errorf("running first, then limited: %+v", r)
	}
	if id := appID(`Programs\Notepad.lnk`); strings.ContainsAny(id, `/\`) || id != appID(`programs\NOTEPAD.lnk`) {
		t.Errorf("%q", id)
	}
}

// The service and the helper, with pipes between them.
func TestHelperProtocol(t *testing.T) {
	f := &fakeSys{}
	f.set(win(1, "Doc", 10, ""))
	r1, w1 := io.Pipe() // service to helper
	r2, w2 := io.Pipe() // helper to service
	done := make(chan error, 1)
	go func() { done <- helperServe(r1, w2, f) }()
	c := newHelperClient(r2, w1)
	var list api.DesktopWindows
	if err := c.call(helperReq{Op: "list"}, &list, time.Second); err != nil || len(list.Windows) != 1 {
		t.Fatalf("%+v %v", list, err)
	}
	// A coded error comes back with its code.
	var sw api.DesktopSwitched
	err := c.call(helperReq{Op: "switch", Switch: &api.WindowSwitch{ID: 77}}, &sw, time.Second)
	if !isCoded(err, api.CodeNoWindow) {
		t.Errorf("%v", err)
	}
	// A bad request is a bad request.
	err = c.call(helperReq{Op: "switch", Switch: &api.WindowSwitch{}}, &sw, time.Second)
	var bad errCoded
	if !errors.As(err, &bad) || bad.code != api.CodeBadRequest {
		t.Errorf("%v", err)
	}
	if err := c.call(helperReq{Op: "nonsense"}, nil, time.Second); err == nil {
		t.Error("an unknown operation was accepted")
	}
	// The helper ends: the next call says so, and the client stays dead.
	w1.Close()
	if err := <-done; err != nil {
		t.Errorf("%v", err)
	}
	if err := c.call(helperReq{Op: "list"}, &list, time.Second); err == nil || c.alive() {
		t.Errorf("%v", err)
	}
}

func TestHelperThatDoesNotAnswer(t *testing.T) {
	r1, w1 := io.Pipe()
	r2, w2 := io.Pipe()
	go func() { io.Copy(io.Discard, r1) }() // reads, never answers
	_ = w2
	c := newHelperClient(r2, w1)
	if err := c.call(helperReq{Op: "list"}, nil, 50*time.Millisecond); err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Errorf("%v", err)
	}
	if c.alive() {
		t.Error("alive")
	}
}

func TestReadLineLimit(t *testing.T) {
	br := bufio.NewReaderSize(strings.NewReader(strings.Repeat("a", 5000)+"\n"), 64)
	if _, err := readLine(br, 1000); err == nil {
		t.Error("a line over the limit was read")
	}
	br = bufio.NewReaderSize(strings.NewReader(strings.Repeat("a", 500)+"\nrest"), 64)
	if l, err := readLine(br, 1000); err != nil || len(l) != 501 {
		t.Errorf("%d %v", len(l), err)
	}
}

// A shortcut file, made by hand: a header, no item list, a LinkInfo.
func makeLnk(base, suffix string, withInfo bool) []byte {
	b := make([]byte, 76)
	binary.LittleEndian.PutUint32(b[0:], 0x4C)
	flags := uint32(0)
	if withInfo {
		flags |= 2
	}
	binary.LittleEndian.PutUint32(b[20:], flags)
	if !withInfo {
		return b
	}
	li := make([]byte, 28)
	text := append([]byte(base), 0)
	sfxOff := 28 + len(text)
	text = append(text, append([]byte(suffix), 0)...)
	binary.LittleEndian.PutUint32(li[0:], uint32(28+len(text)))
	binary.LittleEndian.PutUint32(li[4:], 28)
	binary.LittleEndian.PutUint32(li[8:], 1)
	binary.LittleEndian.PutUint32(li[16:], 28)
	binary.LittleEndian.PutUint32(li[24:], uint32(sfxOff))
	return append(append(b, li...), text...)
}

func TestLnkTarget(t *testing.T) {
	if p, ok := lnkTarget(makeLnk(`C:\Windows\System32`, `notepad.exe`, true)); !ok || p != `C:\Windows\System32\notepad.exe` {
		t.Errorf("%q %v", p, ok)
	}
	if p, ok := lnkTarget(makeLnk(`C:\Program Files\App\app.exe`, ``, true)); !ok || p != `C:\Program Files\App\app.exe` {
		t.Errorf("%q %v", p, ok)
	}
	for _, bad := range [][]byte{nil, make([]byte, 80), makeLnk("", "", false), makeLnk(`..\x.exe`, "", true), makeLnk("\\\\srv\\share\\x.exe", "", true), makeLnk("C:\\a\x01b.exe", "", true), makeLnk("C:\\\xffa.exe", "", true)} {
		if p, ok := lnkTarget(bad); ok {
			t.Errorf("accepted %q", p)
		}
	}
}

func FuzzLnkTarget(f *testing.F) {
	f.Add(makeLnk(`C:\a`, `b.exe`, true))
	f.Add(makeLnk(``, ``, false))
	f.Fuzz(func(t *testing.T, b []byte) {
		p, ok := lnkTarget(b)
		if ok && (len(p) < 4 || p[1] != ':' || p[2] != '\\' || strings.ContainsAny(p, "\x00\n\r")) {
			t.Fatalf("%q", p)
		}
	})
}

func FuzzHelperServe(f *testing.F) {
	f.Add([]byte(`{"id":1,"op":"list"}` + "\n"))
	f.Add([]byte(`{"id":2,"op":"switch","switch":{"id":4294967295}}` + "\n"))
	f.Add([]byte(`{"id":3,"op":"open","open":{"command":["a"],"wait_ms":1}}` + "\n"))
	f.Add([]byte("not json\n\n{"))
	f.Fuzz(func(t *testing.T, in []byte) {
		fs := &fakeSys{}
		fs.start = func([]string) startedProc { return &fakeStarted{pid: 1, done: true} }
		fs.set(win(1, "a", 1, ""))
		var out strings.Builder
		_ = helperServe(strings.NewReader(string(in)), &out, fs)
	})
}

func TestShellExecuteInfoLayout(t *testing.T) {
	var s shellExecuteInfo
	if unsafe.Sizeof(s) != 112 || unsafe.Offsetof(s.Show) != 48 || unsafe.Offsetof(s.InstApp) != 56 ||
		unsafe.Offsetof(s.HotKey) != 88 || unsafe.Offsetof(s.Process) != 104 || unsafe.Offsetof(s.Verb) != 16 {
		t.Errorf("size %d, show %d, hotkey %d, process %d", unsafe.Sizeof(s), unsafe.Offsetof(s.Show), unsafe.Offsetof(s.HotKey), unsafe.Offsetof(s.Process))
	}
}

// A Windows machine's screen is its desktop: the Linux console's target is
// refused by name, not started somewhere else.
func TestConsoleTargetIsRefusedOnWindows(t *testing.T) {
	for _, target := range []string{"console", "elsewhere"} {
		if err := refuseConsoleTarget(target); err == nil || !strings.Contains(err.Error(), "target") {
			t.Errorf("target %q: %v", target, err)
		}
	}
	for _, ok := range []string{"", "desktop"} {
		if err := refuseConsoleTarget(ok); err != nil {
			t.Errorf("target %q: %v", ok, err)
		}
	}
}

// A free command starts only in the session of the account the daemon names,
// compared as accounts (SIDs), not as text.
func TestFreeCommandStartsOnlyInTheNamedUsersSession(t *testing.T) {
	const local, domain, system = "S-1-5-21-1-2-3-1001", "S-1-5-21-9-9-9-1001", "S-1-5-18"
	accounts := map[string]string{"vagrant": local, "CORP\\vagrant": domain, "SYSTEM": system, "Users": ""}
	resolve := func(n string) (string, error) {
		sid, ok := accounts[n]
		if !ok || sid == "" {
			return "", errors.New("no such account or not a user")
		}
		return sid, nil
	}
	cmd := func(user string) api.DesktopOpen { return api.DesktopOpen{Command: []string{"cmd"}, CommandUser: user} }
	other := func(err error) bool {
		var c errCoded
		return errors.As(err, &c) && c.code == api.CodeOtherUser && c.status == 409
	}
	for _, c := range []struct {
		name    string
		req     api.DesktopOpen
		session string
		refused bool
	}{
		{"the named user is signed in", cmd("vagrant"), local, false},
		{"the SID's case does not matter", cmd("vagrant"), strings.ToLower(local), false},
		{"another user is signed in", cmd("vagrant"), "S-1-5-21-1-2-3-1002", true},
		{"a domain account of the same name is another account", cmd("CORP\\vagrant"), local, true},
		{"and the local one is not the domain's", cmd("vagrant"), domain, true},
		{"no user named", cmd(""), local, true},
		{"a name that is no user", cmd("Users"), local, true},
		{"a name that is no account", cmd("nobody"), local, true},
		{"never as the system", cmd("SYSTEM"), system, true},
		{"nor in a session of the system", cmd("vagrant"), system, true},
		{"a menu application is for whoever is signed in", api.DesktopOpen{App: "x", CommandUser: "vagrant"}, domain, false},
		{"and without a user too", api.DesktopOpen{App: "x"}, domain, false},
	} {
		err := checkCommandUser(c.req, c.session, resolve)
		if c.refused != other(err) || (err != nil) != c.refused {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}
