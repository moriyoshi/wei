package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"golang.org/x/sys/windows"

	"github.com/moriyoshi/wei/packaging/wsl/msix/launcher/internal/check"
)

func start() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return startup(exe, check.IsRegistered, confirmInstall, openImage, func() error {
		return supervise(distro, check.Hold, desktopAction(exe))
	})
}

// Registration and interactive account setup belong to the .wsl handler.
// Opening the installer doesn't mean setup succeeded. Check again on next launch.
func startup(exe string, registered func(string) (bool, error), confirm func() (bool, error), open func(string) error, resume func() error) error {
	exists, err := registered(distro)
	if err != nil {
		return err
	}
	if exists {
		return resume()
	}
	if !check.ImagePresent(exe) {
		return errors.New("Missing or empty wei.wsl beside launcher.exe")
	}
	yes, err := confirm()
	if err != nil || !yes {
		return err
	}
	// Another installer might have registered it while the prompt was open.
	exists, err = registered(distro)
	if err != nil {
		return err
	}
	if exists {
		return errors.New("The distribution was registered while setup was open. Finish setup and launch wei again.")
	}
	return open(filepath.Join(filepath.Dir(exe), check.ImageName))
}

func confirmInstall() (bool, error) {
	const prompt = "Install the bundled wei distribution with WSL?\r\n\r\nWindows will open the installer. Choose a Linux user name and password, then start wei again.\r\n\r\nOther Incus distributions may already be using the same network ports."
	const idYes = 6
	answer, err := windows.MessageBox(0, trayString(prompt), trayString("wei setup"), windows.MB_YESNO|windows.MB_ICONQUESTION|windows.MB_DEFBUTTON2)
	return answer == idYes, err
}

func openImage(path string) error {
	// Use the same native shell association as double-clicking the .wsl file.
	// Only the absolute sibling path is passed, with no command-line arguments.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err != nil && !errors.Is(err, windows.Errno(1)) {
		return err
	}
	defer windows.CoUninitialize()
	if err := windows.ShellExecute(0, trayString("open"), trayString(path), nil, nil, windows.SW_SHOWNORMAL); err != nil {
		return fmt.Errorf("Cannot open the bundled .wsl image. Check that WSL is installed and handles .wsl files: %w", err)
	}
	return nil
}

// Use only the sibling shipped in the optional Desktop package. Desktop
// performs its own local login, so no credentials cross the command line.
func desktopAction(exe string) func() error {
	path := filepath.Join(filepath.Dir(exe), "wei-desktop.exe")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return nil
	}
	return func() error {
		cmd := exec.Command(path)
		cmd.Dir = filepath.Dir(path)
		if err := cmd.Start(); err != nil {
			return err
		}
		return cmd.Process.Release()
	}
}
