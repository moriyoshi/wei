package egress_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/egress"
	"github.com/moriyoshi/wei/internal/egress/egresstest"
	"github.com/moriyoshi/wei/internal/testtls"
)

// The inspection of HTTPS (R6) and the headers the host adds (R7). The server the host talks to is a TLS server of the test with a
// self-signed certificate, which the service is told to trust through UpstreamRoots (a build for tests, never the daemon).

const hostSecret = "Bearer HOST-SECRET-VALUE-1"

type irig struct {
	*rig
	dir    string
	origin *originLog
	conns  *egresstest.Counter
	roots  *x509.CertPool
	auth   *egresstest.Authority
	// server is the certificate of the one server of the test.
	server *x509.Certificate
}

// originLog is what the server of the test saw.
type originLog struct {
	mu   sync.Mutex
	reqs []seenRequest
}

type seenRequest struct {
	Method, Path, Host string
	Header             http.Header
}

func (o *originLog) add(r *http.Request) {
	o.mu.Lock()
	o.reqs = append(o.reqs, seenRequest{r.Method, r.URL.Path, r.Host, r.Header.Clone()})
	o.mu.Unlock()
}

func (o *originLog) all() []seenRequest {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]seenRequest(nil), o.reqs...)
}

// newIRig makes a rig whose service trusts the certificate of its one server, api.example.org (or no certificate: trustServer false).
func newIRig(t *testing.T, trustServer bool, mod ...func(*egress.Options)) *irig {
	t.Helper()
	cert := testtls.Cert(t, "api.example.org")
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if trustServer {
		roots.AddCert(leaf)
	} else {
		other := testtls.Cert(t, "somewhere.else")
		oc, _ := x509.ParseCertificate(other.Certificate[0])
		roots.AddCert(oc)
	}
	r := &irig{rig: &rig{t: t, host: egresstest.NewHost(t), net: egresstest.NewInternet(t)}, origin: &originLog{}, roots: roots, dir: t.TempDir(), auth: egresstest.NewAuthority(t, nil)}
	r.server = leaf
	r.ref = egress.NewRefuserWith(func() []netipPrefix { return nil })
	r.guest = r.host.Add("e", "web")
	o := egress.Options{Config: egress.Config{Enabled: true, Ask: true}, Host: r.host, Refuser: r.ref, Dialer: r.net.Dialer(r.ref), ReconcileEvery: 50 * time.Millisecond,
		Dir: r.dir, UpstreamRoots: roots, Authority: r.auth}
	for _, m := range mod {
		m(&o)
	}
	svc, err := egress.New(o)
	if err != nil {
		t.Fatal(err)
	}
	r.svc = svc
	svc.Start(context.Background())
	t.Cleanup(svc.Close)
	r.waitState("ok")
	r.net.Name("api.example.org", "8.8.4.4")
	r.conns = r.net.HTTPS("8.8.4.4", 443, cert, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.origin.add(req)
		if req.URL.Path == "/big" { // 512 KiB, for the rate tests
			_, _ = w.Write(make([]byte, 512<<10))
			return
		}
		fmt.Fprintf(w, "origin %s %s auth=%s", req.Method, req.URL.Path, strings.Join(req.Header.Values("Authorization"), "|"))
	}))
	return r
}

// client is a program of the machine that trusts the CA of the environment (what the agent's install is for) and goes through the
// proxy.
func (r *irig) client() *http.Client {
	ca := r.svc.CA("e")
	if !ca.Present {
		r.t.Fatal("the environment has no CA")
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(ca.Certificate)) {
		r.t.Fatal("the CA's PEM")
	}
	addr := r.guest.ProxyAddr()
	return &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{
		Proxy:           func(*http.Request) (*url.URL, error) { return url.Parse("http://" + addr) },
		TLSClientConfig: &tls.Config{RootCAs: pool}, ForceAttemptHTTP2: false,
	}}
}

func (r *irig) inspectRule(req provapi.EgressRuleRequest) provapi.EgressRule {
	r.t.Helper()
	if req.Host == "" {
		req.Host = "api.example.org"
	}
	req.Inspect = true
	if len(req.Ports) == 0 {
		req.Ports = []int{443}
	}
	rule, err := r.svc.AddRule("e", req, "test")
	if err != nil {
		r.t.Fatal(err)
	}
	return rule
}

func (r *irig) waitInspection(want string) provapi.EgressInspection {
	r.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	var in *provapi.EgressInspection
	for time.Now().Before(deadline) {
		if m, ok := r.svc.MachineEgress("e", "web"); ok {
			in = m.Inspection
			if in != nil && in.State == want {
				return *in
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	r.t.Fatalf("the machine's inspection did not get to %s: %+v", want, in)
	return provapi.EgressInspection{}
}

func read(t *testing.T, c *http.Client, method, u string, hdr map[string]string) (int, string, http.Header) {
	t.Helper()
	req, _ := http.NewRequest(method, u, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, u, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

func TestInspectionJudgesEveryRequestOfAKeptAliveConnection(t *testing.T) {
	r := newIRig(t, true)
	r.inspectRule(provapi.EgressRuleRequest{Methods: []string{"GET"}, PathPrefixes: []string{"/v1/"}})
	c := r.client()
	for _, p := range []string{"/v1/a", "/v1/b"} {
		st, body, _ := read(t, c, "GET", "https://api.example.org"+p, nil)
		if st != 200 || body != "origin GET "+p+" auth=" {
			t.Fatalf("%s: %d %q", p, st, body)
		}
	}
	if n := r.conns.N(); n != 1 {
		t.Fatalf("two requests of one connection made %d connections to the server", n)
	}
	// The method and the path are each judged, per request: the answer is the host's, in HTTP, and the connection ends.
	st, body, h := read(t, c, "POST", "https://api.example.org/v1/a", nil)
	if st != 403 || h.Get("X-Wei-Egress") == "" || !strings.Contains(body, "POST") {
		t.Fatalf("a method that is not allowed: %d %q %v", st, body, h)
	}
	st, body, _ = read(t, c, "GET", "https://api.example.org/admin", nil)
	if st != 403 || !strings.Contains(body, "/admin") {
		t.Fatalf("a path that is not allowed: %d %q", st, body)
	}
	if got := len(r.origin.all()); got != 2 {
		t.Fatalf("the server saw %d requests, want the 2 that were allowed: %+v", got, r.origin.all())
	}
	// A path that climbs out of the prefix.
	if st, _, _ := read(t, c, "GET", "https://api.example.org/v1/../admin", nil); st == 200 {
		t.Fatal("a path with .. was let through")
	}
	for _, q := range r.origin.all() {
		if strings.Contains(q.Path, "..") || q.Path == "/admin" {
			t.Fatalf("the server saw %+v", q)
		}
	}
	in := r.waitInspection("ok")
	if in.Fingerprint == "" {
		t.Fatalf("%+v", in)
	}
	// What the agent says covers which programs is on the machine's view, for a person.
	var system bool
	for _, c := range in.Coverage {
		system = system || c.State == "covered" && strings.Contains(c.Target, "system")
	}
	if !system {
		t.Fatalf("the agent's report of coverage is not there: %+v", in.Coverage)
	}
	// The same, as the certificate manager's tool asks for it (the callback egress.trust-coverage): the machines of the environment and no other's.
	list := r.svc.InspectionOf("e")
	if len(list) != 1 || list[0].Machine != "web" || list[0].State != "ok" || list[0].Fingerprint != in.Fingerprint || len(list[0].Coverage) != len(in.Coverage) {
		t.Fatalf("%+v", list)
	}
	if got := r.svc.InspectionOf("elsewhere"); len(got) != 0 {
		t.Fatalf("another environment's machines: %+v", got)
	}
}

func TestInspectionAddsTheHostsCredentialsAndStripsTheMachinesOwn(t *testing.T) {
	r := newIRig(t, true)
	rule := r.inspectRule(provapi.EgressRuleRequest{Credentials: []provapi.EgressCredentialRequest{{Header: "Authorization", Value: hostSecret}}})
	if len(rule.Credentials) != 1 || rule.Credentials[0].Header != "Authorization" || !rule.Credentials[0].Set {
		t.Fatalf("%+v", rule.Credentials)
	}
	c := r.client()
	st, body, _ := read(t, c, "GET", "https://api.example.org/x", map[string]string{"Authorization": "Bearer GUEST-OWN"})
	if st != 200 || body != "origin GET /x auth="+hostSecret {
		t.Fatalf("%d %q", st, body)
	}
	seen := r.origin.all()
	if len(seen) != 1 {
		t.Fatalf("the server saw %+v", seen)
	}
	if got := seen[0].Header.Values("Authorization"); len(got) != 1 || got[0] != hostSecret {
		t.Fatalf("the server saw %+v", seen)
	}
	// Nothing says the value: not the rule, the environment, the overview, the log, nor the files of the daemon and the machine.
	sources := map[string]any{"rules": r.svc.Rules("e"), "environment": r.svc.Environment("e"), "overview": r.svc.Overview(),
		"log": r.svc.Log("e", time.Time{}, 500), "pending": r.svc.PendingOf("e"), "ca": r.svc.CA("e")}
	for name, v := range sources {
		b, _ := json.Marshal(v)
		if strings.Contains(string(b), "HOST-SECRET") {
			t.Errorf("%s says the value: %s", name, b)
		}
	}
	r.svc.Close() // writes what is waiting
	filepath.WalkDir(r.dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		b, _ := os.ReadFile(p)
		has := strings.Contains(string(b), "HOST-SECRET")
		if filepath.Base(p) == "egress-secrets.json" {
			if !has {
				t.Errorf("the value is not in %s", p)
			}
			if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
				t.Errorf("%s is %v", p, st.Mode())
			}
		} else if has {
			t.Errorf("the value is in %s", p)
		}
		return nil
	})
	if err := filepath.WalkDir(r.guest.Root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if b, _ := os.ReadFile(p); strings.Contains(string(b), "HOST-SECRET") {
				t.Errorf("the value reached the machine: %s", p)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCredentialsCanBeReplacedKeptAndCleared(t *testing.T) {
	r := newIRig(t, true)
	rule := r.inspectRule(provapi.EgressRuleRequest{Credentials: []provapi.EgressCredentialRequest{{Header: "Authorization", Value: "one"}}})
	c := r.client()
	auth := func() string {
		c.CloseIdleConnections()
		_, body, _ := read(t, c, "GET", "https://api.example.org/x", map[string]string{"Authorization": "guest"})
		return strings.TrimPrefix(body, "origin GET /x auth=")
	}
	if got := auth(); got != "one" {
		t.Fatalf("%q", got)
	}
	upd := func(creds []provapi.EgressCredentialRequest) (provapi.EgressRule, error) {
		return r.svc.UpdateRule("e", rule.ID, provapi.EgressRuleRequest{Host: "api.example.org", Ports: []int{443}, Inspect: true, Credentials: creds}, "test")
	}
	// absent: kept. A header without a value: its value is kept. With one: replaced.
	if _, err := upd(nil); err != nil {
		t.Fatal(err)
	}
	if got := auth(); got != "one" {
		t.Fatalf("kept: %q", got)
	}
	if _, err := upd([]provapi.EgressCredentialRequest{{Header: "Authorization"}}); err != nil {
		t.Fatal(err)
	}
	if got := auth(); got != "one" {
		t.Fatalf("kept by name: %q", got)
	}
	if _, err := upd([]provapi.EgressCredentialRequest{{Header: "Authorization", Value: "two"}}); err != nil {
		t.Fatal(err)
	}
	if got := auth(); got != "two" {
		t.Fatalf("replaced: %q", got)
	}
	// A header that has no value yet is refused, naming the field.
	if _, err := upd([]provapi.EgressCredentialRequest{{Header: "X-Never-Set"}}); err == nil || !strings.Contains(err.Error(), "credentials/0/value") {
		t.Fatalf("%v", err)
	}
	// Cleared: the rule adds nothing, and the machine's own header goes through as it is. A connection that was made while the
	// rule had the header does not go on without it: it fails closed, and the server sees nothing.
	live := r.client()
	if _, body, _ := read(t, live, "GET", "https://api.example.org/x", nil); body != "origin GET /x auth=two" {
		t.Fatalf("%q", body)
	}
	before := len(r.origin.all())
	out, err := upd([]provapi.EgressCredentialRequest{})
	if err != nil || len(out.Credentials) != 0 {
		t.Fatalf("%+v %v", out, err)
	}
	if st, body, _ := read(t, live, "GET", "https://api.example.org/x", map[string]string{"Authorization": "guest"}); st != 403 || !strings.Contains(body, "no value") {
		t.Fatalf("a connection made under the old rule: %d %q", st, body)
	}
	if got := len(r.origin.all()); got != before {
		t.Fatalf("the server saw %d request(s) from the connection of the old rule", got-before)
	}
	if got := auth(); got != "guest" {
		t.Fatalf("cleared: %q", got)
	}
	// And the value is gone from the daemon's file.
	r.svc.Close()
	if b, _ := os.ReadFile(filepath.Join(r.dir, "egress-secrets.json")); strings.Contains(string(b), "two") || strings.Contains(string(b), "one") {
		t.Fatalf("the cleared values are still kept: %s", b)
	}
}

func TestCredentialsAreRefusedWhereTheHostCouldNotKeepThemInTheRulesDestination(t *testing.T) {
	r := newIRig(t, true)
	cred := []provapi.EgressCredentialRequest{{Header: "Authorization", Value: "v"}}
	many := make([]provapi.EgressCredentialRequest, 9)
	for i := range many {
		many[i] = provapi.EgressCredentialRequest{Header: fmt.Sprintf("X-H%d", i), Value: "v"}
	}
	cases := []struct {
		name string
		req  provapi.EgressRuleRequest
		want string
	}{
		{"TLS that is not inspected", provapi.EgressRuleRequest{Host: "api.example.org", Ports: []int{443}, Protocol: "tls", Credentials: cred}, "credentials"},
		{"no protocol at all", provapi.EgressRuleRequest{Host: "api.example.org", Ports: []int{443}, Credentials: cred}, "credentials"},
		{"SSH", provapi.EgressRuleRequest{Host: "api.example.org", Ports: []int{22}, Protocol: "ssh", Credentials: cred}, "credentials"},
		{"every host", provapi.EgressRuleRequest{Host: "*", Inspect: true, Credentials: cred}, "credentials"},
		{"an address", provapi.EgressRuleRequest{Host: "203.0.113.7", Inspect: true, Credentials: cred}, "credentials"},
		{"a network", provapi.EgressRuleRequest{Host: "203.0.113.0/24", Inspect: true, Credentials: cred}, "credentials"},
		{"a deny rule with headers", provapi.EgressRuleRequest{Host: "api.example.org", Action: "deny", Inspect: true, Credentials: cred}, "credentials"},
		{"a deny rule that inspects", provapi.EgressRuleRequest{Host: "api.example.org", Action: "deny", Inspect: true}, "inspect"},
		{"too many", provapi.EgressRuleRequest{Host: "api.example.org", Inspect: true, Credentials: many}, "credentials"},
		{"a header that frames the request", provapi.EgressRuleRequest{Host: "api.example.org", Inspect: true, Credentials: []provapi.EgressCredentialRequest{{Header: "Content-Length", Value: "1"}}}, "credentials"},
		{"a header with a bad name", provapi.EgressRuleRequest{Host: "api.example.org", Inspect: true, Credentials: []provapi.EgressCredentialRequest{{Header: "X Bad", Value: "1"}}}, "credentials"},
		{"a value with a line break", provapi.EgressRuleRequest{Host: "api.example.org", Inspect: true, Credentials: []provapi.EgressCredentialRequest{{Header: "X-A", Value: "a\r\nX-B: c"}}}, "credentials"},
		{"the same header twice", provapi.EgressRuleRequest{Host: "api.example.org", Inspect: true, Credentials: []provapi.EgressCredentialRequest{{Header: "X-A", Value: "1"}, {Header: "x-a", Value: "2"}}}, "credentials"},
		{"inspect on UDP", provapi.EgressRuleRequest{Host: "api.example.org", Proto: "udp", Inspect: true}, "inspect"},
		{"inspect with ECH allowed", provapi.EgressRuleRequest{Host: "api.example.org", Inspect: true, ECH: "allow"}, "inspect"},
		{"inspect with SSH", provapi.EgressRuleRequest{Host: "api.example.org", Inspect: true, Protocol: "ssh"}, "inspect"},
	}
	for _, c := range cases {
		_, err := r.svc.AddRule("e", c.req, "test")
		if err == nil {
			t.Errorf("%s: accepted", c.name)
			continue
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: the error does not name %q: %v", c.name, c.want, err)
		}
		if strings.Contains(err.Error(), "a\r\n") {
			t.Errorf("%s: the error quotes the value", c.name)
		}
	}
	if n := len(r.svc.Rules("e")); n != 0 {
		t.Fatalf("%d rules were kept", n)
	}
}

func TestCredentialsOfAPlainHTTPRuleAreAddedOnlyForTheRulesHost(t *testing.T) {
	r := newIRig(t, true)
	r.net.Name("mirror.example.org", "8.8.8.8")
	var mu sync.Mutex
	var hits []string
	r.net.HTTP("8.8.8.8", 80, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		hits = append(hits, req.Host+" "+strings.Join(req.Header.Values("Authorization"), "|"))
		mu.Unlock()
		fmt.Fprint(w, "ok")
	}))
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "mirror.example.org", Ports: []int{80}, Protocol: "http",
		Credentials: []provapi.EgressCredentialRequest{{Header: "Authorization", Value: "plain-secret"}}}, "test"); err != nil {
		t.Fatal(err)
	}
	cl := r.guest.ProxyClient()
	req, _ := http.NewRequest("GET", "http://mirror.example.org/x", nil)
	req.Header.Set("Authorization", "guest")
	resp, err := cl.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	mu.Lock()
	if len(hits) != 1 || hits[0] != "mirror.example.org plain-secret" {
		t.Fatalf("%v", hits)
	}
	mu.Unlock()
	// A request for another host on the connection that was made for the rule's host is not given the secret (it is not carried).
	c, err := net.Dial("tcp", r.guest.ProxyAddr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "CONNECT mirror.example.org:80 HTTP/1.1\r\nHost: mirror.example.org:80\r\n\r\n")
	br := bufio.NewReader(c)
	if resp, err := http.ReadResponse(br, nil); err != nil || resp.StatusCode != 200 {
		t.Fatalf("%v %v", resp, err)
	}
	fmt.Fprintf(c, "GET /x HTTP/1.1\r\nHost: evil.example.net\r\n\r\n")
	resp, err = http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != 403 {
		t.Fatalf("%v %v", resp, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(hits) != 1 {
		t.Fatalf("the server saw %v", hits)
	}
}

func TestAServerTheHostCannotVerifyGetsNothingAndTheMachineIsToldWhy(t *testing.T) {
	r := newIRig(t, false)
	r.inspectRule(provapi.EgressRuleRequest{Credentials: []provapi.EgressCredentialRequest{{Header: "Authorization", Value: hostSecret}}})
	st, body, h := read(t, r.client(), "GET", "https://api.example.org/x", nil)
	if st != 502 || h.Get("X-Wei-Egress") == "" || !strings.Contains(body, "verify") {
		t.Fatalf("%d %q %v", st, body, h)
	}
	if strings.Contains(body, "HOST-SECRET") {
		t.Fatal("the answer quotes the secret")
	}
	if n := len(r.origin.all()); n != 0 {
		t.Fatalf("the server that could not be verified saw %d request(s)", n)
	}
}

func TestInspectionRefusesWhatItCannotCarry(t *testing.T) {
	r := newIRig(t, true)
	r.inspectRule(provapi.EgressRuleRequest{})
	ca := r.svc.CA("e")
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM([]byte(ca.Certificate))
	connect := func(name string) (net.Conn, *bufio.Reader) {
		c, err := net.Dial("tcp", r.guest.ProxyAddr())
		if err != nil {
			t.Fatal(err)
		}
		_ = c.SetDeadline(time.Now().Add(15 * time.Second))
		fmt.Fprintf(c, "CONNECT %s:443 HTTP/1.1\r\nHost: %s:443\r\n\r\n", name, name)
		br := bufio.NewReader(c)
		resp, err := http.ReadResponse(br, nil)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("connect: %v %v", resp, err)
		}
		return c, br
	}
	// A client that speaks HTTP/2 only has no protocol in common with the host, which offers HTTP/1.1.
	c, br := connect("api.example.org")
	tc := tls.Client(&bufConn{Conn: c, r: br}, &tls.Config{ServerName: "api.example.org", RootCAs: pool, NextProtos: []string{"h2"}})
	if err := tc.Handshake(); err == nil {
		t.Fatal("a client that needs h2 completed a handshake")
	}
	c.Close()
	// A client that does not trust the CA fails its handshake: the machine does not accept the host's certificate.
	c, br = connect("api.example.org")
	tc = tls.Client(&bufConn{Conn: c, r: br}, &tls.Config{ServerName: "api.example.org", RootCAs: x509.NewCertPool()})
	if err := tc.Handshake(); err == nil {
		t.Fatal("a client that does not trust the CA completed a handshake")
	}
	c.Close()
	// A request for another host than the name the connection was made for: 421, and nothing goes to the server.
	c, br = connect("api.example.org")
	tc = tls.Client(&bufConn{Conn: c, r: br}, &tls.Config{ServerName: "api.example.org", RootCAs: pool})
	if err := tc.Handshake(); err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(tc, "GET /x HTTP/1.1\r\nHost: other.example.org\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(tc), nil)
	if err != nil || resp.StatusCode != 421 {
		t.Fatalf("%v %v", resp, err)
	}
	c.Close()
	// A hello for another name than the one asked for in CONNECT is closed as before (R2), inspection or not.
	c, br = connect("api.example.org")
	tc = tls.Client(&bufConn{Conn: c, r: br}, &tls.Config{ServerName: "other.example.org", InsecureSkipVerify: true})
	if err := tc.Handshake(); err == nil {
		t.Fatal("a hello for another name went through")
	}
	c.Close()
	// Not TLS on the port of an inspecting rule: closed.
	c, br = connect("api.example.org")
	fmt.Fprintf(c, "GET / HTTP/1.1\r\nHost: api.example.org\r\n\r\n")
	if b, _ := io.ReadAll(br); strings.Contains(string(b), "200") {
		t.Fatalf("plain HTTP on an inspected port: %q", b)
	}
	c.Close()
	if n := len(r.origin.all()); n != 0 {
		t.Fatalf("the server saw %d request(s)", n)
	}
}

func caFile(g *egresstest.Guest) string {
	m, _ := filepath.Glob(filepath.Join(g.Root, "usr/local/share/ca-certificates", "wei-egress-*.crt"))
	if len(m) == 1 {
		b, _ := os.ReadFile(m[0])
		return string(b)
	}
	return ""
}

// envCAFile is the environment CA the machine's agent put in the trust store ("" when none).
func envCAFile(g *egresstest.Guest) string {
	m, _ := filepath.Glob(filepath.Join(g.Root, "usr/local/share/ca-certificates", "wei-env-*.crt"))
	if len(m) == 1 {
		b, _ := os.ReadFile(m[0])
		return string(b)
	}
	return ""
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out: %s", what)
}

func TestTheCAIsInTheMachineWhileSomeRuleInspectsAndOnlyThen(t *testing.T) {
	r := newIRig(t, true)
	// The plugin makes both CAs when it first answers (the machines get the environment CA at once), but the inspection CA is not in use and not in the machine.
	if st := r.svc.CA("e"); st.InUse {
		t.Fatalf("an inspection CA in use before any rule inspects: %+v", st)
	}
	if caFile(r.guest) != "" {
		t.Fatal("a certificate in the machine before any rule inspects")
	}
	rule := r.inspectRule(provapi.EgressRuleRequest{})
	ca := r.svc.CA("e")
	if !ca.Present || !ca.InUse || !strings.Contains(ca.Certificate, "BEGIN CERTIFICATE") || strings.Contains(ca.Certificate, "PRIVATE") {
		t.Fatalf("%+v", ca)
	}
	r.waitInspection("ok")
	if got := caFile(r.guest); got != ca.Certificate {
		t.Fatalf("what the agent put in the trust store is not the environment's CA:\n%s\n%s", got, ca.Certificate)
	}
	// The files of the machine's agent have the certificate and not the key.
	filepath.WalkDir(filepath.Dir(r.guest.Root), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if b, _ := os.ReadFile(p); strings.Contains(string(b), "PRIVATE KEY") {
				t.Errorf("a private key in the machine: %s", p)
			}
		}
		return nil
	})
	env := r.svc.Environment("e")
	if env.CA == nil || env.CA.Fingerprint != ca.Fingerprint {
		t.Fatalf("%+v", env.CA)
	}
	// Made again: the machine gets the new one, and the old stops being trusted.
	rot, err := r.svc.RotateCA("e", "test")
	if err != nil || rot.Fingerprint == ca.Fingerprint {
		t.Fatalf("%+v %v", rot, err)
	}
	waitFor(t, "the new CA in the machine", func() bool { return caFile(r.guest) == rot.Certificate })
	if m, _ := r.svc.MachineEgress("e", "web"); m.Inspection == nil || m.Inspection.Fingerprint != rot.Fingerprint {
		waitFor(t, "the state names the new CA", func() bool {
			m, _ := r.svc.MachineEgress("e", "web")
			return m.Inspection != nil && m.Inspection.Fingerprint == rot.Fingerprint
		})
	}
	// The last rule that inspects goes: the CA goes out of the machine.
	if err := r.svc.DeleteRule("e", rule.ID, "test"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the CA out of the machine", func() bool { return caFile(r.guest) == "" })
	r.waitInspection("off")
	if got := r.svc.CA("e"); got.InUse {
		t.Fatalf("%+v", got)
	}
	// A rule that does not inspect never put one there.
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "api.example.org", Ports: []int{443}}, "test"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if caFile(r.guest) != "" {
		t.Fatal("a certificate in the machine for a rule that does not inspect")
	}
}

func TestAMachineThatCannotHaveTheCAIsToldWhyAndNeverGoesUninspected(t *testing.T) {
	r := newIRig(t, true)
	r.guest.NoCA(true) // an agent of an older build
	r.inspectRule(provapi.EgressRuleRequest{})
	in := r.waitInspection("unsupported")
	if !strings.Contains(in.Reason, "egress-ca/1") {
		t.Fatalf("the reason does not say what is lacking: %q", in.Reason)
	}
	c, err := net.Dial("tcp", r.guest.ProxyAddr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(15 * time.Second))
	fmt.Fprintf(c, "CONNECT api.example.org:443 HTTP/1.1\r\nHost: api.example.org:443\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == 200 || !strings.Contains(string(b), "egress-ca/1") {
		t.Fatalf("%d %q", resp.StatusCode, b)
	}
	if len(r.net.Dialed) != 0 {
		t.Fatalf("the host connected to %v although the machine could not trust its certificate", r.net.Dialed)
	}
	if caFile(r.guest) != "" {
		t.Fatal("a certificate in the machine of an agent that can't")
	}
}

// A machine that had the CA and is not listed any more (destroyed, or its isolation ended) is told to take the CA out, once, and
// is not asked again when that has worked. (The first version of this panicked in the daemon of the fakes: a map was never made.)
func TestAMachineThatWentAwayIsToldToTakeTheCAOut(t *testing.T) {
	r := newIRig(t, true)
	r.inspectRule(provapi.EgressRuleRequest{})
	r.waitInspection("ok")
	r.host.Remove("e", "web")
	waitFor(t, "the CA taken out of the machine that went away", func() bool { return len(r.host.CARemoved()) > 0 })
	n := len(r.host.CARemoved())
	time.Sleep(300 * time.Millisecond)
	if got := r.host.CARemoved(); len(got) != n {
		t.Fatalf("asked again: %v", got)
	}
}

// The daemon keeps no key of the authority (the plugin does, in its volume, which goes with the environment), and an environment that is
// gone takes its credentials with it.
func TestAnEnvironmentThatIsGoneTakesItsSecretsWithItAndTheDaemonHoldsNoCAKey(t *testing.T) {
	r := newIRig(t, true)
	r.inspectRule(provapi.EgressRuleRequest{Credentials: []provapi.EgressCredentialRequest{{Header: "Authorization", Value: hostSecret}}})
	r.waitInspection("ok")
	if _, err := os.Stat(filepath.Join(r.dir, "egress-ca.json")); err == nil {
		t.Fatal("the daemon made a CA file of its own")
	}
	r.svc.ForgetEnvironment("e")
	r.svc.Close()
	entries, _ := os.ReadDir(r.dir)
	for _, e := range entries {
		b, _ := os.ReadFile(filepath.Join(r.dir, e.Name()))
		if strings.Contains(string(b), "HOST-SECRET") || strings.Contains(string(b), "PRIVATE KEY") {
			t.Errorf("%s still has what belonged to the environment, or a key", e.Name())
		}
	}
}

func TestASpecRuleMayInspectButCarriesNoCredentials(t *testing.T) {
	r := newIRig(t, true)
	errs := r.svc.SyncSpec("e", map[string][]provapi.EgressRuleSpec{"web": {{Host: "api.example.org", Ports: []int{443}, Inspect: true, Methods: []string{"GET"}}}}, nil)
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	rules := r.svc.Rules("e")
	if len(rules) != 1 || !rules[0].Inspect || rules[0].Source != "spec" || len(rules[0].Credentials) != 0 {
		t.Fatalf("%+v", rules)
	}
	r.waitInspection("ok")
	// A spec has no field for a header (the API refuses unknown fields; the spec type has none).
	b, _ := json.Marshal(provapi.EgressRuleSpec{Host: "h", Inspect: true})
	if strings.Contains(string(b), "credentials") {
		t.Fatalf("%s", b)
	}
}

func TestInspectionOfTheTransparentWayOut(t *testing.T) {
	cert := testtls.Cert(t, "api.example.org")
	leaf, _ := x509.ParseCertificate(cert.Certificate[0])
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	r := &trig{t: t, host: egresstest.NewHost(t), net: egresstest.NewInternet(t), orig: map[string]netip.AddrPort{}, origEr: map[string]error{}}
	r.host.AddTransparent("e", "web", "127.0.0.1", "127.0.0.2")
	ref := egress.NewRefuserWith(func() []netip.Prefix { return nil })
	r.conn, r.dns = freePort(t), freePort(t)
	dir := t.TempDir()
	svc, err := egress.New(egress.Options{Config: egress.Config{Enabled: true, Ask: true}, Host: r.host, Refuser: ref, Dialer: r.net.Dialer(ref), ReconcileEvery: 30 * time.Millisecond, Dir: dir,
		TransparentPort: r.conn, TransparentDNSPort: r.dns, UpstreamRoots: roots, Authority: egresstest.NewAuthority(t, nil),
		OrigDst: func(c *net.TCPConn) (netip.AddrPort, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.orig[c.RemoteAddr().(*net.TCPAddr).IP.String()], nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	r.svc = svc
	svc.Start(context.Background())
	t.Cleanup(svc.Close)
	r.waitState("web", "ok")
	r.net.Name("api.example.org", "8.8.4.4")
	var mu sync.Mutex
	var auth []string
	r.net.HTTPS("8.8.4.4", 443, cert, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		auth = append(auth, strings.Join(req.Header.Values("Authorization"), "|"))
		mu.Unlock()
		fmt.Fprintf(w, "origin %s %s", req.Method, req.URL.Path)
	}))
	if _, err := svc.AddRule("e", provapi.EgressRuleRequest{Host: "api.example.org", Ports: []int{443}, Inspect: true, Methods: []string{"GET"},
		Credentials: []provapi.EgressCredentialRequest{{Header: "Authorization", Value: "transparent-secret"}}}, "t"); err != nil {
		t.Fatal(err)
	}
	if rc, a, ok := r.query("127.0.0.2", "api.example.org", dnsmessage.TypeA, false); !ok || rc != dnsmessage.RCodeSuccess || len(a) != 1 {
		t.Fatalf("%v %v %v", ok, rc, a)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM([]byte(svc.CA("e").Certificate))
	waitFor(t, "the CA in the machine", func() bool {
		m, _ := svc.MachineEgress("e", "web")
		return m.Inspection != nil && m.Inspection.State == "ok"
	})
	do := func(method string) (int, string) {
		r.to("127.0.0.2", "8.8.4.4:443")
		c, err := r.dial("127.0.0.2")
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(15 * time.Second))
		tc := tls.Client(c, &tls.Config{ServerName: "api.example.org", RootCAs: pool})
		if err := tc.Handshake(); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(tc, "%s /t HTTP/1.1\r\nHost: api.example.org\r\nAuthorization: guest\r\nConnection: close\r\n\r\n", method)
		resp, err := http.ReadResponse(bufio.NewReader(tc), nil)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if st, body := do("GET"); st != 200 || body != "origin GET /t" {
		t.Fatalf("%d %q", st, body)
	}
	if st, _ := do("DELETE"); st != 403 {
		t.Fatalf("a method that is not allowed: %d", st)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(auth) != 1 || auth[0] != "transparent-secret" {
		t.Fatalf("the server saw %v", auth)
	}
}
