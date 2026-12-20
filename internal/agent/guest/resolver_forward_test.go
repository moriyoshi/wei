package guest

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// askerFunc is an outwardAsker that a test writes as a function.
type askerFunc func(name string, qtype uint16) outwardResult

func (f askerFunc) ask(name string, qtype uint16) outwardResult { return f(name, qtype) }

func answerOf(rcode int, ede int, why string, addrs ...string) outwardResult {
	return outwardResult{ans: api.ResolverAnswer{RCode: rcode, Addrs: addrs, EDE: ede, Why: why}}
}

// ---- the engine builds its answers from the host's line ----

func TestTheHostsAnswerIsBuiltIntoTheReply(t *testing.T) {
	e := testEngine(t, testConfig(api.ResolverModeAll))
	var asked []string
	e.fwd = askerFunc(func(name string, qtype uint16) outwardResult {
		asked = append(asked, name+"/"+dnsmessage.Type(qtype).String())
		switch name {
		case "ok.example.org":
			return answerOf(0, 0, "", "104.16.1.34", "2606:4700::1", "104.16.1.35")
		case "denied.example.org":
			return answerOf(3, api.ResolverEDEBlocked, "wei: the egress rules deny this name")
		case "empty.example.org":
			return answerOf(0, 0, "")
		case "down.example.org":
			return answerOf(2, api.ResolverEDENetwork, "wei: the host could not look the name up")
		case "limit.example.org":
			return answerOf(5, api.ResolverEDEProhibited, "wei: too many")
		case "many.example.org":
			return answerOf(0, 0, "", "1.1.1.1", "1.1.1.2", "1.1.1.3", "1.1.1.4", "1.1.1.5", "1.1.1.6", "1.1.1.7", "1.1.1.8")
		}
		return answerOf(3, 0, "")
	})
	// A: only the addresses of the family that was asked for, with the host's TTL of 60 seconds.
	a := ask(t, e, "ok.example.org", dnsmessage.TypeA, qopts{opt: true, optSize: 1232})
	if a.h.RCode != dnsmessage.RCodeSuccess || strings.Join(addrsOf(a), " ") != "104.16.1.34 104.16.1.35" {
		t.Fatalf("A: %v %v", a.h.RCode, addrsOf(a))
	}
	for _, r := range a.answers {
		if r.Header.TTL != 60 {
			t.Errorf("ttl %d", r.Header.TTL)
		}
	}
	if a.ede != "" {
		t.Errorf("an extended error on an answer that has none: %q", a.ede)
	}
	if a := ask(t, e, "ok.example.org", dnsmessage.TypeAAAA, qopts{}); strings.Join(addrsOf(a), " ") != "2606:4700::1" {
		t.Errorf("AAAA: %v", addrsOf(a))
	}
	// A name that is denied is NXDOMAIN, with the host's words in the extended error and the root's SOA as the authority.
	a = ask(t, e, "denied.example.org", dnsmessage.TypeA, qopts{opt: true, optSize: 1232})
	if a.h.RCode != dnsmessage.RCodeNameError || a.ede != "wei: the egress rules deny this name" || a.opt == nil {
		t.Errorf("denied: %v %q", a.h.RCode, a.ede)
	}
	if len(a.auth) != 1 || a.auth[0].Header.Name.String() != "." || a.auth[0].Body.(*dnsmessage.SOAResource).MinTTL != 5 {
		t.Errorf("denied: authority %v", a.auth)
	}
	if code := edeCodeOf(t, a); code != 15 {
		t.Errorf("the code of the extended error is %d", code)
	}
	// Without OPT there is no extended error to carry.
	if a := ask(t, e, "denied.example.org", dnsmessage.TypeA, qopts{}); a.opt != nil || a.ede != "" || a.h.RCode != dnsmessage.RCodeNameError {
		t.Errorf("%+v", a)
	}
	// An allowed name with no address of the family (and an HTTPS question, which carries nothing): NOERROR, empty, with the SOA.
	if a := ask(t, e, "empty.example.org", dnsmessage.TypeHTTPS, qopts{}); a.h.RCode != dnsmessage.RCodeSuccess || len(a.answers) != 0 || len(a.auth) != 1 {
		t.Errorf("empty: %+v", a)
	}
	if a := ask(t, e, "ok.example.org", dnsmessage.TypeAAAA, qopts{}); len(a.answers) != 1 {
		t.Errorf("%+v", a)
	}
	if a := ask(t, e, "down.example.org", dnsmessage.TypeA, qopts{opt: true, optSize: 1232}); a.h.RCode != dnsmessage.RCodeServerFailure || edeCodeOf(t, a) != 23 {
		t.Errorf("servfail: %v", a.h.RCode)
	}
	if a := ask(t, e, "limit.example.org", dnsmessage.TypeA, qopts{opt: true, optSize: 1232}); a.h.RCode != dnsmessage.RCodeRefused || edeCodeOf(t, a) != 18 {
		t.Errorf("refused: %v", a.h.RCode)
	}
	if a := ask(t, e, "many.example.org", dnsmessage.TypeA, qopts{}); len(a.answers) != 8 {
		t.Errorf("at most 8 addresses in one answer: %d", len(a.answers))
	}
	// Whatever the type: it is the host's table that decides, so TXT and the like are asked, and the host's REFUSED is carried.
	e.fwd = askerFunc(func(name string, qtype uint16) outwardResult {
		asked = append(asked, name+"/"+dnsmessage.Type(qtype).String())
		return answerOf(5, api.ResolverEDEProhibited, "wei: query type TXT is not carried")
	})
	asked = nil
	for _, typ := range []dnsmessage.Type{dnsmessage.TypeTXT, dnsmessage.TypeMX, dnsmessage.TypeALL, dnsmessage.TypeSRV, dnsmessage.TypeNS, dnsmessage.TypePTR} {
		if a := ask(t, e, "example.org", typ, qopts{}); a.h.RCode != dnsmessage.RCodeRefused {
			t.Errorf("%v: %v", typ, a.h.RCode)
		}
	}
	if len(asked) != 6 {
		t.Errorf("every type goes to the host: %v", asked)
	}
}

func edeCodeOf(t *testing.T, a answer) int {
	t.Helper()
	if a.opt == nil {
		t.Fatal("no OPT")
	}
	for _, op := range a.opt.Body.(*dnsmessage.OPTResource).Options {
		if op.Code == 15 && len(op.Data) >= 2 {
			return int(op.Data[0])<<8 | int(op.Data[1])
		}
	}
	return -1
}

func TestNamesThatCannotBeLookedUpAreNeverSent(t *testing.T) {
	e := testEngine(t, testConfig(api.ResolverModeAll))
	e.fwd = askerFunc(func(name string, qtype uint16) outwardResult {
		t.Errorf("%q was sent to the host", name)
		return outwardResult{}
	})
	for _, name := range []string{"web", "intranet", "_dmarc.example.org", "-a.example.org", "a-.example.org", "example.123", "x_y.example.org"} {
		if a := ask(t, e, name, dnsmessage.TypeA, qopts{}); a.h.RCode != dnsmessage.RCodeNameError {
			t.Errorf("%q: %v", name, a.h.RCode)
		}
	}
	// A type number that is none.
	if a := ask(t, e, "example.org", dnsmessage.Type(0), qopts{}); a.h.RCode != dnsmessage.RCodeRefused {
		t.Errorf("type 0: %v", a.h.RCode)
	}
	// A machine that is not isolated has no names outside its zone: they are a mistake, and the host is not asked.
	e = testEngine(t, testConfig(api.ResolverModeZone))
	e.fwd = askerFunc(func(string, uint16) outwardResult { t.Error("asked"); return outwardResult{} })
	if a := ask(t, e, "example.org", dnsmessage.TypeA, qopts{}); a.h.RCode != dnsmessage.RCodeRefused {
		t.Errorf("a name that is not routed here: %v", a.h.RCode)
	}
}

func TestWithNoHostTheAnswerIsSERVFAILAndSaysSo(t *testing.T) {
	e := testEngine(t, testConfig(api.ResolverModeAll))
	a := ask(t, e, "example.org", dnsmessage.TypeA, qopts{opt: true, optSize: 1232})
	if a.h.RCode != dnsmessage.RCodeServerFailure || a.ede != "wei: the host is not attached" || edeCodeOf(t, a) != 23 {
		t.Fatalf("%v %q", a.h.RCode, a.ede)
	}
	if e.ctr.away.Load() != 1 {
		t.Errorf("away %d", e.ctr.away.Load())
	}
}

func TestAnAnswerThatTheHostDroppedIsNotAnswered(t *testing.T) {
	e := testEngine(t, testConfig(api.ResolverModeAll))
	e.fwd = askerFunc(func(string, uint16) outwardResult { return outwardResult{dropped: true} })
	if out, limited := e.answer(query(t, "example.org", dnsmessage.TypeA, qopts{}), false); out != nil || !limited {
		t.Fatalf("%v %v", out, limited)
	}
}

// A datagram that waits for the host does not hold the ones after it, and a TCP connection that waits is left when the server stops.
func TestAQuestionThatWaitsForTheHostDoesNotHoldTheOthers(t *testing.T) {
	e := testEngine(t, testConfig(api.ResolverModeAll))
	gate := make(chan struct{})
	block := make(chan struct{})
	e.fwd = askerFunc(func(name string, qtype uint16) outwardResult {
		switch name {
		case "slow.example.org":
			<-gate
		case "stuck.example.org":
			<-block
		}
		return answerOf(0, 0, "", "9.9.9.9")
	})
	s, err := startDNS(e, "127.0.0.1:0", &ownAddrs{})
	if err != nil {
		t.Fatal(err)
	}
	c, err := net.Dial("udp", s.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, _ = c.Write(query(t, "slow.example.org", dnsmessage.TypeA, qopts{id: 1}))
	_, _ = c.Write(query(t, "fast.example.org", dnsmessage.TypeA, qopts{id: 2}))
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 600)
	n, err := c.Read(buf)
	if err != nil {
		t.Fatalf("the second question waited for the first: %v", err)
	}
	if a := parse(t, buf[:n]); a.h.ID != 2 {
		t.Fatalf("the first answer is for id %d", a.h.ID)
	}
	close(gate)
	n, err = c.Read(buf)
	if err != nil || parse(t, buf[:n]).h.ID != 1 {
		t.Fatalf("the slow answer: %v", err)
	}
	// A TCP connection waiting for the host is left behind when the server stops, which does not wait for a person.
	tc, err := net.Dial("tcp", s.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	q := query(t, "stuck.example.org", dnsmessage.TypeA, qopts{})
	_, _ = tc.Write(append([]byte{byte(len(q) >> 8), byte(len(q))}, q...))
	time.Sleep(100 * time.Millisecond)
	done := make(chan struct{})
	go func() { s.stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("stopping the server waits for a question that waits for the host")
	}
	close(block)
}

// ---- the stream protocol, the agent's end and the host's, over a real mux session ----

// hostEnd plays the host: the server of the control session, which answers the streams the agent opens with the function it is given.
type hostEnd struct {
	t       *testing.T
	sess    *mux.Session
	mu      sync.Mutex
	lines   []api.ResolverQuestion
	raw     []string
	streams int
}

// attachFwdHost connects a forwarder to a host end over a pipe, as the control request's connection does.
func attachFwdHost(t *testing.T, f *forwarder, handle func(h *hostEnd, st *mux.Stream, q api.ResolverQuestion)) *hostEnd {
	t.Helper()
	a, b := net.Pipe()
	h := &hostEnd{t: t}
	ready := make(chan struct{})
	go func() {
		sess, err := mux.Server(b, b, b, mux.Config{Agent: "test-host", MaxStreams: 32})
		if err != nil {
			t.Error(err)
			return
		}
		h.sess = sess
		close(ready)
		for {
			st, target, err := sess.Accept(t.Context())
			if err != nil {
				return
			}
			go func() {
				defer st.Close()
				if target != api.ResolverTargetDNS {
					t.Errorf("target %q", target)
					return
				}
				line, err := api.ReadLine(bufio.NewReader(st), api.MaxResolverQuestionLine)
				if err != nil {
					t.Errorf("the host reads the line: %v", err)
					return
				}
				q, err := api.ParseResolverQuestion(line)
				if err != nil {
					t.Errorf("the host parses %q: %v", line, err)
					return
				}
				h.mu.Lock()
				h.lines = append(h.lines, q)
				h.raw = append(h.raw, string(line))
				h.streams++
				h.mu.Unlock()
				handle(h, st, q)
			}()
		}
	}()
	go f.attach(a, bufio.NewReader(a), nil)
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("the session did not start")
	}
	for i := 0; i < 500 && !f.attached(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !f.attached() {
		t.Fatal("the forwarder has no session")
	}
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	return h
}

func hostReply(st *mux.Stream, a api.ResolverAnswer) {
	b, _ := json.Marshal(a)
	_, _ = st.Write(append(b, '\n'))
	_ = st.CloseWrite()
	_ = st.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.Copy(io.Discard, st) // as the host does: the stream is not closed before the agent's fin is in (a reset would drop the answer)
}

func newTestForwarder() (*forwarder, *resCounters) {
	ctr := &resCounters{}
	f := newForwarder(ctr, func() time.Duration { return 2 * time.Second })
	f.awaitHost = 50 * time.Millisecond
	f.slack = 200 * time.Millisecond
	return f, ctr
}

func TestAQuestionIsALineAndTheAnswerIsALine(t *testing.T) {
	f, ctr := newTestForwarder()
	h := attachFwdHost(t, f, func(h *hostEnd, st *mux.Stream, q api.ResolverQuestion) {
		hostReply(st, api.ResolverAnswer{RCode: 0, Addrs: []string{"104.16.1.34"}})
	})
	res := f.ask("registry.npmjs.org", 1)
	if res.dropped || res.ans.RCode != 0 || len(res.ans.Addrs) != 1 || res.ans.Addrs[0] != "104.16.1.34" {
		t.Fatalf("%+v", res)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.raw) != 1 || h.raw[0] != `{"name":"registry.npmjs.org","type":1}` {
		t.Fatalf("the line the host got: %q", h.raw)
	}
	if ctr.forwarded.Load() != 1 {
		t.Errorf("forwarded %d", ctr.forwarded.Load())
	}
}

func TestIdenticalQuestionsInFlightShareOneStream(t *testing.T) {
	f, ctr := newTestForwarder()
	gate := make(chan struct{})
	h := attachFwdHost(t, f, func(h *hostEnd, st *mux.Stream, q api.ResolverQuestion) {
		<-gate
		hostReply(st, api.ResolverAnswer{RCode: 0, Addrs: []string{"104.16.1.34"}})
	})
	var wg sync.WaitGroup
	var ok atomic.Int32
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if r := f.ask("same.example.org", 1); r.ans.RCode == 0 && len(r.ans.Addrs) == 1 {
				ok.Add(1)
			}
		}()
	}
	// a question of another type, and one of another name, are other questions
	wg.Add(2)
	go func() { defer wg.Done(); f.ask("same.example.org", 28) }()
	go func() { defer wg.Done(); f.ask("other.example.org", 1) }()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		n := h.streams
		h.mu.Unlock()
		if n == 3 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // a late one that would open a fourth stream
	close(gate)
	wg.Wait()
	h.mu.Lock()
	defer h.mu.Unlock()
	if ok.Load() != 10 || h.streams != 3 {
		t.Fatalf("answered %d, streams %d", ok.Load(), h.streams)
	}
	if ctr.forwarded.Load() != 3 || ctr.coalesced.Load() != 9 {
		t.Errorf("forwarded %d, coalesced %d", ctr.forwarded.Load(), ctr.coalesced.Load())
	}
	// The next question of the same name is a new stream: the agent keeps no answers.
	h.mu.Unlock()
	f.ask("same.example.org", 1)
	h.mu.Lock()
	if h.streams != 4 {
		t.Errorf("the agent has a cache: %d streams", h.streams)
	}
}

func TestAHeldLookupIsAStreamThatWaitsAndIsCounted(t *testing.T) {
	f, ctr := newTestForwarder()
	f.heldAfter = 30 * time.Millisecond
	attachFwdHost(t, f, func(h *hostEnd, st *mux.Stream, q api.ResolverQuestion) {
		time.Sleep(120 * time.Millisecond) // a person is asked
		hostReply(st, api.ResolverAnswer{RCode: 0, Addrs: []string{"1.2.3.4"}})
	})
	start := time.Now()
	r := f.ask("held.example.org", 1)
	if r.ans.RCode != 0 || len(r.ans.Addrs) != 1 || time.Since(start) < 100*time.Millisecond {
		t.Fatalf("%+v after %v", r, time.Since(start))
	}
	if ctr.held.Load() != 1 {
		t.Errorf("held %d", ctr.held.Load())
	}
	// A library that gives up and asks again joins the question that is still open.
	f2, ctr2 := newTestForwarder()
	attachFwdHost(t, f2, func(h *hostEnd, st *mux.Stream, q api.ResolverQuestion) {
		time.Sleep(150 * time.Millisecond)
		hostReply(st, api.ResolverAnswer{RCode: 0, Addrs: []string{"1.2.3.4"}})
	})
	first := make(chan outwardResult, 1)
	go func() { first <- f2.ask("held.example.org", 1) }()
	time.Sleep(60 * time.Millisecond)
	if r := f2.ask("held.example.org", 1); r.ans.RCode != 0 {
		t.Fatalf("%+v", r)
	}
	<-first
	if ctr2.forwarded.Load() != 1 || ctr2.coalesced.Load() != 1 {
		t.Errorf("forwarded %d, coalesced %d", ctr2.forwarded.Load(), ctr2.coalesced.Load())
	}
}

func TestTheAgentsBucketAndItsStreamsAreLimitedAndTheDropsAreTold(t *testing.T) {
	f, ctr := newTestForwarder()
	now := time.Unix(5000, 0)
	f.now = func() time.Time { return now }
	gate := make(chan struct{})
	h := attachFwdHost(t, f, func(h *hostEnd, st *mux.Stream, q api.ResolverQuestion) {
		<-gate
		hostReply(st, api.ResolverAnswer{RCode: 3})
	})
	// 24 questions of different names are 24 streams; the 25th has no stream to go on, and is dropped.
	var wg sync.WaitGroup
	for i := 0; i < api.ResolverInflight; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); f.ask("n"+string(rune('a'+i))+".example.org", 1) }()
	}
	for i := 0; i < 500; i++ {
		f.mu.Lock()
		n := len(f.flights)
		f.mu.Unlock()
		if n == api.ResolverInflight {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if r := f.ask("over.example.org", 1); !r.dropped {
		t.Fatalf("a 25th stream: %+v", r)
	}
	// Questions that join one in flight need no stream: they wait (up to the number that may).
	var joined sync.WaitGroup
	for i := 0; i < 5; i++ {
		joined.Add(1)
		go func() { defer joined.Done(); f.ask("na.example.org", 1) }()
	}
	time.Sleep(50 * time.Millisecond)
	close(gate)
	wg.Wait()
	joined.Wait()
	if ctr.dropped.Load() != 1 {
		t.Errorf("dropped %d", ctr.dropped.Load())
	}
	// The next stream carries how many were dropped since the last one.
	f.ask("after.example.org", 1)
	h.mu.Lock()
	last := h.lines[len(h.lines)-1]
	h.mu.Unlock()
	if last.Name != "after.example.org" || last.Dropped != 1 {
		t.Errorf("the line after a drop: %+v", last)
	}
	f.ask("again.example.org", 1)
	h.mu.Lock()
	last = h.lines[len(h.lines)-1]
	h.mu.Unlock()
	if last.Dropped != 0 {
		t.Errorf("a drop is told once: %+v", last)
	}

	// The bucket: 100 at once, then 50 a second.
	f2, ctr2 := newTestForwarder()
	now2 := time.Unix(9000, 0)
	f2.now = func() time.Time { return now2 }
	attachFwdHost(t, f2, func(h *hostEnd, st *mux.Stream, q api.ResolverQuestion) { hostReply(st, api.ResolverAnswer{RCode: 3}) })
	dropped := 0
	for i := 0; i < 130; i++ {
		if f2.ask("b"+strings.Repeat("x", i%7)+string(rune('a'+i%20))+string(rune('a'+i/20))+".example.org", 1).dropped {
			dropped++
		}
	}
	if dropped != 30 || ctr2.dropped.Load() != 30 {
		t.Fatalf("dropped %d (counter %d) after a burst of 100", dropped, ctr2.dropped.Load())
	}
	now2 = now2.Add(time.Second)
	for i := 0; i < 60; i++ {
		if !f2.ask("c"+string(rune('a'+i%20))+string(rune('a'+i/20))+".example.org", 1).dropped {
			continue
		}
		if i < 50 {
			t.Fatalf("question %d of the second after the burst is dropped", i)
		}
	}
}

func TestWhenTheHostIsAwayTheAnswerIsSERVFAILAfterAShortWait(t *testing.T) {
	f, ctr := newTestForwarder()
	start := time.Now()
	r := f.ask("example.org", 1)
	if r.dropped || r.ans.RCode != api.ResolverRCodeServFail || r.ans.EDE != api.ResolverEDENetwork || r.ans.Why != "wei: the host is not attached" {
		t.Fatalf("%+v", r)
	}
	if time.Since(start) > time.Second {
		t.Errorf("waited %v for a host that is not there", time.Since(start))
	}
	if ctr.away.Load() != 1 || ctr.forwarded.Load() != 0 {
		t.Errorf("away %d forwarded %d", ctr.away.Load(), ctr.forwarded.Load())
	}
	// A session that comes within the wait is used.
	done := make(chan outwardResult, 1)
	f.awaitHost = 2 * time.Second
	go func() { done <- f.ask("example.org", 1) }()
	time.Sleep(100 * time.Millisecond)
	attachFwdHost(t, f, func(h *hostEnd, st *mux.Stream, q api.ResolverQuestion) { hostReply(st, api.ResolverAnswer{RCode: 3}) })
	if r := <-done; r.ans.RCode != 3 {
		t.Fatalf("%+v", r)
	}
}

func TestASessionThatEndsFailsTheQuestionsInFlight(t *testing.T) {
	f, _ := newTestForwarder()
	attachFwdHost(t, f, func(h *hostEnd, st *mux.Stream, q api.ResolverQuestion) {
		go func() { time.Sleep(50 * time.Millisecond); _ = h.sess.Close() }()
		<-st.Done()
	})
	r := f.ask("example.org", 1)
	if r.ans.RCode != api.ResolverRCodeServFail || r.ans.EDE != api.ResolverEDENetwork {
		t.Fatalf("%+v", r)
	}
	if f.attached() {
		for i := 0; i < 100 && f.attached(); i++ {
			time.Sleep(10 * time.Millisecond)
		}
		if f.attached() {
			t.Error("the ended session is still the session")
		}
	}
}

func TestAHostThatNeverAnswersIsGivenUpOnAfterTheHoldTime(t *testing.T) {
	f, _ := newTestForwarder()
	f.hold = func() time.Duration { return 100 * time.Millisecond }
	attachFwdHost(t, f, func(h *hostEnd, st *mux.Stream, q api.ResolverQuestion) { <-st.Done() })
	start := time.Now()
	r := f.ask("example.org", 1)
	if r.ans.RCode != api.ResolverRCodeServFail || r.ans.Why != "wei: the host did not answer in time" {
		t.Fatalf("%+v", r)
	}
	if d := time.Since(start); d < 250*time.Millisecond || d > 3*time.Second {
		t.Errorf("gave up after %v: the hold time and the slack are 300 ms", d)
	}
}

func TestALineOfTheHostThatIsNotUnderstoodIsServfail(t *testing.T) {
	for name, line := range map[string]string{
		"unknown field": `{"rcode":0,"surprise":1}`,
		"bad rcode":     `{"rcode":9}`,
		"bad address":   `{"rcode":0,"addrs":["not an address"]}`,
		"bad ede":       `{"rcode":3,"ede":7}`,
		"not json":      `rcode=0`,
		"too long":      `{"rcode":0,"why":"` + strings.Repeat("x", api.MaxResolverAnswerLine) + `"}`,
		"two values":    `{"rcode":0}{"rcode":0}`,
		"control byte":  `{"rcode":3,"why":"a\u0001b"}`,
	} {
		f, _ := newTestForwarder()
		attachFwdHost(t, f, func(h *hostEnd, st *mux.Stream, q api.ResolverQuestion) {
			_, _ = st.Write([]byte(line + "\n"))
			_ = st.CloseWrite()
			_ = st.SetReadDeadline(time.Now().Add(5 * time.Second))
			_, _ = io.Copy(io.Discard, st)
		})
		r := f.ask("example.org", 1)
		if r.dropped || r.ans.RCode != api.ResolverRCodeServFail || !strings.Contains(r.ans.Why, "was not understood") && !strings.Contains(r.ans.Why, "went away") {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

func TestADropAnswerIsNoAnswer(t *testing.T) {
	f, ctr := newTestForwarder()
	attachFwdHost(t, f, func(h *hostEnd, st *mux.Stream, q api.ResolverQuestion) {
		hostReply(st, api.ResolverAnswer{RCode: 5, Drop: true})
	})
	if r := f.ask("example.org", 1); !r.dropped {
		t.Fatalf("%+v", r)
	}
	if ctr.dropped.Load() != 1 {
		t.Errorf("dropped %d", ctr.dropped.Load())
	}
}

func TestANewSessionReplacesTheOldOne(t *testing.T) {
	f, _ := newTestForwarder()
	h1 := attachFwdHost(t, f, func(h *hostEnd, st *mux.Stream, q api.ResolverQuestion) { hostReply(st, api.ResolverAnswer{RCode: 3}) })
	h2 := attachFwdHost(t, f, func(h *hostEnd, st *mux.Stream, q api.ResolverQuestion) { hostReply(st, api.ResolverAnswer{RCode: 0}) })
	select { // the old session ends when the new one is set
	case <-h1.sess.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the old session was not closed")
	}
	if r := f.ask("example.org", 1); r.ans.RCode != 0 {
		t.Fatalf("the newer session answers: %+v", r)
	}
	select {
	case <-h1.sess.Done():
	case <-time.After(2 * time.Second):
		t.Error("the old session was not closed")
	}
	_ = h2
}

// ---- fuzz: the agent reads the host's line ----

func FuzzResolverAnswerLine(f *testing.F) {
	for _, s := range []string{`{"rcode":0,"addrs":["104.16.1.34"]}`, `{"rcode":3,"ede":15,"why":"wei: denied"}`, `{"rcode":5,"drop":true}`, `{}`, `{"rcode":0,"addrs":["::1"]}`,
		`{"rcode":2,"ede":23,"why":"x"}`, `{"rcode":0,"addrs":["1.1.1.1","1.1.1.1","1.1.1.1","1.1.1.1","1.1.1.1","1.1.1.1","1.1.1.1","1.1.1.1","1.1.1.1"]}`, `null`, `[]`, `{"rcode":1e3}`} {
		f.Add([]byte(s), uint16(1))
	}
	e := newDNSEngine(nil)
	e.table.Store(newResTable(testConfig(api.ResolverModeAll), nil))
	f.Fuzz(func(t *testing.T, line []byte, qtype uint16) {
		// What the agent does with the line: read it through ReadLine and the parser, and build a reply from it. Nothing panics, and a reply that is
		// built is a message a real parser reads.
		br := bufio.NewReader(strings.NewReader(string(line) + "\n"))
		raw, err := api.ReadLine(br, api.MaxResolverAnswerLine)
		if err != nil {
			return
		}
		ans, err := api.ParseResolverAnswer(raw)
		if err != nil {
			return
		}
		q := &question{id: 1, rd: true, raw: []byte{3, 'a', 'b', 'c', 0, 0, 1, 0, 1}, name: "abc", qtype: qtype, qclass: classIN, opt: true, optSize: 1232}
		r := &reply{q: q}
		e.fill(r, ans, qtype, 7)
		out := r.build(512)
		var p dnsmessage.Parser
		if _, err := p.Start(out); err != nil {
			t.Fatalf("a reply that does not parse: %v\n% x", err, out)
		}
		if _, err := p.AllQuestions(); err != nil {
			t.Fatalf("questions: %v", err)
		}
		if _, err := p.AllAnswers(); err != nil {
			t.Fatalf("answers: %v", err)
		}
		if _, err := p.AllAuthorities(); err != nil {
			t.Fatalf("authorities: %v", err)
		}
		if _, err := p.AllAdditionals(); err != nil {
			t.Fatalf("additionals: %v", err)
		}
		if len(out) > 512 {
			t.Fatalf("a UDP reply of %d bytes", len(out))
		}
	})
}

var (
	_ io.Reader = (*strings.Reader)(nil)
	_ netip.Addr
)
