//go:build !windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// startInstall runs `install` of a downloaded program in a session of its own: install ends this process (and starts the new
// one), and must outlive it.
func startInstall(path string) error {
	if err := os.MkdirAll(api.StateDir, 0o700); err != nil {
		return err
	}
	lf, err := os.OpenFile(filepath.Join(api.StateDir, "agent-update.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer lf.Close()
	cmd := exec.Command(path, "install")
	cmd.Stdout, cmd.Stderr = lf, lf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
