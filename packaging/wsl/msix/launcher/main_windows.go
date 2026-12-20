// Command launcher holds one foreground WSL session while its tray icon is active.
package main

import (
	"context"
	"errors"
	"os"

	"golang.org/x/sys/windows"

	"github.com/moriyoshi/wei/packaging/wsl/msix/launcher/internal/check"
)

const distro = "wei"

var errRunning = errors.New("wei is already running. Use its notification area icon to quit.")

func singleInstance(start func() error) error {
	mutex, err := windows.CreateMutex(nil, false, trayString(`Local\Wei.Runtime`))
	if mutex != 0 {
		defer windows.CloseHandle(mutex)
	}
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return errRunning
	}
	if err != nil {
		return err
	}
	return start()
}

func supervise(name string, hold func(context.Context, string, chan struct{}) error, openDesktop func() error) error {
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() { defer close(done); done <- hold(ctx, name, ready) }()
	err := tray(ready, done, openDesktop)
	cancel()
	if stopped := <-done; err == nil {
		return stopped
	}
	return err
}

func diagnose() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if !check.ImagePresent(exe) {
		return errors.New("Missing or empty wei.wsl beside launcher.exe")
	}
	if err := check.Registered(distro); err != nil {
		return err
	}
	windows.MessageBox(0, trayString("Image present. Distribution registered."), trayString("wei"), windows.MB_OK)
	return nil
}

func main() {
	if len(os.Args) > 1 {
		if len(os.Args) != 2 || os.Args[1] != "--diagnose" {
			os.Exit(2)
		}
		if err := diagnose(); err != nil {
			windows.MessageBox(0, trayString(err.Error()), trayString("wei"), windows.MB_OK)
			os.Exit(1)
		}
		return
	}
	if err := singleInstance(start); err != nil {
		windows.MessageBox(0, trayString(err.Error()), trayString("wei"), windows.MB_OK|windows.MB_ICONINFORMATION)
		os.Exit(1)
	}
}
