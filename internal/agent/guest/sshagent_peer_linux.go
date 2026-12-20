//go:build linux

package guest

import (
	"net"
	"os"
	"os/user"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// checkSSHAgentPeer says whether the connection's peer may use the session's socket (its user, or root: the socket's mode says so
// already, and this is for what the mode can't help: a socket that was passed to another user), and which program it is.
func checkSSHAgentPeer(c net.Conn, owner string) (*api.EgressProgram, bool) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return nil, true
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return nil, false
	}
	var cred *unix.Ucred
	var cerr error
	if err := raw.Control(func(fd uintptr) { cred, cerr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED) }); err != nil || cerr != nil || cred == nil {
		return nil, false
	}
	if cred.Uid != 0 {
		if u, err := user.Lookup(owner); err != nil || u.Uid != strconv.Itoa(int(cred.Uid)) {
			return nil, false
		}
	}
	p := &api.EgressProgram{PID: int(cred.Pid)}
	if b, err := os.ReadFile("/proc/" + strconv.Itoa(int(cred.Pid)) + "/comm"); err == nil {
		p.Name = cleanProgramText(string(b), 32)
	}
	if u, err := user.LookupId(strconv.Itoa(int(cred.Uid))); err == nil {
		p.User = cleanProgramText(u.Username, 32)
	} else {
		p.User = strings.TrimSpace(strconv.Itoa(int(cred.Uid)))
	}
	return p, true
}
