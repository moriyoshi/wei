package mux

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"
)

// Hello is the first frame each way. The client sends it first, with a random
// Nonce; the server answers with its own, echoing the Nonce, so that an answer
// belongs to this session and no other.
type Hello struct {
	Proto int `json:"proto"`
	// Agent is the sender's program version (informational).
	Agent string `json:"agent,omitempty"`
	// Nonce is chosen by the client; the server repeats it.
	Nonce string `json:"nonce"`
	// Guest identifies the machine the server runs on (its own stable id), Boot
	// this start of it. The host keeps them to notice an instance that was
	// replaced under the same name, or a machine that restarted.
	Guest string `json:"guest,omitempty"`
	Boot  string `json:"boot,omitempty"`
	// What the sender is willing to receive.
	MaxFrame   int      `json:"max_frame"`
	Window     int      `json:"window"`
	MaxStreams int      `json:"max_streams"`
	Features   []string `json:"features,omitempty"`
}

// Goodbye reasons: why the peer closed the session on purpose.
const (
	// ByeRestart: the sender will come back soon (a daemon restart).
	ByeRestart = 1
	// ByeStopped: the sender stops for a long time (an upgrade, uninstall).
	ByeStopped = 2
	// ByeHalting: the machine is going down.
	ByeHalting = 3
)

// Bye is a goodbye the peer sent.
type Bye struct {
	Reason int
	Text   string
}

// Config sets up a session. Zero values are replaced by the defaults.
type Config struct {
	// Hello is what this side says about itself (Proto, Nonce and the limits
	// are filled in).
	Agent    string
	Guest    string
	Boot     string
	Features []string

	MaxFrame   int
	Window     int
	MaxStreams int

	// PingEvery and PingTimeout: a ping after this much silence, and the
	// silence after which the session is declared dead. Each end pings when
	// it has heard nothing for PingEvery, and what it hears (a ping too)
	// ends the silence: two ends with the same value ping together, four
	// frames in each round, and ends with different values give two, the
	// one with the shorter value pinging and the other only answering
	// (PingHost, PingGuest).
	PingEvery   time.Duration
	PingTimeout time.Duration
	// HelloTimeout bounds the exchange of hellos.
	HelloTimeout time.Duration
}

// The pings of a session between the daemon and a Linux guest (PROPOSED, JOURNAL.md 2026-12-31). An idle machine's session carries nothing but pings, and
// each frame passes through Incus's exec: with 20 machines the 5 s of both ends (four frames in a round) were most of what Incus spent on an idle
// daemon. The host asks every 10 s and the guest, which would ask after 14 s, is asked before that and never does while the host lives. The silence
// that ends a session (PingTimeout, 20 s) is the same, and so is the time a dead peer is noticed in; a live peer has 10 s, not 15, to answer.
// Windows guests keep 5 s at both ends (the guest's watchdog and the stalls of its Incus agent were fitted to it).
const (
	PingHost  = 10 * time.Second
	PingGuest = 14 * time.Second
)

func (c *Config) defaults() {
	if c.MaxFrame <= 0 || c.MaxFrame > HardMaxFrame {
		c.MaxFrame = DefaultMaxFrame
	}
	c.MaxFrame = max(c.MaxFrame, MinMaxFrame)
	if c.Window <= 0 {
		c.Window = DefaultWindow
	}
	if c.MaxStreams <= 0 {
		c.MaxStreams = DefaultMaxStreams
	}
	if c.PingEvery <= 0 {
		c.PingEvery = 5 * time.Second
	}
	if c.PingTimeout <= 0 {
		c.PingTimeout = 20 * time.Second
	}
	if c.HelloTimeout <= 0 {
		c.HelloTimeout = 15 * time.Second
	}
}

// PingEvery is the silence after which this end pings.
func (s *Session) PingEvery() time.Duration { return s.cfg.PingEvery }

// PingsSent is how many pings this end has sent (a side that is pinged often enough never has to).
func (s *Session) PingsSent() uint64 { return s.pings.Load() }

// Session is one end of a multiplexed pipe.
type Session struct {
	cfg    Config
	client bool
	r      *bufio.Reader
	w      io.Writer
	closer io.Closer

	Peer Hello // the other side's hello (set before the session is returned)

	mu      sync.Mutex
	streams map[uint32]*Stream
	nextID  uint32 // client: next id to allocate; server: highest id seen
	ctrl    [][]byte
	pong    []byte // the pong to send next, if a ping is unanswered (one at most)
	dataQ   []*Stream
	slots   *sync.Cond // streams waiting for a free stream slot (Open)
	kick    chan struct{}

	err      error
	done     chan struct{}
	bye      *Bye
	byeSent  bool
	lastRecv time.Time
	accept   chan *Stream

	sent, received uint64        // bytes of data frames, for tests and the log
	pings          atomic.Uint64 // pings this side sent
	inflight       bool          // the writer is inside a Write of the pipe
	writeStart     time.Time     // since when
}

// Client starts the session on the host's end of the pipe: it sends its hello
// and waits for the guest's.
func Client(r io.Reader, w io.Writer, c io.Closer, cfg Config) (*Session, error) {
	return start(r, w, c, cfg, true)
}

// Server starts the session on the guest's end of the pipe: it waits for the
// client's hello and answers it.
func Server(r io.Reader, w io.Writer, c io.Closer, cfg Config) (*Session, error) {
	return start(r, w, c, cfg, false)
}

func newNonce() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func start(r io.Reader, w io.Writer, c io.Closer, cfg Config, client bool) (*Session, error) {
	cfg.defaults()
	s := &Session{
		cfg: cfg, client: client, r: bufio.NewReaderSize(r, 64<<10), w: w, closer: c,
		streams: map[uint32]*Stream{}, kick: make(chan struct{}, 1),
		done: make(chan struct{}), accept: make(chan *Stream, cfg.MaxStreams+1),
		lastRecv: time.Now(),
	}
	s.slots = sync.NewCond(&s.mu)
	if client {
		s.nextID = 1
	}
	// The hellos are exchanged before the writer starts, so that the handshake
	// has its own deadline: if nothing comes the pipe is closed.
	hs := time.AfterFunc(cfg.HelloTimeout, func() { s.fail(fmt.Errorf("%w: no hello within %s", ErrTimeout, cfg.HelloTimeout)) })
	defer hs.Stop()
	mine := Hello{Proto: ProtoVersion, Agent: cfg.Agent, Guest: cfg.Guest, Boot: cfg.Boot,
		MaxFrame: cfg.MaxFrame, Window: cfg.Window, MaxStreams: cfg.MaxStreams, Features: cfg.Features}
	var theirs Hello
	var err error
	if client {
		mine.Nonce = newNonce()
		if err = s.writeHello(mine); err == nil {
			theirs, err = s.readHello()
		}
		if err == nil && theirs.Nonce != mine.Nonce {
			err = protoErr("the hello answers another session")
		}
	} else {
		theirs, err = s.readHello()
		if err == nil {
			mine.Nonce = theirs.Nonce
			err = s.writeHello(mine)
		}
	}
	if err == nil {
		err = checkHello(theirs)
	}
	if err != nil {
		s.fail(err)
		s.mu.Lock()
		e := s.err
		s.mu.Unlock()
		return nil, e
	}
	theirs.MaxFrame = min(theirs.MaxFrame, HardMaxFrame)
	s.Peer = theirs
	s.lastRecv = time.Now()
	go s.writeLoop()
	go s.readLoop()
	go s.pinger()
	return s, nil
}

func checkHello(h Hello) error {
	if h.Proto < 1 {
		return protoErr("protocol version %d", h.Proto)
	}
	if h.MaxFrame < MinMaxFrame || h.Window < 1 || h.MaxStreams < 1 || h.Window > 64<<20 || h.MaxStreams > 1024 {
		return protoErr("limits in the hello are out of range")
	}
	if len(h.Nonce) < 8 || len(h.Nonce) > 64 {
		return protoErr("bad nonce")
	}
	return nil
}

func (s *Session) writeHello(h Hello) error {
	b, _ := json.Marshal(h)
	_, err := s.w.Write(appendFrame(nil, tHello, 0, b))
	return err
}

func (s *Session) readHello() (Hello, error) {
	var hdr [headerLen]byte
	f, err := readFrame(s.r, &hdr, maxHello)
	if err != nil {
		return Hello{}, err
	}
	if f.typ != tHello || f.stream != 0 {
		return Hello{}, protoErr("the first frame is not a hello")
	}
	var h Hello
	if err := json.Unmarshal(f.payload, &h); err != nil {
		return Hello{}, protoErr("hello: %v", err)
	}
	return h, nil
}

// Done is closed when the session ended; Err then says why (nil after a
// goodbye or a local Close).
func (s *Session) Done() <-chan struct{} { return s.done }

// Err returns why the session ended, or nil while it runs or after a clean end.
func (s *Session) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err == ErrClosed {
		return nil
	}
	return s.err
}

// Bye returns the goodbye the peer sent, if it did.
func (s *Session) Bye() *Bye {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bye
}

// NumStreams returns the number of open streams.
func (s *Session) NumStreams() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.streams)
}

// fail ends the session with err (once).
func (s *Session) fail(err error) {
	s.mu.Lock()
	if s.err != nil {
		s.mu.Unlock()
		return
	}
	s.err = err
	close(s.done)
	for _, st := range s.streams {
		st.endLocked(err)
	}
	s.streams = map[uint32]*Stream{}
	s.ctrl, s.dataQ, s.pong = nil, nil, nil
	s.slots.Broadcast()
	s.mu.Unlock()
	if s.closer != nil {
		_ = s.closer.Close()
	}
}

// Close ends the session at once.
func (s *Session) Close() error {
	s.fail(ErrClosed)
	return nil
}

// Goodbye tells the peer why the session ends, waits (briefly) for the
// frame to leave, and closes. A guest that knows the closing is on purpose
// does not try to revive the connection.
func (s *Session) Goodbye(reason int, text string) {
	if len(text) > maxReasonLen {
		text = text[:maxReasonLen]
	}
	p := make([]byte, 2, 2+len(text))
	binary.LittleEndian.PutUint16(p, uint16(reason))
	p = append(p, text...)
	s.mu.Lock()
	if s.err == nil && !s.byeSent {
		s.byeSent = true
		s.ctrl = append(s.ctrl, appendFrame(nil, tGoodbye, 0, p))
		s.wake()
	}
	s.mu.Unlock()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		busy := len(s.ctrl) > 0 || s.pong != nil || s.inflight
		dead := s.err != nil
		s.mu.Unlock()
		if !busy || dead {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	_ = s.Close()
}

func (s *Session) wake() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// Open opens a stream to the named target on the server. It waits while the
// server's limit of streams is reached.
func (s *Session) Open(ctx context.Context, target string) (*Stream, error) {
	if !s.client {
		return nil, fmt.Errorf("mux: only the client opens streams")
	}
	if target == "" || len(target) > maxTargetLen {
		return nil, fmt.Errorf("mux: bad target name")
	}
	stop := context.AfterFunc(ctx, func() {
		s.mu.Lock()
		s.slots.Broadcast()
		s.mu.Unlock()
	})
	defer stop()
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		if s.err != nil {
			return nil, s.errForCaller()
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(s.streams) < s.Peer.MaxStreams {
			break
		}
		s.slots.Wait()
	}
	if s.nextID >= maxClientStreamID {
		// The ids are about to wrap: end this session (the host starts
		// another for its next call).
		s.mu.Unlock()
		s.fail(ErrExhausted)
		s.mu.Lock()
		return nil, s.errForCaller()
	}
	id := s.nextID
	s.nextID += 2
	st := s.newStream(id)
	s.streams[id] = st
	s.ctrl = append(s.ctrl, appendFrame(nil, tOpen, id, []byte(target)))
	s.wake()
	return st, nil
}

func (s *Session) errForCaller() error {
	if s.err == ErrClosed {
		return io.ErrClosedPipe
	}
	return s.err
}

// Accept returns the next stream the client opened, and its target.
func (s *Session) Accept(ctx context.Context) (*Stream, string, error) {
	select {
	case st := <-s.accept:
		return st, st.target, nil
	case <-s.done:
		select {
		case st := <-s.accept:
			return st, st.target, nil
		default:
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		return nil, "", s.errForCaller()
	case <-ctx.Done():
		return nil, "", ctx.Err()
	}
}

// writeLoop is the only writer of the pipe. Control frames always go first;
// data frames go one per stream in turn, so that a bulk transfer cannot hold
// up the others for more than one frame.
func (s *Session) writeLoop() {
	var buf []byte
	for {
		s.mu.Lock()
		for s.err == nil && len(s.ctrl) == 0 && s.pong == nil && len(s.dataQ) == 0 {
			s.mu.Unlock()
			select {
			case <-s.kick:
			case <-s.done:
			}
			s.mu.Lock()
		}
		if s.err != nil {
			s.mu.Unlock()
			return
		}
		buf = buf[:0]
		if len(s.ctrl) > 0 {
			buf = append(buf, s.ctrl[0]...)
			s.ctrl[0] = nil
			s.ctrl = s.ctrl[1:]
		} else if s.pong != nil {
			buf = append(buf, s.pong...)
			s.pong = nil
		} else {
			st := s.dataQ[0]
			s.dataQ[0] = nil
			s.dataQ = s.dataQ[1:]
			f := st.slot
			st.slot = nil
			buf = appendFrame(buf, tData, st.id, f)
			s.sent += uint64(len(f))
			st.cond.Broadcast() // the slot is free again
		}
		s.inflight, s.writeStart = true, time.Now()
		s.mu.Unlock()
		_, err := s.w.Write(buf)
		s.mu.Lock()
		s.inflight = false
		s.mu.Unlock()
		if err != nil {
			s.fail(fmt.Errorf("mux: write: %w", err))
			return
		}
	}
}

func (s *Session) pinger() {
	t := time.NewTicker(min(s.cfg.PingEvery, time.Second))
	defer t.Stop()
	var lastPing time.Time
	for {
		select {
		case <-s.done:
			return
		case now := <-t.C:
			s.mu.Lock()
			quiet := now.Sub(s.lastRecv)
			if quiet > s.cfg.PingTimeout {
				s.mu.Unlock()
				s.fail(fmt.Errorf("%w for %s", ErrTimeout, quiet.Truncate(time.Second)))
				return
			}
			if s.inflight && now.Sub(s.writeStart) > s.cfg.PingTimeout {
				// A peer that answers pings but doesn't read what we write
				// holds the writer, and with it every stream, for ever.
				stuck := now.Sub(s.writeStart).Truncate(time.Millisecond)
				s.mu.Unlock()
				s.fail(fmt.Errorf("%w: a write made no progress for %s", ErrTimeout, stuck))
				return
			}
			if quiet >= s.cfg.PingEvery && now.Sub(lastPing) >= s.cfg.PingEvery {
				lastPing = now
				s.pings.Add(1)
				var p [8]byte
				binary.LittleEndian.PutUint64(p[:], uint64(now.UnixNano()))
				s.ctrl = append(s.ctrl, appendFrame(nil, tPing, 0, p[:]))
				s.wake()
			}
			s.mu.Unlock()
		}
	}
}

func (s *Session) readLoop() {
	var hdr [headerLen]byte
	for {
		f, err := readFrame(s.r, &hdr, s.cfg.MaxFrame)
		if err != nil {
			s.mu.Lock()
			bye := s.bye != nil
			s.mu.Unlock()
			if bye || err == io.EOF {
				s.fail(ErrClosed)
			} else {
				s.fail(err)
			}
			return
		}
		if err := s.handle(f); err != nil {
			s.fail(err)
			return
		}
	}
}

func (s *Session) handle(f frame) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastRecv = time.Now()
	if s.err != nil {
		return s.err
	}
	if err := s.handleLocked(f); err != nil {
		return err
	}
	// Whatever the peer provokes (a refusal for each open, a credit for each
	// read) is answered in the control lane; a peer that doesn't read the
	// answers must not make the queue grow without end.
	if len(s.ctrl) > maxCtrlQueue {
		return fmt.Errorf("%w: %d control frames wait for a peer that does not read", ErrTimeout, len(s.ctrl))
	}
	return nil
}

func (s *Session) handleLocked(f frame) error {
	switch f.typ {
	case tHello:
		return protoErr("a second hello")
	case tPing:
		if len(f.payload) != 8 || f.stream != 0 {
			return protoErr("bad ping")
		}
		// One pong waits at most: a peer that doesn't read can't make the
		// queue grow by pinging.
		s.pong = appendFrame(s.pong[:0], tPong, 0, f.payload)
		s.wake()
	case tPong:
		if len(f.payload) != 8 || f.stream != 0 {
			return protoErr("bad pong")
		}
	case tGoodbye:
		if f.stream != 0 || len(f.payload) < 2 || len(f.payload) > 2+maxReasonLen {
			return protoErr("bad goodbye")
		}
		s.bye = &Bye{Reason: int(binary.LittleEndian.Uint16(f.payload)), Text: sanitize(string(f.payload[2:]))}
		// The peer closes the pipe after this; the end of input then ends the
		// session without an error.
	case tOpen:
		return s.handleOpen(f)
	case tData, tFin, tReset, tCredit:
		return s.handleStream(f)
	default:
		if f.critical {
			return protoErr("unsupported critical frame type %d", f.typ)
		}
		// Unknown and not critical: skipped (its payload was read and bounded).
	}
	return nil
}

func (s *Session) handleOpen(f frame) error {
	if s.client {
		return protoErr("the server opened a stream")
	}
	if f.stream == 0 || f.stream%2 == 0 || f.stream <= s.nextID {
		return protoErr("bad stream id %d", f.stream)
	}
	if len(f.payload) == 0 || len(f.payload) > maxTargetLen {
		return protoErr("bad target name length")
	}
	s.nextID = f.stream
	if len(s.streams) >= s.cfg.MaxStreams {
		s.ctrl = append(s.ctrl, appendFrame(nil, tReset, f.stream, []byte("too many streams")))
		s.wake()
		return nil
	}
	st := s.newStream(f.stream)
	st.target = sanitize(string(f.payload))
	s.streams[f.stream] = st
	s.accept <- st // cannot block: it holds at most MaxStreams streams
	return nil
}

func (s *Session) handleStream(f frame) error {
	if f.stream == 0 {
		return protoErr("stream frame without a stream")
	}
	st := s.streams[f.stream]
	if st == nil {
		// A frame for a stream that is gone is normal after a reset or a
		// close crossing in flight; for one that was never opened it is not.
		known := f.stream < s.nextID
		if !s.client {
			known = f.stream <= s.nextID
		}
		if !known || f.stream%2 == 0 {
			return protoErr("frame for the unknown stream %d", f.stream)
		}
		return nil
	}
	switch f.typ {
	case tData:
		n := len(f.payload)
		if n > st.recvCredit {
			return protoErr("stream %d sent %d bytes beyond its credit", f.stream, n)
		}
		st.recvCredit -= n
		s.received += uint64(n)
		if st.closedLocal {
			// Nobody reads any more: drop it, and the credit is not needed.
			return nil
		}
		st.rbuf = append(st.rbuf, f.payload...)
		st.cond.Broadcast()
	case tFin:
		st.finRecv = true
		st.cond.Broadcast()
		s.maybeRemove(st)
	case tReset:
		st.endLocked(fmt.Errorf("%w: reset by the peer: %s", ErrClosed, sanitize(string(f.payload))))
		s.removeLocked(st)
	case tCredit:
		if len(f.payload) != 4 {
			return protoErr("bad credit")
		}
		n := int64(binary.LittleEndian.Uint32(f.payload))
		if n <= 0 || int64(st.sendCredit)+n > int64(s.Peer.Window) {
			return protoErr("stream %d credit %d beyond the window", f.stream, n)
		}
		st.sendCredit += int(n)
		st.cond.Broadcast()
	}
	return nil
}

func (s *Session) removeLocked(st *Stream) {
	if s.streams[st.id] == st {
		delete(s.streams, st.id)
		s.slots.Broadcast()
	}
}

// maybeRemove forgets a stream that both sides have finished.
func (s *Session) maybeRemove(st *Stream) {
	if st.finRecv && st.finSent {
		s.removeLocked(st)
	}
}

// sanitize keeps text from the peer short and printable.
func sanitize(t string) string {
	b := make([]rune, 0, len(t))
	for _, r := range t {
		if len(b) >= 200 {
			break
		}
		if r < 0x20 || r == 0x7f || r == 0xfffd {
			r = '?'
		}
		b = append(b, r)
	}
	return string(b)
}
