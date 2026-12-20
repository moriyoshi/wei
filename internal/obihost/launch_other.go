//go:build !linux

package obihost

import (
	"os/exec"
	"syscall"
)

func setup(cmd *exec.Cmd) {}

func signalGroup(pid int, sig syscall.Signal) {}

const sigTERM, sigKILL = syscall.Signal(15), syscall.Signal(9)
