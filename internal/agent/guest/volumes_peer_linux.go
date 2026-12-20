//go:build linux

package guest

import (
	"net"
	"os"
	"os/user"
	"strconv"

	"golang.org/x/sys/unix"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// peerProgram says which program connected to a socket, as far as the system tells (the machine's word; it is shown and decides nothing).
func unixPeerProgram(c net.Conn) *api.EgressProgram {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return nil
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return nil
	}
	var cred *unix.Ucred
	var cerr error
	if err := raw.Control(func(fd uintptr) { cred, cerr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED) }); err != nil || cerr != nil || cred == nil {
		return nil
	}
	p := &api.EgressProgram{PID: int(cred.Pid)}
	if b, err := os.ReadFile("/proc/" + strconv.Itoa(int(cred.Pid)) + "/comm"); err == nil {
		p.Name = cleanProgramText(string(b), 32)
	}
	if u, err := user.LookupId(strconv.Itoa(int(cred.Uid))); err == nil {
		p.User = cleanProgramText(u.Username, 32)
	} else {
		p.User = strconv.Itoa(int(cred.Uid))
	}
	return p
}
