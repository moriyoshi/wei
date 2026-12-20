package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// rig is a host server with the machine's end of a control session: the test plays the agent and opens the streams.
type rig struct {
	t      *testing.T
	srv    *Server
	guest  *mux.Session
	served atomic.Int32
	whos   chan Who
	hold   chan struct{} // closed to let the served connections end
	done   chan struct{}
	clock  atomic.Int64
}

func newRig(t *testing.T, o Options) *rig {
	t.Helper()
	r := &rig{t: t, whos: make(chan Who, 64), hold: make(chan struct{}), done: make(chan struct{})}
	r.clock.Store(time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC).UnixNano())
	if o.Name == "" {
		o.Name = "mcp"
	}
	if o.Who == (Who{}) {
		o.Who = Who{Env: "shop", Machine: "web"}
	}
	o.Now = func() time.Time { return time.Unix(0, r.clock.Load()).UTC() }
	o.Serve = func(ctx context.Context, who Who, open agentapi.RelayOpen, c Conn) {
		r.served.Add(1)
		r.whos <- who
		<-r.hold
	}
	r.srv = NewServer(o)
	hc, gc := net.Pipe()
	type res struct {
		s   *mux.Session
		err error
	}
	ch := make(chan res, 1)
	go func() {
		s, err := mux.Client(gc, gc, gc, mux.Config{Agent: "test-guest", MaxStreams: 256})
		ch <- res{s, err}
	}()
	hs, err := mux.Server(hc, hc, hc, mux.Config{Agent: "wei"})
	if err != nil {
		t.Fatal(err)
	}
	g := <-ch
	if g.err != nil {
		t.Fatal(g.err)
	}
	r.guest = g.s
	go func() {
		defer close(r.done)
		r.srv.Serve(context.Background(), hs)
	}()
	t.Cleanup(func() {
		select {
		case <-r.hold:
		default:
			close(r.hold)
		}
		_ = r.guest.Close()
		<-r.done
	})
	return r
}

func (r *rig) advance(d time.Duration) { r.clock.Add(int64(d)) }

// open opens a stream for target, sends line (a newline is added), and returns the host's answer: the line, and whether the stream gave one.
func (r *rig) open(target, line string) (agentapi.RelayOpened, bool, *mux.Stream) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	st, err := r.guest.Open(ctx, target)
	if err != nil {
		r.t.Fatal(err)
	}
	_, _ = st.Write([]byte(line + "\n"))
	_ = st.SetReadDeadline(time.Now().Add(3 * time.Second))
	ans, err := agentapi.ReadRelayLine(st)
	if err != nil {
		r.t.Logf("no answer: %v", err)
		return agentapi.RelayOpened{}, false, st
	}
	var o agentapi.RelayOpened
	if err := json.Unmarshal(ans, &o); err != nil {
		r.t.Fatalf("the answer is not JSON: %q", ans)
	}
	return o, true, st
}

func (r *rig) good() string { return `{"relay":"mcp","protocol":"stdio"}` }

func TestAnOpeningThatIsRightIsServedAsTheMachineOfTheSession(t *testing.T) {
	r := newRig(t, Options{})
	o, ok, _ := r.open("mcp", r.good())
	if !ok || !o.OK {
		t.Fatalf("%+v %v", o, ok)
	}
	select {
	case w := <-r.whos:
		if w != (Who{Env: "shop", Machine: "web"}) {
			t.Errorf("served as %+v", w)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("not served")
	}
	if s := r.srv.Stats(); s.Open != 1 || s.Opened != 1 {
		t.Errorf("%+v", s)
	}
}

// What the machine writes in its opening is never what says which machine it is, or which relay: both come from the session.
func TestAnOpeningThatNamesAnotherRelayOrMachineIsRefused(t *testing.T) {
	r := newRig(t, Options{})
	for _, line := range []string{
		`{"relay":"certs","protocol":"stdio"}`,
		`{"relay":"mcp","machine":"db","env":"other"}`,
		`{"relay":"mcp","env":"other"}`,
	} {
		o, ok, _ := r.open("mcp", line)
		if ok && o.OK {
			t.Errorf("%s was served", line)
		}
	}
	// A stream for a target that is not the relay's gets no answer at all.
	if _, ok, _ := r.open("certs", r.good()); ok {
		t.Error("a stream for another target was answered")
	}
	if r.served.Load() != 0 {
		t.Fatalf("%d connections were served", r.served.Load())
	}
}

func TestHostileOpeningsAreRefusedWithoutServing(t *testing.T) {
	r := newRig(t, Options{})
	for name, line := range map[string]string{
		"not JSON":       "hello",
		"empty":          "",
		"an array":       "[1,2]",
		"a number":       "7",
		"trailing value": `{"relay":"mcp"} {"relay":"mcp"}`,
		"trailing junk":  `{"relay":"mcp"} x`,
		"unknown field":  `{"relay":"mcp","path":"/etc/shadow"}`,
		"a path":         `{"relay":"../mcp"}`,
		"a long label":   `{"relay":"mcp","protocol":"` + strings.Repeat("p", 100) + `"}`,
		"a bad label":    `{"relay":"mcp","protocol":"a b"}`,
		"a wrong type":   `{"relay":5}`,
		"deep nesting":   strings.Repeat("[", 500),
		"too long":       `{"relay":"mcp","protocol":"` + strings.Repeat("x", 3000) + `"}`,
	} {
		o, ok, _ := r.open("mcp", line)
		if ok && o.OK {
			t.Errorf("%s: served", name)
		}
		if ok && o.Reason == "" {
			t.Errorf("%s: refused with no reason", name)
		}
	}
	if r.served.Load() != 0 {
		t.Fatalf("%d connections were served", r.served.Load())
	}
	if s := r.srv.Stats(); s.Open != 0 || s.Opened != 0 || s.Refused == 0 {
		t.Errorf("%+v", s)
	}
}

func TestTheConnectionLimitTurnsTheNextOneAway(t *testing.T) {
	r := newRig(t, Options{Limits: Limits{MaxConns: 3, OpensPerMinute: -1}})
	for i := 0; i < 3; i++ {
		if o, ok, _ := r.open("mcp", r.good()); !ok || !o.OK {
			t.Fatalf("connection %d: %+v %v", i, o, ok)
		}
	}
	o, ok, _ := r.open("mcp", r.good())
	if !ok || o.OK || !strings.Contains(o.Reason, "too many connections") {
		t.Fatalf("the fourth: %+v %v", o, ok)
	}
	close(r.hold)
	deadline := time.Now().Add(3 * time.Second)
	for r.srv.Stats().Open != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the connections did not end")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if o, ok, _ := r.open("mcp", r.good()); !ok || !o.OK {
		t.Errorf("after they ended: %+v %v", o, ok)
	}
}

func TestTheOpeningRateIsBoundedAndComesBack(t *testing.T) {
	r := newRig(t, Options{Limits: Limits{MaxConns: 64, OpensPerMinute: 60}})
	close(r.hold) // connections end at once: only the rate limits here
	served, refused := 0, 0
	for i := 0; i < 30; i++ {
		o, ok, _ := r.open("mcp", r.good())
		switch {
		case ok && o.OK:
			served++
		case ok && strings.Contains(o.Reason, "short time"):
			refused++
		default:
			t.Fatalf("%+v %v", o, ok)
		}
	}
	// The burst is 64 here (at least 10, the connection limit): all are served; a faster hammering than the rate would be refused.
	if served == 0 {
		t.Fatalf("served %d refused %d", served, refused)
	}
	r2 := newRig(t, Options{Limits: Limits{MaxConns: 4, OpensPerMinute: 60}})
	close(r2.hold)
	n := 0
	for {
		o, ok, _ := r2.open("mcp", r2.good())
		if !ok {
			t.Fatal("no answer")
		}
		if !o.OK {
			if !strings.Contains(o.Reason, "short time") {
				t.Fatalf("%+v", o)
			}
			break
		}
		if n++; n > 100 {
			t.Fatal("never limited")
		}
	}
	if n != 10 {
		t.Errorf("the burst was %d, want 10", n)
	}
	r2.advance(2 * time.Second) // 60 a minute: one a second
	if o, _, _ := r2.open("mcp", r2.good()); !o.OK {
		t.Errorf("after two seconds: %+v", o)
	}
}

func TestTheFeatureMayRefuseWithItsOwnWords(t *testing.T) {
	r := newRig(t, Options{Admit: func(agentapi.RelayOpen) error { return errors.New("the plugin is not running") }})
	o, ok, _ := r.open("mcp", r.good())
	if !ok || o.OK || o.Reason != "the plugin is not running" {
		t.Fatalf("%+v %v", o, ok)
	}
	if r.served.Load() != 0 || r.srv.Stats().Open != 0 {
		t.Error("a refused connection was served or kept a place")
	}
}

func TestAnOpeningThatNeverComesIsGivenUp(t *testing.T) {
	r := newRig(t, Options{Limits: Limits{OpenTimeout: 100 * time.Millisecond}})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	st, err := r.guest.Open(ctx, "mcp")
	if err != nil {
		t.Fatal(err)
	}
	_ = st.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.ReadAll(st); err != nil && !errors.Is(err, io.EOF) {
		// a reset is also the host giving up
		t.Logf("read: %v", err)
	}
	if r.served.Load() != 0 || r.srv.Stats().Open != 0 {
		t.Error("served")
	}
}

func TestConfigCarriesTheSameConnectionLimit(t *testing.T) {
	s := NewServer(Options{Name: "mcp", Limits: Limits{MaxConns: 7}, Serve: func(context.Context, Who, agentapi.RelayOpen, Conn) {}})
	c := s.Config("alice", "stdio")
	if c.User != "alice" || c.Protocol != "stdio" || c.MaxConns != 7 {
		t.Errorf("%+v", c)
	}
	if err := c.Check("mcp"); err != nil {
		t.Error(err)
	}
	if NewServer(Options{Name: "mcp", Limits: Limits{MaxConns: 1000}}).Config("u", "").MaxConns != agentapi.MaxRelayConns {
		t.Error("the limit is not capped")
	}
}

func TestNewServerRefusesANameThatIsNotARelays(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("no panic")
		}
	}()
	NewServer(Options{Name: "../x"})
}

// fuzzRig is one session for all the inputs of the fuzz run: a session per input would cost more memory than the input is worth.
type fuzzRig struct {
	once   sync.Once
	guest  *mux.Session
	served atomic.Int32
	bad    atomic.Value // string: a connection that was served though it should not have been
}

var fz fuzzRig

func (f *fuzzRig) start() {
	f.once.Do(func() {
		hc, gc := net.Pipe()
		gch := make(chan *mux.Session, 1)
		go func() {
			s, _ := mux.Client(gc, gc, gc, mux.Config{Agent: "g", MaxStreams: 256})
			gch <- s
		}()
		hs, err := mux.Server(hc, hc, hc, mux.Config{Agent: "wei", MaxStreams: 256})
		if err != nil {
			return
		}
		f.guest = <-gch
		srv := NewServer(Options{Name: "mcp", Who: Who{"e", "m"}, Limits: Limits{MaxConns: 64, OpensPerMinute: -1, OpenTimeout: 200 * time.Millisecond},
			Serve: func(ctx context.Context, w Who, o agentapi.RelayOpen, c Conn) {
				f.served.Add(1)
				if w != (Who{"e", "m"}) || o.Relay != "mcp" || o.Check("mcp") != nil {
					f.bad.Store("served as " + w.Env + "/" + w.Machine + " " + o.Relay)
				}
			}})
		go srv.Serve(context.Background(), hs)
	})
}

// Whatever bytes a machine sends as an opening: the host doesn't panic or hang, serves only an opening that parses and names the target,
// and answers with JSON lines or nothing.
func FuzzOpening(f *testing.F) {
	for _, s := range []string{`{"relay":"mcp","protocol":"stdio"}`, `{"relay":"mcp"}`, `{}`, `null`, "\x00\xff", `{"relay":"mcp","relay":"x"}`, `{"relay":"mcp"}` + "\n" + `{"relay":"mcp"}`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		fz.start()
		if fz.guest == nil {
			t.Skip()
		}
		before := fz.served.Load()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		st, err := fz.guest.Open(ctx, "mcp")
		if err != nil {
			t.Skip()
		}
		defer st.Close()
		_, _ = st.Write(data)
		_ = st.CloseWrite()
		_ = st.SetReadDeadline(time.Now().Add(2 * time.Second))
		out, _ := io.ReadAll(io.LimitReader(st, 1<<16))
		for _, line := range bytes.Split(bytes.TrimRight(out, "\n"), []byte("\n")) {
			if len(line) == 0 {
				continue
			}
			var o agentapi.RelayOpened
			if json.Unmarshal(line, &o) != nil {
				t.Fatalf("not a JSON answer: %.100q", line)
			}
		}
		if v := fz.bad.Load(); v != nil {
			t.Fatal(v)
		}
		if fz.served.Load() > before {
			if _, perr := ParseOpen(firstLine(data), "mcp"); perr != nil {
				t.Fatalf("%.100q was served but does not parse: %v", data, perr)
			}
		}
	})
}

func firstLine(b []byte) []byte {
	if i := bytes.IndexByte(b, '\n'); i >= 0 {
		return b[:i]
	}
	return b
}
