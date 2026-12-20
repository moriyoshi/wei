// Package relay is the daemon's end of the generic relay (internal/agent/api/relay.go, .agents/docs/design/plugins.md, "The relay"): the
// connections that programs in a machine make to a relay's socket arrive as streams of the machine's control session, and this package
// takes them, one by one, and hands them to the feature that owns the relay.
//
// What it does for every feature the same way: it names the machine from the session (never from what a stream says), reads the opening
// line within a time and a size, checks it with the same validator the agent uses, limits the connections at once and the openings in a
// minute, answers the opening, and counts. What runs over the bytes afterwards (MCP's JSON-RPC, a plugin's HTTP) is the feature's.
package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"time"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// Who is the machine a connection came from: the one whose control session carried it.
type Who struct{ Env, Machine string }

// Conn is a connection as the feature sees it: the stream. CloseWrite says "no more from me" and lets the other end finish reading what
// was sent; a plain Close resets the stream, and the peer drops the answers it has not read yet.
type Conn interface {
	io.ReadWriteCloser
	CloseWrite() error
}

// Limits bound what one relay of one machine may do. Zero values take the defaults.
type Limits struct {
	// MaxConns is how many connections may be open at once (default agentapi.DefaultRelayConns, at most agentapi.MaxRelayConns).
	MaxConns int
	// OpensPerMinute bounds how fast connections may be opened (default 600; the burst is MaxConns, at least 10). A negative number: no
	// bound.
	OpensPerMinute int
	// OpenTimeout bounds the wait for the opening line (default 10 s).
	OpenTimeout time.Duration
}

func (l Limits) withDefaults() Limits {
	if l.MaxConns <= 0 {
		l.MaxConns = agentapi.DefaultRelayConns
	}
	l.MaxConns = min(l.MaxConns, agentapi.MaxRelayConns)
	if l.OpensPerMinute == 0 {
		l.OpensPerMinute = 600
	}
	if l.OpenTimeout <= 0 {
		l.OpenTimeout = 10 * time.Second
	}
	return l
}

// Options configure a Server.
type Options struct {
	// Name is the relay's name; a stream for any other target is refused.
	Name string
	// Who is the machine; the daemon knows it from the engine, and every connection of this server is its.
	Who    Who
	Limits Limits
	// Admit, when set, may refuse a connection after its opening was validated; the error's text is told to the program, so it is the
	// daemon's own wording, never a guest's.
	Admit func(open agentapi.RelayOpen) error
	// Serve carries one admitted connection and returns when it is done; the server ends the stream after it (CloseWrite, then Close).
	Serve func(ctx context.Context, who Who, open agentapi.RelayOpen, c Conn)
	// Now is the clock (tests).
	Now func() time.Time
}

// Stats are what a server counts.
type Stats struct {
	// Open is the connections open now.
	Open int
	// Opened, Refused are the totals since the server was made: connections that were served, and ones that were turned away (a bad
	// opening, a limit, the feature's refusal).
	Opened, Refused uint64
}

// Server takes the connections of one relay of one machine. It outlives the control sessions: a machine that reconnects keeps its
// counts and its rate.
type Server struct {
	o   Options
	lim Limits
	now func() time.Time

	mu      sync.Mutex
	open    int
	opened  uint64
	refused uint64
	tokens  float64
	last    time.Time
	rate    float64 // tokens a second; 0: unbounded
	burst   float64
}

// NewServer makes a server. It panics for a name that is not a relay's, which is a bug of the caller.
func NewServer(o Options) *Server {
	if err := agentapi.CheckRelayName(o.Name); err != nil {
		panic("relay: " + err.Error())
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	s := &Server{o: o, lim: o.Limits.withDefaults(), now: o.Now}
	if s.lim.OpensPerMinute > 0 {
		s.rate = float64(s.lim.OpensPerMinute) / 60
		s.burst = float64(max(10, s.lim.MaxConns))
		s.tokens, s.last = s.burst, s.now()
	}
	return s
}

// Stats returns the counts.
func (s *Server) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Stats{Open: s.open, Opened: s.opened, Refused: s.refused}
}

// Config is the relay config to ask the machine's agent for: the user whose socket it is, and the same connection limit as this server.
func (s *Server) Config(user, protocol string) agentapi.RelayConfig {
	return agentapi.RelayConfig{User: user, Protocol: protocol, MaxConns: s.lim.MaxConns}
}

// takeTokenLocked says whether another opening is allowed now.
func (s *Server) takeTokenLocked() bool {
	if s.rate == 0 {
		return true
	}
	t := s.now()
	s.tokens = min(s.burst, s.tokens+t.Sub(s.last).Seconds()*s.rate)
	s.last = t
	if s.tokens < 1 {
		return false
	}
	s.tokens--
	return true
}

// Serve accepts the streams of the control session until it ends or ctx does, and serves each in its own goroutine. It closes the session
// before it returns and waits for the connections.
func (s *Server) Serve(ctx context.Context, sess *mux.Session) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-sess.Done():
		case <-ctx.Done():
		}
		cancel()
		_ = sess.Close()
	}()
	var wg sync.WaitGroup
	for {
		st, target, err := sess.Accept(ctx)
		if err != nil {
			break
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.handle(ctx, st, target)
		}()
	}
	cancel()
	wg.Wait()
}

func writeOpened(w io.Writer, o agentapi.RelayOpened) error {
	b, _ := json.Marshal(o)
	_, err := w.Write(append(b, '\n'))
	return err
}

// The sentences a program is told when it is turned away. They are ours.
const (
	reasonOpening = "the opening line is not understood"
	reasonLimit   = "too many connections from this machine"
	reasonRate    = "too many connections opened in a short time"
)

func (s *Server) refuse() {
	s.mu.Lock()
	s.refused++
	s.mu.Unlock()
}

// finish ends a stream the way the peer can read everything that was sent. A fin (CloseWrite) comes first; a plain Close resets the
// stream, and the peer drops the answers it has not read yet (found by TestTheConnectionLimitTurnsTheNextOneAway: the refusal's reason was
// lost about half the time). The peer's own end is waited for a moment, bounded in time and in bytes, so that a machine can't hold the
// stream.
func finish(st *mux.Stream) {
	_ = st.CloseWrite()
	_ = st.SetReadDeadline(time.Now().Add(time.Second))
	_, _ = io.Copy(io.Discard, io.LimitReader(st, 64<<10))
	_ = st.Close()
}

// handle is one connection. The machine is the one whose control session this is, whatever the opening says.
func (s *Server) handle(ctx context.Context, st *mux.Stream, target string) {
	defer finish(st)
	if target != s.o.Name {
		s.refuse()
		return
	}
	_ = st.SetReadDeadline(time.Now().Add(s.lim.OpenTimeout))
	line, err := agentapi.ReadRelayLine(st)
	if err != nil {
		s.refuse()
		return
	}
	_ = st.SetReadDeadline(time.Time{})
	open, err := ParseOpen(line, target)
	if err != nil {
		s.refuse()
		_ = writeOpened(st, agentapi.RelayOpened{Reason: reasonOpening})
		return
	}
	if reason := s.enter(); reason != "" {
		_ = writeOpened(st, agentapi.RelayOpened{Reason: reason})
		return
	}
	defer s.leave()
	if s.o.Admit != nil {
		if err := s.o.Admit(open); err != nil {
			s.refuse()
			_ = writeOpened(st, agentapi.RelayOpened{Reason: err.Error()})
			return
		}
	}
	if writeOpened(st, agentapi.RelayOpened{OK: true}) != nil {
		return
	}
	s.mu.Lock()
	s.opened++
	s.mu.Unlock()
	s.o.Serve(ctx, s.o.Who, open, st)
}

// enter takes a place for a connection: "" when there is one, else the reason it is turned away.
func (s *Server) enter() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open >= s.lim.MaxConns {
		s.refused++
		return reasonLimit
	}
	if !s.takeTokenLocked() {
		s.refused++
		return reasonRate
	}
	s.open++
	return ""
}

func (s *Server) leave() {
	s.mu.Lock()
	s.open--
	s.mu.Unlock()
}

// ErrOpening is the answer of ParseOpen to a line that is not a valid opening.
var ErrOpening = errors.New("the opening line is not valid")

// ParseOpen reads and validates the opening line of a stream for the relay named target. It is the one place that decides what an opening
// may say: the host reads nothing else from a machine before it has answered. Unknown fields, a second value, a name that is not the
// target's and a label that is not short are all refused.
func ParseOpen(line []byte, target string) (agentapi.RelayOpen, error) {
	var open agentapi.RelayOpen
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&open); err != nil {
		return agentapi.RelayOpen{}, ErrOpening
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) { // nothing may follow the object
		return agentapi.RelayOpen{}, ErrOpening
	}
	if err := open.Check(target); err != nil {
		return agentapi.RelayOpen{}, errors.Join(ErrOpening, err)
	}
	return open, nil
}
