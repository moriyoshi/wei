//go:build linux

package isoinspect

import (
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

// nobody is the user the child runs as when the daemon is root.
const nobody = 65534

// confineSelf is the child's own limits, set before it reads the file: no
// new privileges, no core file, no file it could write, few descriptors, and
// an address space that a hostile file can't outgrow.
func confineSelf() error {
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	_ = unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0)
	set := func(res int, v uint64) error {
		return unix.Setrlimit(res, &unix.Rlimit{Cur: v, Max: v})
	}
	for _, l := range []struct {
		res int
		v   uint64
	}{{unix.RLIMIT_CORE, 0}, {unix.RLIMIT_FSIZE, 0}, {unix.RLIMIT_NOFILE, 32}, {unix.RLIMIT_AS, MemoryLimit}} {
		if err := set(l.res, l.v); err != nil {
			return err
		}
	}
	return nil
}

// confineCommand sets how the child is kept in its place, best first, and
// says whether there is a weaker level to try when the start fails (the
// service unit may not allow namespaces or a change of user). Not as root the
// child is unprivileged already.
func confineCommand(cmd *exec.Cmd, level int) (more bool) {
	attr := &syscall.SysProcAttr{Setsid: true, Pdeathsig: syscall.SIGKILL}
	cmd.SysProcAttr = attr
	if os.Geteuid() != 0 {
		return false
	}
	switch level {
	case 0:
		attr.Credential = &syscall.Credential{Uid: nobody, Gid: nobody, Groups: []uint32{}}
		attr.Cloneflags = syscall.CLONE_NEWNET | syscall.CLONE_NEWIPC | syscall.CLONE_NEWUTS | syscall.CLONE_NEWPID
		return true
	case 1:
		attr.Credential = &syscall.Credential{Uid: nobody, Gid: nobody, Groups: []uint32{}}
		return true
	}
	return false
}
