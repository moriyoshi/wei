package egress

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/egress/dest"
)

// peekTimeout is how long the host waits for the bytes it has to read before it relays (the guest's hello, a request, the
// server's banner).
const peekTimeout = 10 * time.Second

// restrictionError is a connection that an access restriction closes: the reason goes to the audit log, and the guest sees the
// connection end (the answer of the proxy has been given by then).
type restrictionError struct{ msg string }

func (e *restrictionError) Error() string { return e.msg }

func restrict(format string, a ...any) error {
	return &restrictionError{fmt.Sprintf(format, a...)}
}

// guestConn is the machine's end of a connection that the host relays: a stream of the proxy's control session, or a TCP connection that
// the firewall redirected to the daemon (the transparent way out).
type guestConn interface {
	io.ReadWriteCloser
	CloseWrite() error
	SetReadDeadline(t time.Time) error
}

var _ guestConn = (*mux.Stream)(nil)
var _ guestConn = (*net.TCPConn)(nil)

// counters count bytes of a machine.
type counters struct {
	in, out atomic.Uint64 // from the internet to the machine, and back
	// limIn and limOut are the byte rate of the machine, one bucket for each direction (ratelimit.go); with no rate they do nothing.
	limIn, limOut bucket
}

// toGuest is a writer for what goes to the machine: it counts the bytes and keeps to the machine's rate.
func (c *counters) toGuest(w io.Writer) io.Writer { return &shaped{w: w, b: &c.limIn, n: &c.in} }

// toServer is a writer for what goes to the destination.
func (c *counters) toServer(w io.Writer) io.Writer { return &shaped{w: w, b: &c.limOut, n: &c.out} }

// relayConn carries a connection that a rule allowed, after its restrictions were checked on what the guest sends first. st is
// the guest's stream and br what has been read ahead of it; conn is the connection to the destination. rules are the allow
// rules that cover the connection: it passes when it satisfies any one of them.
func relayConn(st guestConn, br *bufio.Reader, conn net.Conn, tgt dest.Target, kind string, rules []Rule, cnt *counters, ins *inspectEnv) error {
	proto, err := chooseProtocol(st, br, tgt, kind, rules)
	if err != nil {
		return err
	}
	var use []Rule // the rules that allow what was found
	for _, r := range rules {
		if p := r.ProtocolFor(tgt.Port); p == proto || p == ProtoAny {
			use = append(use, r)
		}
	}
	switch proto {
	case ProtoTLS:
		if anyInspect(use) {
			// A rule inspects: the host ends the TLS connection and judges each request. The rules that do not inspect count as
			// rules that allow every request.
			return inspectTLS(st, br, conn, tgt, use, cnt, ins)
		}
		_ = st.SetReadDeadline(time.Now().Add(peekTimeout))
		h, raw, err := ReadClientHello(br)
		_ = st.SetReadDeadline(time.Time{})
		if err != nil {
			return restrict("the rule expects TLS on port %d: %v", tgt.Port, err)
		}
		if err := checkHello(h, tgt, use); err != nil {
			return err
		}
		if _, err := cnt.toServer(conn).Write(raw); err != nil {
			return err
		}
		bridge(st, br, conn, conn, cnt)
		return nil
	case ProtoSSH:
		cr := bufio.NewReaderSize(conn, 1024)
		_ = conn.SetReadDeadline(time.Now().Add(peekTimeout))
		banner, err := ReadSSHBanner(cr)
		_ = conn.SetReadDeadline(time.Time{})
		if err != nil {
			return restrict("the rule expects SSH on port %d: %v", tgt.Port, err)
		}
		if _, err := cnt.toGuest(st).Write(banner); err != nil {
			return err
		}
		bridge(st, br, conn, cr, cnt)
		return nil
	case ProtoHTTP:
		return relayHTTP(st, br, conn, tgt, use, cnt, ins)
	}
	bridge(st, br, conn, conn, cnt)
	return nil
}

// chooseProtocol decides what the host expects on the connection. When the rules agree on one protocol, that is it. When one of
// them allows any protocol and has no restriction on what it reads, nothing is read. When they differ, the first bytes tell
// (a TLS record or an HTTP method), and a server that speaks first is SSH.
func chooseProtocol(st guestConn, br *bufio.Reader, tgt dest.Target, kind string, rules []Rule) (string, error) {
	var protos []string
	for _, r := range rules {
		p := r.ProtocolFor(tgt.Port)
		if p == ProtoAny && len(r.Methods) == 0 && len(r.PathPrefixes) == 0 {
			return ProtoAny, nil
		}
		if p == ProtoAny { // a rule with methods or paths is about HTTP
			p = ProtoHTTP
		}
		if !slices.Contains(protos, p) {
			protos = append(protos, p)
		}
	}
	if kind == api.EgressHTTP {
		// A plain request in absolute form is HTTP, whatever else the rules allow.
		if slices.Contains(protos, ProtoHTTP) {
			return ProtoHTTP, nil
		}
		return "", restrict("a plain HTTP request was made for a destination that the rules allow only as %s", strings.Join(protos, " or "))
	}
	switch len(protos) {
	case 0:
		return ProtoAny, nil
	case 1:
		return protos[0], nil
	}
	_ = st.SetReadDeadline(time.Now().Add(peekTimeout))
	b, err := br.Peek(5)
	_ = st.SetReadDeadline(time.Time{})
	if err != nil && len(b) == 0 {
		if slices.Contains(protos, ProtoSSH) {
			return ProtoSSH, nil
		}
		return "", restrict("the guest sent nothing to tell the protocol by")
	}
	switch {
	case len(b) > 0 && b[0] == tlsRecordHandshake && slices.Contains(protos, ProtoTLS):
		return ProtoTLS, nil
	case LooksLikeHTTP(b) && slices.Contains(protos, ProtoHTTP):
		return ProtoHTTP, nil
	}
	return "", restrict("the first bytes are neither of what the rules expect (%s)", strings.Join(protos, ", "))
}

// checkHello applies R2: the server name in the hello must be one the person allowed, when the rule is about names; a hello
// that hides the name (ECH) is refused unless a rule allows it.
func checkHello(h ClientHello, tgt dest.Target, rules []Rule) error {
	var why string
	for _, r := range rules {
		if h.ECH && r.ECH != "allow" {
			why = "the hello hides the server name (Encrypted Client Hello); a rule needs `ech: allow` to let it through"
			continue
		}
		if h.ECH {
			return nil // allowed to hide the name: nothing to compare
		}
		if !r.pat.IsName() {
			return nil // allowed by address: the name is not what was approved
		}
		if h.SNI == "" {
			why = "the TLS hello has no server name, and the rule allows names"
			continue
		}
		if r.pat.MatchName(h.SNI) {
			return nil
		}
		why = fmt.Sprintf("the TLS hello asks for %s, which the rule (%s) does not allow", h.SNI, r.Host)
	}
	if why == "" {
		why = "no rule allows this hello"
	}
	return restrict("%s", why)
}

// relayHTTP carries plain HTTP the way R2 and R5 need: it reads one request, judges it, sends it on in origin form with
// "Connection: close", and carries the answer back. What the guest sends after that request is not sent on, so a second request
// can't carry another Host or path past the check. A request that switches protocols (a WebSocket) is carried on afterwards.
func relayHTTP(st guestConn, br *bufio.Reader, conn net.Conn, tgt dest.Target, rules []Rule, cnt *counters, ins *inspectEnv) error {
	_ = st.SetReadDeadline(time.Now().Add(peekTimeout))
	req, rbr, err := ReadRequestHead(br)
	_ = st.SetReadDeadline(time.Time{})
	if err != nil {
		return restrict("the rule expects plain HTTP on port %d: %v", tgt.Port, err)
	}
	if !strings.HasPrefix(req.RequestURI, "/") {
		return restrict("the request is not in the form the proxy gives (a path), but %q", clipText(req.RequestURI, 60))
	}
	host := RequestHost(req)
	allowed, why := judgeRequest(req, host, rules)
	ok := len(allowed) > 0
	if !ok {
		if why == "" {
			why = "no rule allows this request"
		}
		// The program is speaking HTTP, so it is told in HTTP: the answer it would have had from the server.
		body := "wei egress: " + cleanLog(why, 400) + "\n"
		_, _ = fmt.Fprintf(st, "HTTP/1.1 403 Forbidden\r\nX-Wei-Egress: %s\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
			api.EgressCodeDenied, len(body), body)
		finish(st, rbr)
		return restrict("%s", why)
	}
	// R7: a header the host adds goes only where the name is the connection's: the rule says a name, and the request is for it.
	var secrets *Secrets
	if ins != nil {
		secrets = ins.secrets
	}
	for _, r := range allowed {
		if len(r.Credentials) > 0 && !tgt.IsAddr() && host != tgt.Name {
			why := fmt.Sprintf("the request is for %q on a connection made for %s: the host adds a rule's headers only when they are the same", clipText(host, 80), tgt.Name)
			deny(st, http.StatusForbidden, why)
			finish(st, rbr)
			return restrict("%s", why)
		}
	}
	if missing := applyCredentials(req, allowed, secrets); missing != "" {
		deny(st, http.StatusForbidden, "a credential of the rule is not available: the header "+clipText(missing, 60)+" has no value (set it again)")
		finish(st, rbr)
		return restrict("a rule adds the header %s and has no value for it", clipText(missing, 60))
	}
	dropProxyHeaders(req.Header)
	upgrade := hasToken(req.Header, "Connection", "upgrade") && req.Header.Get("Upgrade") != ""
	req.Close = !upgrade
	if _, has := req.Header["User-Agent"]; !has {
		req.Header["User-Agent"] = []string{""}
	}
	// The request is written in origin form (Write uses the path of URL for a request that has no scheme and host).
	req.URL.Scheme, req.URL.Host = "", ""
	req.RequestURI = ""
	if err := req.Write(cnt.toServer(conn)); err != nil {
		return err
	}
	if upgrade {
		bridge(st, rbr, conn, conn, cnt)
		return nil
	}
	// The answer, until the server closes.
	_, _ = io.Copy(cnt.toGuest(st), conn)
	finish(st, rbr)
	return nil
}

// finish ends a stream whose answer was written in full, without losing it: a Close of a stream whose peer has not finished
// sends a reset, which drops what the peer has not read yet. So the host finishes its side, and waits (for a while, and for a
// bounded amount) until the peer has finished its own.
func finish(st guestConn, rest io.Reader) {
	if st.CloseWrite() != nil {
		return
	}
	_ = st.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.Copy(io.Discard, io.LimitReader(rest, 1<<20))
}

func clipText(s string, n int) string {
	s = cleanLog(s, n)
	return s
}

// bridge copies both ways between the guest's stream (st, with what was read ahead in stBuf) and the server's connection (c;
// cBuf is what is read from it), passing the end of each direction on, until both are done. It closes both.
func bridge(st guestConn, stBuf io.Reader, c net.Conn, cBuf io.Reader, cnt *counters) {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { // server -> guest
		defer wg.Done()
		_, err := io.Copy(cnt.toGuest(st), cBuf)
		if err != nil {
			_ = st.Close()
			return
		}
		_ = st.CloseWrite()
	}()
	go func() { // guest -> server
		defer wg.Done()
		_, err := io.Copy(cnt.toServer(c), stBuf)
		if err != nil {
			_ = c.Close()
			return
		}
		if cw, ok := c.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		} else {
			_ = c.Close()
		}
	}()
	wg.Wait()
	_ = st.Close()
	_ = c.Close()
}

var (
	_ = errors.New
	_ http.Header
)
