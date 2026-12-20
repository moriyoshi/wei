//go:build !windows

package guest

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// socksReq is a SOCKS5 request for CONNECT (cmd 1) or another command, with the address as the test gives it.
func socksReq(cmd, atyp byte, addr []byte, port int) []byte {
	b := []byte{5, cmd, 0, atyp}
	b = append(b, addr...)
	return append(b, byte(port>>8), byte(port))
}

func socksDomain(name string) []byte { return append([]byte{byte(len(name))}, name...) }

// dialSocks opens a connection to the proxy and does the greeting for "no authentication".
func (r *proxyRig) dialSocks() (net.Conn, *bufio.Reader) {
	r.t.Helper()
	c, err := net.Dial("tcp", r.addr)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { c.Close() })
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	br := bufio.NewReader(c)
	if _, err := c.Write([]byte{5, 2, 2, 0}); err != nil { // offers username/password and no authentication
		r.t.Fatal(err)
	}
	var sel [2]byte
	if _, err := io.ReadFull(br, sel[:]); err != nil || sel != [2]byte{5, 0} {
		r.t.Fatalf("the method chosen: %v %v", sel, err)
	}
	return c, br
}

func readSocksReply(t *testing.T, br *bufio.Reader) byte {
	t.Helper()
	var rep [10]byte
	if _, err := io.ReadFull(br, rep[:]); err != nil {
		t.Fatalf("the reply: %v", err)
	}
	if rep[0] != 5 || rep[2] != 0 || rep[3] != 1 {
		t.Fatalf("a malformed reply: %v", rep)
	}
	return rep[1]
}

func (r *proxyRig) openCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.opens)
}

func TestSocks5ConnectCarriesBytesAndAsksTheHostLikeAConnect(t *testing.T) {
	r := newProxyRig(t)
	r.attach()
	r.answer = func(o api.EgressOpen) (api.EgressOpened, func(*mux.Stream, *bufio.Reader)) {
		return api.EgressOpened{OK: true}, func(st *mux.Stream, br *bufio.Reader) {
			buf := make([]byte, 64)
			n, _ := br.Read(buf)
			_, _ = st.Write(bytes.ToUpper(buf[:n]))
			_ = st.CloseWrite()
			_, _ = io.Copy(io.Discard, br)
		}
	}
	for name, c := range map[string]struct {
		atyp byte
		addr []byte
		port int
		want api.EgressOpen
	}{
		"a name (socks5h)": {3, socksDomain("Example.org"), 443, api.EgressOpen{Kind: "connect", Host: "example.org", Port: 443}},
		"an IPv4 address":  {1, []byte{8, 8, 8, 8}, 853, api.EgressOpen{Kind: "connect", Host: "8.8.8.8", Port: 853}},
		"an IPv6 address":  {4, net.ParseIP("2606:4700::1111").To16(), 443, api.EgressOpen{Kind: "connect", Host: "2606:4700::1111", Port: 443}},
	} {
		t.Run(name, func(t *testing.T) {
			conn, br := r.dialSocks()
			// The request and the first bytes of the program go in one write: what follows the request must not be lost.
			_, _ = conn.Write(append(socksReq(1, c.atyp, c.addr, c.port), "ping"...))
			if rep := readSocksReply(t, br); rep != 0 {
				t.Fatalf("reply %d", rep)
			}
			got, _ := io.ReadAll(br)
			if string(got) != "PING" {
				t.Errorf("the bytes came back as %q", got)
			}
			o := r.lastOpen()
			if tg, err := o.Check(); err != nil || o.Kind != c.want.Kind || tg.Host() != c.want.Host || o.Port != c.want.Port {
				t.Errorf("the host was asked for %+v, want %+v", o, c.want)
			}
		})
	}
}

func TestSocks5RefusesWhatItDoesNotCarryAndTheHostIsNotAsked(t *testing.T) {
	r := newProxyRig(t)
	r.attach()
	for name, c := range map[string]struct {
		req  []byte
		want byte
	}{
		"BIND":                {socksReq(2, 1, []byte{1, 2, 3, 4}, 80), 0x07},
		"UDP ASSOCIATE":       {socksReq(3, 1, []byte{0, 0, 0, 0}, 0), 0x07},
		"an unknown command":  {socksReq(9, 1, []byte{1, 2, 3, 4}, 80), 0x07},
		"an unknown address":  {socksReq(1, 9, []byte{1, 2, 3, 4}, 80), 0x08},
		"port 0":              {socksReq(1, 3, socksDomain("example.org"), 0), 0x01},
		"an empty name":       {socksReq(1, 3, socksDomain(""), 80), 0x01},
		"a name with a space": {socksReq(1, 3, socksDomain("a b.example"), 80), 0x01},
		"a name with a slash": {socksReq(1, 3, socksDomain("a/b.example"), 80), 0x01},
		"a name with a nul":   {socksReq(1, 3, socksDomain("a\x00b.example"), 80), 0x01},
		"a name of 255 bytes": {socksReq(1, 3, socksDomain(string(bytes.Repeat([]byte("a"), 255))), 80), 0x01},
	} {
		t.Run(name, func(t *testing.T) {
			before := r.openCount()
			conn, br := r.dialSocks()
			_, _ = conn.Write(c.req)
			if rep := readSocksReply(t, br); rep != c.want {
				t.Errorf("reply %#x, want %#x", rep, c.want)
			}
			if _, err := br.ReadByte(); err == nil {
				t.Error("the connection stayed open after a refusal")
			}
			if r.openCount() != before {
				t.Error("the host was asked for a request that was not one the proxy carries")
			}
		})
	}
}

func TestSocks5ShapesTheHostsRefusalsAsReplyCodes(t *testing.T) {
	r := newProxyRig(t)
	// Nobody attached: network unreachable.
	conn, br := r.dialSocks()
	_, _ = conn.Write(socksReq(1, 3, socksDomain("example.org"), 443))
	if rep := readSocksReply(t, br); rep != 0x03 {
		t.Errorf("not attached: %#x", rep)
	}
	r.attach()
	for code, want := range map[string]byte{"denied": 0x02, "refused": 0x02, "limit": 0x01, "unreachable": 0x04, "away": 0x03, "timeout": 0x06, "bad": 0x01} {
		r.answer = func(api.EgressOpen) (api.EgressOpened, func(*mux.Stream, *bufio.Reader)) {
			return api.EgressOpened{Code: code, Reason: "because"}, nil
		}
		conn, br := r.dialSocks()
		_, _ = conn.Write(socksReq(1, 3, socksDomain("example.org"), 443))
		if rep := readSocksReply(t, br); rep != want {
			t.Errorf("%s: reply %#x, want %#x", code, rep, want)
		}
	}
	if n := r.m.status().Refused; n < 7 {
		t.Errorf("the refusals are counted: %d", n)
	}
}

func TestSocks5GreetingNeedsNoAuthenticationAndSurvivesHostileBytes(t *testing.T) {
	r := newProxyRig(t)
	r.attach()
	// Only username/password offered: no acceptable method.
	c, err := net.Dial("tcp", r.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = c.Write([]byte{5, 1, 2})
	var sel [2]byte
	if _, err := io.ReadFull(c, sel[:]); err != nil || sel != [2]byte{5, 0xFF} {
		t.Errorf("%v %v", sel, err)
	}
	// Short and wrong things: the connection ends, nothing hangs, the host is not asked.
	for name, in := range map[string][]byte{
		"a greeting that stops":      {5, 3, 0},
		"a request that stops":       append([]byte{5, 1, 0}, 5, 1, 0, 3, 10, 'a'),
		"a wrong version in request": append([]byte{5, 1, 0}, 4, 1, 0, 1, 1, 2, 3, 4, 0, 80),
		"a wrong version of socks":   {4, 1, 0, 80, 1, 2, 3, 4, 0},
	} {
		c, err := net.Dial("tcp", r.addr)
		if err != nil {
			t.Fatal(err)
		}
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		_, _ = c.Write(in)
		_ = c.(*net.TCPConn).CloseWrite()
		if _, err := io.Copy(io.Discard, c); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		c.Close()
	}
	if n := r.openCount(); n != 0 {
		t.Errorf("the host was asked %d times for hostile bytes", n)
	}
}
