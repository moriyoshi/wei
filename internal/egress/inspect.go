package egress

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/certauth"
	"github.com/moriyoshi/wei/internal/egress/dest"
)

// HTTPS inspection (R6) and the headers the host adds (R7): for a connection that a rule with `inspect: true` covers, the host ends
// the machine's TLS connection itself, with a certificate that the environment's CA made for the name the machine asked for,
// reads the HTTP/1.1 requests, judges each one by the rules' methods and paths, and sends it to the real server over a TLS
// connection of its own, which it verifies against the host's roots. Each request is read, judged and written again by the host
// (a parsed request, not the machine's bytes), so what the host judged is what the server reads, and nothing can be hidden in how
// the request was framed.
//
// What is offered: ALPN http/1.1 only, on both sides (HTTP/2 is not done: a client that needs it fails its handshake, and the
// audit log says so). After a response with status 101 (a WebSocket) the bytes are carried on without being read: what was judged
// is the request that asked for the upgrade.

const (
	handshakeTimeout = 15 * time.Second
	firstReqTimeout  = 30 * time.Second
	idleTimeout      = 5 * time.Minute
	headTimeout      = 30 * time.Second
	maxRespHead      = 64 << 10
)

// inspectEnv is what the inspection of one machine's connections needs of the service.
type inspectEnv struct {
	// leaf returns the certificate to show for a name: the environment's certificate manager made it (leafcache.go).
	leaf func(ctx context.Context, name string) (*tls.Certificate, error)
	// secrets holds the values of the headers a rule adds.
	secrets *Secrets
	// roots are what the real server is verified against; nil means the host's own roots.
	roots *x509.CertPool
	// verifier adds what the environment trusts of its upstreams (anchors and pins); nil: nothing more than roots.
	verifier func(ctx context.Context) (*certauth.Verifier, error)
	// upstreamFailed is told when the verification of a server failed (for the card that asks a person to trust it).
	upstreamFailed func(host string, port int, err error)
	// clientCert returns the client certificate of the environment by name (clientcerts.go); clientCertUsed is told when one was presented to a server.
	clientCert     func(name string) (*tls.Certificate, bool)
	clientCertUsed func(name, host string, port int)
}

// anyInspect says whether one of the rules inspects.
func anyInspect(rules []Rule) bool {
	for i := range rules {
		if rules[i].Inspect {
			return true
		}
	}
	return false
}

// replayConn is the machine's connection with the bytes that were read ahead (the hello) put back in front of it.
type replayConn struct {
	net.Conn
	r io.Reader
}

func (c *replayConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// headLimit bounds how much a head may take: a request line and its headers, or a response's.
type headLimit struct {
	r io.Reader
	n int64
}

func (l *headLimit) Read(p []byte) (int, error) {
	if l.n <= 0 {
		return 0, errors.New("the head is longer than allowed")
	}
	if int64(len(p)) > l.n {
		p = p[:l.n]
	}
	n, err := l.r.Read(p)
	l.n -= int64(n)
	return n, err
}

const noLimit = int64(1) << 62

// inspectedName is the name the connection is for: the one the certificate is made for, and the one the real server must prove it
// is. A connection for a name must ask for that name (the name's rule is what allowed it); a connection to an address asks
// for whatever name its hello carries, which the rules' patterns have judged (checkHello), and with no name the address is it.
func inspectedName(h ClientHello, tgt dest.Target) (string, error) {
	sni := strings.TrimSuffix(strings.ToLower(h.SNI), ".")
	if !tgt.IsAddr() {
		if sni != "" && sni != strings.ToLower(tgt.Name) {
			return "", restrict("the hello asks for %s but the connection was made for %s", clipText(h.SNI, 80), tgt.Name)
		}
		return strings.ToLower(tgt.Name), nil
	}
	if sni != "" {
		return sni, nil
	}
	return tgt.Addr.Unmap().String(), nil
}

// inspectTLS carries a TLS connection of a rule that inspects.
func inspectTLS(st guestConn, br *bufio.Reader, up net.Conn, tgt dest.Target, rules []Rule, cnt *counters, ins *inspectEnv) error {
	nc, ok := st.(net.Conn)
	if !ok || ins == nil || ins.leaf == nil {
		return restrict("a rule inspects HTTPS here, and this connection can't be inspected")
	}
	_ = st.SetReadDeadline(time.Now().Add(peekTimeout))
	h, raw, err := ReadClientHello(br)
	_ = st.SetReadDeadline(time.Time{})
	if err != nil {
		return restrict("the rule expects TLS on port %d: %v", tgt.Port, err)
	}
	if err := checkHello(h, tgt, rules); err != nil {
		return err
	}
	name, err := inspectedName(h, tgt)
	if err != nil {
		return err
	}
	lctx, lcancel := context.WithTimeout(context.Background(), leafAskTimeout+time.Second)
	leaf, err := ins.leaf(lctx, name)
	lcancel()
	if err != nil {
		return restrict("a certificate for %s could not be made by the environment's certificate manager: %v", clipText(name, 80), clipText(err.Error(), 160))
	}
	cfg := &tls.Config{
		MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}, SessionTicketsDisabled: true,
		// Whatever the hello says, the certificate is for the name that was judged.
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return leaf, nil },
	}
	tc := tls.Server(&replayConn{Conn: nc, r: io.MultiReader(bytes.NewReader(raw), br)}, cfg)
	timer := time.AfterFunc(handshakeTimeout, func() { _ = nc.Close() })
	err = tc.Handshake()
	timer.Stop()
	if err != nil {
		return restrict("%s", handshakeProblem(name, err))
	}
	if p := tc.ConnectionState().NegotiatedProtocol; p != "" && p != "http/1.1" {
		return restrict("the machine chose %s", clipText(p, 20))
	}
	err = serveInspected(tc, up, name, tgt.Port, rules, cnt, ins)
	// A reply that ends the connection must not be lost to the reset that a close sends: finish the TLS session, then the stream.
	_ = tc.CloseWrite()
	finish(st, br)
	return err
}

// handshakeProblem says in words why the machine's handshake with the host's certificate failed.
func handshakeProblem(name string, err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "unsupported application protocols"):
		return fmt.Sprintf("the machine's program asked for %s with an application protocol the host does not offer (only HTTP/1.1 is inspected; HTTP/2 only clients fail here)", clipText(name, 80))
	case strings.Contains(msg, "unknown certificate") || strings.Contains(msg, "bad certificate") || strings.Contains(msg, "certificate") && strings.Contains(msg, "remote error"):
		return fmt.Sprintf("the machine's program did not accept the host's certificate for %s: the environment's CA is not in its trust store (a program with a trust store of its own, or a pinned certificate, never will; see `egress ca`): %v", clipText(name, 80), clipText(msg, 120))
	}
	return fmt.Sprintf("the TLS handshake with the machine failed for %s: %v", clipText(name, 80), clipText(msg, 160))
}

// judgeRequest says which of the rules let a request through, and why not when none does.
func judgeRequest(req *http.Request, host string, rules []Rule) (ok []Rule, why string) {
	for _, r := range rules {
		if r.pat.IsName() && (host == "" || !r.pat.MatchName(host)) {
			why = fmt.Sprintf("the request is for the host %q, which the rule (%s) does not allow", clipText(host, 80), r.Host)
			continue
		}
		if len(r.Methods) > 0 && !slices.Contains(r.Methods, req.Method) {
			why = fmt.Sprintf("the method %s is not one the rule (%s) allows", clipText(req.Method, 20), r.Host)
			continue
		}
		if len(r.PathPrefixes) > 0 && !PathAllowed(req.RequestURI, r.PathPrefixes) {
			why = fmt.Sprintf("the path %q is not under a prefix the rule (%s) allows", clipText(req.RequestURI, 80), r.Host)
			continue
		}
		if len(r.Queries) > 0 && !QueryAllowed(req.RequestURI, r.Queries) {
			why = fmt.Sprintf("the query of %q is not one the rule (%s) allows", clipText(req.RequestURI, 80), r.Host)
			continue
		}
		ok = append(ok, r)
	}
	if len(ok) == 0 && why == "" {
		why = "no rule allows this request"
	}
	return ok, why
}

// applyCredentials adds the headers of the rules that let a request through (R7): first the headers of the machine's own that have
// the same name are taken off (and the spellings that a CGI-style server folds into it: `X_Api_Key` is `X-Api-Key` there), then
// the values of the first rule that has each header are put. It returns the header of a credential whose value is missing (the
// request must not go without it), or "". A header that a rule adds is not taken off a request that no rule adds it to: that is
// the machine's own, for a server that is not the rule's.
func applyCredentials(req *http.Request, ok []Rule, secrets *Secrets) (missing string) {
	type cred struct{ header, value string }
	var add []cred
	seen := map[string]bool{}
	for _, r := range ok {
		for _, h := range r.Credentials {
			l := lower(h)
			if seen[l] {
				continue
			}
			seen[l] = true
			v, has := "", false
			if secrets != nil {
				v, has = secrets.Lookup(r.ID, h)
			}
			if !has {
				return h
			}
			add = append(add, cred{h, v})
		}
	}
	for _, c := range add {
		want := lower(c.header)
		for k := range req.Header {
			if lower(strings.ReplaceAll(k, "_", "-")) == want {
				delete(req.Header, k)
			}
		}
	}
	for _, c := range add {
		req.Header.Set(c.header, c.value)
	}
	return ""
}

// deny answers a request that no rule allows, in HTTP, as the plain-HTTP restriction does.
func deny(w io.Writer, status int, why string) { denyCode(w, status, api.EgressCodeDenied, why) }

// denyCode is deny with the code of the X-Wei-Egress header.
func denyCode(w io.Writer, status int, code, why string) {
	body := "wei egress: " + cleanLog(why, 400) + "\n"
	_, _ = fmt.Fprintf(w, "HTTP/1.1 %d %s\r\nX-Wei-Egress: %s\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		status, http.StatusText(status), code, len(body), body)
}

func hasToken(h http.Header, key, token string) bool {
	for _, v := range h.Values(key) {
		for _, t := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(t), token) {
				return true
			}
		}
	}
	return false
}

// dropProxyHeaders takes off what a request carries for a proxy of its own: the machine's program may be set up for one.
func dropProxyHeaders(h http.Header) {
	for k := range h {
		if strings.HasPrefix(strings.ToLower(k), "proxy-") {
			delete(h, k)
		}
	}
}

// serveInspected reads the requests of an ended TLS connection one after the other and carries each one the rules allow.
func serveInspected(tc *tls.Conn, up net.Conn, name string, port int, rules []Rule, cnt *counters, ins *inspectEnv) error {
	lim := &headLimit{r: tc, n: maxHTTPHead}
	tbr := bufio.NewReaderSize(lim, 8192)
	var ut *tls.Conn
	var ubr *bufio.Reader
	var ulim *headLimit
	var uauth *clientAuth // what the connection to the server did about a client certificate
	utCert := ""          // the client certificate the connection to the server was made with ("": none)
	toGuest := cnt.toGuest(tc)
	for first := true; ; first = false {
		wait := idleTimeout
		if first {
			wait = firstReqTimeout
		}
		_ = tc.SetReadDeadline(time.Now().Add(wait))
		lim.n = maxHTTPHead
		if _, err := tbr.Peek(1); err != nil {
			return nil // the machine is done (or went quiet): the connection ends
		}
		_ = tc.SetReadDeadline(time.Now().Add(headTimeout))
		req, err := http.ReadRequest(tbr)
		_ = tc.SetReadDeadline(time.Time{})
		lim.n = noLimit
		if err != nil {
			deny(tc, http.StatusBadRequest, "the request could not be read: "+briefHTTP(err))
			return restrict("an HTTP request could not be read from the machine: %s", briefHTTP(err))
		}
		if !strings.HasPrefix(req.RequestURI, "/") {
			deny(tc, http.StatusBadRequest, "only requests with a path are carried")
			return restrict("a request is not in the form with a path (%q)", clipText(req.RequestURI, 60))
		}
		host := RequestHost(req)
		if host != name {
			deny(tc, http.StatusMisdirectedRequest, fmt.Sprintf("this connection is for %s, and the request is for %s", name, clipText(host, 80)))
			return restrict("a request on the connection for %s is for the host %q", clipText(name, 80), clipText(host, 80))
		}
		ok, why := judgeRequest(req, host, rules)
		if len(ok) == 0 {
			deny(tc, http.StatusForbidden, why)
			return restrict("%s", why)
		}
		if missing := applyCredentials(req, ok, ins.secrets); missing != "" {
			deny(tc, http.StatusForbidden, "a credential of the rule is not available: the header "+clipText(missing, 60)+" has no value (set it again)")
			return restrict("a rule adds the header %s and has no value for it", clipText(missing, 60))
		}
		dropProxyHeaders(req.Header)
		// The client certificate is the one that the rule which let this request through names (the first that names one). A name that is not
		// imported refuses the request before anything is sent; the key never leaves ins.clientCert's caller.
		certName, cert := clientCertName(ok), (*tls.Certificate)(nil)
		if certName != "" {
			var found bool
			if ins.clientCert != nil {
				cert, found = ins.clientCert(certName)
			}
			if !found {
				denyCode(tc, http.StatusServiceUnavailable, api.EgressCodeClientCert, "the rule for "+clipText(name, 80)+" presents the client certificate "+clipText(certName, 63)+", which is not imported: nothing was sent to the server (a person imports it with `wei certs client import`)")
				return restrict("the rule presents the client certificate %s, which is not imported", clipText(certName, 63))
			}
		}
		if ut != nil && certName != utCert {
			// The connection to the server was made, and authenticated, with another identity than this request's rule names: it is not reused.
			deny(tc, http.StatusMisdirectedRequest, "this connection to "+clipText(name, 80)+" was made with another client certificate than the rule that allows this request names: send it on a new connection")
			return restrict("a request on the connection for %s needs another client certificate than the one the server connection was made with", clipText(name, 80))
		}
		if ut == nil {
			ucfg, uauth0, uerr := ins.upstreamConfig(name, port, certName, cert)
			uauth = uauth0
			if uerr != nil {
				deny502Text(tc, "the host could not read what the environment trusts of servers, so nothing was sent to "+clipText(name, 80)+": "+clipText(uerr.Error(), 160))
				return restrict("the environment's trust of servers could not be read: %s", clipText(uerr.Error(), 160))
			}
			ut = tls.Client(up, ucfg)
			ctx, cancel := context.WithTimeout(context.Background(), handshakeTimeout)
			err := ut.HandshakeContext(ctx)
			cancel()
			if err != nil {
				if ins.upstreamFailed != nil {
					ins.upstreamFailed(name, port, err)
				}
				if why := uauth.problem(name, err); why != "" {
					deny502Text(tc, why)
					return restrict("%s", why)
				}
				deny502(tc, name, err)
				return restrict("the host could not verify the server of %s: %s", clipText(name, 80), clipText(err.Error(), 200))
			}
			utCert = certName
			ulim = &headLimit{r: ut, n: noLimit}
			ubr = bufio.NewReaderSize(ulim, 8192)
		}
		if strings.EqualFold(req.Header.Get("Expect"), "100-continue") {
			// The server has not seen the request yet: the host says "go on" for it, and the body is carried as it comes.
			req.Header.Del("Expect")
			if _, err := io.WriteString(tc, "HTTP/1.1 100 Continue\r\n\r\n"); err != nil {
				return err
			}
		}
		upgrade := hasToken(req.Header, "Connection", "upgrade") && req.Header.Get("Upgrade") != ""
		if _, has := req.Header["User-Agent"]; !has {
			req.Header["User-Agent"] = []string{""}
		}
		req.URL.Scheme, req.URL.Host = "", ""
		if err := req.Write(cnt.toServer(ut)); err != nil {
			return err
		}
		ulim.n = maxRespHead
		resp, err := http.ReadResponse(ubr, req)
		for err == nil && resp.StatusCode >= 100 && resp.StatusCode < 200 && resp.StatusCode != http.StatusSwitchingProtocols {
			if err = resp.Write(toGuest); err != nil {
				return err
			}
			ulim.n = maxRespHead
			resp, err = http.ReadResponse(ubr, req)
		}
		ulim.n = noLimit
		if err != nil {
			if why := uauth.problem(name, err); why != "" {
				// TLS 1.3: a server that refuses the certificate says so after the handshake, as the answer to the first request.
				deny502Text(tc, why)
				return restrict("%s", why)
			}
			deny502Text(tc, "the server's answer could not be read: "+briefHTTP(err))
			return restrict("the answer of the server of %s could not be read: %s", clipText(name, 80), briefHTTP(err))
		}
		werr := resp.Write(toGuest)
		_ = resp.Body.Close()
		if werr != nil {
			return werr
		}
		if resp.StatusCode == http.StatusSwitchingProtocols && upgrade {
			bridge(tc, tbr, ut, ubr, cnt)
			return nil
		}
		if req.Close || resp.Close {
			return nil
		}
	}
}

// upstreamConfig is the TLS configuration for the real server of name: the host's roots (or the seam's) with the authorities the environment
// trusts for that name added, and the pins of the name (the verified chain must hold one of the pinned keys).
//
// The client certificate is presented only here: GetClientCertificate runs when the server asks for one, and hands over cert (the one the rule
// that let the request through names) or nothing. The list of authorities that the server accepts is not consulted: many servers send an empty
// one, and a certificate that the server does not accept is refused by the server, which the answer then says. With no cert nothing is
// presented, whoever asks; clientAuth remembers that the server asked, to say so when it then refuses the connection.
func (ins *inspectEnv) upstreamConfig(name string, port int, certName string, cert *tls.Certificate) (*tls.Config, *clientAuth, error) {
	cfg := &tls.Config{ServerName: name, RootCAs: ins.roots, NextProtos: []string{"http/1.1"}, MinVersion: tls.VersionTLS12}
	ca := &clientAuth{name: certName}
	cfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
		ca.asked.Store(true)
		if cert == nil {
			return &tls.Certificate{}, nil
		}
		ca.presented.Store(true)
		if ins.clientCertUsed != nil {
			ins.clientCertUsed(certName, name, port)
		}
		return cert, nil
	}
	if ins.verifier == nil {
		return cfg, ca, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), leafAskTimeout)
	defer cancel()
	v, err := ins.verifier(ctx)
	if err != nil {
		return nil, nil, err
	}
	roots, err := v.Roots(name, ins.roots)
	if err != nil {
		return nil, nil, err
	}
	cfg.RootCAs = roots
	if v.HasPins(name) {
		cfg.VerifyPeerCertificate = func(_ [][]byte, chains [][]*x509.Certificate) error { return v.CheckPins(name, chains) }
	}
	return cfg, ca, nil
}

// clientAuth records what the handshake with a server did about a client certificate.
type clientAuth struct {
	name      string
	asked     atomic.Bool // the server sent a CertificateRequest
	presented atomic.Bool // a certificate was handed to it
}

// problem says in words why a failure was about the client certificate, or "" when it was not: the server refused the certificate that was
// presented, or asked for one when none was named. Nothing of the certificate but its name is in the words.
func (ca *clientAuth) problem(host string, err error) string {
	if ca == nil || !strings.Contains(err.Error(), "remote error: tls:") {
		return ""
	}
	alert := clipText(strings.TrimPrefix(err.Error()[strings.Index(err.Error(), "remote error: tls:"):], "remote error: tls: "), 60)
	switch {
	case ca.presented.Load():
		return fmt.Sprintf("the server of %s did not accept the client certificate %s (%s): nothing more was sent to it", clipText(host, 80), clipText(ca.name, 63), alert)
	case ca.asked.Load():
		return fmt.Sprintf("the server of %s asked for a client certificate (%s), and the rule that allows this request names none: set client_cert on the rule", clipText(host, 80), alert)
	}
	return ""
}

func deny502(w io.Writer, name string, err error) {
	deny502Text(w, fmt.Sprintf("the host could not verify the server of %s (%s), so nothing was sent to it", clipText(name, 80), clipText(err.Error(), 200)))
}

func deny502Text(w io.Writer, why string) {
	body := "wei egress: " + cleanLog(why, 400) + "\n"
	_, _ = fmt.Fprintf(w, "HTTP/1.1 502 Bad Gateway\r\nX-Wei-Egress: %s\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		api.EgressCodeUnreachable, len(body), body)
}
