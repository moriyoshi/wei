//go:build linux

package guest

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// An OBI that the agent started must not outlive it. The kernel is asked to kill it with the agent (Pdeathsig, see obiProcAttr), and for the cases where that
// does not happen (an agent that was killed in a way that skipped it, a kernel or a container runtime that clears it) the agent keeps a record of the process
// it started, in its own folder, and the next agent finds the process and stops it. It only ever stops a process that is identified by all of: the PID the agent
// recorded, the start time the kernel gave that process (so a PID that was reused is not it), and the executable it was started from (so the record says
// what ran). A process that has the same name and is any other is left alone.

const obiPidFileName = "obi.pid"

// obiProcStat is what /proc/<pid>/stat says that we need: the process group and the start time (clock ticks since boot, unique for a PID's life).
type obiProcStat struct {
	pgid  int
	start uint64
}

func readObiProcStat(pid int) (obiProcStat, error) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return obiProcStat{}, err
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')') // the name in parentheses may hold anything, even a ')'
	if i < 0 || i+2 >= len(s) {
		return obiProcStat{}, fmt.Errorf("unreadable /proc/%d/stat", pid)
	}
	f := strings.Fields(s[i+2:]) // from field 3 (state)
	// field 5 is pgrp (index 2 here), field 22 is starttime (index 19 here)
	if len(f) < 20 {
		return obiProcStat{}, fmt.Errorf("short /proc/%d/stat", pid)
	}
	pg, err1 := strconv.Atoi(f[2])
	st, err2 := strconv.ParseUint(f[19], 10, 64)
	if err1 != nil || err2 != nil {
		return obiProcStat{}, fmt.Errorf("unreadable /proc/%d/stat", pid)
	}
	return obiProcStat{pgid: pg, start: st}, nil
}

func procExe(pid int) string {
	e, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(e, " (deleted)") // the program of an older version is removed while it runs
}

// obiRecord writes down the process just started: "pid start exe". It is the agent's own file in the agent's own folder (mode 0600 in 0700).
func obiRecord(dir string, pid int) error {
	st, err := readObiProcStat(pid)
	if err != nil {
		return err
	}
	exe := procExe(pid)
	if exe == "" || strings.ContainsAny(exe, "\n\r") {
		return fmt.Errorf("can't tell the executable of process %d", pid)
	}
	tmp := filepath.Join(dir, obiPidFileName+".tmp")
	if err := os.WriteFile(tmp, []byte(fmt.Sprintf("%d %d %s\n", pid, st.start, exe)), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, obiPidFileName))
}

// obiForget removes the record of a process that has ended.
func obiForget(dir string) { _ = os.Remove(filepath.Join(dir, obiPidFileName)) }

// sweepOBI stops an OBI that an earlier agent started and left, and says whether it stopped one. A record that does not describe a process that is alive
// and is the one that was recorded is only deleted.
func sweepOBI(dir string, logf func(string, ...any)) bool {
	path := filepath.Join(dir, obiPidFileName)
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	_ = os.Remove(path)
	f := strings.SplitN(strings.TrimSuffix(string(b), "\n"), " ", 3)
	if len(f) != 3 {
		return false
	}
	pid, err1 := strconv.Atoi(f[0])
	start, err2 := strconv.ParseUint(f[1], 10, 64)
	if err1 != nil || err2 != nil || pid < 2 || f[2] == "" {
		return false
	}
	st, err := readObiProcStat(pid)
	if err != nil || st.start != start || procExe(pid) != f[2] {
		return false // gone, or another process that has the PID now
	}
	// It is the process the agent started. It was started as the leader of a group of its own, so the group goes with it.
	if st.pgid == pid {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	} else {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	logf("obi: stopped an OBI (process %d) that an earlier agent left running", pid)
	return true
}
