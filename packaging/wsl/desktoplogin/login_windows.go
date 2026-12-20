package desktoplogin

import (
	"bytes"
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

func Link(ctx context.Context, name string) (string, error) {
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		return "", Diagnostic{"Windows system directory unavailable."}
	}
	ctx, cancel := context.WithTimeout(ctx, 55*time.Second)
	defer cancel()
	return connect(ctx, func(ctx context.Context, args ...string) (string, string, error) {
		cmd := exec.CommandContext(ctx, filepath.Join(dir, "wsl.exe"), args...)
		// Starting from a UNC checkout can make the Windows launcher
		// reach back into the caller's distribution before executing --cd.
		cmd.Dir = dir
		// Supply an EOF pipe, not the NUL device inherited by a GUI process.
		cmd.Stdin = strings.NewReader("")
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		cmd.WaitDelay = time.Second
		out, err := cmd.Output()
		return decode(out), decode(stderr.Bytes()), err
	}, name)
}
