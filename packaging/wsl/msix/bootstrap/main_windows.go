package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

var errChild = errors.New("elevated deployment failed")

const appID = "Wei.Spike.Dev_wcgqwt4nc1scp!Launcher"

func dialog(message string, flags uint32) int32 {
	answer, _ := windows.MessageBox(0, windows.StringToUTF16Ptr(message), windows.StringToUTF16Ptr("wei setup"), flags)
	return answer
}

func main() {
	runtime.LockOSThread()
	if err := start(); err != nil {
		if !errors.Is(err, errChild) {
			dialog(err.Error(), windows.MB_ICONERROR)
		}
		os.Exit(1)
	}
}

func start() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if len(os.Args) == 2 && os.Args[1] == "--verify" {
		if err := readPayload(exe, io.Discard); err != nil {
			os.Exit(1)
		}
		return nil
	}
	elevated := windows.GetCurrentProcessToken().IsElevated()
	if len(os.Args) == 2 && os.Args[1] == "--deploy" && elevated {
		return deploy(exe)
	}
	if len(os.Args) != 1 {
		return errors.New("unexpected setup arguments")
	}
	if elevated {
		return errors.New("open wei setup from File Explorer without Run as administrator")
	}
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err != nil {
		return err
	}
	defer windows.CoUninitialize()
	return installThenLaunch(func() bool {
		return dialog("Install wei (Development) for all users and open it for your account?\r\n\r\nThis unsigned test build requires Windows App Runtime 1.8 x64. Quit any running wei tray and Desktop apps first. Windows will request administrator approval.", windows.MB_YESNO|windows.MB_ICONQUESTION|windows.MB_DEFBUTTON2) == 6
	}, func() (bool, error) { return elevate(exe) }, activate)
}

// SHELLEXECUTEINFOW. The parent retains the original interactive token.
type shellExecuteInfo struct {
	size, mask                        uint32
	hwnd                              windows.HWND
	verb, file, parameters, directory *uint16
	show                              int32
	instance, idList, class, classKey uintptr
	hotKey                            uint32
	icon                              uintptr
	process                           windows.Handle
}

func elevate(exe string) (bool, error) {
	info := shellExecuteInfo{mask: 0x40 | 0x100 | 0x400, // NOCLOSEPROCESS | NOASYNC | FLAG_NO_UI
		verb: windows.StringToUTF16Ptr("runas"), file: windows.StringToUTF16Ptr(exe), parameters: windows.StringToUTF16Ptr("--deploy"), show: windows.SW_SHOWNORMAL}
	info.size = uint32(unsafe.Sizeof(info))
	ok, _, err := windows.NewLazySystemDLL("shell32.dll").NewProc("ShellExecuteExW").Call(uintptr(unsafe.Pointer(&info)))
	runtime.KeepAlive(info)
	if ok == 0 {
		if errors.Is(err, windows.ERROR_CANCELLED) {
			return false, nil
		}
		return false, fmt.Errorf("copy setup to a local Windows folder and retry. Elevation failed: %w", err)
	}
	defer func() { _ = windows.CloseHandle(info.process) }()
	if _, err := windows.WaitForSingleObject(info.process, windows.INFINITE); err != nil {
		return false, err
	}
	var code uint32
	if err := windows.GetExitCodeProcess(info.process, &code); err != nil {
		return false, err
	}
	// The child displays the deployment error itself.
	if code != 0 {
		return false, errChild
	}
	return true, nil
}

func readPayload(exe string, dest io.Writer) error {
	f, err := os.Open(exe)
	if err != nil {
		return err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return err
	}
	return extract(f, stat.Size(), dest)
}

func deploy(exe string) error {
	if err := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED); err != nil {
		return err
	}
	defer windows.CoUninitialize()
	if stop, err := progress(); err == nil {
		defer stop()
	}
	// Use an administrator-owned directory, never a caller-writable temp path.
	root, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp(root, "wei-setup-")
	if err != nil {
		return err
	}
	defer os.Remove(dir)
	path := filepath.Join(dir, "wei-dev.msix")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer os.Remove(path)
	if err := errors.Join(readPayload(exe, f), f.Close()); err != nil {
		return err
	}
	return addPackage(path)
}
