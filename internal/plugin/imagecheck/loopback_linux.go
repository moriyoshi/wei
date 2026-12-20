//go:build linux

package imagecheck

import (
	"syscall"
	"unsafe"
)

// RaiseLoopback brings `lo` up (an SIOCSIFFLAGS ioctl), as the init of an embedded image does: the daemon reaches the plugin through the agent's
// connection to a port of the container's loopback, which a container with no network manager (and no card) may have down. A box with systemd has
// it up already, and the call changes nothing then.
func RaiseLoopback() {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
	if err != nil {
		return
	}
	defer func() { _ = syscall.Close(fd) }()
	var ifr [40]byte
	copy(ifr[:], "lo")
	_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.SIOCGIFFLAGS, uintptr(unsafe.Pointer(&ifr[0])))
	fl := uint16(ifr[16]) | uint16(ifr[17])<<8 | syscall.IFF_UP
	ifr[16], ifr[17] = byte(fl), byte(fl>>8)
	_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.SIOCSIFFLAGS, uintptr(unsafe.Pointer(&ifr[0])))
}
