// Package screensession is the daemon's side of graphical screens: it hands
// out sessions, checks who may open their channels, reads each channel's SPICE
// link message and refuses what is not allowed before a byte goes on, and
// carries the bytes both ways with bounded memory. It knows nothing about
// Incus or WebSockets: a screen is an engine.Screen and a channel's transport
// is a Conn.
//
// What a session is, and when it ends, is part of the API contract
// (api/openapi.yaml, screens/{id}/channel):
//
//   - One ticket opens every channel of a session, for as long as it lives.
//   - The first channel must come within 30 seconds, and at most 8 channels
//     are open at once.
//   - It ends when no channel has been open for 10 seconds, on Delete, when
//     the machine stops, when its screen ends, or when the login that opened
//     it ends.
//
// A session holds a resource that outlives the request that made it (an Incus
// console operation, an exec in a guest), so every way out of a session goes
// through end, which releases it exactly once.
package screensession

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

// WebSocket close codes the channels use.
const (
	CloseNormal      = 1000
	CloseGoingAway   = 1001
	CloseUnsupported = 1003
	ClosePolicy      = 1008
	CloseInternal    = 1011
)

// Close reasons for a channel that was refused. They are part of the contract.
const (
	ReasonChannelNotAllowed = "channel type not allowed"
	ReasonBadLink           = "bad link message"
	ReasonLinkTimeout       = "link message not received in time"
	ReasonTextMessage       = "binary messages only"
)

// Errors from Reserve and Open.
var (
	// ErrEnded: the session is over.
	ErrEnded = errors.New("the screen session has ended")
	// ErrTooManyChannels: the session has its 8 channels.
	ErrTooManyChannels = errors.New("the screen session already has the most channels it allows")
	// ErrTooManySessions: the daemon has its most sessions open.
	ErrTooManySessions = errors.New("too many screen sessions are open")
	// ErrTooManyWatches: the daemon has its most watches open.
	ErrTooManyWatches = errors.New("too many screens are being watched")
	// ErrText is what a Conn returns for a message that is not binary.
	ErrText = errors.New("text message")
)

// Conn is one channel's transport: a WebSocket whose messages are raw SPICE
// bytes. Read returns the next whole binary message and ErrText for a text
// one; both Read and Write must return when ctx ends. Close sends the close
// code and reason and drops the connection; it must not block for long, and
// it may be called more than once and from several goroutines (the first call
// wins).
type Conn interface {
	Read(ctx context.Context) ([]byte, error)
	Write(ctx context.Context, b []byte) error
	Close(code int, reason string)
}

// Options tune a Manager; the zero value is the contract's numbers.
type Options struct {
	Log *slog.Logger
	// FirstChannel is how long a new session waits for its first channel
	// (30 s), Idle how long it lives with none (10 s), and LinkTimeout how long
	// a channel has to send its link message (10 s).
	FirstChannel, Idle, LinkTimeout time.Duration
	// MaxChannels is per session (8); MaxSessions is for the daemon (32).
	MaxChannels, MaxSessions int
	// MaxWatches is the daemon's limit of read-only watches (32). They are
	// counted apart from the sessions, so that watchers can't keep anyone
	// from opening a screen.
	MaxWatches int
	// Now is the clock for expires_at.
	Now func() time.Time
}

func (o *Options) defaults() {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.FirstChannel <= 0 {
		o.FirstChannel = api.ScreenFirstChannelTimeout
	}
	if o.Idle <= 0 {
		o.Idle = api.ScreenIdleTimeout
	}
	if o.LinkTimeout <= 0 {
		o.LinkTimeout = 10 * time.Second
	}
	if o.MaxChannels <= 0 {
		o.MaxChannels = api.ScreenMaxChannels
	}
	if o.MaxSessions <= 0 {
		o.MaxSessions = 32
	}
	if o.MaxWatches <= 0 {
		o.MaxWatches = api.ScreenMaxWatches
	}
	if o.Now == nil {
		o.Now = time.Now
	}
}

// Manager owns the open sessions.
type Manager struct {
	o Options
	clipState

	mu       sync.Mutex
	sessions map[string]*Session
	closed   bool
	// eng is the engine Watch follows, which is asked for a machine's state
	// when a channel ends without a reason.
	eng engine.Engine

	// active counts the channels that are reserved and not yet released, so
	// that Close can wait for their close frames to be sent.
	active atomic.Int64
}

// New returns a Manager with no sessions.
func New(o Options) *Manager {
	o.defaults()
	return &Manager{o: o, sessions: map[string]*Session{},
		clipState: clipState{clipClean: map[string]bool{}, clipGen: map[string]uint64{}, clipAsked: map[string]uint64{}}}
}

// Session is one open screen.
type Session struct {
	m       *Manager
	id      string
	env     string
	machine string
	owner   string
	screen  engine.Screen
	ticket  [sha256.Size]byte
	// watch is a read-only view of a screen an AI client holds: it counts
	// apart from the others and is never "a person using the screen".
	watch bool

	done chan struct{}

	// lastInput is when a person last did something on this session: sent a
	// key or a mouse event, opened it, or connected a channel to it (a page that
	// is opened, taken over or reloaded has a person at it who has not typed
	// yet; nothing else tells the daemon). Unix nanoseconds, 0 for never.
	lastInput atomic.Int64

	mu         sync.Mutex
	why        string
	code       int    // the close code of the end (api.ScreenClose*), 0 for the ordinary one
	takeover   string // an AI client is taking the screen over: the reason the session ends with
	ended      bool
	channels   int
	everOpened bool
	timer      *time.Timer

	playback   atomic.Bool  // a playback channel is open: a session has one
	audioBytes atomic.Int64 // the sound relayed to the browser, for the stats

	relay relayStats // the display channel's timing, recorded while the Performance panel asks

	inj atomic.Pointer[injector] // the inputs channel of a person's viewer, while one is connected
}

func random(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("screensession: no randomness: " + err.Error()) // like crypto/rand's own contract
	}
	return b
}

// Open registers a screen as a session and returns what the viewer needs. The
// Manager owns scr from here on: it is closed when the session ends, and
// also when Open fails. owner identifies the login that opened it ("" for the
// Unix socket, where there is no login); it decides who may close it and
// which logout ends it.
func (m *Manager) Open(owner, env, machine string, scr engine.Screen) (api.ScreenSession, error) {
	return m.open(owner, env, machine, scr, false)
}

// OpenWatch is Open for a read-only view of a screen that an AI client holds
// (package screenwatch). Watches have a limit of their own, and are not "a
// person using the screen": they don't count in InUse or RecentInput, and an
// AI client's taking the screen over leaves them to the client's own end.
func (m *Manager) OpenWatch(owner, env, machine string, scr engine.Screen) (api.ScreenSession, error) {
	return m.open(owner, env, machine, scr, true)
}

func (m *Manager) open(owner, env, machine string, scr engine.Screen, watch bool) (api.ScreenSession, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		scr.Close()
		return api.ScreenSession{}, ErrEnded
	}
	if watches := m.watchesLocked(); (!watch && len(m.sessions)-watches >= m.o.MaxSessions) || (watch && watches >= m.o.MaxWatches) {
		m.mu.Unlock()
		scr.Close()
		if watch {
			return api.ScreenSession{}, ErrTooManyWatches
		}
		return api.ScreenSession{}, ErrTooManySessions
	}
	id := hex.EncodeToString(random(16))
	ticket := base64.RawURLEncoding.EncodeToString(random(32))
	s := &Session{m: m, id: id, env: env, machine: machine, owner: owner, screen: scr, watch: watch,
		ticket: sha256.Sum256([]byte(ticket)), done: make(chan struct{})}
	if !watch {
		s.lastInput.Store(m.o.Now().UnixNano())
	}
	m.sessions[id] = s
	m.mu.Unlock()

	s.mu.Lock()
	s.timer = time.AfterFunc(m.o.FirstChannel, func() { s.end("no channel was opened in time") })
	s.mu.Unlock()
	go func() {
		select {
		case <-scr.Done():
			r := scr.Reason()
			code := 0
			if c, ok := scr.(interface{ EndCode() int }); ok {
				code = c.EndCode()
			}
			if t := s.takeoverReason(); t != "" {
				r, code = t, api.ScreenCloseTakenOver
			}
			if r == "" {
				r = "the screen ended"
			}
			s.endCode(code, r)
		case <-s.done:
		}
	}()
	m.o.Log.Info("screen session opened", "session", id, "kind", scr.Kind(), "environment", env, "machine", machine, "watch", watch)
	return api.ScreenSession{ID: id, Kind: scr.Kind(), Ticket: ticket, Password: scr.Password(),
		ExpiresAt: m.o.Now().Add(m.o.FirstChannel).UTC(), ReadOnly: watch}, nil
}

// watchesLocked counts the watches among the sessions.
func (m *Manager) watchesLocked() int {
	n := 0
	for _, s := range m.sessions {
		if s.watch {
			n++
		}
	}
	return n
}

// Get finds a live session of that machine.
func (m *Manager) Get(id, env, machine string) (*Session, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[id]
	if s == nil || s.env != env || s.machine != machine {
		return nil, false
	}
	return s, true
}

// Delete ends a session on request. A non-empty owner may only end its own
// sessions; the Unix socket passes "" and may end any. It reports whether a
// session was ended.
func (m *Manager) Delete(id, env, machine, owner string) bool {
	s, ok := m.Get(id, env, machine)
	if !ok || (owner != "" && s.owner != owner) {
		return false
	}
	s.end("session closed")
	return true
}

// CloseOwner ends the sessions a login opened, when the login ends.
func (m *Manager) CloseOwner(owner string) {
	if owner == "" {
		return
	}
	for _, s := range m.snapshot() {
		if s.owner == owner {
			s.end("login ended")
		}
	}
}

// CloseMachine ends a machine's sessions (stopped, removed).
func (m *Manager) CloseMachine(env, machine, reason string) {
	for _, s := range m.snapshot() {
		if s.env == env && (machine == "" || s.machine == machine) {
			s.end(reason)
		}
	}
}

// CloseKind ends the sessions of one kind of a machine, for a desktop that is
// stopped.
func (m *Manager) CloseKind(env, machine string, kind api.ScreenKind, reason string) {
	for _, s := range m.snapshot() {
		if s.env == env && s.machine == machine && s.screen.Kind() == kind {
			s.end(reason)
		}
	}
}

// InUse says whether a session of that kind is open on the machine: a person
// is viewing it.
func (m *Manager) InUse(env, machine string, kind api.ScreenKind) bool {
	for _, s := range m.snapshot() {
		if !s.watch && s.env == env && s.machine == machine && s.screen.Kind() == kind {
			return true
		}
	}
	return false
}

// BeginTakeover is for an AI client that is about to take the screen over
// from the people who have it open (not the watchers of a client's screen:
// they follow the client's own session). It marks their sessions, and returns
// the way to finish: finish(true) ends them with the code api.ScreenCloseTakenOver
// and the reason; finish(false) takes the marks off and leaves them. A session
// whose screen is cut by the takeover itself in between (the guest has one
// viewer, and the client is the new one) ends with the same code and reason, not
// with the guest's.
func (m *Manager) BeginTakeover(env, machine string, kind api.ScreenKind, reason string) (finish func(ok bool)) {
	var marked []*Session
	for _, s := range m.snapshot() {
		if s.watch || s.env != env || s.machine != machine || s.screen.Kind() != kind {
			continue
		}
		s.mu.Lock()
		if !s.ended {
			s.takeover = reason
			marked = append(marked, s)
		}
		s.mu.Unlock()
	}
	return func(ok bool) {
		for _, s := range marked {
			if ok {
				s.endCode(api.ScreenCloseTakenOver, reason)
				continue
			}
			s.mu.Lock()
			s.takeover = ""
			s.mu.Unlock()
		}
	}
}

func (s *Session) takeoverReason() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.takeover
}

// Close ends every session and refuses new ones: the daemon is leaving.
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	for _, s := range m.snapshot() {
		s.end("the daemon is shutting down")
	}
	// The viewers are told why before the daemon cancels the requests'
	// contexts, which would drop their connections without a close frame.
	deadline := time.Now().Add(closeWait)
	for m.active.Load() > 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
}

// closeWait bounds how long Close waits for channels to say goodbye: a viewer
// that does not answer the close frame is dropped after the connection
// adapter's own limit, so this need not be longer.
const closeWait = 3 * time.Second

// Count is the number of open sessions.
func (m *Manager) Count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sessions)
}

func (m *Manager) snapshot() []*Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		out = append(out, s)
	}
	return out
}

// ID is the session's id.
func (s *Session) ID() string { return s.id }

// Kind is the kind of its screen.
func (s *Session) Kind() api.ScreenKind { return s.screen.Kind() }

// CheckTicket compares ticket with the session's in constant time. Only a
// hash of the ticket is kept, and both sides are hashed first, so the compare
// doesn't depend on how much of a guess is right or on its length.
func (s *Session) CheckTicket(ticket string) bool {
	h := sha256.Sum256([]byte(ticket))
	return subtle.ConstantTimeCompare(h[:], s.ticket[:]) == 1
}

// end ends the session once: it stops the timers, closes the screen (which
// ends every channel's backend) and forgets the session. Channels notice
// through Done and close their WebSockets with the reason.
func (s *Session) end(reason string) { s.endCode(0, reason) }

// endCode is end with the close code the viewers are given (see
// api.ScreenClose*; 0 is the ordinary one).
func (s *Session) endCode(code int, reason string) {
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	s.ended = true
	s.why = reason
	s.code = code
	if s.timer != nil {
		s.timer.Stop()
	}
	close(s.done)
	s.mu.Unlock()

	s.m.mu.Lock()
	delete(s.m.sessions, s.id)
	s.m.mu.Unlock()
	s.screen.Close()
	s.m.o.Log.Info("screen session ended", "session", s.id, "kind", s.screen.Kind(), "environment", s.env, "machine", s.machine, "reason", reason)
}

// RelayStats starts the session's display-channel timing if it is not on (it stays on for 10 seconds
// after the last call) and returns what it has recorded; reset starts the numbers over.
func (s *Session) RelayStats(reset bool) api.ScreenRelayStats {
	st := s.relay.ask(reset)
	st.AudioBytes = s.audioBytes.Load()
	return st
}

// Owner is the login that opened the session ("" for the Unix socket).
func (s *Session) Owner() string { return s.owner }

// Done is closed when the session has ended.
func (s *Session) Done() <-chan struct{} { return s.done }

// ReadOnly says that the session is a watch.
func (s *Session) ReadOnly() bool { return s.watch }

// closeCode is the WebSocket close code the session's end is announced with.
func (s *Session) closeCode() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.code != 0 {
		return s.code
	}
	return CloseGoingAway
}

// Reason says why a session ended ("" while it lives).
func (s *Session) Reason() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.why
}

// Channel is a reserved place among a session's channels.
type Channel struct {
	s    *Session
	once sync.Once
}

// Reserve takes one of the session's places before the WebSocket is
// upgraded, so that a refusal can still be an HTTP error. Serve or Release
// gives it back.
func (s *Session) Reserve() (*Channel, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return nil, ErrEnded
	}
	if s.channels >= s.m.o.MaxChannels {
		return nil, ErrTooManyChannels
	}
	s.channels++
	s.m.active.Add(1)
	s.everOpened = true
	if s.timer != nil {
		s.timer.Stop() // the first-channel limit, or an idle one
		s.timer = nil
	}
	return &Channel{s: s}, nil
}

// Release gives the place back without serving.
func (c *Channel) Release() {
	c.once.Do(func() {
		s := c.s
		defer s.m.active.Add(-1)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.channels--
		if s.channels == 0 && !s.ended {
			s.timer = time.AfterFunc(s.m.o.Idle, func() { s.end("no channel was open for " + s.m.o.Idle.String()) })
		}
	})
}

// messageReader presents a Conn's messages as a byte stream. The link
// message is read through it; what comes after it in the same message is kept
// for the up pump.
type messageReader struct {
	ctx  context.Context
	c    Conn
	left []byte
}

func (r *messageReader) Read(p []byte) (int, error) {
	for len(r.left) == 0 {
		b, err := r.c.Read(r.ctx)
		if err != nil {
			return 0, err
		}
		r.left = b
	}
	n := copy(p, r.left)
	r.left = r.left[n:]
	return n, nil
}

// downBuffer is the size of one read from the screen. With one read and one
// write in flight each way and net.Pipe's rendezvous in between, a channel
// holds at most about this much plus one client message.
const downBuffer = 64 << 10

// allowed channel types: main, display, inputs, cursor, and playback (the machine's sound to the viewer: it carries
// nothing from the viewer, and a watch, which shows an AI client's screen, has none). Everything else (record, which would
// be a microphone, smartcard, usbredir, webdav, port) would give a viewer more reach into the machine than a screen needs.
func allowedChannel(t uint8, watch bool) bool {
	switch t {
	case spice.ChannelMain, spice.ChannelDisplay, spice.ChannelInputs, spice.ChannelCursor:
		return true
	case spice.ChannelPlayback:
		return !watch
	}
	return false
}

const (
	// audioMaxPerSec is the most a playback channel may carry in one second: 48 kHz stereo S16 is 192 KB/s, so this leaves room
	// for 192 kHz stereo. A channel over it is closed, not trimmed: the stream is framed and cutting it would break the viewer.
	audioMaxPerSec = 1 << 20
	// ReasonSoundRate is the close reason of a playback channel over its limit.
	ReasonSoundRate = "sound over its rate limit"
	// ReasonSoundTwice is the reason of a second playback channel in one session.
	ReasonSoundTwice = "the session already has its sound channel"
)

// Serve carries one channel until it ends, and closes conn. It always
// releases the channel's place. Nothing reaches the screen before the link
// message has been read and its channel type allowed.
//
// A close frame with the reason is sent before anything cancels the
// connection's context: the WebSocket library drops the connection at once
// when a context ends during a read, and the reason would be lost.
func (c *Channel) Serve(ctx context.Context, conn Conn) {
	s := c.s
	defer c.Release()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-s.done:
			// The viewer is told why before anything is cancelled: cancelling a
			// WebSocket read or write drops the connection without a close
			// frame, and the reason would be lost.
			conn.Close(s.closeCode(), s.Reason())
			cancel()
		case <-ctx.Done():
		}
	}()

	// closeFor closes the connection the way the situation calls for: with the
	// session's reason if the session is over, else with the given code.
	closeFor := func(code int, reason string) {
		select {
		case <-s.done:
			conn.Close(s.closeCode(), s.Reason())
		default:
			conn.Close(code, reason)
		}
	}

	// The link message: bounded in size by the SPICE package, and in time here.
	var timedOut atomic.Bool
	timer := time.AfterFunc(s.m.o.LinkTimeout, func() {
		timedOut.Store(true)
		conn.Close(ClosePolicy, ReasonLinkTimeout)
	})
	rd := &messageReader{ctx: ctx, c: conn}
	lm, raw, err := spice.ReadLinkMess(rd)
	timer.Stop()
	switch {
	case timedOut.Load():
		return
	case err == nil:
	case errors.Is(err, ErrText):
		closeFor(CloseUnsupported, ReasonTextMessage)
		return
	case ctx.Err() != nil, errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), isConnErr(err):
		closeFor(CloseNormal, "")
		return
	default:
		closeFor(ClosePolicy, ReasonBadLink)
		return
	}
	if !allowedChannel(lm.ChannelType, s.watch) {
		s.m.o.Log.Warn("screen channel refused", "session", s.id, "channel_type", lm.ChannelType)
		closeFor(ClosePolicy, ReasonChannelNotAllowed)
		return
	}

	if lm.ChannelType == spice.ChannelPlayback {
		if !s.playback.CompareAndSwap(false, true) {
			closeFor(ClosePolicy, ReasonSoundTwice)
			return
		}
		defer s.playback.Store(false)
	}

	// What a viewer of the inputs channel sends is looked at, to tell a person
	// at the keyboard from the viewer's own acknowledgements: the bytes still
	// go on unchanged.
	if !s.watch {
		s.lastInput.Store(s.m.o.Now().UnixNano())
	}
	seen := func([]byte) {}
	var inj *injector
	if lm.ChannelType == spice.ChannelInputs && !s.watch {
		sn := newInputSniffer(lm)
		seen = func(b []byte) {
			if sn.feed(b) {
				s.lastInput.Store(s.m.o.Now().UnixNano())
			}
		}
		inj = &injector{sn: sn, mini: sn.mini, clientMini: sn.mini, clientAuth: spice.HasCap(lm.CommonCaps, spice.CommonCapProtocolAuthSelection)}
		s.inj.Store(inj)
		defer s.inj.CompareAndSwap(inj, nil)
	}

	// A viewer's offer of its clipboard is noted, by its kind alone: the guard
	// of a machine whose agent can't tell a person's text from a program's
	// (a VM console) asks whether there may be some (see PersonMayHaveOffered).
	if lm.ChannelType == spice.ChannelMain && !s.watch { // a watch offers nothing: the viewer is read-only
		sn, was := newClipSniffer(lm), seen
		seen = func(b []byte) {
			was(b)
			if sn.feed(b) {
				s.m.personOffered(s.env, s.machine)
			}
		}
	}

	// Only now is the screen touched.
	front, back := net.Pipe()
	type end struct {
		err    error
		screen bool
		client bool // the viewer's side ended
	}
	first := make(chan end, 3)
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		first <- end{err: s.screen.Channel(ctx, back), screen: true}
	}()
	go func() { // client to screen
		defer wg.Done()
		if inj != nil {
			inj.front = front
		}
		_, err := front.Write(raw)
		for err == nil {
			if len(rd.left) > 0 {
				err = inj.forward(front, rd.left, seen)
				rd.left = nil
				continue
			}
			var b []byte
			b, err = conn.Read(ctx)
			if err == nil {
				err = inj.forward(front, b, seen)
			}
		}
		first <- end{err: err, client: true}
	}()
	go func() { // screen to client
		defer wg.Done()
		buf := make([]byte, downBuffer)
		var err error
		timed := lm.ChannelType == spice.ChannelDisplay
		firstChunk := true
		var secStart time.Time
		var secBytes int
		for err == nil {
			var n int
			var t0 time.Time
			active := timed && s.relay.on.Load()
			if active {
				t0 = time.Now()
			}
			n, err = front.Read(buf)
			if n > 0 {
				var t1 time.Time
				if active {
					t1 = time.Now()
				}
				if inj != nil {
					inj.learn(buf[:n])
				}
				if lm.ChannelType == spice.ChannelPlayback {
					// relayed as it is, counted, and the channel is closed if it carries more than its limit: nothing is decoded here
					if now := time.Now(); now.Sub(secStart) >= time.Second {
						secStart, secBytes = now, 0
					}
					secBytes += n
					s.audioBytes.Add(int64(n))
					if secBytes > audioMaxPerSec {
						closeFor(ClosePolicy, ReasonSoundRate)
						err = errors.New(ReasonSoundRate)
						break
					}
				}
				werr := conn.Write(ctx, buf[:n])
				if active {
					s.relay.chunk(t1.Sub(t0), time.Since(t1), n, werr == nil, firstChunk)
				}
				firstChunk = false
				if werr != nil {
					err = werr
				}
			}
		}
		first <- end{err: err}
	}()

	e := <-first
	if !e.client {
		// The machine's side ended. If that is because the session did (the
		// machine stopped, the console was taken over), the session's reason is
		// what the viewer should hear, and it may be a moment behind the end of
		// the channel: the screen and the watcher notice the same event
		// separately.
		s.explainEnd(ctx)
	}
	if e.screen && e.err != nil && ctx.Err() == nil {
		s.m.o.Log.Debug("screen channel failed", "session", s.id, "error", e.err)
		closeFor(CloseInternal, "the screen connection failed")
	} else {
		closeFor(CloseNormal, "")
	}
	cancel()
	_ = front.Close()
	wg.Wait()
}

// endGrace is how long a channel whose screen side ended waits for the
// session to say why, when the engine knows nothing that explains it.
const endGrace = time.Second

// stateEvery is how often a channel that ended without a reason asks the
// engine for the machine's state meanwhile.
const stateEvery = 50 * time.Millisecond

// explainEnd runs when a channel's screen side has ended and the session has
// not. When a container stops, the channel to its screen ends before the
// engine's state stream says so, and how much later is not ours to know, so
// waiting longer only moves the problem: ask the engine instead (engine.WaitGone),
// and end the session with what it says.
//
//   - The machine's state says it doesn't run (or isn't there): "the machine
//     stopped" (or "was removed").
//   - A stop was asked for or reported but the guest is still shutting down, as
//     slow as it likes: wait for the stop itself, for as long as the halt
//     takes (engine.StopWait at most), and say "the machine stopped" when the
//     state does. The viewer's picture is dead meanwhile, and it hears the
//     words that are true; after the bound, "the machine is stopping".
//   - The machine is restarting, or its guest agent is being replaced, which
//     takes the screen with it: said as such, at once.
//   - Nothing is known (a guest that powers itself off with no stop event, or
//     an engine that can't tell): the session's own end is waited for, for the
//     grace. After it the channel closes and the session lives; the state
//     stream ends it with "the machine stopped" when the machine does stop.
func (s *Session) explainEnd(ctx context.Context) {
	if t := s.takeoverReason(); t != "" {
		// An AI client is taking the screen over: that is why this one ended.
		s.endCode(api.ScreenCloseTakenOver, t)
		return
	}
	s.m.mu.Lock()
	eng := s.m.eng
	s.m.mu.Unlock()
	if eng == nil {
		select {
		case <-ctx.Done():
		case <-time.After(endGrace):
		}
		return
	}
	if why := engine.WaitGone(ctx, eng, s.env, s.machine, endGrace, stateEvery); why != "" {
		s.end(why)
	}
}

func isConnErr(err error) bool {
	var ne net.Error
	return errors.As(err, &ne)
}
