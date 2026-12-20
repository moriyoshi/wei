package fetch

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/egress"
	"github.com/moriyoshi/wei/internal/plugin/urlpattern"
)

// pub is the address a name resolves to in these tests: a public one, which the refusal check lets through, and which the test's connect maps to the
// listener of an httptest server. Nothing here touches the network.
var pub = netip.MustParseAddr("93.184.216.34")

type rig struct {
	t       *testing.T
	srv     *httptest.Server
	f       *Fetcher
	mu      sync.Mutex
	answers map[string][]netip.Addr // what a name resolves to; a name with a list of lists is read in turn
	lookups map[string]int
	seq     map[string][][]netip.Addr
	dialed  []netip.AddrPort
	own     []netip.Prefix
}

func newRig(t *testing.T, h http.Handler) *rig {
	t.Helper()
	r := &rig{t: t, answers: map[string][]netip.Addr{"plugins.example.test": {pub}, "other.example.test": {pub}}, lookups: map[string]int{}, seq: map[string][][]netip.Addr{}}
	cert, leaf := testCert(t, "plugins.example.test", "other.example.test", "internal.example.test")
	r.srv = httptest.NewUnstartedServer(h)
	r.srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	r.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	r.srv.StartTLS()
	t.Cleanup(r.srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	d := &egress.Dialer{Refuser: egress.NewRefuserWith(func() []netip.Prefix { return r.own })}
	d.Resolve = func(ctx context.Context, name string) ([]netip.Addr, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.lookups[name]++
		if s := r.seq[name]; len(s) > 0 {
			a := s[0]
			if len(s) > 1 {
				r.seq[name] = s[1:]
			}
			return a, nil
		}
		if a, ok := r.answers[name]; ok {
			return a, nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
	}
	d.Connect = func(ctx context.Context, to netip.AddrPort) (net.Conn, error) {
		r.mu.Lock()
		r.dialed = append(r.dialed, to)
		r.mu.Unlock()
		var nd net.Dialer
		return nd.DialContext(ctx, "tcp", r.srv.Listener.Addr().String())
	}
	r.f = &Fetcher{Dialer: d, Roots: pool, Timeout: 5 * time.Second}
	return r
}

func allow(t *testing.T, pats ...string) urlpattern.Set {
	t.Helper()
	s, err := urlpattern.ParseAll(pats)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func code(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return "(not a fetch error: " + errString(err) + ")"
}

func errString(err error) string {
	if err == nil {
		return "nil"
	}
	return err.Error()
}

func (r *rig) get(raw string, set urlpattern.Set, max int64) ([]byte, error) {
	rc, err := r.f.Open(context.Background(), raw, set, max)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

var all = []string{"https://plugins.example.test/**", "https://other.example.test/**"}

func TestFetchesAnAllowedAddress(t *testing.T) {
	r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.Header.Get("Cookie") != "" || q.Header.Get("Authorization") != "" || q.Header.Get("Accept-Encoding") != "identity" {
			t.Errorf("headers: %v", q.Header)
		}
		_, _ = io.WriteString(w, "the package")
	}))
	b, err := r.get("https://plugins.example.test/pkgs/x.weiplugin", allow(t, all...), 1<<20)
	if err != nil || string(b) != "the package" {
		t.Fatalf("%q %v", b, err)
	}
	if len(r.dialed) != 1 || r.dialed[0].Addr() != pub || r.dialed[0].Port() != 443 {
		t.Fatalf("dialed %v", r.dialed)
	}
}

func TestRefusesWhatTheConfigurationDoesNotList(t *testing.T) {
	r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) { _, _ = io.WriteString(w, "x") }))
	for name, c := range map[string]struct {
		raw   string
		allow urlpattern.Set
		want  string
	}{
		"no patterns":     {"https://plugins.example.test/x", nil, api.CodeSourceRefused},
		"another host":    {"https://evil.example.test/x", allow(t, all...), api.CodeSourceRefused},
		"another path":    {"https://plugins.example.test/x", allow(t, "https://plugins.example.test/pkgs/**"), api.CodeSourceRefused},
		"a dot segment":   {"https://plugins.example.test/pkgs/../x", allow(t, "https://plugins.example.test/pkgs/**"), api.CodeSourceRefused},
		"another port":    {"https://plugins.example.test:8443/x", allow(t, all...), api.CodeSourceRefused},
		"plain http":      {"http://plugins.example.test/x", allow(t, all...), api.CodeBundleInvalid},
		"a user name":     {"https://user:pw@plugins.example.test/x", allow(t, all...), api.CodeBundleInvalid},
		"a space":         {"https://plugins.example.test/a b", allow(t, all...), api.CodeBundleInvalid},
		"not a URL":       {"%%", allow(t, all...), api.CodeBundleInvalid},
		"a file":          {"file:///etc/passwd", allow(t, all...), api.CodeBundleInvalid},
		"an empty string": {"", allow(t, all...), api.CodeBundleInvalid},
	} {
		if _, err := r.get(c.raw, c.allow, 1<<20); code(err) != c.want {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(r.dialed) != 0 || len(r.lookups) != 0 {
		t.Fatalf("something was connected to or looked up for an address that was refused: %v %v", r.dialed, r.lookups)
	}
}

// Every range that is never reachable, as the answer of a name and as a literal address in the URL: refused, and nothing is connected to.
func TestRefusesEveryAddressThatIsNeverReachable(t *testing.T) {
	r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) { t.Error("a request reached the server") }))
	r.own = []netip.Prefix{netip.MustParsePrefix("93.184.216.99/32"), netip.MustParsePrefix("2606:2800::/32")}
	for _, a := range []string{"10.1.2.3", "172.16.0.9", "172.31.255.254", "192.168.1.1", "127.0.0.1", "127.255.255.254", "169.254.169.254", "100.64.0.1", "0.0.0.0", "224.0.0.1",
		"240.0.0.1", "192.0.2.1", "198.18.0.1", "255.255.255.255", "::1", "fe80::1", "fc00::1", "fd12:3456::1", "::", "ff02::1", "::ffff:10.0.0.1", "::ffff:127.0.0.1",
		"2001:db8::1", "64:ff9b::a00:1", "93.184.216.99", "2606:2800::1"} {
		for _, form := range []string{"name", "literal"} {
			host := "plugins.example.test"
			if form == "name" {
				r.answers[host] = []netip.Addr{netip.MustParseAddr(a)}
			} else {
				host = a
				if strings.Contains(a, ":") {
					host = "[" + a + "]"
				}
			}
			_, err := r.get("https://"+host+"/x", allow(t, "https://"+host+"/**"), 1<<20)
			if code(err) != api.CodeAddressRefused {
				t.Errorf("%s as a %s: %v", a, form, err)
			}
		}
	}
	// A name that only means this computer or a local network.
	for _, h := range []string{"localhost", "printer.local", "nas.lan", "db.internal", "x.localhost", "x.home.arpa"} {
		_, err := r.get("https://"+h+"/x", allow(t, "https://"+h+"/**"), 1<<20)
		if code(err) != api.CodeAddressRefused {
			t.Errorf("%s: %v", h, err)
		}
	}
	if len(r.dialed) != 0 {
		t.Fatalf("connected to %v", r.dialed)
	}
}

func TestADroppedAnswerDoesNotBlockAPublicOne(t *testing.T) {
	r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) { _, _ = io.WriteString(w, "ok") }))
	r.answers["plugins.example.test"] = []netip.Addr{netip.MustParseAddr("10.0.0.5"), netip.MustParseAddr("127.0.0.1"), pub}
	if b, err := r.get("https://plugins.example.test/x", allow(t, all...), 1<<20); err != nil || string(b) != "ok" {
		t.Fatalf("%q %v", b, err)
	}
	for _, d := range r.dialed {
		if d.Addr() != pub {
			t.Errorf("connected to %v", d)
		}
	}
}

// DNS rebinding: a name that answers with a public address the first time and a private one after. The connection is made to the address the one
// look-up gave (the public one) and is never made to the second; a redirect to the same name looks it up again and is refused.
func TestARebindingResolverIsNotFollowed(t *testing.T) {
	srv := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Path == "/start" {
			http.Redirect(w, q, "https://plugins.example.test/second", http.StatusFound)
			return
		}
		t.Errorf("the second request reached the server: %s", q.URL.Path)
	}))
	srv.seq["plugins.example.test"] = [][]netip.Addr{{pub}, {netip.MustParseAddr("169.254.169.254")}}
	_, err := srv.get("https://plugins.example.test/start", allow(t, all...), 1<<20)
	if code(err) != api.CodeAddressRefused {
		t.Fatalf("%v", err)
	}
	if len(srv.dialed) != 1 || srv.dialed[0].Addr() != pub || srv.lookups["plugins.example.test"] != 2 {
		t.Fatalf("dialed %v after %v look-ups", srv.dialed, srv.lookups)
	}
}

func TestRedirects(t *testing.T) {
	var hops atomic.Int32
	r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		switch q.URL.Path {
		case "/ok":
			http.Redirect(w, q, "https://other.example.test/final", http.StatusFound)
		case "/final":
			_, _ = io.WriteString(w, "final")
		case "/off-list":
			http.Redirect(w, q, "https://evil.example.test/x", http.StatusFound)
		case "/plain":
			http.Redirect(w, q, "http://plugins.example.test/x", http.StatusFound)
		case "/private":
			http.Redirect(w, q, "https://127.0.0.1/x", http.StatusFound)
		case "/private-name":
			http.Redirect(w, q, "https://internal.example.test/x", http.StatusFound)
		case "/user":
			http.Redirect(w, q, "https://u:p@other.example.test/x", http.StatusFound)
		case "/loop":
			hops.Add(1)
			http.Redirect(w, q, "https://plugins.example.test/loop", http.StatusFound)
		}
	}))
	r.answers["internal.example.test"] = []netip.Addr{netip.MustParseAddr("10.9.9.9")}
	set := allow(t, "https://plugins.example.test/**", "https://other.example.test/**", "https://internal.example.test/**", "https://127.0.0.1/**")
	if b, err := r.get("https://plugins.example.test/ok", set, 1<<20); err != nil || string(b) != "final" {
		t.Fatalf("a redirect inside the list: %q %v", b, err)
	}
	for path, want := range map[string]string{"/off-list": api.CodeSourceRefused, "/plain": api.CodeSourceRefused, "/private": api.CodeAddressRefused, "/private-name": api.CodeAddressRefused,
		"/user": api.CodeSourceRefused, "/loop": api.CodeFetchFailed} {
		if _, err := r.get("https://plugins.example.test"+path, set, 1<<20); code(err) != want {
			t.Errorf("%s: %v (want %s)", path, err, want)
		}
	}
	if n := hops.Load(); n != MaxRedirects+1 {
		t.Errorf("the loop was followed %d times", n)
	}
}

func TestSizeStatusAndEncoding(t *testing.T) {
	r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		switch q.URL.Path {
		case "/big":
			w.Header().Set("Content-Length", "5000")
			_, _ = w.Write(make([]byte, 5000))
		case "/chunked":
			for i := 0; i < 50; i++ {
				_, _ = w.Write(make([]byte, 1000))
				w.(http.Flusher).Flush()
			}
		case "/missing":
			http.NotFound(w, q)
		case "/gz":
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = io.WriteString(w, "x")
		case "/exact":
			_, _ = w.Write(make([]byte, 1000))
		}
	}))
	set := allow(t, all...)
	if _, err := r.get("https://plugins.example.test/big", set, 1000); code(err) != api.CodeBundleInvalid {
		t.Errorf("a length over the limit: %v", err)
	}
	if _, err := r.get("https://plugins.example.test/chunked", set, 1000); code(err) != api.CodeBundleInvalid {
		t.Errorf("an answer with no length that grows past the limit: %v", err)
	}
	if b, err := r.get("https://plugins.example.test/exact", set, 1000); err != nil || len(b) != 1000 {
		t.Errorf("an answer of exactly the limit: %d %v", len(b), err)
	}
	if _, err := r.get("https://plugins.example.test/missing", set, 1000); code(err) != api.CodeFetchFailed {
		t.Errorf("404: %v", err)
	}
	if _, err := r.get("https://plugins.example.test/gz", set, 1000); code(err) != api.CodeFetchFailed {
		t.Errorf("a content encoding: %v", err)
	}
}

func TestSlowServers(t *testing.T) {
	release := make(chan struct{})
	r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		switch q.URL.Path {
		case "/never":
			select {
			case <-release:
			case <-q.Context().Done():
			}
		case "/trickle":
			w.WriteHeader(200)
			for i := 0; i < 100; i++ {
				_, _ = io.WriteString(w, "x")
				w.(http.Flusher).Flush()
				select {
				case <-time.After(100 * time.Millisecond):
				case <-q.Context().Done():
					return
				case <-release:
					return
				}
			}
		}
	}))
	defer close(release)
	r.f.Timeout = 600 * time.Millisecond
	set := allow(t, all...)
	start := time.Now()
	if _, err := r.get("https://plugins.example.test/never", set, 1<<20); code(err) != api.CodeFetchFailed || !strings.Contains(err.Error(), "in time") {
		t.Errorf("a server that never answers: %v", err)
	}
	if _, err := r.get("https://plugins.example.test/trickle", set, 1<<20); code(err) != api.CodeFetchFailed || !strings.Contains(err.Error(), "longer than") {
		t.Errorf("a server that trickles: %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the two took %s", d)
	}
}

func TestACertificateThatCannotBeVerifiedIsRefused(t *testing.T) {
	r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) { t.Error("served") }))
	r.f.Roots = x509.NewCertPool()
	if _, err := r.get("https://plugins.example.test/x", allow(t, all...), 1<<20); code(err) != api.CodeFetchFailed || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("%v", err)
	}
	// And a name the certificate is not for.
	r2 := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) { t.Error("served") }))
	r2.answers["wrong.example.test"] = []netip.Addr{pub}
	if _, err := r2.get("https://wrong.example.test/x", allow(t, "https://wrong.example.test/**"), 1<<20); code(err) != api.CodeFetchFailed {
		t.Fatalf("%v", err)
	}
}

// The roots are asked at each fetch when a function gives them: the end-to-end build's are the origins of a scenario, which come after the daemon
// started (a pool read once at the start trusted none of them: found by the scenario of signed packages).
func TestTheRootsAreAskedAtEachFetch(t *testing.T) {
	r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) { _, _ = io.WriteString(w, "ok") }))
	good := r.f.Roots
	var calls int
	r.f.Roots = nil
	r.f.RootsFunc = func() *x509.CertPool {
		calls++
		if calls == 1 {
			return x509.NewCertPool() // none yet
		}
		return good
	}
	if _, err := r.get("https://plugins.example.test/x", allow(t, all...), 1<<20); code(err) != api.CodeFetchFailed {
		t.Fatalf("the first fetch, with no root: %v", err)
	}
	if b, err := r.get("https://plugins.example.test/x", allow(t, all...), 1<<20); err != nil || string(b) != "ok" {
		t.Fatalf("the second fetch, with the root that came since: %q %v", b, err)
	}
}

// With no seam, the real dialer: a listener on the loopback is refused at the connection, whatever the configuration lists.
func TestTheRealDialerRefusesTheLoopback(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) { t.Error("a request reached the server") }))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	f := &Fetcher{Dialer: &egress.Dialer{Refuser: egress.NewRefuser(nil)}, Timeout: 3 * time.Second}
	set := allow(t, "https://"+u.Host+"/**")
	if _, err := f.Open(context.Background(), srv.URL+"/x", set, 1<<20); code(err) != api.CodeAddressRefused {
		t.Fatalf("%v", err)
	}
	// The host's own address is refused as well, found from its interfaces.
	as, _ := net.InterfaceAddrs()
	for _, a := range as {
		if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil && !ipn.IP.IsLoopback() {
			h := net.JoinHostPort(ipn.IP.String(), u.Port())
			if _, err := f.Open(context.Background(), "https://"+h+"/x", allow(t, "https://"+h+"/**"), 1<<20); code(err) != api.CodeAddressRefused {
				t.Errorf("%s: %v", h, err)
			}
			break
		}
	}
}

// testCert is a certificate for the names, which the tests' fetcher trusts as its only root.
func testCert(t *testing.T, names ...string) (tls.Certificate, *x509.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fetch test"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		DNSNames: names, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, leaf
}
