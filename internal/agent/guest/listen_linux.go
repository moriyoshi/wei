//go:build linux

package guest

import (
	"bufio"
	"encoding/binary"
	"io"
	"os"
	"strconv"
	"strings"
)

// listeningOn reports whether something listens for TCP connections on port at an address that a connection from inside the
// machine reaches (every address, or loopback), by reading the kernel's socket tables. It opens no connection, so it leaves
// nothing in the SSH server's log: a probe that connects and leaves (even one that reads the banner) is logged by sshd for every
// look ("Connection closed by ...", or "kex_exchange_identification: read: Connection reset by peer" when it leaves before
// sending its own identification), which fills the journal of every machine. A listener that systemd holds for a socket-activated
// sshd counts: a connection to it starts the server.
func listeningOn(port int) (bool, error) {
	fh, err := os.Open("/proc/net/tcp") // without the table of IPv4 sockets there is no answer
	if err != nil {
		return false, err
	}
	ok := parseProcNetTCP(fh, port)
	_ = fh.Close()
	if ok {
		return true, nil
	}
	if fh, err = os.Open("/proc/net/tcp6"); err != nil { // a machine without IPv6 has none, and nothing listens on it
		return false, nil
	}
	defer func() { _ = fh.Close() }()
	return parseProcNetTCP(fh, port), nil
}

// parseProcNetTCP reads a /proc/net/tcp or /proc/net/tcp6 table and reports whether a socket in the LISTEN state is bound to port
// at the wildcard address or at loopback (an IPv4-mapped IPv6 address counts as the IPv4 one). A line it does not understand is
// skipped.
func parseProcNetTCP(r io.Reader, port int) bool {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 4096), 64<<10)
	first := true
	for sc.Scan() {
		if first { // the header
			first = false
			continue
		}
		f := strings.Fields(sc.Text())
		if len(f) < 4 || f[3] != "0A" { // 0A is TCP_LISTEN
			continue
		}
		addr, p, ok := strings.Cut(f[1], ":")
		if !ok {
			continue
		}
		n, err := strconv.ParseUint(p, 16, 32)
		if err != nil || int(n) != port {
			continue
		}
		if reachableAddr(addr) {
			return true
		}
	}
	return false
}

// reachableAddr reports whether a hex address of the tables (an IPv4 one is the 32-bit value as the host stores it, an IPv6 one
// is four such words) is the wildcard or loopback.
func reachableAddr(h string) bool {
	word := func(s string) (b [4]byte, ok bool) {
		v, err := strconv.ParseUint(s, 16, 32)
		if err != nil {
			return b, false
		}
		binary.NativeEndian.PutUint32(b[:], uint32(v))
		return b, true
	}
	switch len(h) {
	case 8:
		b, ok := word(h)
		return ok && (b == [4]byte{} || b[0] == 127)
	case 32:
		var a [16]byte
		for w := 0; w < 4; w++ {
			b, ok := word(h[w*8 : w*8+8])
			if !ok {
				return false
			}
			copy(a[w*4:], b[:])
		}
		zero := func(s []byte) bool {
			for _, c := range s {
				if c != 0 {
					return false
				}
			}
			return true
		}
		switch {
		case zero(a[:]): // ::
			return true
		case zero(a[:15]) && a[15] == 1: // ::1
			return true
		case zero(a[:10]) && a[10] == 0xff && a[11] == 0xff: // ::ffff:a.b.c.d
			return zero(a[12:]) || a[12] == 127
		}
	}
	return false
}
