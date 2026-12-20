package worker

import (
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// What the worker takes from itself before it reads the script, in this
// order, each step needing no right that the daemon's service unit does not
// give (the unit has no CAP_SETUID, CAP_SYS_ADMIN or the like):
//
//  1. every descriptor but 0, 1, 2 and 3 is closed;
//  2. what is needed later from files is loaded (the local time zone);
//  3. all capabilities are dropped, the process is made non-dumpable and may
//     not gain privileges;
//  4. Landlock with no rules, where the kernel has it: no file access at all;
//  5. the system call filter: an allow list. A root without capabilities
//     still owns root's files, so the filter is what keeps it from opening
//     them.
//
// Confine returns a short account of what holds, for the daemon's log. The
// filter and the capability drop are not optional: when they can't be put
// on, the worker does not run.
//
// The steps must all happen on one thread, which is why this pins it. Linux
// keeps no_new_privs, the capabilities and Landlock per thread, and the Go
// runtime has started threads by the time this runs (it always does: the
// garbage collector and its monitor) and moves a goroutine to another one
// whenever it likes, most often when the machine is busy. A seccomp filter put
// on by a thread that has not itself set no_new_privs is refused with EACCES
// ("permission denied"), and the worker would stop with "not confined" at
// random. The thread stays pinned: the worker runs one script, and the thread
// that holds the confinement being the one that goes on running is no loss.
func confine() (string, error) {
	runtime.LockOSThread()
	var got []string
	if err := closeInherited(); err != nil {
		return "", err
	}
	got = append(got, "descriptors closed")
	preload()
	if err := dropCapabilities(); err != nil {
		return "", err
	}
	got = append(got, "no capabilities")
	if v, err := landlock(); err != nil {
		got = append(got, "no Landlock ("+err.Error()+")")
	} else {
		got = append(got, fmt.Sprintf("Landlock v%d", v))
	}
	if err := installFilter(); err != nil {
		return "", err
	}
	got = append(got, "system call allow list")
	return strings.Join(got, ", "), nil
}

// closeInherited closes all descriptors above 3: the daemon passes the pipes
// (0, 1, 2) and the lifeline (3), and Go opens its own files close-on-exec, but
// one that the daemon itself inherited (from the service manager, say) and left
// open would come along. The runtime's own poller (an epoll and an eventfd,
// made by a package that started before this ran) is not closed: that would
// kill the runtime. The directory is read without os.Open, which would start
// the poller.
func closeInherited() error {
	dfd, err := unix.Open("/proc/self/fd", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("closing descriptors: %w", err)
	}
	// The directory is read to its end before anything is closed: one read
	// holds a few hundred entries, and a process may have thousands.
	buf := make([]byte, 16<<10)
	var names []string
	for {
		n, err := unix.ReadDirent(dfd, buf)
		if err != nil {
			_ = unix.Close(dfd)
			return fmt.Errorf("closing descriptors: %w", err)
		}
		if n <= 0 {
			break
		}
		_, _, names = unix.ParseDirent(buf[:n], -1, names)
	}
	for _, nm := range names {
		fd, err := strconv.Atoi(nm)
		if err != nil || fd <= 3 || fd == dfd {
			continue
		}
		if isRuntimePoller(nm) {
			continue
		}
		_ = unix.Close(fd)
	}
	_ = unix.Close(dfd)
	return nil
}

// isRuntimePoller tells the Go runtime's own poller descriptors (an epoll and
// an eventfd, made by the process itself, never inherited) from the rest.
func isRuntimePoller(name string) bool {
	link, _ := os.Readlink("/proc/self/fd/" + name)
	return link == "anon_inode:[eventpoll]" || link == "anon_inode:[eventfd]"
}

// preload does what would need a file later.
func preload() {
	// The local time zone is read from a file on first use.
	_, _ = time.Now().Zone()
}

func dropCapabilities() error {
	_ = unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0)
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("no_new_privs: %w", err)
	}
	_ = unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0)
	// The bounding set can only be lowered with CAP_SETPCAP, which the unit does
	// not give: where it can't be, the empty permitted set does the work (a
	// process with none gains none, because it may not gain privileges).
	for c := 0; c <= 63; c++ {
		_ = unix.Prctl(unix.PR_CAPBSET_DROP, uintptr(c), 0, 0, 0)
	}
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if err := unix.Capset(&hdr, &data[0]); err != nil {
		return fmt.Errorf("dropping capabilities: %w", err)
	}
	return nil
}

// landlock denies all file access to the process, with no exception, where the
// kernel has Landlock. Best effort: it returns the ABI version it used.
func landlock() (int, error) {
	abi, _, e := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, 1) // LANDLOCK_CREATE_RULESET_VERSION
	if e != 0 {
		return 0, e
	}
	fs := uint64(1<<13 - 1) // ABI 1: execute, write, read, readdir, remove, make ...
	if abi >= 2 {
		fs |= 1 << 13 // refer
	}
	if abi >= 3 {
		fs |= 1 << 14 // truncate
	}
	if abi >= 5 {
		fs |= 1 << 15 // ioctl on devices
	}
	attr := struct{ fs, net uint64 }{fs: fs}
	size := uintptr(8)
	if abi >= 4 {
		attr.net = 3 // bind, connect TCP
		size = 16
	}
	fd, _, e := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), size, 0)
	if e != 0 {
		return 0, e
	}
	defer func() { _ = unix.Close(int(fd)) }()
	if _, _, e := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, fd, 0, 0); e != 0 {
		return 0, e
	}
	return int(abi), nil
}

// The filter's instructions.
const (
	ldAbsW = 0x20 // BPF_LD | BPF_W | BPF_ABS
	jeqK   = 0x15 // BPF_JMP | BPF_JEQ | BPF_K
	jsetK  = 0x45 // BPF_JMP | BPF_JSET | BPF_K
	retK   = 0x06 // BPF_RET | BPF_K

	// seccomp_data: nr at 0, arch at 4, args at 16 (low word first).
	offNR, offArch, offArg0 = 0, 4, 16

	retAllow = 0x7fff0000
	retErrno = 0x00050000
)

func eperm() uint32  { return retErrno | uint32(unix.EPERM) }
func enosys() uint32 { return retErrno | uint32(unix.ENOSYS) }

// A flag in clone's first argument that makes a new namespace.
const cloneNew = 0x7E020000
const cloneThread = 0x10000

// filterProgram builds the allow list for a process with this id (the only
// one it may signal, with tgkill, which the Go runtime does to its own threads).
func filterProgram(pid uint32) []unix.SockFilter {
	var p []unix.SockFilter
	add := func(code uint16, jt, jf uint8, k uint32) int {
		p = append(p, unix.SockFilter{Code: code, Jt: jt, Jf: jf, K: k})
		return len(p) - 1
	}
	// Calls made for another architecture, and x32: never.
	add(ldAbsW, 0, 0, offArch)
	add(jeqK, 1, 0, auditArch)
	add(retK, 0, 0, eperm())
	add(ldAbsW, 0, 0, offNR)
	if rejectBit != 0 {
		add(jsetK, 0, 1, rejectBit)
		add(retK, 0, 0, eperm())
	}
	// Each allowed call jumps to the allow at the end of the tests: its
	// distance is patched when the end is known.
	var toAllow []int
	for _, nr := range allowedCalls {
		toAllow = append(toAllow, add(jeqK, 0, 0, nr))
	}
	// Calls that are allowed with conditions: each jumps to its own block.
	type cond struct {
		nr   uint32
		at   int
		body func()
	}
	conds := []cond{
		{nr: unix.SYS_CLONE, body: func() {
			// Threads only, and no new namespace.
			add(ldAbsW, 0, 0, offArg0)
			add(jsetK, 0, 1, cloneNew) // new namespace: deny
			add(retK, 0, 0, eperm())
			add(jsetK, 0, 1, cloneThread) // a thread: allow
			add(retK, 0, 0, retAllow)
			add(retK, 0, 0, eperm())
		}},
		{nr: unix.SYS_TGKILL, body: func() {
			add(ldAbsW, 0, 0, offArg0)
			add(jeqK, 0, 1, pid)
			add(retK, 0, 0, retAllow)
			add(retK, 0, 0, eperm())
		}},
		{nr: unix.SYS_PRLIMIT64, body: func() {
			// Our own limits (the Go runtime reads the descriptor limit), not
			// another process's.
			add(ldAbsW, 0, 0, offArg0)
			add(jeqK, 1, 0, 0)
			add(jeqK, 0, 1, pid)
			add(retK, 0, 0, retAllow)
			add(retK, 0, 0, eperm())
		}},
		{nr: unix.SYS_PRCTL, body: func() {
			// Only naming memory areas (the Go runtime does).
			add(ldAbsW, 0, 0, offArg0)
			add(jeqK, 0, 1, 0x53564d41) // PR_SET_VMA
			add(retK, 0, 0, retAllow)
			add(retK, 0, 0, eperm())
		}},
		// clone3 takes its flags from memory, where a filter can't see them:
		// "not implemented" makes a C library fall back to clone, which can be
		// checked. (The Go runtime uses clone itself.)
		{nr: unix.SYS_CLONE3, body: func() { add(retK, 0, 0, enosys()) }},
	}
	for i := range conds {
		conds[i].at = add(jeqK, 0, 0, conds[i].nr)
	}
	add(retK, 0, 0, eperm())
	allow := add(retK, 0, 0, retAllow)
	for _, at := range toAllow {
		p[at].Jt = uint8(allow - at - 1)
	}
	for i := range conds {
		start := len(p)
		conds[i].body()
		p[conds[i].at].Jt = uint8(start - conds[i].at - 1)
	}
	return p
}

func installFilter() error {
	prog := filterProgram(uint32(os.Getpid()))
	fprog := unix.SockFprog{Len: uint16(len(prog)), Filter: &prog[0]}
	const seccompSetModeFilter, filterFlagTSYNC = 1, 1
	if _, _, e := unix.Syscall(unix.SYS_SECCOMP, seccompSetModeFilter, filterFlagTSYNC, uintptr(unsafe.Pointer(&fprog))); e != 0 {
		return fmt.Errorf("system call filter: %w", e)
	}
	return nil
}
