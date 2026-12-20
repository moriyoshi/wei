//go:build windows

package guest

import (
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The input process (windesk_pointer.go says why it exists). The service starts it as SYSTEM, in the active console
// session: the service's own token, copied, with the session changed (it has the privilege for that, and the one for
// CreateProcessAsUser). It is the same program with the argument `input-helper`, and its standard input and output are
// anonymous pipes, so nothing but the service has a way to it (the same as for the desktop helper, startPiped). The
// session's desktop is where it starts; before each message it attaches its thread to the desktop that has the input
// at that moment (Default, or Winlogon: the lock screen, the sign-in screen and the secure desktop of a consent prompt),
// which only a process of SYSTEM can do for the ones that are not the user's. Pointer input only: it opens no
// clipboard, starts no program, reads no file.

const inputSessionTimeout = 3 * time.Second

// startInputProc starts an input process in the session.
func startInputProc(sid uint32) (inputProc, error) {
	var self windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY, &self); err != nil {
		return nil, fmt.Errorf("OpenProcessToken: %w", err)
	}
	defer self.Close()
	var tok windows.Token
	if err := windows.DuplicateTokenEx(self, windows.MAXIMUM_ALLOWED, nil, windows.SecurityImpersonation, windows.TokenPrimary, &tok); err != nil {
		return nil, fmt.Errorf("DuplicateTokenEx: %w", err)
	}
	defer tok.Close()
	if err := windows.SetTokenInformation(tok, windows.TokenSessionId, (*byte)(unsafe.Pointer(&sid)), 4); err != nil {
		return nil, fmt.Errorf("SetTokenInformation(TokenSessionId=%d): %w", sid, err)
	}
	p, err := startPiped(tok, "input-helper")
	if err != nil {
		return nil, err
	}
	done := func() {
		if p.job != nil {
			_ = p.job.terminate()
			p.job.close()
		}
		windows.CloseHandle(p.proc)
		p.in.Close()
		p.out.Close()
	}
	return &winInputProc{pipeProc: newPipeProc(p.out, p.in, inputSessionTimeout, done), proc: p.proc}, nil
}

type winInputProc struct {
	*pipeProc
	proc windows.Handle
}

func (w *winInputProc) alive() bool {
	if !w.pipeProc.alive() {
		return false
	}
	ev, _ := windows.WaitForSingleObject(w.proc, 0)
	return ev == uint32(windows.WAIT_TIMEOUT)
}

func activeConsoleSession() uint32 { return windows.WTSGetActiveConsoleSessionId() }

// ---- in the input process ----

// InputHelperMain is `wei-agent input-helper`: it moves the pointer as the service tells it until its input
// ends or a message is not right.
func InputHelperMain(in io.Reader, out io.Writer) int {
	runtime.LockOSThread() // SetThreadDesktop is for this thread, and all of the work is on it
	procSetProcessDPIAware.Call()
	s := &inputSys{}
	defer s.release()
	if err := pointerServe(in, out, s); err != nil {
		fmt.Fprintln(os.Stderr, "input-helper:", err)
		return 1
	}
	return 0
}

type inputSys struct {
	desk windows.Handle // the desktop this thread is on, when it is one that we opened
	name string
}

// winStatus is an error that carries a Windows error number back to the service.
type winStatus struct {
	what string
	code uint32
}

func (e winStatus) Error() string  { return fmt.Sprintf("%s: %v", e.what, windows.Errno(e.code)) }
func (e winStatus) Status() uint32 { return e.code }

func deskName(h uintptr) string {
	buf := make([]uint16, 64)
	var need uint32
	if r, _, _ := procGetUserObjectInformation.Call(h, 2, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)*2), uintptr(unsafe.Pointer(&need))); r == 0 {
		return ""
	}
	return windows.UTF16ToString(buf)
}

var procSetThreadDesktop = user32.NewProc("SetThreadDesktop")

const genericAll = 0x10000000

// attach puts the thread on the desktop that has the input now, when it is not on it already. The desktop switches
// while a prompt comes up or goes away, and opening it can fail for a moment: that is tried once more.
func (s *inputSys) attach() error {
	var last error
	for try := 0; try < 2; try++ {
		if try > 0 {
			time.Sleep(50 * time.Millisecond)
		}
		h, _, e := procOpenInputDesktop.Call(0, 0, genericAll)
		if h == 0 {
			last = winStatus{"OpenInputDesktop", errnoOf(e)}
			continue
		}
		name := deskName(h)
		if s.desk != 0 && strings.EqualFold(name, s.name) {
			procCloseDesktop.Call(h)
			return nil
		}
		if r, _, e := procSetThreadDesktop.Call(h); r == 0 {
			procCloseDesktop.Call(h)
			last = winStatus{"SetThreadDesktop(" + name + ")", errnoOf(e)}
			continue
		}
		if s.desk != 0 {
			procCloseDesktop.Call(uintptr(s.desk)) // the thread is not on it any more
		}
		s.desk, s.name = windows.Handle(h), name
		return nil
	}
	return last
}

func (s *inputSys) release() {
	if s.desk != 0 {
		procCloseDesktop.Call(uintptr(s.desk))
	}
}

func errnoOf(e error) uint32 {
	if en, ok := e.(windows.Errno); ok && en != 0 {
		return uint32(en)
	}
	return statusRefused
}

func (s *inputSys) ScreenSize() (int, int) {
	_ = s.attach() // the size of the screen that has the input
	w, _, _ := procGetSystemMetrics.Call(smCxScreen)
	h, _, _ := procGetSystemMetrics.Call(smCyScreen)
	return int(w), int(h)
}

// SendInput, with positions in the 0-65535 range over the primary screen (the process is DPI aware, so the screen size
// is in real pixels like the console's).
var procSendInput = user32.NewProc("SendInput")

type winInput struct { // INPUT with a MOUSEINPUT, 40 bytes on a 64-bit Windows
	Type  uint32
	_     uint32
	DX    int32
	DY    int32
	Data  uint32
	Flags uint32
	Time  uint32
	_     uint32
	Extra uintptr
}

var _ [40 - unsafe.Sizeof(winInput{})]byte
var _ [unsafe.Sizeof(winInput{}) - 40]byte

const (
	inputMouse         = 0
	mouseeventMove     = 0x0001
	mouseeventAbs      = 0x8000
	mouseeventWheel    = 0x0800
	wheelDelta         = 120
	xbutton1, xbutton2 = 1, 2
)

var buttonFlags = map[int][2]uint32{ // down, up
	1: {0x0002, 0x0004}, 2: {0x0020, 0x0040}, 3: {0x0008, 0x0010}, 4: {0x0080, 0x0100}, 5: {0x0080, 0x0100},
}

func (s *inputSys) Pointer(x, y int, steps []pointerStep) error {
	if err := s.attach(); err != nil {
		return err
	}
	w, h := s.ScreenSize()
	norm := func(v, size int) int32 {
		if size <= 1 {
			return 0
		}
		return int32((int64(v)*65535 + int64(size-1)/2) / int64(size-1))
	}
	in := []winInput{{Type: inputMouse, DX: norm(x, w), DY: norm(y, h), Flags: mouseeventMove | mouseeventAbs}}
	for _, st := range steps {
		e := winInput{Type: inputMouse, DX: norm(x, w), DY: norm(y, h), Flags: mouseeventAbs}
		switch {
		case st.Wheel != 0:
			e.Flags |= mouseeventWheel
			e.Data = uint32(int32(st.Wheel * wheelDelta))
		case st.Button >= 1 && st.Button <= 5:
			f := buttonFlags[st.Button]
			if st.Down {
				e.Flags |= f[0]
			} else {
				e.Flags |= f[1]
			}
			if st.Button == 4 {
				e.Data = xbutton1
			} else if st.Button == 5 {
				e.Data = xbutton2
			}
		default:
			continue
		}
		in = append(in, e)
	}
	n, _, err := procSendInput.Call(uintptr(len(in)), uintptr(unsafe.Pointer(&in[0])), unsafe.Sizeof(in[0]))
	if int(n) != len(in) {
		return winStatus{fmt.Sprintf("SendInput took %d of %d events on desktop %q", n, len(in), s.name), errnoOf(err)}
	}
	return nil
}
