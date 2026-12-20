package mcpscript

import (
	"os"
	"os/exec"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// nobody is the user and group the script's process runs as when the daemon
// is root.
const nobody = 65534

// How far the process could be confined, best first. The worker puts the
// system call filter on itself in every case (no sockets, no programs); these
// are the things the daemon does around it, which the service unit may not
// allow (no CAP_SETUID, no CAP_SYS_ADMIN, RestrictNamespaces).
const (
	levelNamespaces = iota // an unprivileged user in new network, IPC, UTS and PID namespaces
	levelUser              // an unprivileged user
	levelSameUser          // the daemon's own user
	levels
)

// confine sets how the script's process is kept in its place on cmd, and
// says how, for the log. As root it tries the levels in order; not as root
// the process is already unprivileged. It starts its own session; the daemon
// kills it, and it leaves by itself when the pipe the daemon holds at fd 3
// closes. Its environment is empty but the variable that makes it a worker.
func confine(cmd *exec.Cmd, level int) string {
	cmd.Dir = "/"
	cmd.Env = append([]string{"GOMAXPROCS=2", "GOGC=50"}, workerEnv(cmd)...)
	attr := &syscall.SysProcAttr{Setsid: true}
	cmd.SysProcAttr = attr
	if os.Geteuid() != 0 {
		return "unprivileged user, system call filter"
	}
	switch level {
	case levelNamespaces:
		attr.Credential = &syscall.Credential{Uid: nobody, Gid: nobody, Groups: []uint32{}}
		attr.Cloneflags = syscall.CLONE_NEWNET | syscall.CLONE_NEWIPC | syscall.CLONE_NEWUTS | syscall.CLONE_NEWPID
		return "user nobody, own network and PID namespaces, system call filter"
	case levelUser:
		attr.Credential = &syscall.Credential{Uid: nobody, Gid: nobody, Groups: []uint32{}}
		return "user nobody, system call filter"
	}
	return "daemon's user, system call filter only"
}

// workerEnv is the only environment the command brings: the variables that
// Command set that make it a worker (WORKER marker), nothing from the daemon.
func workerEnv(cmd *exec.Cmd) []string {
	var keep []string
	for _, e := range cmd.Env {
		if len(e) > 0 && (hasPrefix(e, "WEI_SCRIPT_WORKER=")) {
			keep = append(keep, e)
		}
	}
	return keep
}

func hasPrefix(s, p string) bool { return len(s) >= len(p) && s[:len(p)] == p }

// limit sets resource limits on the started process. The time limit also
// bounds the CPU time, as a second line behind the daemon's own kill.
func limit(pid int, timeout time.Duration) {
	set := func(res int, v uint64) {
		_ = unix.Prlimit(pid, res, &unix.Rlimit{Cur: v, Max: v}, nil)
	}
	set(unix.RLIMIT_CORE, 0)
	set(unix.RLIMIT_FSIZE, 0)
	set(unix.RLIMIT_NOFILE, 64)
	set(unix.RLIMIT_CPU, uint64(timeout/time.Second)+10)
	set(unix.RLIMIT_DATA, 2<<30)
}
