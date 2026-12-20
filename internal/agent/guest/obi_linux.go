//go:build linux

package guest

import (
	"os"
	"os/exec"
	"runtime"
	"syscall"

	"github.com/moriyoshi/wei/internal/obi"
)

// obiSystemProbe is what this machine is, for obi.Check.
func obiSystemProbe() obi.Probe {
	p := obi.Probe{OS: runtime.GOOS, Root: os.Geteuid() == 0}
	var u syscall.Utsname
	if syscall.Uname(&u) == nil {
		p.Release = utsString(u.Release[:])
		p.Machine = utsString(u.Machine[:])
	}
	if fi, err := os.Stat(obi.BTFPath); err == nil && fi.Mode().IsRegular() {
		p.HasBTF = true
	}
	return p
}

// utsString reads a field of utsname (int8 or uint8 by architecture).
func utsString[T int8 | uint8](b []T) string {
	out := make([]byte, 0, len(b))
	for _, c := range b {
		if c == 0 {
			break
		}
		out = append(out, byte(c))
	}
	return string(out)
}

// obiProcAttr makes OBI the leader of a group of its own, so that what it starts goes with it, and asks the kernel to kill it when the agent goes. The
// kernel counts the death of the thread that started the process, so the caller keeps that thread (runtime.LockOSThread) for as long as OBI runs.
func obiProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
}

// obiSignalGroup sends SIGTERM (SIGKILL when kill) to OBI's group. Its leader is the process we started and have not yet waited for, or only
// just have, so the number is ours (a process group outlives its leader while it has members).
func obiSignalGroup(cmd *exec.Cmd, kill bool) {
	if cmd.Process == nil {
		return
	}
	sig := syscall.SIGTERM
	if kill {
		sig = syscall.SIGKILL
	}
	_ = syscall.Kill(-cmd.Process.Pid, sig)
}
