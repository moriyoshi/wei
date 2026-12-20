//go:build windows

package guest

import (
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// checkJobSpecHere refuses what this system can't do with a spec the portable
// validation accepted.
func checkJobSpecHere(spec *api.JobSpec) error {
	if spec.Interpreter != "" && spec.Script == "" {
		return badf("interpreter: applies to a script, not to argv")
	}
	if err := api.ValidInterpreter(spec.Interpreter); err != nil {
		return badf("%v", err)
	}
	if spec.Dir != "" && !winAbsPath(spec.Dir) {
		return badf("dir: %q is not an absolute Windows path (C:\\dir or C:/dir)", spec.Dir)
	}
	if spec.User != "" {
		if !api.ValidWindowsUserName(spec.User) {
			return badf("user: %q is not a valid Windows account name", spec.User)
		}
		if _, err := lookupUserSID(spec.User); err != nil {
			return badf("user %q does not exist", spec.User)
		}
	}
	if spec.Script != "" {
		if _, err := winScriptCmdLine(spec, `C:\Windows\System32`, `C:\x`); err != nil {
			return badf("%v", err)
		}
	}
	return nil
}

// startRunner starts the runner of the job in dir detached from the agent: no
// console, a process group of its own, and out of the service's job object if
// it is in one that allows breaking away, so that stopping or upgrading the
// service leaves it running.
func startRunner(mk func(dir string) *exec.Cmd, dir string, log *os.File) (*exec.Cmd, error) {
	flags := uint32(windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP)
	var err error
	for _, extra := range []uint32{windows.CREATE_BREAKAWAY_FROM_JOB, 0} {
		cmd := mk(dir)
		cmd.Stdin = nil
		cmd.Stdout = log
		cmd.Stderr = log
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: flags | extra, HideWindow: true}
		if err = cmd.Start(); err == nil {
			return cmd, nil
		}
	}
	return nil, err
}

// runnerAlive reports whether the runner recorded in st still exists. A PID
// reused by another process is told by its creation time.
func runnerAlive(st *jobStatus) bool {
	if st.RunnerPID <= 0 || rebooted(st) {
		return false
	}
	start, running, err := processStart(st.RunnerPID)
	if err != nil || !running {
		return false
	}
	return st.RunnerStart == 0 || start == st.RunnerStart
}

func rebooted(st *jobStatus) bool {
	return st.BootID != "" && bootsDiffer(st.BootID, bootID())
}

// signalCancel does nothing: the cancel file the agent wrote is what the
// runner watches, as Windows has no signal to send.
func signalCancel(*jobStatus) {}
