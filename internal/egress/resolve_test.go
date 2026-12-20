package egress_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/egress"
)

// The host's end of the resolver's control session (resolve.go): a question is a line, the answer is a line, and a name is judged exactly as
// the transparent way out's own DNS judges it.

func q(name string, typ dnsmessage.Type) api.ResolverQuestion {
	return api.ResolverQuestion{Name: name, Type: int(typ)}
}

func addrStrings(as []netip.Addr) []string {
	var out []string
	for _, a := range as {
		out = append(out, a.String())
	}
	sort.Strings(out)
	return out
}

// The table of names runs through both paths, the gateway's DNS (UDP and TCP, as a program of the machine asks it) and the question of the
// machine's resolver, and compares what comes out: the same rcode, the same addresses.
func TestTheQuestionIsJudgedAsTheGatewaysDNSJudgesIt(t *testing.T) {
	for _, gate := range []string{egress.GateStrict, egress.GateConnect} {
		t.Run(gate, func(t *testing.T) {
			// The two paths share a machine's bucket of lookups; a clock that moves a second for every case keeps it full.
			var cmu sync.Mutex
			clock := time.Now()
			now := func() time.Time { cmu.Lock(); defer cmu.Unlock(); return clock }
			tick := func() { cmu.Lock(); clock = clock.Add(time.Second); cmu.Unlock() }
			r := newTrigClock(t, egress.Config{DNSGate: gate, HoldSeconds: 5}, now)
			r.wait = 8 * time.Second
			r.net.Name("ok.example.org", "8.8.4.4", "2001:4860:4860::8888")
			r.net.Name("v4only.example.org", "8.8.8.8")
			r.net.Name("bad.example.org", "8.8.8.8")
			r.net.Name("rebind.example.org", "10.0.0.5")
			r.net.Name("mixed.example.org", "10.0.0.5", "8.8.4.4")
			r.net.Name("unknown.example.net", "1.1.1.1")
			r.net.Name("cdn.example.com", "9.9.9.9", "9.9.9.10")
			for _, rule := range []provapi.EgressRuleRequest{
				{Host: "*.example.org", Ports: []int{443}},
				{Host: "bad.example.org", Action: "deny"},
				{Host: "cdn.example.com"},
				{Host: "blocked.example.net", Action: "deny", Ports: []int{25}},
			} {
				if _, err := r.svc.AddRule("e", rule, "t"); err != nil {
					t.Fatal(err)
				}
			}
			// db is a machine that nobody is asked about: a name that no rule covers is refused.
			r.svc.Policy().SetAsk("e", "db", false)
			cases := []struct {
				machine, src, name string
				typ                dnsmessage.Type
			}{
				{"web", "127.0.0.2", "ok.example.org", dnsmessage.TypeA},
				{"web", "127.0.0.2", "ok.example.org", dnsmessage.TypeAAAA},
				{"web", "127.0.0.2", "v4only.example.org", dnsmessage.TypeAAAA},
				{"web", "127.0.0.2", "v4only.example.org", dnsmessage.TypeA},
				{"web", "127.0.0.2", "ok.example.org", dnsmessage.TypeHTTPS},
				{"web", "127.0.0.2", "ok.example.org", dnsmessage.TypeSVCB},
				{"web", "127.0.0.2", "ok.example.org", dnsmessage.TypeCNAME},
				{"web", "127.0.0.2", "bad.example.org", dnsmessage.TypeA},
				{"web", "127.0.0.2", "bad.example.org", dnsmessage.TypeHTTPS},
				{"web", "127.0.0.2", "rebind.example.org", dnsmessage.TypeA},
				{"web", "127.0.0.2", "mixed.example.org", dnsmessage.TypeA},
				{"web", "127.0.0.2", "cdn.example.com", dnsmessage.TypeA},
				{"web", "127.0.0.2", "nothere.example.org", dnsmessage.TypeA},
				{"web", "127.0.0.2", "intranet", dnsmessage.TypeA},
				{"web", "127.0.0.2", "localhost", dnsmessage.TypeA},
				{"web", "127.0.0.2", "printer.local", dnsmessage.TypeA},
				{"web", "127.0.0.2", "x.internal", dnsmessage.TypeA},
				{"web", "127.0.0.2", "1.0.0.127.in-addr.arpa", dnsmessage.TypeA},
				{"web", "127.0.0.2", "_dmarc.example.org", dnsmessage.TypeA},
				{"web", "127.0.0.2", "ok.example.org", dnsmessage.TypeTXT},
				{"web", "127.0.0.2", "ok.example.org", dnsmessage.TypeMX},
				{"web", "127.0.0.2", "ok.example.org", dnsmessage.TypeALL},
				{"web", "127.0.0.2", "ok.example.org", dnsmessage.TypeNS},
				{"web", "127.0.0.2", "ok.example.org", dnsmessage.TypePTR},
				{"web", "127.0.0.2", "ok.example.org", dnsmessage.TypeSRV},
				// a machine that is not asked about: an unknown name is refused, and a name a rule covers is allowed
				{"db", "127.0.0.3", "unknown.example.net", dnsmessage.TypeA},
				{"db", "127.0.0.3", "ok.example.org", dnsmessage.TypeA},
				{"db", "127.0.0.3", "blocked.example.net", dnsmessage.TypeA},
			}
			if gate == egress.GateConnect {
				// no question for an unknown name: it is looked up
				cases = append(cases, struct {
					machine, src, name string
					typ                dnsmessage.Type
				}{"web", "127.0.0.2", "unknown.example.net", dnsmessage.TypeA})
			}
			for _, c := range cases {
				for _, tcp := range []bool{false, true} {
					tick()
					rc, addrs, ok := r.query(c.src, c.name, c.typ, tcp)
					if !ok {
						t.Fatalf("%s %s %v tcp=%v: the gateway did not answer", c.machine, c.name, c.typ, tcp)
					}
					got := r.svc.ResolveFor(context.Background(), "e", c.machine, q(c.name, c.typ))
					if got.Drop {
						t.Fatalf("%s %s %v: dropped", c.machine, c.name, c.typ)
					}
					sort.Strings(got.Addrs)
					if got.RCode != int(rc) || !slices.Equal(got.Addrs, addrStrings(addrs)) && !(len(got.Addrs) == 0 && len(addrs) == 0) {
						t.Errorf("%s %s %v: the gateway says %v %v, the question says %d %v (%s)", c.machine, c.name, c.typ, rc, addrStrings(addrs), got.RCode, got.Addrs, got.Why)
					}
					if got.RCode != 0 && got.RCode != 2 && got.RCode != 3 && got.RCode != 5 {
						t.Errorf("%s %v: rcode %d is not one the line carries", c.name, c.typ, got.RCode)
					}
					if err := got.Check(); err != nil {
						t.Errorf("%s %v: the host's own line does not pass the agent's check: %v", c.name, c.typ, err)
					}
				}
			}
			if gate == egress.GateStrict {
				// Neither path raised a question for any of these: the rules and the table of refusals decided them all (web's unknown names were
				// not in the list).
				if n := len(r.svc.PendingOf("e")); n != 0 {
					t.Errorf("%d questions raised: %+v", n, r.svc.PendingOf("e"))
				}
			}
		})
	}
}

// A name no rule covers is a question for a person; the lookup waits for the answer (up to the hold time), exactly as the gateway's does.
func TestAnUnknownNameIsAQuestionForAPersonAndTheLookupWaits(t *testing.T) {
	r := newTrig(t, egress.Config{HoldSeconds: 30})
	newo := "new.example.org"
	r.net.Name(newo, "8.8.4.4")
	ctx := context.Background()
	done := make(chan api.ResolverAnswer, 1)
	go func() { done <- r.svc.ResolveFor(ctx, "e", "web", q(newo, dnsmessage.TypeA)) }()
	p := r.waitPending(1)[0]
	if p.Kind != "dns" || p.Destination != newo || p.Port != 0 || p.Via != "transparent" || len(p.Machines) != 1 || p.Machines[0] != "web" {
		t.Fatalf("the question: %+v", p)
	}
	select {
	case a := <-done:
		t.Fatalf("answered before a person did: %+v", a)
	case <-time.After(300 * time.Millisecond):
	}
	if _, err := r.svc.Decide("e", p.ID, provapi.EgressDecision{Decision: "allow", Scope: "machine"}, "me"); err != nil {
		t.Fatal(err)
	}
	if a := <-done; a.RCode != 0 || len(a.Addrs) != 1 || a.Addrs[0] != "8.8.4.4" {
		t.Fatalf("%+v", a)
	}
	// denied: NXDOMAIN, and the words say so
	r.net.Name("no.example.org", "8.8.8.8")
	go func() { done <- r.svc.ResolveFor(ctx, "e", "web", q("no.example.org", dnsmessage.TypeA)) }()
	p = r.waitPending(1)[0]
	if _, err := r.svc.Decide("e", p.ID, provapi.EgressDecision{Decision: "deny", Scope: "machine"}, "me"); err != nil {
		t.Fatal(err)
	}
	if a := <-done; a.RCode != 3 || a.EDE != api.ResolverEDEBlocked || !strings.HasPrefix(a.Why, "wei: ") {
		t.Fatalf("%+v", a)
	}
}

// Nobody answers within the hold time: SERVFAIL (a temporary failure: the library asks again, and the question may still be answered).
func TestAQuestionNobodyAnswersIsServfail(t *testing.T) {
	r := newTrig(t, egress.Config{HoldSeconds: 1})
	r.net.Name("late.example.org", "8.8.4.4")
	start := time.Now()
	a := r.svc.ResolveFor(context.Background(), "e", "web", q("late.example.org", dnsmessage.TypeA))
	if a.RCode != 2 || !strings.Contains(a.Why, "nobody answered") {
		t.Fatalf("%+v", a)
	}
	if d := time.Since(start); d < 900*time.Millisecond || d > 8*time.Second {
		t.Errorf("held for %v", d)
	}
}

// The agent gives up (it resets the stream, a library's wait is over long before a person answers): the question stays for the person until its hold
// time is over, as a connection's does, and the decision makes the next lookup succeed.
func TestAQuestionTheAgentGaveUpOnStaysForThePersonAndTheNextLookupGetsTheAnswer(t *testing.T) {
	r := newTrig(t, egress.Config{HoldSeconds: 30})
	r.net.Name("giveup.example.org", "8.8.4.4")
	cli, _ := serveSession(t, r.svc, "web")
	st, err := cli.Open(context.Background(), api.ResolverTargetDNS)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(q("giveup.example.org", dnsmessage.TypeA))
	_, _ = st.Write(append(b, '\n'))
	_ = st.CloseWrite()
	p := r.waitPending(1)[0]
	_ = st.Close() // the agent's wait is over
	time.Sleep(300 * time.Millisecond)
	if w := r.waitPending(1); len(w) != 1 || w[0].ID != p.ID {
		t.Fatalf("the question went with the stream: %+v", r.svc.PendingOf("e"))
	}
	if _, err := r.svc.Decide("e", p.ID, provapi.EgressDecision{Decision: "allow", Scope: "machine"}, "me"); err != nil {
		t.Fatal(err)
	}
	a, _, err := exchange(t, cli, api.ResolverTargetDNS, append(b, '\n'))
	if err != nil || a.RCode != 0 || len(a.Addrs) != 1 {
		t.Fatalf("the retry: %v %+v", err, a)
	}
	// What a reset stream held is let go: the machine's lookups in flight are back to none.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if a := r.svc.ResolveFor(context.Background(), "e", "web", q("giveup.example.org", dnsmessage.TypeA)); a.RCode == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the lookups of the machine stayed in flight")
}

// serveSession serves the control session of a machine over a pipe, and returns the agent's end.
func serveSession(t *testing.T, svc *egress.Service, machine string) (*mux.Session, func()) {
	t.Helper()
	a, b := net.Pipe()
	type res struct {
		s   *mux.Session
		err error
	}
	ch := make(chan res, 1)
	go func() {
		s, err := mux.Server(b, b, b, mux.Config{Agent: "wei", MaxStreams: 32})
		ch <- res{s, err}
	}()
	cli, err := mux.Client(a, a, a, mux.Config{Agent: "wei-agent"})
	if err != nil {
		t.Fatal(err)
	}
	r := <-ch
	if r.err != nil {
		t.Fatal(r.err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); svc.ServeResolver(ctx, "e", machine, r.s) }()
	stop := func() {
		cancel()
		_ = cli.Close()
		_ = r.s.Close()
		wg.Wait()
	}
	t.Cleanup(stop)
	return cli, stop
}

// exchange is what the agent does: a stream, one line out, one line back.
func exchange(t *testing.T, cli *mux.Session, target string, line []byte) (api.ResolverAnswer, string, error) {
	t.Helper()
	st, err := cli.Open(context.Background(), target)
	if err != nil {
		return api.ResolverAnswer{}, "", err
	}
	defer st.Close()
	_ = st.SetDeadline(time.Now().Add(10 * time.Second))
	_, _ = st.Write(line)
	_ = st.CloseWrite()
	raw, err := api.ReadLine(bufio.NewReader(st), api.MaxResolverAnswerLine)
	if err != nil {
		return api.ResolverAnswer{}, "", err
	}
	a, err := api.ParseResolverAnswer(raw)
	return a, string(raw), err
}

func TestTheStreamProtocolFromTheHostsSide(t *testing.T) {
	r := newTrig(t, egress.Config{})
	r.net.Name("ok.example.org", "8.8.4.4")
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "ok.example.org", Ports: []int{443}}, "t"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "bad.example.org", Action: "deny"}, "t"); err != nil {
		t.Fatal(err)
	}
	cli, _ := serveSession(t, r.svc, "web")
	ask := func(s string) (api.ResolverAnswer, string) {
		t.Helper()
		a, raw, err := exchange(t, cli, api.ResolverTargetDNS, []byte(s+"\n"))
		if err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		return a, raw
	}
	if a, raw := ask(`{"name":"ok.example.org","type":1,"dropped":0}`); a.RCode != 0 || len(a.Addrs) != 1 || a.Addrs[0] != "8.8.4.4" || a.Drop || strings.Contains(raw, "why") {
		t.Errorf("an allowed name: %s", raw)
	}
	if a, raw := ask(`{"name":"bad.example.org","type":1}`); a.RCode != 3 || a.EDE != 15 || !strings.HasPrefix(a.Why, "wei: ") || len(a.Addrs) != 0 {
		t.Errorf("a denied name: %s", raw)
	}
	if a, raw := ask(`{"name":"ok.example.org","type":16}`); a.RCode != 5 || a.EDE != 18 || !strings.Contains(a.Why, "TXT") {
		t.Errorf("a type that is not carried: %s", raw)
	}
	// What the guest sends is data, and a refusal names the field.
	for line, field := range map[string]string{
		`{"name":"ok.example.org","type":1,"machine":"db"}`:       "machine", // the question carries no machine
		`{"name":"ok.example.org","type":70000}`:                  "type",
		`{"name":"ok.example.org","type":0}`:                      "type",
		`{"name":"ok.example.org","type":-1}`:                     "type",
		`{"name":"ok.example.org","type":"A"}`:                    "type",
		`{"name":"ok.example.org","type":1,"dropped":4294967295}`: "dropped",
		`{"name":"ok.example.org","type":1,"dropped":-1}`:         "dropped",
		`{"name":"OK.example.org","type":1}`:                      "name",
		`{"name":"ok.example.org.","type":1}`:                     "name",
		`{"name":"ok.example.org","type":1}{"name":"x","type":1}`: "",
		`not json`: "",
		`{"name":"` + strings.Repeat("a", 300) + `.org","type":1}`:   "name",
		`{"name":"a b.example.org","type":1}`:                        "name",
		"{\"name\":\"a\\u0000b.example.org\",\"type\":1}":            "name",
		`{"name":"ok.example.org","type":1,"dropped":9999999999999}`: "dropped",
		`{"name":"","type":1}`:                                       "name",
	} {
		a, raw := ask(line)
		if field == "name" {
			// a name that is not looked up is NXDOMAIN, as at the gateway
			if a.RCode != 3 {
				t.Errorf("%s: %s", line, raw)
			}
			continue
		}
		if a.RCode != 5 || a.EDE != 18 || (field != "" && !strings.Contains(a.Why, field)) {
			t.Errorf("%s: %s (wants a refusal naming %q)", line, raw, field)
		}
	}
	// A line that is too long is refused without being read to its end.
	big := `{"name":"` + strings.Repeat("a", api.MaxResolverQuestionLine) + `","type":1}`
	if a, raw, err := exchange(t, cli, api.ResolverTargetDNS, []byte(big+"\n")); err != nil || a.RCode != 5 || !strings.Contains(a.Why, "longer than") {
		t.Errorf("a long line: %v %s", err, raw)
	}
	// A stream that never sends its line gets an answer too (after the host's read time), and one with a target that is not dns is closed.
	if _, _, err := exchange(t, cli, "tcp", []byte(`{"name":"ok.example.org","type":1}`+"\n")); err == nil {
		t.Error("a stream with another target was answered")
	}
}

func TestAHostileAgentCannotMakeTheHostKeepWhatItSends(t *testing.T) {
	r := newTrig(t, egress.Config{})
	cli, _ := serveSession(t, r.svc, "web")
	// 1000 streams: the session's limit of 32 holds, the rest wait for a slot (the agent's Open waits), and what is never answered is let go by the
	// host's read deadline. Here a thousand lines of garbage go through one after the other, and the session is closed after a hundred.
	closed := false
	for i := 0; i < 1000 && !closed; i++ {
		_, _, err := exchange(t, cli, api.ResolverTargetDNS, []byte("garbage\n"))
		if err != nil {
			closed = true
		}
	}
	if !closed {
		t.Fatal("a thousand lines that can't be read and the session is still open")
	}
	select {
	case <-cli.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the session is not closed")
	}
	if n := len(r.svc.Log("e", time.Time{}, 100)); n == 0 {
		t.Error("nothing in the audit log about it")
	}
}

// A machine with no way out (via none), or while egress is off, gets NXDOMAIN at once with the reason, nothing is looked up, and the log has
// a line that names the name.
func TestAMachineWithNoWayOutIsToldSoAndTheNameIsLogged(t *testing.T) {
	r := newTrig(t, egress.Config{})
	r.net.Name("example.org", "8.8.4.4")
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "example.org"}, "t"); err != nil {
		t.Fatal(err)
	}
	r.host.Change("e", "db", func(i *egress.MachineInfo) { i.Via = provapi.EgressNone; i.Gateway = "" })
	// the service sees the change at the next reconcile
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if m, ok := r.svc.MachineEgress("e", "db"); ok && m.Via == provapi.EgressNone {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	a := r.svc.ResolveFor(context.Background(), "e", "db", q("example.org", dnsmessage.TypeA))
	if a.RCode != 3 || a.EDE != 15 || !strings.Contains(a.Why, "no way out") || !strings.Contains(a.Why, "isolation via none") || len(a.Addrs) != 0 {
		t.Fatalf("%+v", a)
	}
	// the same name, allowed by a rule, resolves for a machine that has a way out
	if a := r.svc.ResolveFor(context.Background(), "e", "web", q("example.org", dnsmessage.TypeA)); a.RCode != 0 || len(a.Addrs) != 1 {
		t.Fatalf("%+v", a)
	}
	if m, _ := r.svc.MachineEgress("e", "db"); len(m.Lookups) != 0 {
		t.Errorf("a machine with no way out has a lookup in its ring: %+v", m.Lookups)
	}
	r.svc.Flush()
	var found bool
	for _, e := range r.svc.Log("e", time.Time{}, 200) {
		if e.Kind == "refuse" && e.Machine == "db" && e.Destination == "example.org" && strings.Contains(e.Detail, "no way out") {
			found = true
		}
	}
	if !found {
		t.Errorf("no line of the log names the name: %+v", r.svc.Log("e", time.Time{}, 200))
	}
}

// The rate: 50 a second, a burst of 100, per machine, counted and logged; a flood mutes the machine's lookups for a minute.
func TestTheHostsLimitsAndTheMute(t *testing.T) {
	var mu sync.Mutex
	now := time.Unix(100000, 0)
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	r := newTrigClock(t, egress.Config{}, clock)
	r.net.Name("ok.example.org", "8.8.4.4")
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "*.example.org", Ports: []int{443}}, "t"); err != nil {
		t.Fatal(err)
	}
	ask := func(i int, machine string) api.ResolverAnswer {
		return r.svc.ResolveFor(context.Background(), "e", machine, q(fmt.Sprintf("h%d.example.org", i), dnsmessage.TypeA))
	}
	dropped := 0
	for i := 0; i < 130; i++ {
		if ask(i, "web").Drop {
			dropped++
		}
	}
	if dropped != 30 {
		t.Fatalf("dropped %d after a burst of 100", dropped)
	}
	// another machine has its own bucket
	if ask(1, "db").Drop {
		t.Error("one machine's flood limits another")
	}
	advance(time.Second)
	got := 0
	for i := 0; i < 60; i++ {
		if !ask(i, "web").Drop {
			got++
		}
	}
	if got != 50 {
		t.Errorf("%d lookups a second after the burst, want 50", got)
	}
	// The log has the limit, aggregated.
	r.svc.Flush()
	var limited bool
	for _, e := range r.svc.Log("e", time.Time{}, 200) {
		if e.Kind == "limit" && e.Machine == "web" {
			limited = true
		}
	}
	if !limited {
		t.Error("the limit is not in the log")
	}
	// A flood for a few seconds mutes the machine's lookups for a minute: even a lookup that the bucket would allow is dropped.
	for s := 0; s < 12; s++ {
		for i := 0; i < 200; i++ {
			ask(i, "web")
		}
		advance(500 * time.Millisecond)
	}
	advance(2 * time.Second) // the bucket has refilled; the mute is what drops now
	if !ask(1, "web").Drop {
		t.Fatal("the machine is not muted after a flood")
	}
	if ask(1, "db").Drop {
		t.Error("another machine is muted")
	}
	advance(61 * time.Second)
	if ask(1, "web").Drop {
		t.Error("the mute does not end after a minute")
	}
	// a person's own unmute of a machine that asked too often (the pending questions' mute) is a different thing, and is not touched here
}

func TestTheQuestionsInFlightOfAMachineAreBounded(t *testing.T) {
	r := newTrig(t, egress.Config{HoldSeconds: 30, Limits: egress.Limits{PendingPerMachine: 100, PendingTotal: 100}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.svc.ResolveFor(ctx, "e", "web", q(fmt.Sprintf("p%d.example.org", i), dnsmessage.TypeA))
		}()
	}
	r.waitPending(32)
	a := r.svc.ResolveFor(context.Background(), "e", "web", q("one-more.example.org", dnsmessage.TypeA))
	if a.RCode != 5 || a.EDE != 18 || !strings.Contains(a.Why, "wait at once") {
		t.Fatalf("the 33rd: %+v", a)
	}
	// the other machine is not held back by it
	r.svc.Policy().SetAsk("e", "db", false)
	if a := r.svc.ResolveFor(context.Background(), "e", "db", q("x.example.org", dnsmessage.TypeA)); a.RCode != 3 {
		t.Errorf("%+v", a)
	}
	cancel()
	wg.Wait()
}

func TestAMachineTheServiceDoesNotKnowIsServfail(t *testing.T) {
	r := newTrig(t, egress.Config{})
	if a := r.svc.ResolveFor(context.Background(), "e", "nobody", q("example.org", dnsmessage.TypeA)); a.RCode != 2 || a.EDE != api.ResolverEDENetwork {
		t.Fatalf("%+v", a)
	}
	if a := r.svc.ResolveFor(context.Background(), "other-env", "web", q("example.org", dnsmessage.TypeA)); a.RCode != 2 {
		t.Fatalf("another environment's machine: %+v", a)
	}
}

// The agent's own count of what its bucket dropped shows in the log.
func TestWhatTheAgentDroppedIsInTheLog(t *testing.T) {
	r := newTrig(t, egress.Config{})
	r.net.Name("ok.example.org", "8.8.4.4")
	_, _ = r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "ok.example.org", Ports: []int{443}}, "t")
	cli, _ := serveSession(t, r.svc, "web")
	if a, raw, err := exchange(t, cli, api.ResolverTargetDNS, []byte(`{"name":"ok.example.org","type":1,"dropped":250}`+"\n")); err != nil || a.RCode != 0 {
		t.Fatalf("%v %s", err, raw)
	}
	r.svc.Flush()
	var n int
	for _, e := range r.svc.Log("e", time.Time{}, 200) {
		if e.Kind == "limit" && e.Machine == "web" && strings.Contains(e.Detail, "resolver dropped") {
			n += max(e.Count, 1)
		}
	}
	if n < 250 {
		t.Errorf("the log counts %d dropped questions", n)
	}
}
