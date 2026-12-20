//go:build linux

package guest

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// peerProgram says which program in the machine opened a connection to the proxy, as far as the machine can tell: the socket
// is found by its ports in /proc/net/tcp*, and the process that holds it by the sockets in /proc/<pid>/fd (a TCP socket has no
// SO_PEERCRED; the kernel gives that for Unix sockets only). It is the machine's word, read by the agent that the machine
// controls, and shown to a person as such; nothing decides on it. It gives up after a short time and says nothing.
func peerProgram(c net.Conn) *api.EgressProgram {
	ta, ok := c.RemoteAddr().(*net.TCPAddr)
	la, ok2 := c.LocalAddr().(*net.TCPAddr)
	if !ok || !ok2 {
		return nil
	}
	deadline := time.Now().Add(300 * time.Millisecond)
	inode := socketInode("/proc/net/tcp", ta, la)
	if inode == 0 {
		inode = socketInode("/proc/net/tcp6", ta, la)
	}
	if inode == 0 {
		return nil
	}
	pid := pidOfSocket(inode, deadline)
	if pid == 0 {
		return nil
	}
	p := &api.EgressProgram{PID: pid}
	if b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/comm"); err == nil {
		p.Name = cleanProgramText(string(b), 32)
	}
	if exe, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe"); err == nil {
		if base := filepath.Base(strings.TrimSuffix(exe, " (deleted)")); base != "" && base != "." && base != "/" && !strings.EqualFold(base, p.Name) && len(base) >= len(p.Name) {
			p.Name = cleanProgramText(base, 64)
		}
	}
	if st, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status"); err == nil {
		for _, l := range strings.Split(string(st), "\n") {
			if rest, ok := strings.CutPrefix(l, "Uid:"); ok {
				if f := strings.Fields(rest); len(f) > 0 {
					if u, err := user.LookupId(f[0]); err == nil {
						p.User = cleanProgramText(u.Username, 32)
					} else {
						p.User = cleanProgramText(f[0], 32)
					}
				}
				break
			}
		}
	}
	return p
}

// socketInode finds the inode of the client's end of a loopback connection: local address and port the client's, remote the
// proxy's.
func socketInode(table string, client, proxy *net.TCPAddr) uint64 {
	f, err := os.Open(table)
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Scan() // header
	want := func(a *net.TCPAddr) string { return hexAddr(a) }
	lw, rw := want(client), want(proxy)
	for sc.Scan() {
		fl := strings.Fields(sc.Text())
		if len(fl) < 10 {
			continue
		}
		if strings.EqualFold(fl[1], lw) && strings.EqualFold(fl[2], rw) {
			n, _ := strconv.ParseUint(fl[9], 10, 64)
			return n
		}
	}
	return 0
}

// hexAddr writes an address the way /proc/net/tcp does: the bytes of the address in host order, then the port.
func hexAddr(a *net.TCPAddr) string {
	ip := a.IP
	if ip4 := ip.To4(); ip4 != nil {
		return fmt.Sprintf("%02X%02X%02X%02X:%04X", ip4[3], ip4[2], ip4[1], ip4[0], a.Port)
	}
	ip = ip.To16()
	if ip == nil {
		return ""
	}
	var b strings.Builder
	for i := 0; i < 16; i += 4 {
		fmt.Fprintf(&b, "%02X%02X%02X%02X", ip[i+3], ip[i+2], ip[i+1], ip[i])
	}
	return fmt.Sprintf("%s:%04X", b.String(), a.Port)
}

// pidOfSocket finds a process that has the socket open.
func pidOfSocket(inode uint64, deadline time.Time) int {
	want := "socket:[" + strconv.FormatUint(inode, 10) + "]"
	procs, err := os.ReadDir("/proc")
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range procs {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if n++; n > 4000 || time.Now().After(deadline) {
			return 0
		}
		fds, err := os.ReadDir("/proc/" + e.Name() + "/fd")
		if err != nil {
			continue
		}
		for _, fd := range fds {
			if l, err := os.Readlink("/proc/" + e.Name() + "/fd/" + fd.Name()); err == nil && l == want {
				return pid
			}
		}
	}
	return 0
}
