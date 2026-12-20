//go:build !windows

package guest

import (
	"os"
	"os/exec"
	"os/user"
	"syscall"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// checkJobSpecHere refuses what this system can't do with a spec the portable
// validation accepted.
func checkJobSpecHere(spec *api.JobSpec) error {
	if spec.Interpreter != "" {
		return badf("interpreter: %q is for Windows guests; a script here runs by its #! line", spec.Interpreter)
	}
	if spec.User != "" {
		if _, err := user.Lookup(spec.User); err != nil {
			return badf("user %q does not exist", spec.User)
		}
	}
	return nil
}

// startRunner starts the runner of the job in dir in a session of its own, so
// that it outlives the agent and its terminal.
func startRunner(mk func(dir string) *exec.Cmd, dir string, log *os.File) (*exec.Cmd, error) {
	cmd := mk(dir)
	cmd.Stdin = nil
	cmd.Stdout = log
	cmd.Stderr = log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd, cmd.Start()
}

// runnerAlive reports whether the runner recorded in st still exists. A reused
// PID is caught by comparing the process start time, and a reboot by the boot
// ID, since containers can keep a boot ID across a restart of their PID space.
func runnerAlive(st *jobStatus) bool {
	if st.RunnerPID <= 0 {
		return false
	}
	if rebooted(st) {
		return false
	}
	ps, err := readProcStat(st.RunnerPID)
	if err != nil {
		return false
	}
	if ps.State == 'Z' || ps.State == 'X' {
		return false
	}
	return st.RunnerStart == 0 || ps.StartTime == st.RunnerStart
}

// rebooted reports whether the machine restarted since the runner started.
func rebooted(st *jobStatus) bool {
	b := bootID()
	return b != "" && st.BootID != "" && b != st.BootID
}

// signalCancel tells a live runner to stop its job now.
func signalCancel(st *jobStatus) { _ = syscall.Kill(st.RunnerPID, syscall.SIGUSR1) }
