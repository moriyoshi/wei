package worker

import (
	"syscall"

	"golang.org/x/sys/unix"
)

// x32Probe makes a call by the x32 table (getpid with the x32 bit set): the
// same architecture, numbers with 0x40000000 added.
func x32Probe(raw func(nr uintptr, args ...uintptr) string) string {
	_ = syscall.Getpid
	return raw(uintptr(unix.SYS_GETPID) | 0x40000000)
}
