//go:build windows

package guest

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The helper of the desktop: this program again, started by the service in the
// signed-in user's session on the user's desktop (winsta0\default), as that
// user. It lists windows, raises and closes them, and starts programs there.
// UNPROVEN: written from the documentation of the calls, never run on Windows.

// Window and style bits of winuser.h that the helper reads.
const (
	wsDisabled      = 0x08000000
	wsCaption       = 0x00C00000
	wsExToolWindow  = 0x00000080
	wsExAppWindow   = 0x00040000
	seeNoCloseProc  = 0x00000040
	seeNoAsync      = 0x00000100
	dwmaCloaked     = 14
	dwmaFrameBounds = 9
)

var (
	user32                       = windows.NewLazySystemDLL("user32.dll")
	dwmapi                       = windows.NewLazySystemDLL("dwmapi.dll")
	shell32                      = windows.NewLazySystemDLL("shell32.dll")
	procEnumWindows              = user32.NewProc("EnumWindows")
	procIsWindowVisible          = user32.NewProc("IsWindowVisible")
	procIsIconic                 = user32.NewProc("IsIconic")
	procIsZoomed                 = user32.NewProc("IsZoomed")
	procGetWindowTextW           = user32.NewProc("GetWindowTextW")
	procGetClassNameW            = user32.NewProc("GetClassNameW")
	procGetWindowThreadProcessID = user32.NewProc("GetWindowThreadProcessId")
	procGetWindowRect            = user32.NewProc("GetWindowRect")
	procGetWindowPlacement       = user32.NewProc("GetWindowPlacement")
	procGetWindowLongPtrW        = user32.NewProc("GetWindowLongPtrW")
	procGetWindow                = user32.NewProc("GetWindow")
	procGetForegroundWindow      = user32.NewProc("GetForegroundWindow")
	procSetForegroundWindow      = user32.NewProc("SetForegroundWindow")
	procBringWindowToTop         = user32.NewProc("BringWindowToTop")
	procShowWindow               = user32.NewProc("ShowWindow")
	procPostMessageW             = user32.NewProc("PostMessageW")
	procGetSystemMetrics         = user32.NewProc("GetSystemMetrics")
	procOpenInputDesktop         = user32.NewProc("OpenInputDesktop")
	procCloseDesktop             = user32.NewProc("CloseDesktop")
	procGetUserObjectInformation = user32.NewProc("GetUserObjectInformationW")
	procAttachThreadInput        = user32.NewProc("AttachThreadInput")
	procSetProcessDPIAware       = user32.NewProc("SetProcessDPIAware")
	procKeybdEvent               = user32.NewProc("keybd_event")
	procDwmGetWindowAttribute    = dwmapi.NewProc("DwmGetWindowAttribute")
	procShellExecuteExW          = shell32.NewProc("ShellExecuteExW")
	procIsWindow                 = user32.NewProc("IsWindow")
	procIsHungAppWindow          = user32.NewProc("IsHungAppWindow")
	procSetWindowPos             = user32.NewProc("SetWindowPos")
	procShowWindowAsync          = user32.NewProc("ShowWindowAsync")
	procGetGUIThreadInfo         = user32.NewProc("GetGUIThreadInfo")
	procGetAsyncKeyState         = user32.NewProc("GetAsyncKeyState")
	procSendMessageTimeoutW      = user32.NewProc("SendMessageTimeoutW")
)

const (
	gwlStyle   = ^uintptr(15) // -16
	gwlExStyle = ^uintptr(19) // -20
	gwOwner    = 4
	swRestore  = 9
	wmClose    = 0x0010
	smCxScreen = 0
	smCyScreen = 1
	vkMenu     = 0x12
	keyUp      = 0x0002
)

type winRect struct{ Left, Top, Right, Bottom int32 }

type windowPlacement struct {
	Length, Flags, ShowCmd uint32
	MinPosition, MaxPos    [2]int32
	NormalPosition         winRect
	Device                 winRect
}

// realSys is winSys on Windows.
type realSys struct {
	mu      sync.Mutex
	apps    []appEntry
	appsAt  time.Time
	self    uint32
	screenW int
	screenH int
}

func newRealSys() *realSys { return &realSys{self: uint32(os.Getpid())} }

func (s *realSys) ScreenSize() (int, int) {
	w, _, _ := procGetSystemMetrics.Call(smCxScreen)
	h, _, _ := procGetSystemMetrics.Call(smCyScreen)
	return int(w), int(h)
}

func getText(proc *windows.LazyProc, h uintptr, max int) string {
	buf := make([]uint16, max)
	n, _, _ := proc.Call(h, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	return windows.UTF16ToString(buf[:n])
}

var enumResult struct {
	mu sync.Mutex
	h  []uintptr
}

// The callback is made once: each one made stays for the life of the process.
var enumCallback = syscall.NewCallback(func(h, _ uintptr) uintptr {
	enumResult.h = append(enumResult.h, h)
	return 1
})

func (s *realSys) Windows() ([]rawWindow, error) {
	enumResult.mu.Lock()
	enumResult.h = enumResult.h[:0]
	r, _, e := procEnumWindows.Call(enumCallback, 0)
	handles := append([]uintptr(nil), enumResult.h...)
	enumResult.mu.Unlock()
	if r == 0 {
		return nil, fmt.Errorf("EnumWindows: %v", e)
	}
	sw, sh := s.ScreenSize()
	var out []rawWindow
	for _, h := range handles {
		vis, _, _ := procIsWindowVisible.Call(h)
		if vis == 0 {
			continue
		}
		var pid uint32
		procGetWindowThreadProcessID.Call(h, uintptr(unsafe.Pointer(&pid)))
		if pid == s.self {
			continue
		}
		w := rawWindow{HWND: uint64(h), PID: pid, Visible: true}
		w.Title = cut(getText(procGetWindowTextW, h, 512), 1024)
		w.Class = getText(procGetClassNameW, h, 256)
		owner, _, _ := procGetWindow.Call(h, gwOwner)
		w.Owner = uint64(owner)
		style, _, _ := procGetWindowLongPtrW.Call(h, gwlStyle)
		ex, _, _ := procGetWindowLongPtrW.Call(h, gwlExStyle)
		w.Disabled = style&wsDisabled != 0
		w.ToolWindow = ex&wsExToolWindow != 0
		w.AppWindow = ex&wsExAppWindow != 0
		var cloaked uint32
		procDwmGetWindowAttribute.Call(h, dwmaCloaked, uintptr(unsafe.Pointer(&cloaked)), 4)
		w.Cloaked = cloaked != 0
		ic, _, _ := procIsIconic.Call(h)
		zm, _, _ := procIsZoomed.Call(h)
		w.Minimized, w.Maximized = ic != 0, zm != 0
		var rc winRect
		if w.Minimized {
			wp := windowPlacement{Length: uint32(unsafe.Sizeof(windowPlacement{}))}
			procGetWindowPlacement.Call(h, uintptr(unsafe.Pointer(&wp)))
			rc = wp.NormalPosition
		} else if hr, _, _ := procDwmGetWindowAttribute.Call(h, dwmaFrameBounds, uintptr(unsafe.Pointer(&rc)), unsafe.Sizeof(rc)); hr != 0 {
			procGetWindowRect.Call(h, uintptr(unsafe.Pointer(&rc)))
		}
		w.X, w.Y, w.W, w.H = int(rc.Left), int(rc.Top), int(rc.Right-rc.Left), int(rc.Bottom-rc.Top)
		w.Fullscreen = !w.Minimized && style&wsCaption != wsCaption && w.W >= sw && w.H >= sh
		w.Exe = exeOf(pid)
		out = append(out, w)
	}
	return out, nil
}

func exeOf(pid uint32) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, 1024)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &n); err != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

func (s *realSys) Foreground() uint64 {
	h, _, _ := procGetForegroundWindow.Call()
	return uint64(h)
}

// SecureDesktop: when the input desktop is not the user's (a consent prompt, the
// lock screen), a program of the user can't open it, or it isn't "Default".
func (s *realSys) SecureDesktop() bool {
	h, _, _ := procOpenInputDesktop.Call(0, 0, 0x0001) // DESKTOP_READOBJECTS
	if h == 0 {
		return true
	}
	defer procCloseDesktop.Call(h)
	buf := make([]uint16, 64)
	var need uint32
	r, _, _ := procGetUserObjectInformation.Call(h, 2, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)*2), uintptr(unsafe.Pointer(&need)))
	return r != 0 && !strings.EqualFold(windows.UTF16ToString(buf), "Default")
}

func (s *realSys) Activate(h uint64) error {
	hw := uintptr(h)
	if ic, _, _ := procIsIconic.Call(hw); ic != 0 {
		procShowWindow.Call(hw, swRestore)
	}
	try := func() bool {
		fg, _, _ := procGetForegroundWindow.Call()
		var fgThread, tgtThread uint32
		if fg != 0 {
			t, _, _ := procGetWindowThreadProcessID.Call(fg, 0)
			fgThread = uint32(t)
		}
		t, _, _ := procGetWindowThreadProcessID.Call(hw, 0)
		tgtThread = uint32(t)
		me := windows.GetCurrentThreadId()
		attached := fgThread != 0 && fgThread != me
		if attached {
			procAttachThreadInput.Call(uintptr(me), uintptr(fgThread), 1)
		}
		procBringWindowToTop.Call(hw)
		procSetForegroundWindow.Call(hw)
		if attached {
			procAttachThreadInput.Call(uintptr(me), uintptr(fgThread), 0)
		}
		_ = tgtThread
		time.Sleep(50 * time.Millisecond)
		now, _, _ := procGetForegroundWindow.Call()
		return now == hw
	}
	if try() {
		return nil
	}
	// Windows lets a process that has just had input take the foreground: a tap
	// of Alt counts as input.
	procKeybdEvent.Call(vkMenu, 0, 0, 0)
	procKeybdEvent.Call(vkMenu, 0, keyUp, 0)
	try()
	return nil
}

func (s *realSys) CloseWindow(h uint64) error {
	r, _, e := procPostMessageW.Call(uintptr(h), wmClose, 0, 0)
	if r == 0 {
		return fmt.Errorf("PostMessage: %v", e)
	}
	return nil
}

// ---- applications ----

func (s *realSys) Apps() ([]appEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.apps != nil && time.Since(s.appsAt) < 15*time.Second {
		return s.apps, nil
	}
	var out []appEntry
	for _, root := range []string{
		filepath.Join(os.Getenv("ProgramData"), `Microsoft\Windows\Start Menu\Programs`),
		filepath.Join(os.Getenv("APPDATA"), `Microsoft\Windows\Start Menu\Programs`),
	} {
		if root == `Microsoft\Windows\Start Menu\Programs` || strings.HasPrefix(root, `Microsoft`) {
			continue // the variable was not set
		}
		filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil || len(out) >= 2000 {
				return nil
			}
			if d.IsDir() {
				if rel, _ := filepath.Rel(root, p); strings.Count(rel, `\`) > 4 {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.EqualFold(filepath.Ext(p), ".lnk") || d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			e := appEntry{ID: appID(rel), Name: strings.TrimSuffix(d.Name(), filepath.Ext(d.Name())), Path: p}
			if st, err := os.Stat(p); err == nil && st.Size() <= 1<<20 {
				if b, err := os.ReadFile(p); err == nil {
					e.Target, _ = lnkTarget(b)
				}
			}
			out = append(out, e)
			return nil
		})
	}
	s.apps, s.appsAt = out, time.Now()
	return out, nil
}

type shellProc struct {
	pid uint32
	h   windows.Handle
}

func (p *shellProc) PID() int { return int(p.pid) }
func (p *shellProc) Done() (bool, int) {
	if p.h == 0 {
		return false, 0
	}
	if ev, _ := windows.WaitForSingleObject(p.h, 0); ev != uint32(windows.WAIT_OBJECT_0) {
		return false, 0
	}
	var code uint32
	windows.GetExitCodeProcess(p.h, &code)
	return true, int(code)
}
func (p *shellProc) Output() string { return "" }

func (s *realSys) StartApp(a appEntry) (startedProc, error) {
	file, err := windows.UTF16PtrFromString(a.Path)
	if err != nil {
		return nil, err
	}
	verb, _ := windows.UTF16PtrFromString("open")
	info := shellExecuteInfo{Mask: seeNoCloseProc | seeNoAsync, Verb: verb, File: file, Show: 1}
	info.Size = uint32(unsafe.Sizeof(info))
	r, _, e := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&info)))
	if r == 0 {
		return nil, fmt.Errorf("start %s: %v", a.Name, e)
	}
	p := &shellProc{h: windows.Handle(info.Process)}
	if p.h != 0 {
		p.pid, _ = windows.GetProcessId(p.h)
	}
	return p, nil
}

type cmdProc struct {
	cmd  *exec.Cmd
	out  *tailBuffer
	mu   sync.Mutex
	done bool
	code int
}

func (p *cmdProc) PID() int { return p.cmd.Process.Pid }
func (p *cmdProc) Done() (bool, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.done, p.code
}
func (p *cmdProc) Output() string { return p.out.String() }

func (s *realSys) StartCommand(argv []string) (startedProc, error) {
	if len(argv) == 0 {
		return nil, errors.New("no command")
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	out := &tailBuffer{max: 2048}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &cmdProc{cmd: cmd, out: out}
	go func() {
		err := cmd.Wait()
		p.mu.Lock()
		p.done, p.code = true, cmd.ProcessState.ExitCode()
		_ = err
		p.mu.Unlock()
	}()
	return p, nil
}

// Tree is the process and every process started by it, from a snapshot of all
// processes.
func (s *realSys) Tree(pid uint32) map[uint32]bool {
	out := map[uint32]bool{}
	if pid == 0 {
		return out
	}
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		out[pid] = true
		return out
	}
	defer windows.CloseHandle(snap)
	children := map[uint32][]uint32{}
	var e windows.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	for err := windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		children[e.ParentProcessID] = append(children[e.ParentProcessID], e.ProcessID)
	}
	queue := []uint32{pid}
	out[pid] = true
	for len(queue) > 0 && len(out) < 512 {
		p := queue[0]
		queue = queue[1:]
		for _, c := range children[p] {
			if !out[c] {
				out[c] = true
				queue = append(queue, c)
			}
		}
	}
	return out
}

// DesktopHelperMain is `wei-agent desktop-helper`: it answers the
// service on its standard input and output until they close.
func DesktopHelperMain(in io.Reader, out io.Writer) int {
	procSetProcessDPIAware.Call() // real pixels, not scaled ones
	if err := helperServe(in, out, newRealSys()); err != nil {
		fmt.Fprintln(os.Stderr, "desktop-helper:", err)
		return 1
	}
	return 0
}

// ---- arranging ----

const (
	wsThickFrame  = 0x00040000
	wsMaximizeBox = 0x00010000
	swMaximize    = 3
	swpNoZOrder   = 0x0004
	swpNoActivate = 0x0010
	swpNoOwnerZ   = 0x0200
	swpAsync      = 0x4000 // the call returns without waiting for the program
	smXVirtual    = 76
	smYVirtual    = 77
	smCxVirtual   = 78
	smCyVirtual   = 79
	vkLButton     = 0x01
	guiInMoveSize = 0x00000002
)

type guiThreadInfo struct {
	Size, Flags                                        uint32
	Active, Focus, Capture, MenuOwner, MoveSize, Caret uintptr
	CaretRect                                          winRect
}

func (s *realSys) VirtualScreen() (x, y, w, h int) {
	get := func(i uintptr) int { r, _, _ := procGetSystemMetrics.Call(i); return int(int32(r)) }
	return get(smXVirtual), get(smYVirtual), get(smCxVirtual), get(smCyVirtual)
}

func (s *realSys) Geometry(h uint64) (geom, error) {
	hw := uintptr(h)
	if ok, _, _ := procIsWindow.Call(hw); ok == 0 {
		return geom{}, errNoWindow
	}
	var g geom
	style, _, _ := procGetWindowLongPtrW.Call(hw, gwlStyle)
	ic, _, _ := procIsIconic.Call(hw)
	zm, _, _ := procIsZoomed.Call(hw)
	g.Minimized, g.Maximized = ic != 0, zm != 0
	g.Fixed = style&wsThickFrame == 0 && style&wsMaximizeBox == 0
	var outer, frame winRect
	if g.Minimized {
		wp := windowPlacement{Length: uint32(unsafe.Sizeof(windowPlacement{}))}
		procGetWindowPlacement.Call(hw, uintptr(unsafe.Pointer(&wp)))
		outer, frame = wp.NormalPosition, wp.NormalPosition
	} else {
		procGetWindowRect.Call(hw, uintptr(unsafe.Pointer(&outer)))
		if hr, _, _ := procDwmGetWindowAttribute.Call(hw, dwmaFrameBounds, uintptr(unsafe.Pointer(&frame)), unsafe.Sizeof(frame)); hr != 0 {
			frame = outer
		}
	}
	toBox := func(r winRect) box {
		return box{int(r.Left), int(r.Top), int(r.Right - r.Left), int(r.Bottom - r.Top)}
	}
	g.Frame, g.Outer = toBox(frame), toBox(outer)
	var pid uint32
	tid, _, _ := procGetWindowThreadProcessID.Call(hw, uintptr(unsafe.Pointer(&pid)))
	g.Elevated = moreRightsThanUs(pid)
	hung, _, _ := procIsHungAppWindow.Call(hw)
	g.Hung = hung != 0
	if tid != 0 {
		gi := guiThreadInfo{Size: uint32(unsafe.Sizeof(guiThreadInfo{}))}
		if r, _, _ := procGetGUIThreadInfo.Call(tid, uintptr(unsafe.Pointer(&gi))); r != 0 && gi.Flags&guiInMoveSize != 0 {
			key, _, _ := procGetAsyncKeyState.Call(vkLButton)
			g.Dragging = key&0x8000 != 0
		}
	}
	return g, nil
}

// integrityRID is the integrity level of the process's token (0x2000 medium,
// 0x3000 high), and false when it can't be read.
func integrityRID(proc windows.Handle) (uint32, bool) {
	var tok windows.Token
	if err := windows.OpenProcessToken(proc, windows.TOKEN_QUERY, &tok); err != nil {
		return 0, false
	}
	defer tok.Close()
	var need uint32
	_ = windows.GetTokenInformation(tok, windows.TokenIntegrityLevel, nil, 0, &need)
	if need == 0 || need > 1024 {
		return 0, false
	}
	buf := make([]byte, need)
	if err := windows.GetTokenInformation(tok, windows.TokenIntegrityLevel, &buf[0], need, &need); err != nil {
		return 0, false
	}
	sid := (*windows.Tokenmandatorylabel)(unsafe.Pointer(&buf[0])).Label.Sid
	n := sid.SubAuthorityCount()
	if n == 0 {
		return 0, false
	}
	return sid.SubAuthority(uint32(n - 1)), true
}

var (
	ownIntegrityOnce sync.Once
	ownIntegrity     uint32
)

// moreRightsThanUs reports whether the process has a higher integrity level
// than this one, or can't be looked at (which only a process with more rights
// does to one with fewer): its windows can't be changed from here (UIPI).
func moreRightsThanUs(pid uint32) bool {
	ownIntegrityOnce.Do(func() {
		ownIntegrity, _ = integrityRID(windows.CurrentProcess())
	})
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	defer windows.CloseHandle(h)
	rid, ok := integrityRID(h)
	if !ok {
		return true
	}
	return ownIntegrity != 0 && rid > ownIntegrity
}

// sysFailed turns the failure of a call that returned 0 into an error.
func sysFailed(what string, h uintptr, e error) error {
	if ok, _, _ := procIsWindow.Call(h); ok == 0 {
		return errNoWindow
	}
	if errors.Is(e, windows.ERROR_ACCESS_DENIED) {
		return errAccessDenied
	}
	return fmt.Errorf("%s: %v", what, e)
}

// Place asks for the rectangle without waiting for the program: a program
// that doesn't take its messages must not hold the helper.
func (s *realSys) Place(h uint64, outer box) error {
	hw := uintptr(h)
	r, _, e := procSetWindowPos.Call(hw, 0, uintptr(int32(outer.X)), uintptr(int32(outer.Y)), uintptr(int32(outer.W)), uintptr(int32(outer.H)),
		swpNoZOrder|swpNoActivate|swpNoOwnerZ|swpAsync)
	if r == 0 {
		return sysFailed("SetWindowPos", hw, e)
	}
	return nil
}

func (s *realSys) ShowWindow(h uint64, c showCmd) error {
	hw := uintptr(h)
	cmd := uintptr(swRestore)
	if c == showMaximize {
		cmd = swMaximize
	}
	// ShowWindowAsync posts the request to the program's own thread.
	r, _, e := procShowWindowAsync.Call(hw, cmd)
	if r == 0 {
		return sysFailed("ShowWindowAsync", hw, e)
	}
	return nil
}

// Responds sends WM_NULL, which carries nothing and does nothing, with a time
// limit and without waiting for a program that is known to be hung.
func (s *realSys) Responds(h uint64, within time.Duration) bool {
	const wmNull, smtoAbortIfHung = 0, 0x0002
	var res uintptr
	r, _, _ := procSendMessageTimeoutW.Call(uintptr(h), wmNull, 0, 0, smtoAbortIfHung, uintptr(within.Milliseconds()), uintptr(unsafe.Pointer(&res)))
	return r != 0
}
