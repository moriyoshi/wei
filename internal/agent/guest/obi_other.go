//go:build !linux

package guest

import (
	"os/exec"
	"runtime"
	"syscall"

	"github.com/moriyoshi/wei/internal/obi"
)

// OBI runs on Linux only: elsewhere the machine is described as what it is, and obi.Check refuses it in words.
func obiSystemProbe() obi.Probe { return obi.Probe{OS: runtime.GOOS} }

func obiProcAttr() *syscall.SysProcAttr { return nil }

func obiSignalGroup(cmd *exec.Cmd, kill bool) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
