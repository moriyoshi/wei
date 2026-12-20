package e2e

import (
	"bufio"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/cgi"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The origins of the egress scenarios: servers that stand for the internet. Each one listens on the loopback of the machine the
// daemon runs on, and the daemon of the end-to-end build (the egress seam, internal/egress/seam_on.go) maps a public-looking
// address to it, after its own refusal check. Nothing here is reachable from a machine except through the daemon's proxy, and
// nothing of the real internet is ever contacted.

// originRequest is what an origin saw.
type originRequest struct {
	Kind   string `json:"kind"`
	Host   string `json:"host,omitempty"`
	Method string `json:"method,omitempty"`
	Path   string `json:"path,omitempty"`
	SNI    string `json:"sni,omitempty"`
	Bytes  int64  `json:"bytes,omitempty"`
	// Auth is what the Authorization headers of the request said (joined with " | "), and Headers every other header of the
	// request that a scenario may want to see (the https kind only: what reached the server after the host's inspection).
	Auth    string            `json:"auth,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	// Client is the common name of the client certificate that the request's connection presented (the https kind with client_auth).
	Client string `json:"client,omitempty"`
}

type origin struct {
	id    int
	name  string // the DNS name, "" for none
	addr  string // the public-looking address the daemon maps
	port  int    // the port of that address
	kind  string
	ln    net.Listener
	cert  *tls.Certificate
	extra string
	// untrusted: the daemon's seam does not list the certificate of an https origin as a root, so the host can't verify the server.
	untrusted bool
	// clientAuth is "" (the server asks for nothing), "request" (it asks, and goes on without a certificate) or "require" (https only). clientCA
	// issues the client certificates it accepts; rogueCA issues ones that it does not know.
	clientAuth        string
	clientCA, rogueCA *originCA

	// A git origin: the repository's folder, a work tree to make commits in, and the backend that serves it (origin_git.go).
	gitRoot, gitWork string
	cgi              *cgi.Handler

	mu    sync.Mutex
	reqs  []originRequest
	files map[string]originFile
}

// originFile is what an origin answers for one path that a scenario made (origin_file): bytes, or a redirect.
type originFile struct {
	status   int
	body     []byte
	location string
}

func (o *origin) setFile(path string, f originFile) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.files == nil {
		o.files = map[string]originFile{}
	}
	o.files[path] = f
}

func (o *origin) file(path string) (originFile, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	f, ok := o.files[path]
	return f, ok
}

func (o *origin) note(r originRequest) {
	o.mu.Lock()
	o.reqs = append(o.reqs, r)
	o.mu.Unlock()
}

func (o *origin) requests() []originRequest {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]originRequest{}, o.reqs...)
}

func selfSigned(names []string) (*tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "wei e2e origin"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), DNSNames: names,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}

// startOrigin listens and serves one kind: http, https, tls, ssh.
func startOrigin(o *origin) error {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	o.ln = ln
	switch o.kind {
	case "http":
		srv := &http.Server{Handler: http.HandlerFunc(o.serveHTTP), ReadHeaderTimeout: 20 * time.Second}
		go func() { _ = srv.Serve(ln) }()
	case "https", "git":
		// HTTP/1.1 over TLS, with a certificate that the daemon's seam trusts (the origins file lists it: originTable): what the
		// host verifies when it inspects.
		cfg := &tls.Config{Certificates: []tls.Certificate{*o.cert}, NextProtos: []string{"http/1.1"}}
		switch o.clientAuth {
		case "request":
			cfg.ClientAuth, cfg.ClientCAs = tls.VerifyClientCertIfGiven, o.clientCA.pool
		case "require":
			cfg.ClientAuth, cfg.ClientCAs = tls.RequireAndVerifyClientCert, o.clientCA.pool
		}
		// A client that walks away from the handshake (the scenarios do, on purpose) is not worth a line of the runner's log.
		handler := http.HandlerFunc(o.serveHTTP)
		if o.kind == "git" {
			if err := o.initGit(); err != nil {
				ln.Close()
				return err
			}
			handler = o.serveGit
		}
		srv := &http.Server{Handler: handler, ReadHeaderTimeout: 20 * time.Second, ErrorLog: log.New(io.Discard, "", 0)}
		go func() { _ = srv.Serve(tls.NewListener(ln, cfg)) }()
	case "tls":
		go o.acceptLoop(o.serveTLS)
	case "ssh":
		go o.acceptLoop(o.serveSSH)
	case "forward":
		// Passes the bytes to a real server (extra is host:port). It is how a scenario lets a build reach what a recipe lists, such as
		// the package mirror of a distribution, and nothing else, through the daemon's seam: the seam reaches only this listener.
		if _, _, err := net.SplitHostPort(o.extra); err != nil {
			ln.Close()
			return fmt.Errorf("kind forward needs extra=\"host:port\", the server to pass the bytes to: %v", err)
		}
		go o.acceptLoopOpen(o.serveForward)
	default:
		ln.Close()
		return fmt.Errorf("kind %q is not http, https, git, tls, ssh or forward", o.kind)
	}
	return nil
}

func (o *origin) acceptLoop(serve func(net.Conn)) {
	for {
		c, err := o.ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			_ = c.SetDeadline(time.Now().Add(60 * time.Second))
			serve(c)
		}()
	}
}

// acceptLoopOpen is acceptLoop without the deadline: a download may take as long as it takes.
func (o *origin) acceptLoopOpen(serve func(net.Conn)) {
	for {
		c, err := o.ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			serve(c)
		}()
	}
}

func (o *origin) serveForward(c net.Conn) {
	up, err := net.DialTimeout("tcp", o.extra, 30*time.Second)
	if err != nil {
		o.note(originRequest{Kind: "forward", Host: o.extra, Path: "dial failed: " + err.Error()})
		return
	}
	defer up.Close()
	o.note(originRequest{Kind: "forward", Host: o.extra})
	done := make(chan struct{}, 2)
	pipe := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		if tc, ok := dst.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
		done <- struct{}{}
	}
	go pipe(up, c)
	go pipe(c, up)
	<-done
	<-done
}

// seen is what an HTTP request showed. The https kind says its headers too (the host adds some and takes the machine's off).
func (o *origin) seen(r *http.Request, n int64) originRequest {
	q := originRequest{Kind: o.kind, Host: r.Host, Method: r.Method, Path: r.URL.RequestURI(), Bytes: n, Auth: strings.Join(r.Header.Values("Authorization"), " | ")}
	if r.TLS != nil && len(r.TLS.PeerCertificates) > 0 {
		q.Client = r.TLS.PeerCertificates[0].Subject.CommonName
	}
	if o.kind == "https" || o.kind == "git" || r.Header.Get("X-Wei-Record") != "" {
		q.Headers = map[string]string{}
		for k, v := range r.Header {
			q.Headers[strings.ToLower(k)] = strings.Join(v, " | ")
		}
	}
	return q
}

func (o *origin) serveHTTP(w http.ResponseWriter, r *http.Request) {
	n := int64(0)
	if f, ok := o.file(r.URL.Path); ok {
		o.note(o.seen(r, int64(len(f.body))))
		if f.location != "" {
			w.Header().Set("Location", f.location)
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.Itoa(len(f.body)))
		w.WriteHeader(f.status)
		_, _ = w.Write(f.body)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/bulk/") {
		size, _ := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/bulk/"), 10, 64)
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		buf := make([]byte, 32<<10)
		for i := range buf {
			buf[i] = byte('a' + i%26)
		}
		for left := size; left > 0; {
			k := int64(len(buf))
			if left < k {
				k = left
			}
			if _, err := w.Write(buf[:k]); err != nil {
				break
			}
			left -= k
			n += k
		}
		o.note(o.seen(r, n))
		return
	}
	if strings.HasPrefix(r.URL.Path, "/slow/") {
		secs, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/slow/"))
		o.note(o.seen(r, 0))
		select {
		case <-time.After(time.Duration(secs) * time.Second):
		case <-r.Context().Done():
		}
		fmt.Fprintf(w, "slow %d", secs)
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	o.note(o.seen(r, int64(len(body))))
	if r.URL.Path == "/echo" {
		_, _ = w.Write(body)
		return
	}
	fmt.Fprintf(w, "origin %s %s %s%s", r.Host, r.Method, r.URL.RequestURI(), o.extra)
}

func (o *origin) serveTLS(c net.Conn) {
	var sni string
	cfg := &tls.Config{Certificates: []tls.Certificate{*o.cert}, GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
		sni = h.ServerName
		return nil, nil
	}}
	tc := tls.Server(c, cfg)
	if err := tc.Handshake(); err != nil {
		return
	}
	o.note(originRequest{Kind: "tls", SNI: sni})
	br := bufio.NewReader(tc)
	_ = tc.SetReadDeadline(time.Now().Add(2 * time.Second))
	line, _ := br.ReadString('\n')
	fmt.Fprintf(tc, "hello from %s %s\n", sni, strings.TrimSpace(line))
	_ = tc.CloseWrite()
}

func (o *origin) serveSSH(c net.Conn) {
	_, _ = io.WriteString(c, "SSH-2.0-e2e-origin\r\n")
	o.note(originRequest{Kind: "ssh"})
	_ = c.SetReadDeadline(time.Now().Add(time.Second))
	_, _ = io.Copy(io.Discard, io.LimitReader(c, 1<<16))
}

// originTable renders the mapping the daemon's seam reads: names to addresses, and each address and port to its listener.
func originTable(os []*origin) string {
	var lines []string
	for _, o := range os {
		if o.name != "" {
			lines = append(lines, o.name+"="+o.addr)
		}
		if (o.kind == "https" || o.kind == "git") && o.cert != nil && !o.untrusted {
			// The roots the host verifies the servers it inspects against (a self-signed certificate is its own root).
			lines = append(lines, "@root="+base64.StdEncoding.EncodeToString(o.cert.Certificate[0]))
		}
		lines = append(lines, net.JoinHostPort(o.addr, strconv.Itoa(o.port))+"="+o.ln.Addr().String())
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n") + "\n"
}

// originCA is an authority that issues the client certificates of an origin that asks for them.
type originCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pool *x509.CertPool
}

func newOriginCA(name string) (*originCA, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: name}, IsCA: true, BasicConstraintsValid: true,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(48 * time.Hour), KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &originCA{cert: cert, key: key, pool: pool}, nil
}

// issue makes a client certificate (clientAuth) valid for days (a negative number: it ended yesterday) and returns it and its PKCS#8 key, both PEM.
// kind is the key's: ecdsa, rsa (2048) or ed25519.
func (ca *originCA) issue(name string, days int, kind string) (certPEM, keyPEM string, err error) {
	var key crypto.Signer
	switch kind {
	case "", "ecdsa":
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case "rsa":
		key, err = rsa.GenerateKey(rand.Reader, 2048)
	case "ed25519":
		_, key, err = ed25519.GenerateKey(rand.Reader)
	default:
		err = fmt.Errorf("key %q is not ecdsa, rsa or ed25519", kind)
	}
	if err != nil {
		return "", "", err
	}
	nb, na := time.Now().Add(-time.Hour), time.Now().Add(time.Duration(days)*24*time.Hour)
	if days < 0 {
		nb = na.Add(-24 * time.Hour)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: name, Organization: []string{"wei e2e"}}, NotBefore: nb, NotAfter: na,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, key.Public(), ca.key)
	if err != nil {
		return "", "", err
	}
	kder, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kder})), nil
}
