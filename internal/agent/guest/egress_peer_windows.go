//go:build windows

package guest

import (
	"net"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// peerProgram says which program in the machine opened a connection to the proxy, as far as the machine can tell: the table of
// TCP connections with their owners (GetExtendedTcpTable) has a row whose local end is the client's and whose remote end is the
// proxy's; the process is named by the file of its program (QueryFullProcessImageName) and its user by its token. It is the
// machine's word, read by the agent that the machine controls, and shown to a person as such; nothing decides on it. A
// process that the agent may not open (a protected one) is given by its number only. UNPROVEN: not run on a Windows yet.

var procGetExtendedTcpTable = iphlpapi.NewProc("GetExtendedTcpTable")

const (
	tcpTableOwnerPIDAll = 5 // TCP_TABLE_OWNER_PID_ALL
	afINET              = 2
	afINET6             = 23
)

func peerProgram(c net.Conn) *api.EgressProgram {
	ra, ok := c.RemoteAddr().(*net.TCPAddr)
	la, ok2 := c.LocalAddr().(*net.TCPAddr)
	if !ok || !ok2 {
		return nil
	}
	client, proxy := ra.AddrPort(), la.AddrPort()
	if !client.IsValid() || !proxy.IsValid() {
		return nil
	}
	v6 := client.Addr().Unmap().Is6()
	pid := ownerOfConnection(parseTCPTable(tcpTable(v6), v6), client, proxy)
	if pid == 0 {
		return nil
	}
	p := &api.EgressProgram{PID: int(pid)}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return p
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) == nil {
		p.Name = cleanProgramText(filepath.Base(windows.UTF16ToString(buf[:n])), 64)
	}
	var tok windows.Token
	if windows.OpenProcessToken(h, windows.TOKEN_QUERY, &tok) == nil {
		defer tok.Close()
		if u, err := tok.GetTokenUser(); err == nil {
			if account, domain, _, err := u.User.Sid.LookupAccount(""); err == nil {
				name := account
				if domain != "" && !strings.EqualFold(domain, "NT AUTHORITY") {
					name = domain + `\` + account
				}
				p.User = cleanProgramText(name, 64)
			}
		}
	}
	return p
}

// tcpTable reads the table of connections of one family; an error is an empty table.
func tcpTable(v6 bool) []byte {
	family := uintptr(afINET)
	if v6 {
		family = afINET6
	}
	size := uint32(16 << 10)
	for try := 0; try < 4; try++ {
		buf := make([]byte, size)
		r, _, _ := procGetExtendedTcpTable.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), 0, family, tcpTableOwnerPIDAll, 0)
		switch syscall.Errno(r) {
		case 0:
			return buf[:size]
		case windows.ERROR_INSUFFICIENT_BUFFER:
			size += size / 4 // the table grows between the two calls
			continue
		default:
			return nil
		}
	}
	return nil
}
