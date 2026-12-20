package guest

import (
	"encoding/binary"
	"net/netip"
)

// The table of the machine's TCP connections that Windows gives with their owners (GetExtendedTcpTable, class
// TCP_TABLE_OWNER_PID_ALL): the parser has no build tag so that a test on any system reads real layouts. The Windows agent
// finds the program that opened a connection to its proxy by the connection's two ends (egress_peer_windows.go).

type tcpRow struct {
	Local, Remote         netip.Addr
	LocalPort, RemotePort uint16
	PID                   uint32
}

// parseTCPTable reads MIB_TCPTABLE_OWNER_PID (v6 false: rows of six DWORDs) or MIB_TCP6TABLE_OWNER_PID (v6 true: rows of 56
// bytes). An address is the bytes in the order of the network; a port is the network order in the low two bytes of its DWORD.
func parseTCPTable(b []byte, v6 bool) []tcpRow {
	if len(b) < 4 {
		return nil
	}
	n := int(binary.LittleEndian.Uint32(b))
	size := 24
	if v6 {
		size = 56
	}
	var rows []tcpRow
	for i := 0; i < n; i++ {
		off := 4 + i*size
		if off+size > len(b) {
			break
		}
		r := b[off : off+size]
		port := func(p []byte) uint16 { return uint16(p[0])<<8 | uint16(p[1]) }
		if v6 {
			rows = append(rows, tcpRow{
				Local:      netip.AddrFrom16([16]byte(r[0:16])),
				LocalPort:  port(r[20:24]),
				Remote:     netip.AddrFrom16([16]byte(r[24:40])),
				RemotePort: port(r[44:48]),
				PID:        binary.LittleEndian.Uint32(r[52:56]),
			})
			continue
		}
		rows = append(rows, tcpRow{
			Local:      netip.AddrFrom4([4]byte(r[4:8])),
			LocalPort:  port(r[8:12]),
			Remote:     netip.AddrFrom4([4]byte(r[12:16])),
			RemotePort: port(r[16:20]),
			PID:        binary.LittleEndian.Uint32(r[20:24]),
		})
	}
	return rows
}

// ownerOfConnection is the process id that owns the client's end of a connection to the proxy: the row whose local end is the
// client's and whose remote end is the proxy's. 0 when there is none.
func ownerOfConnection(rows []tcpRow, client, proxy netip.AddrPort) uint32 {
	client = netip.AddrPortFrom(client.Addr().Unmap(), client.Port())
	proxy = netip.AddrPortFrom(proxy.Addr().Unmap(), proxy.Port())
	for _, r := range rows {
		if r.Local.Unmap() == client.Addr() && r.LocalPort == client.Port() && r.Remote.Unmap() == proxy.Addr() && r.RemotePort == proxy.Port() {
			return r.PID
		}
	}
	return 0
}
