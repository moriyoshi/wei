package egress_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/egress"
	"github.com/moriyoshi/wei/internal/egress/egresstest"
)

// trig is a service with two machines that have the transparent way out. The "gateway" is 127.0.0.1, and the machines are 127.0.0.2
// and 127.0.0.3: a program of a machine connects from its address, which loopback allows. Where a connection was going is what the
// test says (the fake of SO_ORIGINAL_DST).
type trig struct {
	t      *testing.T
	svc    *egress.Service
	host   *egresstest.Host
	net    *egresstest.Internet
	conn   int
	dns    int
	mu     sync.Mutex
	orig   map[string]netip.AddrPort // by the source address of the connection
	origEr map[string]error
	wait   time.Duration // how long a query waits for an answer (0: 20 s)
}

// handedOut keeps freePort from giving one port twice in a process: a port that was free a moment ago is free again, and two services of two
// tests (or the TCP port and the DNS port of one) would bind it.
var (
	handedOutMu sync.Mutex
	handedOut   = map[int]bool{}
)

// freePort picks a port of the loopback that is free for TCP and for UDP (the DNS gateway takes both of one number), and not one of those
// already given in this process. The service binds it later, so another process may take it in between; the service tries again at every
// reconcile, which makes up for that.
func freePort(t *testing.T) int {
	t.Helper()
	for range 50 {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := l.Addr().(*net.TCPAddr).Port
		u, uerr := net.ListenPacket("udp", fmt.Sprintf("127.0.0.1:%d", port))
		if uerr == nil {
			u.Close()
		}
		l.Close()
		handedOutMu.Lock()
		taken := handedOut[port]
		if uerr == nil && !taken {
			handedOut[port] = true
		}
		handedOutMu.Unlock()
		if uerr == nil && !taken {
			return port
		}
	}
	t.Fatal("no port that is free for TCP and UDP")
	return 0
}

func newTrig(t *testing.T, cfg egress.Config, mod ...func(*egresstest.Host)) *trig {
	t.Helper()
	return newTrigWith(t, cfg, nil, mod...)
}

// newTrigWith is newTrig with the certificate manager of the environment (nil: none).
func newTrigWith(t *testing.T, cfg egress.Config, auth *egresstest.Authority, mod ...func(*egresstest.Host)) *trig {
	t.Helper()
	return newTrigFull(t, cfg, auth, nil, mod...)
}

// newTrigClock is newTrig with the service's clock (nil: the real one), which the tests of rates and mutes move.
func newTrigClock(t *testing.T, cfg egress.Config, now func() time.Time, mod ...func(*egresstest.Host)) *trig {
	t.Helper()
	return newTrigFull(t, cfg, nil, now, mod...)
}

func newTrigFull(t *testing.T, cfg egress.Config, auth *egresstest.Authority, now func() time.Time, mod ...func(*egresstest.Host)) *trig {
	t.Helper()
	r := &trig{t: t, host: egresstest.NewHost(t), net: egresstest.NewInternet(t), orig: map[string]netip.AddrPort{}, origEr: map[string]error{}}
	for _, m := range mod {
		m(r.host)
	}
	r.host.AddTransparent("e", "web", "127.0.0.1", "127.0.0.2")
	r.host.AddTransparent("e", "db", "127.0.0.1", "127.0.0.3")
	ref := egress.NewRefuserWith(func() []netip.Prefix { return nil })
	cfg.Enabled, cfg.Ask = true, true
	r.conn, r.dns = freePort(t), freePort(t)
	opts := egress.Options{Config: cfg, Host: r.host, Refuser: ref, Now: now, Dialer: r.net.Dialer(ref), ReconcileEvery: 30 * time.Millisecond, Dir: t.TempDir(),
		TransparentPort: r.conn, TransparentDNSPort: r.dns,
		OrigDst: func(c *net.TCPConn) (netip.AddrPort, error) {
			k := c.RemoteAddr().(*net.TCPAddr).IP.String()
			r.mu.Lock()
			defer r.mu.Unlock()
			if err := r.origEr[k]; err != nil {
				return netip.AddrPort{}, err
			}
			return r.orig[k], nil
		}}
	if auth != nil {
		opts.Authority = auth
	}
	svc, err := egress.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	r.svc = svc
	svc.Start(context.Background())
	t.Cleanup(svc.Close)
	r.waitState("web", "ok")
	r.waitState("db", "ok")
	// the listeners are opened at the reconcile after the machines are seen
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", r.conn), time.Second); err == nil {
			c.Close()
			return r
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the daemon does not listen on the gateway")
	return nil
}

func (r *trig) waitState(machine, want string) {
	r.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if m, ok := r.svc.MachineEgress("e", machine); ok && m.State == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	m, _ := r.svc.MachineEgress("e", machine)
	r.t.Fatalf("%s did not get to state %s: %+v", machine, want, m)
}

// to says that the next connection from the address was going to dst.
func (r *trig) to(src, dst string) {
	r.mu.Lock()
	r.orig[src] = netip.MustParseAddrPort(dst)
	delete(r.origEr, src)
	r.mu.Unlock()
}

// dial is a program of a machine connecting to the gateway's port (the firewall's redirect, in effect).
func (r *trig) dial(src string) (net.Conn, error) {
	d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(src)}, Timeout: 5 * time.Second}
	return d.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", r.conn))
}

func (r *trig) get(src, dst, host, path string) (int, string, error) {
	r.to(src, dst)
	c, err := r.dial(src)
	if err != nil {
		return 0, "", err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", path, host)
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), nil
}

func (r *trig) waitPending(n int) []provapi.EgressPending {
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

// query is a DNS request of a program of a machine, to the resolver port of the gateway.
func (r *trig) query(src, name string, typ dnsmessage.Type, tcp bool) (dnsmessage.RCode, []netip.Addr, bool) {
	r.t.Helper()
	n, _ := dnsmessage.NewName(strings.TrimSuffix(name, ".") + ".")
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 77, RecursionDesired: true})
	_ = b.StartQuestions()
	_ = b.Question(dnsmessage.Question{Name: n, Type: typ, Class: dnsmessage.ClassINET})
	msg, err := b.Finish()
	if err != nil {
		r.t.Fatal(err)
	}
	var resp []byte
	wait := r.wait
	if wait == 0 {
		wait = 20 * time.Second
	}
	if tcp {
		d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(src)}, Timeout: 5 * time.Second}
		c, err := d.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", r.dns))
		if err != nil {
			r.t.Fatal(err)
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(wait))
		_, _ = c.Write(append([]byte{byte(len(msg) >> 8), byte(len(msg))}, msg...))
		var l [2]byte
		if _, err := io.ReadFull(c, l[:]); err != nil {
			return 0, nil, false
		}
		resp = make([]byte, int(l[0])<<8|int(l[1]))
		if _, err := io.ReadFull(c, resp); err != nil {
			return 0, nil, false
		}
	} else {
		c, err := net.DialUDP("udp", &net.UDPAddr{IP: net.ParseIP(src)}, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: r.dns})
		if err != nil {
			r.t.Fatal(err)
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(wait))
		_, _ = c.Write(msg)
		buf := make([]byte, 4096)
		n, err := c.Read(buf)
		if err != nil {
			return 0, nil, false
		}
		resp = buf[:n]
	}
	var p dnsmessage.Parser
	h, err := p.Start(resp)
	if err != nil || h.ID != 77 || !h.Response {
		r.t.Fatalf("a bad answer: %v %+v", err, h)
	}
	_ = p.SkipAllQuestions()
	var out []netip.Addr
	for {
		a, err := p.Answer()
		if err != nil {
			break
		}
		switch body := a.Body.(type) {
		case *dnsmessage.AResource:
			out = append(out, netip.AddrFrom4(body.A))
		case *dnsmessage.AAAAResource:
			out = append(out, netip.AddrFrom16(body.AAAA))
		}
	}
	return h.RCode, out, true
}

func TestTransparentRuleLetsAProgramWithNoSettingsThrough(t *testing.T) {
	r := newTrig(t, egress.Config{})
	r.net.Name("mirror.example.org", "8.8.4.4")
	r.net.HTTP("8.8.4.4", 80, helloHandler("origin"))
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "mirror.example.org", Ports: []int{80}}, "test"); err != nil {
		t.Fatal(err)
	}
	// The program looks the name up (the host answers: the name is allowed), and connects to the address it got, which the
	// firewall redirects here, with the address as where it was going.
	rc, addrs, ok := r.query("127.0.0.2", "mirror.example.org", dnsmessage.TypeA, false)
	if !ok || rc != dnsmessage.RCodeSuccess || len(addrs) != 1 || addrs[0].String() != "8.8.4.4" {
		t.Fatalf("lookup: %v %v %v", ok, rc, addrs)
	}
	st, body, err := r.get("127.0.0.2", "8.8.4.4:80", "mirror.example.org", "/debian/x")
	if err != nil || st != 200 || body != "origin GET /debian/x" {
		t.Fatalf("got %d %q %v", st, body, err)
	}
	m, _ := r.svc.MachineEgress("e", "web")
	if m.Via != provapi.EgressTransparent || m.State != "ok" || m.Gateway != "127.0.0.1" || m.Counters.Allowed != 1 {
		t.Errorf("%+v", m)
	}
	if len(m.Lookups) != 1 || m.Lookups[0].Name != "mirror.example.org" {
		t.Errorf("the ring: %+v", m.Lookups)
	}
}

func TestTransparentFirstReachWaitsThenIsAllowedOrReset(t *testing.T) {
	r := newTrig(t, egress.Config{HoldSeconds: 30})
	r.net.HTTP("8.8.8.8", 80, helloHandler("origin"))
	type res struct {
		st   int
		body string
		err  error
	}
	ch := make(chan res, 1)
	go func() {
		st, body, err := r.get("127.0.0.2", "8.8.8.8:80", "x", "/a")
		ch <- res{st, body, err}
	}()
	p := r.waitPending(1)[0]
	if p.Port != 80 || p.Via != "transparent" || p.Kind != "connect" || p.Program != nil || p.Address != "8.8.8.8" || p.Machines[0] != "web" {
		t.Fatalf("%+v", p)
	}
	select {
	case x := <-ch:
		t.Fatalf("the connection did not wait: %+v", x)
	case <-time.After(300 * time.Millisecond):
	}
	if _, err := r.svc.Decide("e", p.ID, provapi.EgressDecision{Decision: "allow", Scope: "machine"}, "me"); err != nil {
		t.Fatal(err)
	}
	x := <-ch
	if x.err != nil || x.st != 200 || x.body != "origin GET /a" {
		t.Fatalf("%+v", x)
	}
	// Another destination, denied: the connection is reset.
	r.net.HTTP("8.8.4.4", 80, helloHandler("never"))
	errc := make(chan error, 1)
	go func() {
		_, _, err := r.get("127.0.0.2", "8.8.4.4:80", "x", "/b")
		errc <- err
	}()
	q := r.waitPending(1)[0]
	if _, err := r.svc.Decide("e", q.ID, provapi.EgressDecision{Decision: "deny", Scope: "machine"}, "me"); err != nil {
		t.Fatal(err)
	}
	if err := <-errc; err == nil {
		t.Error("a denied connection got an answer")
	} else if !strings.Contains(err.Error(), "reset") && !errors.Is(err, io.EOF) {
		t.Errorf("not a reset: %v", err)
	}
	if len(r.net.Dialed) != 1 {
		t.Errorf("dialed %v", r.net.Dialed)
	}
}

func TestTransparentOneMachineCannotUseAnothersApprovalNorAnUnknownSource(t *testing.T) {
	r := newTrig(t, egress.Config{HoldSeconds: 1})
	r.net.HTTP("8.8.8.8", 80, helloHandler("origin"))
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Machine: "db", Host: "8.8.8.8", Ports: []int{80}}, "test"); err != nil {
		t.Fatal(err)
	}
	if st, _, err := r.get("127.0.0.3", "8.8.8.8:80", "x", "/"); err != nil || st != 200 {
		t.Fatalf("db: %d %v", st, err)
	}
	// web has no rule: it is asked about (and nobody answers within the hold time).
	if _, _, err := r.get("127.0.0.2", "8.8.8.8:80", "x", "/"); err == nil {
		t.Fatal("web used db's rule")
	}
	// An address that is no machine's (a guest that took another one; the firewall drops those before they get here) gets nothing
	// and asks nothing.
	before := len(r.svc.PendingOf("e"))
	if _, _, err := r.get("127.0.0.9", "8.8.8.8:80", "x", "/"); err == nil {
		t.Fatal("a stranger was served")
	}
	if len(r.svc.PendingOf("e")) != before {
		t.Error("a stranger raised a question")
	}
}

func TestTransparentNeverReachableAndNotRedirected(t *testing.T) {
	r := newTrig(t, egress.Config{})
	for _, dst := range []string{"10.0.0.5:80", "127.0.0.1:22", "169.254.169.254:80"} {
		if _, _, err := r.get("127.0.0.2", dst, "x", "/"); err == nil {
			t.Errorf("%s: served", dst)
		}
	}
	if n := len(r.svc.PendingOf("e")); n != 0 {
		t.Errorf("%d questions for destinations that are never reachable", n)
	}
	m, _ := r.svc.MachineEgress("e", "web")
	if m.Counters.Refused != 3 {
		t.Errorf("%+v", m.Counters)
	}
	// A connection to the gateway itself was not redirected: the kernel has no original destination.
	r.mu.Lock()
	r.origEr["127.0.0.2"] = errors.New("not redirected")
	r.mu.Unlock()
	probe := func() {
		c, err := r.dial("127.0.0.2")
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := c.Read(make([]byte, 1)); err == nil {
			t.Error("a connection that was not redirected was kept")
		}
	}
	probe()
	// With connection tracking the kernel says that the connection was going where it came: the gateway's own port.
	r.to("127.0.0.2", fmt.Sprintf("127.0.0.1:%d", r.conn))
	probe()
}

func TestTransparentRestrictionsApplyToATransparentConnection(t *testing.T) {
	r := newTrig(t, egress.Config{})
	r.net.HTTP("8.8.4.4", 80, helloHandler("origin"))
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "8.8.4.4", Ports: []int{80}, Protocol: "http", Methods: []string{"GET"}, PathPrefixes: []string{"/ok"}}, "t"); err != nil {
		t.Fatal(err)
	}
	if st, body, err := r.get("127.0.0.2", "8.8.4.4:80", "x", "/ok/a"); err != nil || st != 200 || body != "origin GET /ok/a" {
		t.Fatalf("%d %q %v", st, body, err)
	}
	if st, _, err := r.get("127.0.0.2", "8.8.4.4:80", "x", "/etc/passwd"); err != nil || st != 403 {
		t.Fatalf("a path outside the prefixes: %d %v", st, err)
	}
	// counted when the relay ends, which is after the program has closed its side
	deadline := time.Now().Add(5 * time.Second)
	for {
		m, _ := r.svc.MachineEgress("e", "web")
		if m.Counters.Restricted == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%+v", m.Counters)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestResolverAnswersAllowedNamesAndNXDOMAINForDenied(t *testing.T) {
	r := newTrig(t, egress.Config{})
	r.net.Name("ok.example.org", "8.8.4.4", "2001:4860:4860::8888")
	r.net.Name("bad.example.org", "8.8.8.8")
	r.net.Name("rebind.example.org", "10.0.0.5")
	r.net.Name("mixed.example.org", "10.0.0.5", "8.8.4.4")
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "*.example.org", Ports: []int{443}}, "t"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "bad.example.org", Action: "deny"}, "t"); err != nil {
		t.Fatal(err)
	}
	// A rule that lists a port allows the name whatever the port (the machine asks for a name before it connects).
	for _, tcp := range []bool{false, true} {
		rc, a, ok := r.query("127.0.0.2", "ok.example.org", dnsmessage.TypeA, tcp)
		if !ok || rc != dnsmessage.RCodeSuccess || len(a) != 1 || a[0].String() != "8.8.4.4" {
			t.Errorf("A (tcp %v): %v %v %v", tcp, ok, rc, a)
		}
		rc, a, ok = r.query("127.0.0.2", "ok.example.org", dnsmessage.TypeAAAA, tcp)
		if !ok || rc != dnsmessage.RCodeSuccess || len(a) != 1 || !a[0].Is6() {
			t.Errorf("AAAA (tcp %v): %v %v %v", tcp, ok, rc, a)
		}
	}
	if rc, _, ok := r.query("127.0.0.2", "bad.example.org", dnsmessage.TypeA, false); !ok || rc != dnsmessage.RCodeNameError {
		t.Errorf("denied: %v %v", ok, rc)
	}
	// Never an address that is never reachable: the machine does not learn it.
	if rc, _, ok := r.query("127.0.0.2", "rebind.example.org", dnsmessage.TypeA, false); !ok || rc != dnsmessage.RCodeNameError {
		t.Errorf("rebinding: %v %v", ok, rc)
	}
	rc, a, ok := r.query("127.0.0.2", "mixed.example.org", dnsmessage.TypeA, false)
	if !ok || rc != dnsmessage.RCodeSuccess || len(a) != 1 || a[0].String() != "8.8.4.4" {
		t.Errorf("mixed: %v %v %v", ok, rc, a)
	}
	// Types that are not carried, and names that mean nothing here.
	for _, typ := range []dnsmessage.Type{dnsmessage.TypeTXT, dnsmessage.TypeMX, dnsmessage.TypePTR, dnsmessage.TypeNS, dnsmessage.TypeALL} {
		if rc, _, ok := r.query("127.0.0.2", "ok.example.org", typ, false); !ok || rc != dnsmessage.RCodeRefused {
			t.Errorf("type %v: %v %v", typ, ok, rc)
		}
	}
	if rc, a, ok := r.query("127.0.0.2", "ok.example.org", dnsmessage.TypeHTTPS, false); !ok || rc != dnsmessage.RCodeSuccess || len(a) != 0 {
		t.Errorf("HTTPS: %v %v %v", ok, rc, a)
	}
	for _, n := range []string{"intranet", "printer.local", "localhost", "x.internal", "1.0.0.127.in-addr.arpa"} {
		if rc, _, ok := r.query("127.0.0.2", n, dnsmessage.TypeA, false); !ok || rc != dnsmessage.RCodeNameError {
			t.Errorf("%s: %v %v", n, ok, rc)
		}
	}
	if n := len(r.svc.PendingOf("e")); n != 0 {
		t.Errorf("%d questions for names that the rules or the table of refusals decide", n)
	}
	// Every answer is in the machine's ring, which names a connection to the address afterwards.
	m, _ := r.svc.MachineEgress("e", "web")
	names := map[string]bool{}
	for _, l := range m.Lookups {
		names[l.Name] = true
	}
	if !names["ok.example.org"] || !names["mixed.example.org"] || names["bad.example.org"] || names["rebind.example.org"] {
		t.Errorf("%+v", m.Lookups)
	}
	if m2, _ := r.svc.MachineEgress("e", "db"); len(m2.Lookups) != 0 {
		t.Errorf("another machine's ring: %+v", m2.Lookups)
	}
	// A stranger gets no answer at all.
	r.wait = 500 * time.Millisecond
	if _, _, ok := r.query("127.0.0.9", "ok.example.org", dnsmessage.TypeA, false); ok {
		t.Error("a stranger was answered")
	}
}

func TestResolverAsksAboutAnUnknownNameAndTheAnswerWaits(t *testing.T) {
	r := newTrig(t, egress.Config{HoldSeconds: 30})
	r.net.Name("new.example.org", "8.8.8.8")
	type ans struct {
		rc dnsmessage.RCode
		a  []netip.Addr
		ok bool
	}
	ch := make(chan ans, 1)
	go func() {
		rc, a, ok := r.query("127.0.0.2", "new.example.org", dnsmessage.TypeA, false)
		ch <- ans{rc, a, ok}
	}()
	p := r.waitPending(1)[0]
	// The question is about the name, not a port, and the way out is said.
	if p.Kind != "dns" || p.Port != 0 || p.Destination != "new.example.org" || p.Via != "transparent" {
		t.Fatalf("%+v", p)
	}
	for _, s := range p.Suggestions {
		if len(s.Ports) != 0 {
			t.Errorf("a suggestion with a port for a lookup: %+v", s)
		}
	}
	select {
	case <-ch:
		t.Fatal("the answer did not wait")
	case <-time.After(300 * time.Millisecond):
	}
	res, err := r.svc.Decide("e", p.ID, provapi.EgressDecision{Decision: "allow", Scope: "environment"}, "me")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rules) != 1 || len(res.Rules[0].Ports) != 0 || res.Rules[0].Host != "new.example.org" {
		t.Errorf("the rule of an answer: %+v", res.Rules)
	}
	if x := <-ch; !x.ok || x.rc != dnsmessage.RCodeSuccess || len(x.a) != 1 || x.a[0].String() != "8.8.8.8" {
		t.Errorf("%+v", x)
	}
	// The same name is now allowed for the other machine too (the rule is the environment's).
	if rc, a, ok := r.query("127.0.0.3", "new.example.org", dnsmessage.TypeA, false); !ok || rc != dnsmessage.RCodeSuccess || len(a) != 1 {
		t.Errorf("db: %v %v %v", ok, rc, a)
	}
	// A denied name: NXDOMAIN, and the name is not resolved.
	r.net.Name("no.example.org", "8.8.4.4")
	go func() {
		rc, a, ok := r.query("127.0.0.2", "no.example.org", dnsmessage.TypeA, false)
		ch <- ans{rc, a, ok}
	}()
	q := r.waitPending(1)[0]
	if _, err := r.svc.Decide("e", q.ID, provapi.EgressDecision{Decision: "deny", Scope: "machine"}, "me"); err != nil {
		t.Fatal(err)
	}
	if x := <-ch; !x.ok || x.rc != dnsmessage.RCodeNameError || len(x.a) != 0 {
		t.Errorf("%+v", x)
	}
	if m, _ := r.svc.MachineEgress("e", "web"); func() bool {
		for _, l := range m.Lookups {
			if l.Name == "no.example.org" {
				return true
			}
		}
		return false
	}() {
		t.Error("a denied name is in the ring")
	}
}

func TestResolverNobodyAnswersAndNobodyIsAsked(t *testing.T) {
	r := newTrig(t, egress.Config{HoldSeconds: 1})
	r.net.Name("quiet.example.org", "8.8.8.8")
	// Nobody answers in the hold time: a temporary failure, which a resolver may retry.
	if rc, _, ok := r.query("127.0.0.2", "quiet.example.org", dnsmessage.TypeA, false); !ok || rc != dnsmessage.RCodeServerFailure {
		t.Errorf("%v %v", ok, rc)
	}
	// With asking turned off for the machine, an unknown name is NXDOMAIN at once.
	r.svc.Policy().SetAsk("e", "db", false)
	start := time.Now()
	if rc, _, ok := r.query("127.0.0.3", "quiet2.example.org", dnsmessage.TypeA, false); !ok || rc != dnsmessage.RCodeNameError || time.Since(start) > 900*time.Millisecond {
		t.Errorf("%v %v %v", ok, rc, time.Since(start))
	}
}

func TestResolverIsRateLimited(t *testing.T) {
	r := newTrig(t, egress.Config{})
	r.net.Name("ok.example.org", "8.8.4.4")
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "ok.example.org"}, "t"); err != nil {
		t.Fatal(err)
	}
	c, err := net.DialUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.2")}, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: r.dns})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	n, _ := dnsmessage.NewName("ok.example.org.")
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 1, RecursionDesired: true})
	_ = b.StartQuestions()
	_ = b.Question(dnsmessage.Question{Name: n, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET})
	msg, _ := b.Finish()
	for i := 0; i < 400; i++ {
		_, _ = c.Write(msg)
	}
	got := 0
	buf := make([]byte, 512)
	for {
		_ = c.SetReadDeadline(time.Now().Add(700 * time.Millisecond))
		if _, err := c.Read(buf); err != nil {
			break
		}
		got++
	}
	if got == 0 || got >= 400 {
		t.Errorf("%d of 400 queries answered: the burst is 100 (a few more as the bucket fills)", got)
	}
}

func TestTransparentStatesAndWhyItIsDown(t *testing.T) {
	t.Run("an agent that is too old leaves the machine down, with the way to fix it", func(t *testing.T) {
		r := &trig{}
		_ = r
		h := egresstest.NewHost(t)
		h.TransparentErr = host.ErrAgentTooOld
		h.AddTransparent("e", "web", "127.0.0.1", "127.0.0.2")
		svc, err := egress.New(egress.Options{Config: egress.Config{Enabled: true, Ask: true}, Host: h, ReconcileEvery: 30 * time.Millisecond,
			TransparentPort: freePort(t), TransparentDNSPort: freePort(t)})
		if err != nil {
			t.Fatal(err)
		}
		svc.Start(context.Background())
		defer svc.Close()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if m, _ := svc.MachineEgress("e", "web"); m.State == "down" {
				if !strings.Contains(m.Reason, "update the agent") {
					t.Errorf("%+v", m)
				}
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		m, _ := svc.MachineEgress("e", "web")
		t.Fatalf("%+v", m)
	})
	t.Run("a kernel that lacks a part names it", func(t *testing.T) {
		h := egresstest.NewHost(t)
		h.Unavailable = "the kernel lacks nft_redir (the redirect)"
		h.AddTransparent("e", "web", "127.0.0.1", "127.0.0.2")
		svc, err := egress.New(egress.Options{Config: egress.Config{Enabled: true, Ask: true}, Host: h, ReconcileEvery: 30 * time.Millisecond,
			TransparentPort: freePort(t), TransparentDNSPort: freePort(t)})
		if err != nil {
			t.Fatal(err)
		}
		svc.Start(context.Background())
		defer svc.Close()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if m, _ := svc.MachineEgress("e", "web"); m.State == "down" {
				if !strings.Contains(m.Reason, "nft_redir") {
					t.Errorf("%+v", m)
				}
				// The daemon refuses the way out in a spec, naming the field and the part.
				o := svc.Options()
				if !strings.Contains(o.TransparentUnavailable, "nft_redir") {
					t.Errorf("%+v", o)
				}
				if ov := svc.Overview(); ov.Helper.State != "unsupported" || !strings.Contains(ov.Helper.Message, "nft_redir") {
					t.Errorf("%+v", ov.Helper)
				}
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("never down")
	})
	t.Run("a host that can filter and not route says so, in the options of a spec and in the helper's message", func(t *testing.T) {
		h := egresstest.NewHost(t)
		h.RoutedUnavailable = "the host lacks ipv4_forwarding_sysctl (the forwarding switch of the bridge)"
		svc, err := egress.New(egress.Options{Config: egress.Config{Enabled: true, Ask: true}, Host: h, ReconcileEvery: 30 * time.Millisecond,
			TransparentPort: freePort(t), TransparentDNSPort: freePort(t)})
		if err != nil {
			t.Fatal(err)
		}
		svc.Start(context.Background())
		defer svc.Close()
		o := svc.Options()
		if o.PeerFilterUnavailable != "" || !strings.Contains(o.PeerRoutedUnavailable, "ipv4_forwarding_sysctl") {
			t.Errorf("%+v", o)
		}
		if ov := svc.Overview(); ov.Helper.State != "ok" || !strings.Contains(ov.Helper.Message, "Routed peers are not available") || !strings.Contains(ov.Helper.Message, "ipv4_forwarding_sysctl") {
			t.Errorf("%+v", ov.Helper)
		}
	})
	t.Run("a machine that is told its route says ok and the daemon was told once", func(t *testing.T) {
		r := newTrig(t, egress.Config{})
		if len(r.host.Told) < 2 {
			t.Errorf("told %v", r.host.Told)
		}
		if ov := r.svc.Overview(); ov.Helper.State != "ok" || len(ov.Settings.AllowVia) != 2 {
			t.Errorf("%+v", ov)
		}
	})
}

// A reconcile that was already running when the service closed must not open the gateway again: nobody would close its listeners, and
// Close (or the test cleanup that calls it) would wait for their goroutines for ever.
func TestAReconcileThatStraddlesCloseOpensNoGateway(t *testing.T) {
	r := newTrig(t, egress.Config{})
	infos, err := r.host.Machines(context.Background())
	if err != nil || len(infos) == 0 {
		t.Fatalf("machines: %v %v", infos, err)
	}
	r.svc.Close()
	// The reconcile that read the machines before Close goes on to the gateways after it.
	egress.SyncGatewaysForTest(r.svc, context.Background(), infos)
	if c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", r.conn), time.Second); err == nil {
		c.Close()
		t.Fatal("a gateway was opened after the service closed")
	}
}
