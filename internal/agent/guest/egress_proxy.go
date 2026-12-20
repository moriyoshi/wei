package guest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/egress/dest"
)

// The proxy: an HTTP proxy for CONNECT and for requests in absolute form, on the machine's loopback. It decides nothing. It
// checks that a request is well formed, asks the host over the control stream and, if the host says yes, carries the bytes.
// The host checks everything again: this process is part of the guest and is not trusted by it.

const (
	// maxProxyHead bounds the request line and the headers of a program's request.
	maxProxyHead = 16 << 10
	// proxyHeadTimeout is how long a program has to send its request.
	proxyHeadTimeout = 30 * time.Second
	// maxLocalConns bounds what the proxy holds at once, whatever the host's own limit is.
	maxLocalConns = 512
)

func (m *egressManager) serve(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		m.mu.Lock()
		busy := m.conns >= maxLocalConns
		if !busy {
			m.conns++
		}
		m.mu.Unlock()
		if busy {
			m.reply(c, api.EgressCodeLimit, "the proxy of this machine holds too many connections at once", false)
			continue
		}
		go func() {
			defer func() {
				m.mu.Lock()
				m.conns--
				m.mu.Unlock()
			}()
			m.handle(c)
		}()
	}
}

// capReader fails after n bytes, so that a request line without an end can't grow a buffer without bound.
type capReader struct {
	r io.Reader
	n int
}

func (c *capReader) Read(p []byte) (int, error) {
	if c.n <= 0 {
		return 0, errors.New("the request head is too long")
	}
	if len(p) > c.n {
		p = p[:c.n]
	}
	n, err := c.r.Read(p)
	c.n -= n
	return n, err
}

// reply answers a program with a refusal: the status of the code, a header that names it, and a text that says why.
func (m *egressManager) reply(c net.Conn, code, reason string, count bool) {
	if count {
		m.refused.Add(1)
	}
	status := api.EgressStatusFor(code)
	body := "wei egress: " + sanitizeReason(reason) + "\n"
	_ = c.SetWriteDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(c, "HTTP/1.1 %d %s\r\nX-Wei-Egress: %s\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		status, http.StatusText(status), code, len(body), body)
	_ = c.Close()
}

// sanitizeReason keeps what the host says to one line of printable text.
func sanitizeReason(s string) string {
	if len(s) > 1000 {
		s = s[:1000]
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
}

// handle reads one request from a program and serves it.
func (m *egressManager) handle(c net.Conn) {
	m.requests.Add(1)
	_ = c.SetReadDeadline(time.Now().Add(proxyHeadTimeout))
	cr := &capReader{r: c, n: maxProxyHead}
	br := bufio.NewReaderSize(cr, 4096)
	if b, err := br.Peek(1); err == nil && b[0] == socksVersion {
		m.handleSocks(c, br, cr)
		return
	}
	req, err := http.ReadRequest(br)
	if err != nil {
		m.reply(c, api.EgressCodeBad, "the request is not one this proxy takes: "+briefErr(err), false)
		return
	}
	cr.n = 1 << 62
	_ = c.SetReadDeadline(time.Time{})

	var open api.EgressOpen
	switch {
	case req.Method == http.MethodConnect:
		host, port, err := dest.SplitHostPort(req.RequestURI)
		if err != nil {
			m.reply(c, api.EgressCodeBad, fmt.Sprintf("CONNECT %q: %v", clip(req.RequestURI, 80), err), false)
			return
		}
		open = api.EgressOpen{Kind: api.EgressConnect, Host: host, Port: port}
	case req.URL != nil && req.URL.Scheme == "http" && req.URL.Opaque == "" && strings.HasPrefix(req.RequestURI, "http://"):
		if req.URL.User != nil {
			m.reply(c, api.EgressCodeBad, "an address with a user name is not accepted", false)
			return
		}
		host, port := req.URL.Hostname(), 80
		if p := req.URL.Port(); p != "" {
			_, pn, err := dest.SplitHostPort(req.URL.Host)
			if err != nil {
				m.reply(c, api.EgressCodeBad, "the port of the address is not valid", false)
				return
			}
			port = pn
		}
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		open = api.EgressOpen{Kind: api.EgressHTTP, Host: host, Port: port}
	case req.URL != nil && req.URL.Scheme == "https":
		m.reply(c, api.EgressCodeBad, "https:// in the form of a plain request is not accepted: a client that uses a proxy for https sends CONNECT", false)
		return
	default:
		m.reply(c, api.EgressCodeBad, "this is a proxy, not a web server: send CONNECT host:port, or a request with the whole address (http://host/path)", false)
		return
	}
	if _, err := open.Check(); err != nil {
		m.reply(c, api.EgressCodeBad, "the destination is not valid: "+err.Error(), false)
		return
	}
	open.Program = peerProgram(c)

	st, rd, ok := m.openStream(c, open)
	if !ok {
		return
	}
	// Bytes the program sent after its request head, already read.
	var fromProgram io.Reader = br
	if open.Kind == api.EgressConnect {
		if _, err := io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
			_ = st.Close()
			_ = c.Close()
			return
		}
		relay(st, rd, c, fromProgram)
		return
	}
	// A request in absolute form is sent on in origin form, once, and the connection ends with the answer.
	req.RequestURI = ""
	req.Host = req.URL.Host
	req.URL.Scheme, req.URL.Host = "", ""
	for _, h := range []string{"Proxy-Connection", "Proxy-Authorization", "Proxy-Authenticate"} {
		req.Header.Del(h)
	}
	if _, has := req.Header["User-Agent"]; !has {
		req.Header["User-Agent"] = []string{""}
	}
	upgrade := strings.EqualFold(req.Header.Get("Connection"), "upgrade") && req.Header.Get("Upgrade") != ""
	req.Close = !upgrade
	pr, pw := io.Pipe()
	go func() {
		err := req.Write(pw)
		_ = pw.CloseWithError(err)
	}()
	relay(st, rd, c, io.MultiReader(pr, ifUpgrade(upgrade, fromProgram)))
}

// ifUpgrade passes the bytes that follow the request on only for a request that switches protocols: for any other, what a
// program sends after its one request is not sent on.
func ifUpgrade(upgrade bool, r io.Reader) io.Reader {
	if upgrade {
		return r
	}
	return strings.NewReader("")
}

// openStream asks the host for a connection and waits for its answer. On a refusal it answers the program and says false.
func (m *egressManager) openStream(c net.Conn, open api.EgressOpen) (*mux.Stream, io.Reader, bool) {
	st, rd, code, why := m.openStreamErr(open)
	if code != "" {
		m.reply(c, code, why, true)
		return nil, nil, false
	}
	return st, rd, true
}

// openStreamErr is openStream without the answer to the program: the refusal is the code of api/egress.go and the reason, which the
// caller says in the language of its own protocol (an HTTP status, a SOCKS reply code).
func (m *egressManager) openStreamErr(open api.EgressOpen) (*mux.Stream, io.Reader, string, string) {
	sess := m.session()
	if sess == nil {
		return nil, nil, api.EgressCodeAway, "the host is not attached to this machine's proxy (the daemon is not running, or is restarting): try again in a moment"
	}
	ctx, cancel := context.WithTimeout(context.Background(), m.holdTime())
	defer cancel()
	st, err := sess.Open(ctx, api.EgressTarget)
	if err != nil {
		code := api.EgressCodeAway
		why := "the host is not attached to this machine's proxy: " + briefErr(err)
		if errors.Is(err, context.DeadlineExceeded) {
			code, why = api.EgressCodeLimit, "the host holds too many connections of this machine at once"
		}
		return nil, nil, code, why
	}
	line, _ := json.Marshal(open)
	if _, err := st.Write(append(line, '\n')); err != nil {
		_ = st.Close()
		return nil, nil, api.EgressCodeAway, "the host did not take the request: " + briefErr(err)
	}
	_ = st.SetReadDeadline(time.Now().Add(m.holdTime()))
	br := bufio.NewReaderSize(st, 4096)
	ans, err := egressReadLine(br, api.MaxEgressLine)
	if err != nil {
		_ = st.Close()
		if errors.Is(err, errReadDeadline) {
			return nil, nil, api.EgressCodeTimeout, "nobody answered in time: the host did not decide on this connection"
		}
		return nil, nil, api.EgressCodeAway, "the host did not answer: " + briefErr(err)
	}
	_ = st.SetReadDeadline(time.Time{})
	var op api.EgressOpened
	if json.Unmarshal(ans, &op) != nil {
		_ = st.Close()
		return nil, nil, api.EgressCodeAway, "the host's answer is not understood"
	}
	if !op.OK {
		_ = st.Close()
		code := op.Code
		if code == "" {
			code = api.EgressCodeDenied
		}
		return nil, nil, code, op.Reason
	}
	return st, br, "", ""
}

var errReadDeadline = errors.New("deadline")

// readLine reads one line, at most max bytes.
func egressReadLine(br *bufio.Reader, max int) ([]byte, error) {
	var out []byte
	for {
		b, err := br.ReadByte()
		if err != nil {
			if isTimeout(err) {
				return nil, errReadDeadline
			}
			return nil, err
		}
		if b == '\n' {
			return out, nil
		}
		out = append(out, b)
		if len(out) > max {
			return nil, errors.New("the line is too long")
		}
	}
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout() || strings.Contains(err.Error(), "deadline exceeded")
}

// relay copies both ways between the stream and the program's connection, passing the end of each direction on. stBuf and
// cBuf are what has been read ahead on each side.
func relay(st *mux.Stream, stBuf io.Reader, c net.Conn, cBuf io.Reader) {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { // host -> program
		defer wg.Done()
		if _, err := io.Copy(c, stBuf); err != nil {
			_ = c.Close()
			return
		}
		if tc, ok := c.(interface{ CloseWrite() error }); ok {
			_ = tc.CloseWrite()
		} else {
			_ = c.Close()
		}
	}()
	go func() { // program -> host
		defer wg.Done()
		if _, err := io.Copy(st, cBuf); err != nil {
			_ = st.Close()
			return
		}
		_ = st.CloseWrite()
	}()
	wg.Wait()
	_ = st.Close()
	_ = c.Close()
}

func briefErr(err error) string {
	s := err.Error()
	if len(s) > 120 {
		s = s[:120]
	}
	return s
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}
