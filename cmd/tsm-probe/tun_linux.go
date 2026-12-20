//go:build linux

package main

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// tunProbe is what a user of the machine, with no capabilities, can try
// against the interface of the agent.
func tunProbe(a []string) error {
	if len(a) < 1 {
		return fmt.Errorf("usage: tun attach NAME | tun rawsock")
	}
	switch a[0] {
	case "attach":
		if len(a) < 2 {
			return fmt.Errorf("usage: tun attach NAME")
		}
		for _, f := range []struct {
			name  string
			flags uint16
		}{
			{"IFF_TUN|IFF_NO_PI", unix.IFF_TUN | unix.IFF_NO_PI},
			{"IFF_TUN|IFF_NO_PI|IFF_MULTI_QUEUE", unix.IFF_TUN | unix.IFF_NO_PI | unix.IFF_MULTI_QUEUE},
			{"IFF_TAP|IFF_NO_PI", unix.IFF_TAP | unix.IFF_NO_PI},
		} {
			fd, err := unix.Open("/dev/net/tun", unix.O_RDWR, 0)
			if err != nil {
				fmt.Printf("attach %s %s: open /dev/net/tun: %v\n", a[1], f.name, err)
				continue
			}
			ifr, _ := unix.NewIfreq(a[1])
			ifr.SetUint16(f.flags)
			err = unix.IoctlIfreq(fd, unix.TUNSETIFF, ifr)
			if err == nil {
				fmt.Printf("attach %s %s: ATTACHED (this must not happen to an interface that is not yours)\n", a[1], f.name)
			} else {
				fmt.Printf("attach %s %s: refused: %v\n", a[1], f.name, err)
			}
			_ = unix.Close(fd)
		}
		// Making a new one of its own is allowed to any user of a machine whose /dev/net/tun is 0666 and has CAP_NET_ADMIN in its namespace.
		fd, err := unix.Open("/dev/net/tun", unix.O_RDWR, 0)
		if err == nil {
			ifr, _ := unix.NewIfreq("mine0")
			ifr.SetUint16(unix.IFF_TUN | unix.IFF_NO_PI)
			fmt.Printf("make mine0: %v\n", unix.IoctlIfreq(fd, unix.TUNSETIFF, ifr))
			_ = unix.Close(fd)
		}
	case "rawsock":
		fd, err := unix.Socket(unix.AF_PACKET, unix.SOCK_RAW, 0x0300)
		if err != nil {
			fmt.Printf("AF_PACKET: refused: %v\n", err)
		} else {
			fmt.Println("AF_PACKET: OPENED")
			_ = unix.Close(fd)
		}
		fd, err = unix.Socket(unix.AF_INET, unix.SOCK_RAW, unix.IPPROTO_ICMP)
		if err != nil {
			fmt.Printf("raw IP: refused: %v\n", err)
		} else {
			fmt.Println("raw IP: OPENED")
			_ = unix.Close(fd)
		}
	default:
		return fmt.Errorf("unknown tun command %q", a[0])
	}
	return nil
}
