package main

import (
	"errors"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Win32 WNDCLASSW, MSG and NOTIFYICONDATAW (version 2).
type trayClass struct {
	style                              uint32
	proc                               uintptr
	classExtra, windowExtra            int32
	instance, icon, cursor, background uintptr
	menu, name                         *uint16
}
type trayPoint struct{ x, y int32 }
type trayMessage struct {
	window         uintptr
	id             uint32
	wParam, lParam uintptr
	time           uint32
	point          trayPoint
	private        uint32
}
type trayIcon struct {
	size                uint32
	window              uintptr
	id, flags, callback uint32
	icon                uintptr
	tip                 [128]uint16
	state, mask         uint32
	info                [256]uint16
	timeout             uint32
	title               [64]uint16
	infoFlags           uint32
}

func trayString(s string) *uint16 {
	p, _ := windows.UTF16PtrFromString(s)
	return p
}

const (
	trayClassName  = "WeiTray"
	wmCommand      = 0x111
	quitCommand    = 1
	desktopCommand = 2
)

func tray(ready <-chan struct{}, done <-chan error, openDesktop func() error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	user := windows.NewLazySystemDLL("user32.dll").NewProc
	notify := windows.NewLazySystemDLL("shell32.dll").NewProc("Shell_NotifyIconW")
	const (
		wmTray       = 0x8001
		wmTimer      = 0x113
		wmEndSession = 0x16
		wmLeftUp     = 0x202
		wmRightUp    = 0x205
		nimAdd       = 0
		nimModify    = 1
		nimDelete    = 2
	)
	menu, _, err := user("CreatePopupMenu").Call()
	if menu == 0 {
		return err
	}
	defer user("DestroyMenu").Call(menu)
	if openDesktop != nil {
		const mfGrayed = 1
		if ok, _, err := user("AppendMenuW").Call(menu, mfGrayed, desktopCommand, uintptr(unsafe.Pointer(trayString("Open wei Desktop")))); ok == 0 {
			return err
		}
	}
	if ok, _, err := user("AppendMenuW").Call(menu, 0, quitCommand, uintptr(unsafe.Pointer(trayString("Quit")))); ok == 0 {
		return err
	}

	var icon trayIcon
	icon.size = uint32(unsafe.Sizeof(icon))
	icon.flags = 7 // NIF_MESSAGE | NIF_ICON | NIF_TIP
	icon.callback = wmTray
	icon.icon, _, err = user("LoadIconW").Call(0, 32512) // IDI_APPLICATION
	if icon.icon == 0 {
		return err
	}
	copy(icon.tip[:], windows.StringToUTF16("wei - Starting Incus"))
	taskbar, _, _ := user("RegisterWindowMessageW").Call(uintptr(unsafe.Pointer(trayString("TaskbarCreated"))))

	var result error
	var quitting, inMenu bool
	quit := func(err error) {
		if quitting {
			return
		}
		quitting = true
		result = err
		if inMenu {
			user("EndMenu").Call()
		}
	}
	defWindowProc := user("DefWindowProcW")
	proc := windows.NewCallback(func(hwnd, msg, w, l uintptr) uintptr {
		switch {
		case msg == wmEndSession && w != 0:
			user("PostMessageW").Call(hwnd, 0, 0, 0) // Wake GetMessage after a sent message.
			quit(nil)
		case msg == 0x10 || (msg == wmCommand && w == quitCommand && l == 0): // WM_CLOSE or Quit
			quit(nil)
			user("PostMessageW").Call(hwnd, 0, 0, 0)
		case msg == wmCommand && w == desktopCommand && l == 0 && openDesktop != nil && ready == nil && !quitting:
			if err := openDesktop(); err != nil {
				windows.MessageBox(windows.HWND(hwnd), trayString("Could not open wei Desktop. "+err.Error()), trayString("wei"), windows.MB_OK|windows.MB_ICONERROR)
			}
		case msg == wmTray && !inMenu && (l == wmLeftUp || l == wmRightUp):
			var point trayPoint
			if ok, _, err := user("GetCursorPos").Call(uintptr(unsafe.Pointer(&point))); ok == 0 {
				quit(err)
				return 0
			}
			inMenu = true
			user("SetForegroundWindow").Call(hwnd)
			// TPM_RIGHTBUTTON. Windows posts WM_COMMAND to the owner.
			user("TrackPopupMenu").Call(menu, 0x2, uintptr(point.x), uintptr(point.y), 0, hwnd, 0)
			inMenu = false
			user("PostMessageW").Call(hwnd, 0, 0, 0)
		case msg == wmTimer:
			// Poll on the window thread so no goroutine outlives the tray.
			select {
			case err := <-done:
				if err == nil {
					err = errors.New("WSL hold exited unexpectedly")
				}
				quit(err)
			case <-ready:
				ready = nil
				if openDesktop != nil {
					user("EnableMenuItem").Call(menu, desktopCommand, 0) // MF_BYCOMMAND | MF_ENABLED
				}
				copy(icon.tip[:], windows.StringToUTF16("wei - Ready"))
				notify.Call(nimModify, uintptr(unsafe.Pointer(&icon)))
			default:
			}
		case taskbar != 0 && msg == taskbar:
			notify.Call(nimAdd, uintptr(unsafe.Pointer(&icon)))
		default:
			r, _, _ := defWindowProc.Call(hwnd, msg, w, l)
			return r
		}
		return 0
	})
	instance, _, err := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetModuleHandleW").Call(0)
	if instance == 0 {
		return err
	}
	class := trayClass{instance: instance, proc: proc, name: trayString(trayClassName)}
	atom, _, err := user("RegisterClassW").Call(uintptr(unsafe.Pointer(&class)))
	if atom == 0 {
		return err
	}
	defer user("UnregisterClassW").Call(atom, instance)
	// A hidden top-level window receives session and taskbar broadcasts.
	hwnd, _, err := user("CreateWindowExW").Call(0, atom, 0, 0, 0, 0, 0, 0, 0, 0, instance, 0)
	if hwnd == 0 {
		return err
	}
	defer user("DestroyWindow").Call(hwnd)
	icon.window = hwnd
	if ok, _, _ := notify.Call(nimAdd, uintptr(unsafe.Pointer(&icon))); ok == 0 {
		return errors.New("cannot add notification icon")
	}
	defer notify.Call(nimDelete, uintptr(unsafe.Pointer(&icon)))
	if timer, _, err := user("SetTimer").Call(hwnd, 1, 200, 0); timer == 0 {
		return err
	}
	var msg trayMessage
	get := user("GetMessageW")
	dispatch := user("DispatchMessageW")
	for !quitting {
		r, _, err := get.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		switch int32(r) {
		case -1:
			return err
		case 0:
			return result
		}
		dispatch.Call(uintptr(unsafe.Pointer(&msg)))
	}
	return result
}
