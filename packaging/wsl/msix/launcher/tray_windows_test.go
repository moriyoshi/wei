package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/moriyoshi/wei/packaging/wsl/msix/launcher/internal/check"
)

// This opt-in test creates a real notification icon. Never post a message
// to another process, even if it uses the same window class.
func TestTrayLifecycle(t *testing.T) {
	if os.Getenv("WEI_TEST_TRAY") != "1" {
		t.Skip("requires an interactive Windows desktop")
	}
	name := os.Getenv("WEI_TEST_DISTRO")
	if name != "" && !strings.HasPrefix(name, "wei-test-") {
		t.Fatal("expected disposable distribution")
	}
	if os.Getenv("WEI_TRAY_CHILD") == "1" {
		err := singleInstance(func() error { return errors.New("duplicate started a session") })
		if !errors.Is(err, errRunning) {
			t.Fatalf("second launch: %v", err)
		}
		return
	}
	ready := make(chan struct{})
	allowReady := make(chan struct{})
	hold := func(ctx context.Context, name string, signal chan struct{}) error {
		if name == "" {
			<-allowReady
			close(signal)
			close(ready)
			<-ctx.Done()
			return nil
		}
		go func() {
			select {
			case <-signal:
				close(ready)
			case <-ctx.Done():
			}
		}()
		return check.Hold(ctx, name, signal)
	}
	done := make(chan error, 1)
	opened := make(chan struct{}, 1)
	go func() {
		done <- singleInstance(func() error { return supervise(name, hold, func() error { opened <- struct{}{}; return nil }) })
	}()
	user := windows.NewLazySystemDLL("user32.dll")
	find := user.NewProc("FindWindowW")
	post := user.NewProc("PostMessageW")
	rect := windows.NewLazySystemDLL("shell32.dll").NewProc("Shell_NotifyIconGetRect")
	var id struct {
		size uint32
		hwnd uintptr
		icon uint32
		guid windows.GUID
	}
	id.size = uint32(unsafe.Sizeof(id))
	visible := func() bool {
		var bounds [4]int32
		hr, _, _ := rect.Call(uintptr(unsafe.Pointer(&id)), uintptr(unsafe.Pointer(&bounds)))
		return int32(hr) >= 0
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		select {
		case err := <-done:
			t.Fatalf("early exit: %v", err)
		default:
		}
		hwnd, _, _ := find.Call(uintptr(unsafe.Pointer(trayString(trayClassName))), 0)
		var pid uint32
		if hwnd != 0 {
			windows.GetWindowThreadProcessId(windows.HWND(hwnd), &pid)
		}
		if pid == windows.GetCurrentProcessId() {
			id.hwnd = hwnd
			if visible() {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("notification icon not found")
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Log("Windows reports the notification icon")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, exe, "-test.run=^TestTrayLifecycle$")
	child.Env = append(os.Environ(), "WEI_TRAY_CHILD=1")
	if output, err := child.CombinedOutput(); err != nil {
		t.Fatalf("second process: %v: %s", err, output)
	}
	t.Log("duplicate launch blocked")
	if name == "" {
		// Send synchronously so the command has returned before readiness changes.
		user.NewProc("SendMessageW").Call(id.hwnd, wmCommand, desktopCommand, 0)
		select {
		case <-opened:
			t.Fatal("Desktop opened before readiness")
		default:
		}
		close(allowReady)
	}
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("startup: %v", err)
	case <-time.After(220 * time.Second):
		t.Fatal("startup timed out")
	}
	// Drive the same readiness timer as the shell before selecting Desktop.
	for _, m := range [][2]uintptr{{0x113, 1}, {wmCommand, desktopCommand}} {
		if ok, _, err := post.Call(id.hwnd, m[0], m[1], 0); ok == 0 {
			t.Fatal(err)
		}
	}
	select {
	case <-opened:
		t.Log("Open wei Desktop dispatched")
	case <-time.After(3 * time.Second):
		t.Fatal("Desktop action did not run after readiness")
	}
	if ok, _, err := post.Call(id.hwnd, wmCommand, quitCommand, 0); ok == 0 {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Quit timed out")
	}
	if visible() {
		t.Fatal("icon remained after Quit")
	}
	t.Log("Quit released the session and removed the icon")
}
