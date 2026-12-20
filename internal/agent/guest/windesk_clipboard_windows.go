//go:build windows

package guest

import (
	"errors"
	"fmt"
	"runtime"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The real clipboard for the helper (see windesk_clipboard.go).
// UNPROVEN: written from the documentation of the calls, never run on Windows.

var (
	procOpenClipboard         = user32.NewProc("OpenClipboard")
	procCloseClipboard        = user32.NewProc("CloseClipboard")
	procEmptyClipboard        = user32.NewProc("EmptyClipboard")
	procEnumClipboardFormats  = user32.NewProc("EnumClipboardFormats")
	procGetClipboardFormatNam = user32.NewProc("GetClipboardFormatNameW")
	procGetClipboardData      = user32.NewProc("GetClipboardData")
	procSetClipboardData      = user32.NewProc("SetClipboardData")
	procCreateWindowExW       = user32.NewProc("CreateWindowExW")
	procDestroyWindow         = user32.NewProc("DestroyWindow")
	procGlobalAlloc           = kernel32.NewProc("GlobalAlloc")
	procGlobalFree            = kernel32.NewProc("GlobalFree")
	procGlobalLock            = kernel32.NewProc("GlobalLock")
	procGlobalUnlock          = kernel32.NewProc("GlobalUnlock")
	procGlobalSize            = kernel32.NewProc("GlobalSize")
)

const (
	clipOpenWait  = 2 * time.Second // another program has it open
	clipOpTimeout = 3 * time.Second // the owner renders its data
	gmemMoveable  = 0x0002
	hwndMessage   = ^uintptr(2) // -3
	maxClipFormat = 256
)

// clipHung counts the workers that were given up on and have not come back:
// each holds the clipboard open, so a new call says so at once.
var clipHung atomic.Int32

// ClipboardDo runs f in a worker that has the clipboard open. OpenClipboard
// belongs to the thread that made it, so the worker keeps its thread for the
// whole of open, f and close; if the owner of the data does not answer, the
// helper gives up on the worker after clipOpTimeout and answers errClipNoReply
// (the worker ends when the owner does, or never).
func (s *realSys) ClipboardDo(f func(c winClip) error) error {
	if clipHung.Load() > 0 {
		return errClipNoReply
	}
	var settled atomic.Bool // set by whichever of the worker and the caller finishes first
	opened := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer func() {
			if !settled.CompareAndSwap(false, true) {
				clipHung.Add(-1) // the caller had given up on it
			}
		}()
		hwnd, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(windows.StringToUTF16Ptr("STATIC"))), 0, 0, 0, 0, 0, 0, hwndMessage, 0, 0, 0)
		if hwnd != 0 {
			defer procDestroyWindow.Call(hwnd)
		}
		deadline := time.Now().Add(clipOpenWait)
		for {
			r, _, e := procOpenClipboard.Call(hwnd)
			if r != 0 {
				break
			}
			if !errors.Is(e, windows.ERROR_ACCESS_DENIED) {
				done <- fmt.Errorf("OpenClipboard: %v", e)
				return
			}
			if time.Now().After(deadline) {
				done <- errClipBusy
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		close(opened)
		defer procCloseClipboard.Call()
		done <- f(&realClip{hwnd: hwnd})
	}()
	select {
	case <-opened:
	case err := <-done:
		return err
	case <-time.After(clipOpenWait + time.Second):
		return giveUp(&settled, errClipBusy)
	}
	select {
	case err := <-done:
		return err
	case <-time.After(clipOpTimeout):
		return giveUp(&settled, errClipNoReply)
	}
}

func giveUp(settled *atomic.Bool, err error) error {
	if settled.CompareAndSwap(false, true) {
		clipHung.Add(1)
	}
	return err
}

type realClip struct{ hwnd uintptr }

func (c *realClip) Formats() []clipFmt {
	var out []clipFmt
	var id uintptr
	for len(out) < maxClipFormat {
		id, _, _ = procEnumClipboardFormats.Call(id)
		if id == 0 {
			break
		}
		f := clipFmt{ID: uint32(id)}
		if id >= 0xC000 {
			buf := make([]uint16, 128)
			n, _, _ := procGetClipboardFormatNam.Call(id, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
			f.Name = windows.UTF16ToString(buf[:n])
		}
		out = append(out, f)
	}
	return out
}

// locked gives the bytes of a clipboard format's memory (n of them at most).
func locked(h uintptr, fn func(p unsafe.Pointer, size int)) {
	size, _, _ := procGlobalSize.Call(h)
	p, _, _ := procGlobalLock.Call(h)
	if p == 0 {
		return
	}
	defer procGlobalUnlock.Call(h)
	// The address comes from GlobalLock, not from Go memory.
	fn(*(*unsafe.Pointer)(unsafe.Pointer(&p)), int(size))
}

func (c *realClip) Dword(id uint32) (uint32, bool) {
	h, _, _ := procGetClipboardData.Call(uintptr(id))
	if h == 0 {
		return 0, false
	}
	var v uint32
	ok := false
	locked(h, func(p unsafe.Pointer, size int) {
		if size >= 4 {
			v, ok = *(*uint32)(p), true
		}
	})
	return v, ok
}

func (c *realClip) Text(limit int) ([]uint16, int, error) {
	h, _, _ := procGetClipboardData.Call(cfUnicodeText)
	if h == 0 {
		return nil, 0, errClipNoReply
	}
	var out []uint16
	total := 0
	locked(h, func(p unsafe.Pointer, size int) {
		all := unsafe.Slice((*uint16)(p), size/2)
		n := 0
		for n < len(all) && all[n] != 0 {
			n++
		}
		total = n
		out = append([]uint16(nil), all[:min(n, limit)]...)
	})
	return out, total, nil
}

func (c *realClip) SetText(u []uint16) error {
	if err := c.Empty(); err != nil {
		return err
	}
	h, _, e := procGlobalAlloc.Call(gmemMoveable, uintptr((len(u)+1)*2))
	if h == 0 {
		return fmt.Errorf("GlobalAlloc: %v", e)
	}
	locked(h, func(p unsafe.Pointer, size int) {
		dst := unsafe.Slice((*uint16)(p), size/2)
		copy(dst, u)
		dst[len(u)] = 0
	})
	// The text is given to the system now: no delayed rendering, so it stays
	// after the clipboard is closed and this window is gone.
	if r, _, e := procSetClipboardData.Call(cfUnicodeText, h); r == 0 {
		procGlobalFree.Call(h)
		return fmt.Errorf("SetClipboardData: %v", e)
	}
	return nil
}

func (c *realClip) Empty() error {
	if r, _, e := procEmptyClipboard.Call(); r == 0 {
		return fmt.Errorf("EmptyClipboard: %v", e)
	}
	return nil
}
