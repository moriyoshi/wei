package guest

import (
	"bufio"
	"io"
	"net"
	"strconv"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// SOCKS5 on the proxy's port (RFC 1928): CONNECT only, no authentication. The first byte of a connection tells it from HTTP (a SOCKS
// client starts with 5; a request starts with a letter), so there is one port, and the programs that want SOCKS say
// `socks5h://127.0.0.1:3128` (the h: the host looks the name up). It decides nothing, like the HTTP proxy: the destination goes
// to the host as a CONNECT would, and the host judges it the same way (the rules, the questions, R1, R2). UDP ASSOCIATE and BIND
// are refused with "command not supported": nothing but TCP leaves the machine through the proxy.

const (
	socksVersion = 5

	socksNoAuth     = 0x00
	socksNoMethod   = 0xFF
	socksCmdConnect = 0x01

	socksAtypIPv4   = 0x01
	socksAtypDomain = 0x03
	socksAtypIPv6   = 0x04

	// The reply codes of RFC 1928.
	socksRepOK               = 0x00
	socksRepFailure          = 0x01 // general SOCKS server failure
	socksRepNotAllowed       = 0x02 // connection not allowed by ruleset
	socksRepNetUnreachable   = 0x03
	socksRepHostUnreachable  = 0x04
	socksRepTTLExpired       = 0x06
	socksRepCmdNotSupported  = 0x07
	socksRepAtypNotSupported = 0x08
)

// socksReplyFor is the SOCKS reply code of a refusal the host gave (the codes of api/egress.go).
func socksReplyFor(code string) byte {
	switch code {
	case api.EgressCodeDenied, api.EgressCodeRefused:
		return socksRepNotAllowed
	case api.EgressCodeUnreachable:
		return socksRepHostUnreachable
	case api.EgressCodeAway:
		return socksRepNetUnreachable
	case api.EgressCodeTimeout:
		return socksRepTTLExpired
	}
	return socksRepFailure // a limit, a request that was not valid, anything else
}

// socksReply writes a reply: the code and an unspecified bound address (nothing here is bound for the program).
func socksReply(c net.Conn, rep byte) {
	_ = c.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, _ = c.Write([]byte{socksVersion, rep, 0, socksAtypIPv4, 0, 0, 0, 0, 0, 0})
}

// handleSocks serves one SOCKS5 connection. br has the connection's bytes from the start (the version byte is still in it).
func (m *egressManager) handleSocks(c net.Conn, br *bufio.Reader, cr *capReader) {
	fail := func(rep byte) {
		socksReply(c, rep)
		_ = c.Close()
	}
	// The greeting: version, the number of methods, the methods. Only "no authentication" is taken (the proxy is on the machine's
	// loopback, like the HTTP one, and the host decides what a connection may reach).
	var head [2]byte
	if _, err := io.ReadFull(br, head[:]); err != nil || head[0] != socksVersion {
		_ = c.Close()
		return
	}
	methods := make([]byte, head[1])
	if _, err := io.ReadFull(br, methods); err != nil {
		_ = c.Close()
		return
	}
	noAuth := false
	for _, mt := range methods {
		noAuth = noAuth || mt == socksNoAuth
	}
	if !noAuth {
		_ = c.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_, _ = c.Write([]byte{socksVersion, socksNoMethod})
		_ = c.Close()
		return
	}
	if _, err := c.Write([]byte{socksVersion, socksNoAuth}); err != nil {
		_ = c.Close()
		return
	}
	// The request: version, command, a reserved byte, the address type, the address, the port.
	var req [4]byte
	if _, err := io.ReadFull(br, req[:]); err != nil || req[0] != socksVersion {
		_ = c.Close()
		return
	}
	var host string
	switch req[3] {
	case socksAtypIPv4:
		var a [4]byte
		if _, err := io.ReadFull(br, a[:]); err != nil {
			_ = c.Close()
			return
		}
		host = net.IP(a[:]).String()
	case socksAtypIPv6:
		var a [16]byte
		if _, err := io.ReadFull(br, a[:]); err != nil {
			_ = c.Close()
			return
		}
		host = "[" + net.IP(a[:]).String() + "]"
	case socksAtypDomain:
		n, err := br.ReadByte()
		if err != nil {
			_ = c.Close()
			return
		}
		name := make([]byte, n)
		if _, err := io.ReadFull(br, name); err != nil {
			_ = c.Close()
			return
		}
		host = string(name)
	default:
		fail(socksRepAtypNotSupported)
		return
	}
	var pb [2]byte
	if _, err := io.ReadFull(br, pb[:]); err != nil {
		_ = c.Close()
		return
	}
	port := int(pb[0])<<8 | int(pb[1])
	if req[1] != socksCmdConnect {
		// BIND would have the machine listen for the internet, and UDP ASSOCIATE would carry datagrams: neither goes through here.
		fail(socksRepCmdNotSupported)
		return
	}
	open := api.EgressOpen{Kind: api.EgressConnect, Host: host, Port: port}
	if _, err := open.Check(); err != nil {
		m.logf("egress: a SOCKS5 request for %q was refused: %v", clip(host, 80), err)
		fail(socksRepFailure)
		return
	}
	cr.n = 1 << 62
	_ = c.SetReadDeadline(time.Time{})
	open.Program = peerProgram(c)
	st, rd, code, why := m.openStreamErr(open)
	if code != "" {
		m.refused.Add(1)
		m.logf("egress: SOCKS5 CONNECT %s:%s: %s: %s", clip(host, 80), strconv.Itoa(port), code, clip(why, 200))
		fail(socksReplyFor(code))
		return
	}
	socksReply(c, socksRepOK)
	_ = c.SetWriteDeadline(time.Time{})
	relay(st, rd, c, br)
}
