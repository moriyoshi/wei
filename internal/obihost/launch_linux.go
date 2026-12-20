//go:build linux

package obihost

import (
	"os/exec"
	"syscall"
)

// setup puts the command in a process group of its own and asks the kernel to kill it when the helper's thread that started it ends.
func setup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
}

// signalGroup sends sig to the process group of pid (nsenter, and the OBI it forked, which share it).
func signalGroup(pid int, sig syscall.Signal) {
	_ = syscall.Kill(-pid, sig)
}

const sigTERM, sigKILL = syscall.SIGTERM, syscall.SIGKILL
