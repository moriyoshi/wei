//go:build windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/windows"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// startInstall runs `install` of a downloaded program outside this service's job, so that stopping the service for the swap
// does not end it.
func startInstall(path string) error {
	if err := os.MkdirAll(api.WindowsStateDir, 0o700); err != nil {
		return err
	}
	lf, err := os.OpenFile(filepath.Join(api.WindowsStateDir, "agent-update.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer lf.Close()
	var last error
	for _, extra := range []uint32{windows.CREATE_BREAKAWAY_FROM_JOB, 0} {
		cmd := exec.Command(path, "install")
		cmd.Stdout, cmd.Stderr = lf, lf
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP | extra, HideWindow: true}
		if last = cmd.Start(); last == nil {
			go cmd.Wait()
			return nil
		}
	}
	return last
}
