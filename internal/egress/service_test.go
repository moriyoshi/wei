package egress_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/egress"
	"github.com/moriyoshi/wei/internal/egress/egresstest"
	"github.com/moriyoshi/wei/internal/testtls"
)

// rig is a service with one machine that has a real guest agent, and a fake internet.
type rig struct {
	t     *testing.T
	svc   *egress.Service
	host  *egresstest.Host
	guest *egresstest.Guest
	net   *egresstest.Internet
	ref   *egress.Refuser
}

func newRig(t *testing.T, cfg egress.Config) *rig {
	t.Helper()
	r := &rig{t: t, host: egresstest.NewHost(t), net: egresstest.NewInternet(t)}
	r.ref = egress.NewRefuserWith(func() []netipPrefix { return nil })
	cfg.Enabled = true
	if !cfg.Ask {
		cfg.Ask = true
	}
	r.guest = r.host.Add("e", "web")
	svc, err := egress.New(egress.Options{Config: cfg, Host: r.host, Refuser: r.ref, Dialer: r.net.Dialer(r.ref), ReconcileEvery: 50 * time.Millisecond, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	r.svc = svc
	svc.Start(context.Background())
	t.Cleanup(svc.Close)
	r.waitState("ok")
	return r
}

func (r *rig) waitState(want string) {
	r.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if m, ok := r.svc.MachineEgress("e", "web"); ok && m.State == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	m, _ := r.svc.MachineEgress("e", "web")
	r.t.Fatalf("the machine did not get to state %s: %+v", want, m)
}

func (r *rig) client() *http.Client { return r.guest.ProxyClient() }

func (r *rig) waitPending(n int) []provapi.EgressPending {
	r.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var w []provapi.EgressPending
		for _, p := range r.svc.PendingOf("e") {
			if p.State == "waiting" {
				w = append(w, p)
			}
		}
		if len(w) >= n {
			return w
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.t.Fatalf("no %d questions: %+v", n, r.svc.PendingOf("e"))
	return nil
}

func helloHandler(body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		fmt.Fprintf(w, "%s %s %s", body, req.Method, req.URL.Path)
	})
}

func get(t *testing.T, c *http.Client, u string) (int, string, http.Header) {
	t.Helper()
	resp, err := c.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

func TestAllowedRuleLetsPlainHTTPThrough(t *testing.T) {
	r := newRig(t, egress.Config{})
	r.net.Name("mirror.example.org", "8.8.4.4")
	r.net.HTTP("8.8.4.4", 80, helloHandler("origin"))
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "mirror.example.org", Ports: []int{80}}, "test"); err != nil {
		t.Fatal(err)
	}
	st, body, _ := get(t, r.client(), "http://mirror.example.org/debian/x")
	if st != 200 || body != "origin GET /debian/x" {
		t.Fatalf("got %d %q", st, body)
	}
	if got := r.net.Dialed; len(got) != 1 || got[0].String() != "8.8.4.4:80" {
		t.Fatalf("dialed %v", got)
	}
	// The name the host looked up is kept for the machine.
	m, _ := r.svc.MachineEgress("e", "web")
	if len(m.Lookups) != 1 || m.Lookups[0].Name != "mirror.example.org" {
		t.Fatalf("lookups %+v", m.Lookups)
	}
}

func TestFirstReachWaitsForAPerson(t *testing.T) {
	r := newRig(t, egress.Config{HoldSeconds: 20})
	r.net.Name("new.example.org", "8.8.8.8")
	r.net.HTTP("8.8.8.8", 80, helloHandler("origin"))
	type res struct {
		st   int
		body string
	}
	ch := make(chan res, 1)
	go func() {
		st, body, _ := get(t, r.client(), "http://new.example.org/a")
		ch <- res{st, body}
	}()
	p := r.waitPending(1)[0]
	if p.Destination != "new.example.org" || p.Port != 80 || p.Machines[0] != "web" || p.Attempts != 1 {
		t.Fatalf("the question is %+v", p)
	}
	select {
	case <-ch:
		t.Fatal("the request did not wait")
	case <-time.After(100 * time.Millisecond):
	}
	if _, err := r.svc.Decide("e", p.ID, provapi.EgressDecision{Decision: "allow", Scope: "once"}, "test"); err != nil {
		t.Fatal(err)
	}
	got := <-ch
	if got.st != 200 || got.body != "origin GET /a" {
		t.Fatalf("got %+v", got)
	}
	rules := r.svc.Rules("e")
	if len(rules) != 1 || !rules[0].Once || rules[0].ExpiresAt == nil || rules[0].Machine != "web" {
		t.Fatalf("the rule is %+v", rules)
	}
	// A second request does not ask again.
	if st, _, _ := get(t, r.client(), "http://new.example.org/b"); st != 200 {
		t.Fatal(st)
	}
	if n := len(r.waitPendingNone()); n != 0 {
		t.Fatalf("%d waiting", n)
	}
}

func (r *rig) waitPendingNone() []provapi.EgressPending {
	var w []provapi.EgressPending
	for _, p := range r.svc.PendingOf("e") {
		if p.State == "waiting" {
			w = append(w, p)
		}
	}
	return w
}

func TestDenyGivesAForbiddenAnswerThatSaysWhy(t *testing.T) {
	r := newRig(t, egress.Config{HoldSeconds: 20})
	r.net.Name("bad.example.org", "8.8.8.8")
	r.net.HTTP("8.8.8.8", 80, helloHandler("origin"))
	ch := make(chan http.Header, 1)
	stc := make(chan int, 1)
	go func() {
		st, _, h := get(t, r.client(), "http://bad.example.org/")
		stc <- st
		ch <- h
	}()
	p := r.waitPending(1)[0]
	if _, err := r.svc.Decide("e", p.ID, provapi.EgressDecision{Decision: "deny", Scope: "machine"}, "test"); err != nil {
		t.Fatal(err)
	}
	if st := <-stc; st != 403 {
		t.Fatalf("status %d", st)
	}
	if h := <-ch; h.Get("X-Wei-Egress") != "denied" {
		t.Fatalf("headers %v", h)
	}
	if len(r.net.Dialed) != 0 {
		t.Fatalf("dialed %v", r.net.Dialed)
	}
}

func TestNeverReachableIsRefusedBeforeAnyQuestion(t *testing.T) {
	r := newRig(t, egress.Config{})
	for _, target := range []string{"127.0.0.1:80", "10.1.2.3:443", "169.254.169.254:80", "[::1]:80", "192.168.0.1:22", "localhost:80", "[fe80::1]:80", "100.64.0.1:80", "[::ffff:127.0.0.1]:80"} {
		st, body, h := connectStatus(t, r, target)
		if st != 403 || h.Get("X-Wei-Egress") != "refused" {
			t.Errorf("%s: %d %q %v", target, st, body, h)
		}
	}
	if n := len(r.svc.PendingOf("e")); n != 0 {
		t.Errorf("%d questions were raised", n)
	}
	if len(r.net.Dialed) != 0 {
		t.Errorf("dialed %v", r.net.Dialed)
	}
}

// connectStatus sends CONNECT to the proxy and returns the status of the answer.
func connectStatus(t *testing.T, r *rig, target string) (int, string, http.Header) {
	t.Helper()
	c, err := net.Dial("tcp", r.guest.ProxyAddr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	resp, err := http.ReadResponse(bufioReader(c), nil)
	if err != nil {
		t.Fatalf("%s: %v", target, err)
	}
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

func TestARuleCannotAllowWhatIsNeverReachable(t *testing.T) {
	r := newRig(t, egress.Config{})
	for _, h := range []string{"10.0.0.0/8", "127.0.0.1", "192.168.0.0/16", "169.254.0.0/16", "100.64.0.0/10", "::1", "fe80::/10", "224.0.0.0/4", "localhost", "*.localhost", "printer.local"} {
		_, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: h}, "test")
		var re *egress.RefusedError
		if err == nil || !asRefused(err, &re) || re.Code != egress.CodeRefusedDestination {
			t.Errorf("a rule for %s was saved or failed otherwise: %v", h, err)
		}
	}
	// And the whole public internet can be allowed with `*`, and is not refused by itself.
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "*"}, "test"); err != nil {
		t.Fatal(err)
	}
	// With `*` allowed, the private addresses still are refused at connect time.
	st, _, h := connectStatus(t, r, "10.0.0.1:80")
	if st != 403 || h.Get("X-Wei-Egress") != "refused" {
		t.Fatalf("%d %v", st, h)
	}
}

func TestNameThatResolvesToAPrivateAddressIsRefused(t *testing.T) {
	r := newRig(t, egress.Config{})
	r.net.Name("rebind.example.org", "10.0.0.5", "127.0.0.1")
	r.net.Name("mixed.example.org", "10.0.0.5", "8.8.4.4")
	r.net.HTTP("8.8.4.4", 80, helloHandler("origin"))
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "*.example.org"}, "test"); err != nil {
		t.Fatal(err)
	}
	st, body, h := get(t, r.client(), "http://rebind.example.org/")
	if st != 403 || h.Get("X-Wei-Egress") != "refused" || !strings.Contains(body, "never reachable") {
		t.Fatalf("%d %q %v", st, body, h)
	}
	// A name with some private answers is dialed on the public one, never the private.
	st, body, _ = get(t, r.client(), "http://mixed.example.org/x")
	if st != 200 || body != "origin GET /x" {
		t.Fatalf("%d %q", st, body)
	}
	for _, d := range r.net.Dialed {
		if d.Addr().IsPrivate() || d.Addr().IsLoopback() {
			t.Fatalf("dialed %v", d)
		}
	}
}

func asRefused(err error, out **egress.RefusedError) bool {
	for err != nil {
		if re, ok := err.(*egress.RefusedError); ok {
			*out = re
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

func TestRestrictionsOnTLS(t *testing.T) {
	r := newRig(t, egress.Config{})
	r.net.Name("secure.example.org", "8.8.4.4")
	r.net.Name("other.example.org", "8.8.4.4")
	cert := testtls.Cert(t, "secure.example.org", "other.example.org")
	r.net.Listen("8.8.4.4", 443, func(c net.Conn) {
		defer c.Close()
		tc := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}})
		if tc.Handshake() != nil {
			return
		}
		_, _ = io.WriteString(tc, "hello from "+tc.ConnectionState().ServerName)
		tc.CloseWrite()
	})
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "secure.example.org", Ports: []int{443}}, "test"); err != nil {
		t.Fatal(err)
	}
	dial := func(connectTo, sni string) (string, error) {
		c, err := net.Dial("tcp", r.guest.ProxyAddr())
		if err != nil {
			return "", err
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", connectTo, connectTo)
		br := bufioReader(c)
		resp, err := http.ReadResponse(br, nil)
		if err != nil || resp.StatusCode != 200 {
			return "", fmt.Errorf("connect: %v %v", resp, err)
		}
		tc := tls.Client(&bufConn{Conn: c, r: br}, &tls.Config{ServerName: sni, InsecureSkipVerify: true})
		if err := tc.Handshake(); err != nil {
			return "", err
		}
		b, _ := io.ReadAll(tc)
		return string(b), nil
	}
	if got, err := dial("secure.example.org:443", "secure.example.org"); err != nil || got != "hello from secure.example.org" {
		t.Fatalf("the allowed name: %q %v", got, err)
	}
	// Allowed name in CONNECT, another name in the hello: closed (R2).
	if got, err := dial("secure.example.org:443", "other.example.org"); err == nil {
		t.Fatalf("a hello for another name went through: %q", got)
	}
	// Not TLS on port 443: closed (R1).
	c, err := net.Dial("tcp", r.guest.ProxyAddr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "CONNECT secure.example.org:443 HTTP/1.1\r\n\r\n")
	br := bufioReader(c)
	if resp, err := http.ReadResponse(br, nil); err != nil || resp.StatusCode != 200 {
		t.Fatal(resp, err)
	}
	io.WriteString(c, "GET / HTTP/1.1\r\nHost: secure.example.org\r\n\r\n")
	if b, _ := io.ReadAll(br); len(b) != 0 {
		t.Fatalf("something came back: %q", b)
	}
	ent := r.svc.Log("e", time.Time{}, 0)
	found := false
	r.svc.Flush()
	for _, e := range r.svc.Log("e", time.Time{}, 0) {
		if e.Kind == egress.LogRestrict {
			found = true
		}
	}
	_ = ent
	if !found {
		t.Fatal("no restriction in the log")
	}
}

type bufConn struct {
	net.Conn
	r io.Reader
}

func (b *bufConn) Read(p []byte) (int, error) { return b.r.Read(p) }

var _ = url.Parse
var _ sync.Mutex

type netipPrefix = netip.Prefix

func bufioReader(c net.Conn) *bufio.Reader { return bufio.NewReader(c) }

// The overview holds no rules, and the event stream sends it only when it differs from the one it sent last: so a change of the
// rules (made on the web, with the CLI, by an answer, or by a Vagrantfile) has to change the overview, or no window learns of it.
func TestOverviewChangesWhenARuleDoes(t *testing.T) {
	r := newRig(t, egress.Config{})
	seen := r.svc.Overview().RulesRevision
	changed := func(what string) {
		t.Helper()
		got := r.svc.Overview().RulesRevision
		if got == seen {
			t.Errorf("%s: the overview did not change (rules_revision %d)", what, got)
		}
		seen = got
	}
	ch, cancel := r.svc.Subscribe()
	defer cancel()
	added, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "a.example.org", Ports: []int{443}}, "test")
	if err != nil {
		t.Fatal(err)
	}
	changed("AddRule")
	select {
	case <-ch:
	default:
		t.Error("AddRule did not tell the subscribers")
	}
	if _, err := r.svc.UpdateRule("e", added.ID, provapi.EgressRuleRequest{Host: "b.example.org", Ports: []int{443}}, "test"); err != nil {
		t.Fatal(err)
	}
	changed("UpdateRule")
	if err := r.svc.DeleteRule("e", added.ID, "test"); err != nil {
		t.Fatal(err)
	}
	changed("DeleteRule")
	if err := r.svc.DeleteRule("e", added.ID, "test"); err != nil {
		t.Fatal(err)
	}
	if got := r.svc.Overview().RulesRevision; got != seen {
		t.Errorf("deleting a rule that is gone changed the overview: %d", got)
	}
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "c.example.org"}, "test"); err != nil {
		t.Fatal(err)
	}
	changed("AddRule again")
	if n := r.svc.ForgetPersonal("e", "test"); n != 1 {
		t.Fatalf("forgot %d", n)
	}
	changed("ForgetPersonal")
	r.svc.SyncSpec("e", map[string][]provapi.EgressRuleSpec{"": {{Host: "d.example.org"}}}, nil)
	changed("SyncSpec")
	// a use of a rule is no change of the rules
	for _, ru := range r.svc.Rules("e") {
		r.svc.Policy().Hit(ru.ID)
	}
	if got := r.svc.Overview().RulesRevision; got != seen {
		t.Errorf("a use of a rule changed the overview: %d", got)
	}
}
