package gossip

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
)

// The plugin's certificate (.agents/docs/design/gossip.md, "Transport"). The plugin makes its own key, in its volume (0600), and a certificate request
// for `gossip.<zone>`; the daemon forwards the request to the environment's `certs` plugin through the callback `certs.issue-service`, which signs it
// for that one name under the internal issuer. A new key is made for each certificate. The plugin renews at two thirds of the certificate's life, keeps
// serving the one it has when it can't (and says so in its health), and asks again every few seconds while it has none.

const (
	// renewNum / renewDen: the certificate is renewed when this part of its life has gone (the same as a machine's agent does).
	renewNum, renewDen = 2, 3
	// leafTick is how often the manager looks at the certificate; retryEvery how long it waits after a failure once it has one, retryFirst while it has none.
	leafTick   = 30 * time.Second
	retryEvery = 5 * time.Minute
	retryFirst = 5 * time.Second
)

// Issuer asks for a certificate for a request: the callback to the daemon, or a test's.
type Issuer func(ctx context.Context, csrPEM string) (api.CertIssueResult, error)

// Leaf keeps the certificate.
type Leaf struct {
	dir   string
	name  string
	issue Issuer
	now   func() time.Time
	// Tick and Retry (zero: the defaults) are for tests.
	Tick, RetryFirst, Retry time.Duration

	mu        sync.Mutex
	cur       *tls.Certificate
	leaf      *x509.Certificate
	root      string
	lastErr   string
	lastTry   time.Time
	issuing   bool
	issuedSeq int
	// stale: a renewal that was asked for (the environment's CA was replaced, so the chain of the certificate in use is not one the machines trust any
	// more) has not succeeded yet; the certificate is due until one does, whatever its age.
	stale bool
}

// NewLeaf makes the manager for the name, with its files in dir/tls. Load reads what an earlier run left.
func NewLeaf(dir, name string, issue Issuer, now func() time.Time) *Leaf {
	if now == nil {
		now = time.Now
	}
	return &Leaf{dir: filepath.Join(dir, "tls"), name: name, issue: issue, now: now}
}

func (l *Leaf) file() string { return filepath.Join(l.dir, "leaf.pem") }
func (l *Leaf) rootFile() string {
	return filepath.Join(l.dir, "root.pem")
}

// Load reads the certificate of an earlier run, when it is there and is for the name.
func (l *Leaf) Load() {
	b, err := os.ReadFile(l.file())
	if err != nil {
		return
	}
	cert, leaf, err := parseLeafFile(b)
	if err != nil || !nameIn(leaf, l.name) {
		return
	}
	root, _ := os.ReadFile(l.rootFile())
	l.mu.Lock()
	l.cur, l.leaf, l.root = cert, leaf, string(root)
	l.mu.Unlock()
}

func nameIn(c *x509.Certificate, name string) bool {
	return len(c.DNSNames) == 1 && c.DNSNames[0] == name
}

// parseLeafFile reads the chain and the key of a leaf.pem.
func parseLeafFile(b []byte) (*tls.Certificate, *x509.Certificate, error) {
	cert, err := tls.X509KeyPair(b, b)
	if err != nil {
		return nil, nil, err
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return nil, nil, err
	}
	cert.Leaf = leaf
	return &cert, leaf, nil
}

// GetCertificate is the TLS server's: the certificate now, or an error that ends the handshake when there is none.
func (l *Leaf) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cur == nil {
		return nil, errors.New("the repository has no certificate yet")
	}
	return l.cur, nil
}

// Root is the environment's root certificate (PEM) as the certificate manager gave it with the last certificate, "" before.
func (l *Leaf) Root() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.root
}

// DueAt is when the certificate is renewed: two thirds of its life after it began.
func DueAt(notBefore, notAfter time.Time) time.Time {
	return notBefore.Add(notAfter.Sub(notBefore) * renewNum / renewDen)
}

// Due says whether a new certificate is wanted now.
func (l *Leaf) Due() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.leaf == nil || l.stale {
		return true
	}
	return !l.now().Before(DueAt(l.leaf.NotBefore, l.leaf.NotAfter))
}

// Info is what status and health say of the certificate.
func (l *Leaf) Info() api.GossipLeaf {
	l.mu.Lock()
	defer l.mu.Unlock()
	v := api.GossipLeaf{State: api.GossipLeafPending, Name: l.name, Error: l.lastErr}
	if l.leaf == nil {
		return v
	}
	nb, na := l.leaf.NotBefore.UTC(), l.leaf.NotAfter.UTC()
	v.Serial, v.NotBefore, v.NotAfter = l.leaf.SerialNumber.Text(16), &nb, &na
	now := l.now()
	switch {
	case !now.Before(l.leaf.NotAfter):
		v.State = api.GossipLeafExpired
	case !now.Before(DueAt(l.leaf.NotBefore, l.leaf.NotAfter).Add(l.leaf.NotAfter.Sub(l.leaf.NotBefore) / 6)):
		// Renewal is a sixth of the life overdue: the certificate manager has been unreachable for a long time.
		v.State = api.GossipLeafExpiring
	default:
		v.State = api.GossipLeafOK
	}
	return v
}

// Ensure issues a certificate when there is none or one is due (or force is set). A failure is kept (Info says it) and returned.
func (l *Leaf) Ensure(ctx context.Context, force bool) error {
	if !force && !l.Due() {
		return nil
	}
	l.mu.Lock()
	if l.issuing {
		l.mu.Unlock()
		return errors.New("a certificate is being issued")
	}
	l.issuing = true
	if force {
		l.stale = true // until one is issued: a forced renewal is asked for when what signed the certificate is gone
	}
	l.mu.Unlock()
	err := l.issueOnce(ctx)
	l.mu.Lock()
	l.issuing = false
	l.lastTry = l.now()
	if err != nil {
		l.lastErr = CleanText(err.Error(), 300)
	} else {
		l.lastErr = ""
	}
	l.mu.Unlock()
	return err
}

func (l *Leaf) issueOnce(ctx context.Context) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: l.name}, DNSNames: []string{l.name}}, key)
	if err != nil {
		return err
	}
	csr := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
	res, err := l.issue(ctx, string(csr))
	if err != nil {
		return err
	}
	kb, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	var file bytes.Buffer
	file.WriteString(res.Certificate)
	if res.Chain != "" {
		if file.Len() > 0 && !bytes.HasSuffix(file.Bytes(), []byte("\n")) {
			file.WriteByte('\n')
		}
		file.WriteString(res.Chain)
	}
	file.Write(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}))
	cert, leaf, err := parseLeafFile(file.Bytes())
	if err != nil {
		return fmt.Errorf("the certificate that was issued can't be used with the key: %w", err)
	}
	if !nameIn(leaf, l.name) {
		return fmt.Errorf("the certificate that was issued is for %v, not for %s", leaf.DNSNames, l.name)
	}
	if res.Root == "" {
		return errors.New("the certificate manager did not say the environment's root")
	}
	if err := os.MkdirAll(l.dir, 0o700); err != nil {
		return err
	}
	if err := writeAtomic(l.rootFile(), []byte(res.Root), 0o644); err != nil {
		return err
	}
	if err := writeAtomic(l.file(), file.Bytes(), 0o600); err != nil {
		return err
	}
	l.mu.Lock()
	l.cur, l.leaf, l.root = cert, leaf, res.Root
	l.stale = false
	l.issuedSeq++
	l.mu.Unlock()
	return nil
}

func writeAtomic(path string, b []byte, mode os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Run keeps the certificate until ctx ends.
func (l *Leaf) Run(ctx context.Context) {
	tick, first, retry := orDur(l.Tick, leafTick), orDur(l.RetryFirst, retryFirst), orDur(l.Retry, retryEvery)
	for {
		wait := tick
		if err := l.Ensure(ctx, false); err != nil && ctx.Err() == nil {
			wait = retry
			l.mu.Lock()
			none := l.leaf == nil || l.stale
			l.mu.Unlock()
			if none {
				wait = first
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func orDur(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// CallbackIssuer asks the daemon, through the callback socket, for a certificate (the callback certs.issue-service).
func CallbackIssuer(socket string) Issuer {
	return func(ctx context.Context, csr string) (api.CertIssueResult, error) {
		var res api.CertIssueResult
		if socket == "" {
			return res, errors.New("the plugin has no callback socket")
		}
		tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		}, DisableKeepAlives: true}
		defer tr.CloseIdleConnections()
		body, _ := json.Marshal(map[string]string{"csr": csr})
		req, err := http.NewRequestWithContext(ctx, "POST", "http://daemon/v1/certs/issue-service", bytes.NewReader(body))
		if err != nil {
			return res, err
		}
		req.Header.Set("Content-Type", "application/json")
		c := &http.Client{Transport: tr, Timeout: 30 * time.Second}
		resp, err := c.Do(req)
		if err != nil {
			return res, fmt.Errorf("the daemon did not answer: %w", err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if resp.StatusCode != 200 {
			var e struct{ Error, Code string }
			_ = json.Unmarshal(b, &e)
			if e.Error == "" {
				e.Error = fmt.Sprintf("the daemon answered %d", resp.StatusCode)
			}
			return res, errors.New(e.Error)
		}
		if err := json.Unmarshal(b, &res); err != nil {
			return res, fmt.Errorf("the certificate manager's answer can't be read: %w", err)
		}
		return res, nil
	}
}
