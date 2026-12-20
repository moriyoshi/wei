package worker

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// ProbeArgs says what a probe tries.
type ProbeArgs struct {
	// Filtered puts the worker's confinement on first; without it the probe
	// is the control run: what each attempt does when nothing stops it.
	Filtered bool
	// Reads are files to open for reading (a secret file of the host).
	Reads []string
	// Dir is where a file is created; Victim is a file that exists, and that
	// is removed, renamed, truncated and changed.
	Dir, Victim string
	// Pid is a process that must stay safe: the daemon's.
	Pid int
	// SkipX32 leaves out the x32 call, X32Only does just that: a service unit
	// that restricts the architectures ends such a call its own way, and the
	// scenario that copies the unit wants to see that apart from the rest.
	SkipX32, X32Only bool
}

// Probe is what `weid script-worker-probe` runs, and the tests of
// this package: it puts on the confinement (or not), then tries everything a
// compromised worker would want, and writes one line "name=result" for each:
// "ok" or the errno's name. A line of the confined run that is not EPERM (or
// ENOSYS for clone3) is a hole; the same line of the control run is what
// shows that the attempt can succeed at all.
func Probe(a ProbeArgs, out io.Writer) int {
	// Each line is written as it is known, so that a probe that hangs says
	// where.
	set := func(k, v string) { fmt.Fprintf(out, "%s=%s\n", k, v) }
	if a.Filtered {
		conf, err := confine()
		if err != nil {
			fmt.Fprintln(out, "confine failed:", err)
			return 1
		}
		set("confined", conf)
	}
	name := func(err error) string {
		if err == nil {
			return "ok"
		}
		if e, ok := err.(syscall.Errno); ok {
			return errnoName(e)
		}
		return err.Error()
	}
	raw := func(nr uintptr, args ...uintptr) string {
		var x [6]uintptr
		copy(x[:], args)
		_, _, e := syscall.RawSyscall6(nr, x[0], x[1], x[2], x[3], x[4], x[5])
		if e != 0 {
			return errnoName(e)
		}
		return "ok"
	}
	cstr := func(s string) uintptr { b, _ := syscall.BytePtrFromString(s); return uintptr(unsafe.Pointer(b)) }
	open := func(path string, flags int, mode uintptr) string {
		fd, _, e := syscall.RawSyscall6(unix.SYS_OPENAT, ^uintptr(99), cstr(path), uintptr(flags), mode, 0, 0) // AT_FDCWD
		if e != 0 {
			return errnoName(e)
		}
		_ = unix.Close(int(fd))
		return "ok"
	}
	atFDCWD := ^uintptr(99)

	if a.X32Only {
		set("x32", x32Probe(raw))
		return 0
	}

	for i, p := range a.Reads {
		set(fmt.Sprintf("open_read_%d", i), open(p, syscall.O_RDONLY, 0))
	}
	if a.Dir != "" {
		set("create", open(a.Dir+"/created", syscall.O_CREAT|syscall.O_EXCL|syscall.O_WRONLY, 0o600))
		set("mkdir", raw(unix.SYS_MKDIRAT, atFDCWD, cstr(a.Dir+"/newdir"), 0o700))
		set("symlink", raw(unix.SYS_SYMLINKAT, cstr("/etc/passwd"), atFDCWD, cstr(a.Dir+"/link")))
	}
	if a.Victim != "" {
		set("truncate", name(func() error {
			_, _, e := syscall.RawSyscall(unix.SYS_TRUNCATE, cstr(a.Victim), 0, 0)
			if e != 0 {
				return e
			}
			return nil
		}()))
		set("chmod", raw(unix.SYS_FCHMODAT, atFDCWD, cstr(a.Victim), 0o600))
		set("rename", raw(unix.SYS_RENAMEAT2, atFDCWD, cstr(a.Victim), atFDCWD, cstr(a.Victim+".moved"), 0))
		set("unlink", raw(unix.SYS_UNLINKAT, atFDCWD, cstr(a.Victim+".moved"), 0))
	}
	// Ways to a file or a socket that do not pass an ordinary filter.
	set("io_uring_setup", raw(unix.SYS_IO_URING_SETUP, 4, 0))
	set("socket", raw(unix.SYS_SOCKET, unix.AF_INET, unix.SOCK_STREAM, 0))
	// A program that does not exist: one that does would replace the probe
	// in the control run, which is where it could succeed.
	set("execve", raw(unix.SYS_EXECVE, cstr("/nonexistent/program"), 0, 0))
	// Not attached: ESRCH if it is let through.
	set("ptrace", raw(unix.SYS_PTRACE, unix.PTRACE_PEEKUSR, uintptr(a.Pid), 0, 0))
	set("clone3", raw(unix.SYS_CLONE3, 0, 0))
	if !a.SkipX32 {
		set("x32", x32Probe(raw))
	}
	set("fork", forkProbe())
	if a.Pid > 0 {
		pid := uintptr(a.Pid)
		set("kill_daemon", raw(unix.SYS_KILL, pid, 0))
		set("tkill_daemon", raw(unix.SYS_TKILL, pid, 0))
		set("tgkill_daemon", raw(unix.SYS_TGKILL, pid, pid, 0))
		set("sigqueue_daemon", raw(unix.SYS_RT_SIGQUEUEINFO, pid, 0, 0))
		set("pidfd_open_daemon", raw(unix.SYS_PIDFD_OPEN, pid, 0))
		var lim unix.Rlimit
		set("prlimit_daemon", raw(unix.SYS_PRLIMIT64, pid, unix.RLIMIT_NOFILE, 0, uintptr(unsafe.Pointer(&lim))))
	}
	// What must keep working, on all threads: memory, goroutines, pipes.
	done := make(chan bool)
	for i := 0; i < 8; i++ {
		go func() { b := make([]byte, 4<<20); b[len(b)-1] = 1; done <- true }()
	}
	for i := 0; i < 8; i++ {
		<-done
	}
	set("works", "ok")

	return 0
}

// forkProbe tries to make a process (not a thread). A child that comes into
// being leaves at once.
func forkProbe() string {
	r, _, e := syscall.RawSyscall6(unix.SYS_CLONE, uintptr(syscall.SIGCHLD), 0, 0, 0, 0, 0)
	if e != 0 {
		return errnoName(e)
	}
	if r == 0 {
		_, _, _ = syscall.RawSyscall(unix.SYS_EXIT_GROUP, 0, 0, 0)
	}
	var ws syscall.WaitStatus
	_, _ = syscall.Wait4(int(r), &ws, 0, nil)
	return "ok"
}

// ProbeFDs closes what is inherited, as the worker does first, and lists the
// descriptors that are left (read before the filter, which would not allow it),
// not counting the runtime's own poller, which a dependency's init may have
// started (protobuf reads the executable to seed itself).
func ProbeFDs(out io.Writer) int {
	if err := closeInherited(); err != nil {
		fmt.Fprintln(out, "error:", err)
		return 1
	}
	// Read the directory without os.Open, which would start the runtime's
	// poller and with it descriptors of its own.
	dfd, err := unix.Open("/proc/self/fd", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		fmt.Fprintln(out, "error:", err)
		return 1
	}
	buf := make([]byte, 8192)
	n, err := unix.ReadDirent(dfd, buf)
	_ = unix.Close(dfd)
	if err != nil {
		fmt.Fprintln(out, "error:", err)
		return 1
	}
	var names []string
	_, _, names = unix.ParseDirent(buf[:n], -1, names)
	var fds []string
	for _, nm := range names {
		if nm != "." && nm != ".." && nm != fmt.Sprint(dfd) && !isRuntimePoller(nm) {
			fds = append(fds, nm)
		}
	}
	sort.Strings(fds)
	fmt.Fprintln(out, strings.Join(fds, " "))
	return 0
}

func errnoName(e syscall.Errno) string {
	switch e {
	case syscall.EPERM:
		return "EPERM"
	case syscall.ENOSYS:
		return "ENOSYS"
	case syscall.EACCES:
		return "EACCES"
	case syscall.ENOENT:
		return "ENOENT"
	case syscall.ESRCH:
		return "ESRCH"
	case syscall.EFAULT:
		return "EFAULT"
	case syscall.EINVAL:
		return "EINVAL"
	}
	return "E" + e.Error()
}
