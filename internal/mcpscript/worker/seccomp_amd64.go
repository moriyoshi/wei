package worker

import "golang.org/x/sys/unix"

const (
	auditArch = 0xC000003E // AUDIT_ARCH_X86_64
	// x32 is the x86-64 kernel's other call table: same architecture, numbers
	// with this bit set. No call of it is allowed.
	rejectBit = 0x40000000
)

// allowedCalls are the system calls that a Go program (with or without cgo)
// makes after it has started and while it reads and writes its two pipes,
// found by tracing the worker through the whole test corpus (see JOURNAL.md),
// and nothing else. No call that opens, creates, removes or changes a file,
// makes a socket, starts a program or reaches another process is here.
var allowedCalls = []uint32{
	unix.SYS_READ, unix.SYS_WRITE, unix.SYS_CLOSE, unix.SYS_FSTAT, unix.SYS_LSEEK,
	unix.SYS_MMAP, unix.SYS_MUNMAP, unix.SYS_MPROTECT, unix.SYS_MREMAP, unix.SYS_BRK, unix.SYS_MADVISE,
	unix.SYS_RT_SIGACTION, unix.SYS_RT_SIGPROCMASK, unix.SYS_RT_SIGRETURN, unix.SYS_SIGALTSTACK,
	unix.SYS_SCHED_YIELD, unix.SYS_SCHED_GETAFFINITY, unix.SYS_NANOSLEEP, unix.SYS_CLOCK_NANOSLEEP, unix.SYS_CLOCK_GETTIME,
	unix.SYS_GETTIMEOFDAY, unix.SYS_GETPID, unix.SYS_GETTID, unix.SYS_FUTEX,
	unix.SYS_EPOLL_CTL, unix.SYS_EPOLL_PWAIT, unix.SYS_EPOLL_WAIT, unix.SYS_EPOLL_CREATE1, unix.SYS_EVENTFD2, unix.SYS_PIPE2, unix.SYS_FCNTL,
	unix.SYS_EXIT, unix.SYS_EXIT_GROUP, unix.SYS_RESTART_SYSCALL, unix.SYS_RSEQ, unix.SYS_SET_ROBUST_LIST, unix.SYS_SET_TID_ADDRESS,
	unix.SYS_GETRANDOM, unix.SYS_ARCH_PRCTL,
}
