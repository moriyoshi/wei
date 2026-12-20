//go:build linux

package main

import (
	"os"
	"os/signal"
	"syscall"
	"unsafe"
)

// runInit is the container's first process. A container made from the plugin's image has no init system, no network card and no shell: it
// needs /run (the agent's state and sockets), the loopback up (the daemon reaches the plugin through the agent on it) and something that
// reaps orphans.
func runInit() {
	_ = syscall.Mount("tmpfs", "/run", "tmpfs", 0, "mode=0755")
	// The loopback is down in a container nothing has configured.
	if fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0); err == nil {
		var ifr [40]byte
		copy(ifr[:], "lo")
		_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.SIOCGIFFLAGS, uintptr(unsafe.Pointer(&ifr[0])))
		fl := uint16(ifr[16]) | uint16(ifr[17])<<8 | syscall.IFF_UP
		ifr[16], ifr[17] = byte(fl), byte(fl>>8)
		_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.SIOCSIFFLAGS, uintptr(unsafe.Pointer(&ifr[0])))
		_ = syscall.Close(fd)
	}
	c := make(chan os.Signal, 8)
	signal.Notify(c, syscall.SIGCHLD, syscall.SIGTERM, syscall.SIGINT)
	for s := range c {
		if s != syscall.SIGCHLD {
			os.Exit(0)
		}
		for {
			var ws syscall.WaitStatus
			if p, _ := syscall.Wait4(-1, &ws, syscall.WNOHANG, nil); p <= 0 {
				break
			}
		}
	}
}
