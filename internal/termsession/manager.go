// Package termsession keeps terminals for clients that don't hold a
// connection: a login shell on a PTY in a machine, which the daemon owns and
// which survives its client's requests, reconnects and restarts. A client
// names a session by its handle, and every call checks that the caller owns
// it. Nothing here knows about MCP or HTTP.
//
// What a session keeps: the last megabyte of output with absolute positions
// (a reader that falls behind is told how much it missed), and a terminal
// emulator that has seen the same bytes, so the screen of a full-screen
// program can be read as text. Several people may watch a session live, and
// one of them may take over the keyboard.
package termsession

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/termsession/vt"
)

// Defaults.
const (
	DefaultMaxPerOwner = 8
	// DefaultMaxPerMachine is the limit of a shared manager's sessions on one
	// machine.
	DefaultMaxPerMachine = 4
	// DefaultDetach is how long a terminal that people hold stays when nobody
	// looks at it.
	DefaultDetach    = 10 * time.Minute
	DefaultIdle      = 30 * time.Minute
	DefaultKeep      = 5 * time.Minute
	DefaultRingSize  = 1 << 20
	DefaultCols      = 120
	DefaultRows      = 32
	MinCols, MinRows = 20, 4
	maxCols, maxRows = vt.MaxCols, vt.MaxRows
)

// Machines is what the manager needs from the engine.
type Machines interface {
	GetMachine(ctx context.Context, env, machine string) (api.Machine, error)
	Terminal(ctx context.Context, env, machine string, size api.TerminalSize, stream io.ReadWriter, resize <-chan api.TerminalSize) (int, error)
}

// Options configures a Manager. Zero values mean the defaults.
type Options struct {
	Engine      Machines
	Log         *slog.Logger
	MaxPerOwner int
	// Idle is how long a session may go unused before it is closed. A waiting
	// read counts as use.
	Idle time.Duration
	// Keep is how long an ended session stays readable.
	Keep     time.Duration
	RingSize int
	// StartTimeout is how long Open waits for the shell's first output.
	StartTimeout time.Duration
	// InputTimeout is how long a send waits for a shell that doesn't read.
	InputTimeout time.Duration
	Now          func() time.Time
	// OwnerValid says whether owner may still hold sessions. A token that
	// was revoked or has expired is not. It is asked after Open registered a
	// session, because the owner's sessions were closed by then if it was
	// revoked in between, and it is asked again by the housekeeping, which
	// is how an expiry ends the terminals. Nil means every owner is valid.
	OwnerValid func(owner string) bool

	// Shared makes this the manager of people's terminals, which the web UI
	// keeps: there is no client that owns a session, every viewer may type,
	// and the idle limit is replaced by Detach, the time a session survives
	// without a viewer. A shared manager must not be handed to anything that
	// speaks for a client of the MCP endpoint: the two kinds never meet, and
	// that is what keeps a person's shell out of an AI client's reach.
	Shared bool
	// Detach is how long a shared session without a viewer lives.
	Detach time.Duration
	// MaxPerMachine limits the running sessions of one owner on one machine;
	// zero means no limit beyond MaxPerOwner.
	MaxPerMachine int
	// StopGrace is how long a shell that died of a signal is given to be found
	// to have died with its machine (default 3 seconds).
	StopGrace time.Duration
	// IDPrefix starts the handles: "term" by default. People's terminals use
	// another one, so that a handle says whose it is.
	IDPrefix string
}

// Manager holds the sessions.
type Manager struct {
	eng          Machines
	log          *slog.Logger
	maxPerOwner  int
	idle         time.Duration
	keep         time.Duration
	ringSize     int
	startTimeout time.Duration
	inputTimeout time.Duration
	now          func() time.Time
	ownerValid   func(owner string) bool
	shared       bool
	detach       time.Duration
	perMachine   int
	idPrefix     string
	stopGrace    time.Duration

	mu       sync.Mutex
	sessions map[string]*Session
	closed   bool
	wg       sync.WaitGroup
	stop     chan struct{}
}

// New returns a Manager and starts its housekeeping, which Shutdown stops.
func New(o Options) *Manager {
	m := &Manager{
		eng: o.Engine, log: o.Log, maxPerOwner: o.MaxPerOwner, idle: o.Idle, keep: o.Keep, ringSize: o.RingSize,
		startTimeout: o.StartTimeout, inputTimeout: o.InputTimeout, now: o.Now, ownerValid: o.OwnerValid,
		sessions: map[string]*Session{}, stop: make(chan struct{}),
		shared: o.Shared, detach: o.Detach, perMachine: o.MaxPerMachine, idPrefix: o.IDPrefix, stopGrace: o.StopGrace,
	}
	if m.log == nil {
		m.log = slog.New(slog.DiscardHandler)
	}
	if m.maxPerOwner <= 0 {
		m.maxPerOwner = DefaultMaxPerOwner
	}
	if m.idle <= 0 {
		m.idle = DefaultIdle
	}
	if m.detach <= 0 {
		m.detach = DefaultDetach
	}
	if m.shared && m.perMachine <= 0 {
		m.perMachine = DefaultMaxPerMachine
	}
	if m.stopGrace <= 0 {
		m.stopGrace = 3 * time.Second
	}
	if m.idPrefix == "" {
		m.idPrefix = "term"
	}
	if m.keep <= 0 {
		m.keep = DefaultKeep
	}
	if m.ringSize <= 0 {
		m.ringSize = DefaultRingSize
	}
	if m.startTimeout <= 0 {
		m.startTimeout = 5 * time.Second
	}
	if m.inputTimeout <= 0 {
		m.inputTimeout = 5 * time.Second
	}
	if m.now == nil {
		m.now = time.Now
	}
	m.wg.Add(1)
	go m.sweep()
	return m
}

// OpenRequest says what to open.
type OpenRequest struct {
	// Owner is an opaque id of the caller; sessions are visible to it alone.
	Owner string
	// Client is a name for people to read in lists.
	Client  string
	Env     string
	Machine string
	// Cols and Rows default to 120x32.
	Cols, Rows int
}

// Open starts a login shell in a running machine. It waits briefly for the
// shell to show something, so that a failure to start is an error here and
// not a session that is dead on arrival.
func (m *Manager) Open(ctx context.Context, req OpenRequest) (*Session, error) {
	if req.Cols == 0 {
		req.Cols = DefaultCols
	}
	if req.Rows == 0 {
		req.Rows = DefaultRows
	}
	req.Cols, req.Rows = clamp(req.Cols, MinCols, vt.MaxCols), clamp(req.Rows, MinRows, vt.MaxRows)
	mc, err := m.eng.GetMachine(ctx, req.Env, req.Machine)
	if err != nil {
		return nil, err
	}
	if mc.State != api.StateRunning {
		return nil, engine.Conflict("machine is not running")
	}
	id, err := newID(m.idPrefix)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, ErrEnded
	}
	live, here := 0, 0
	for _, s := range m.sessions {
		if s.owner == req.Owner && s.Running() {
			live++
			if s.env == req.Env && s.machine == req.Machine {
				here++
			}
		}
	}
	if live >= m.maxPerOwner {
		m.mu.Unlock()
		return nil, ErrTooMany
	}
	if m.perMachine > 0 && here >= m.perMachine {
		m.mu.Unlock()
		return nil, ErrTooManyOnMachine
	}
	sctx, cancel := context.WithCancelCause(context.Background())
	now := m.now()
	s := &Session{
		m: m, id: id, owner: req.Owner, client: req.Client, env: req.Env, machine: req.Machine, created: now,
		ctx: sctx, cancel: cancel, in: make(chan []byte, 256), resize: make(chan api.TerminalSize, 1),
		done: make(chan struct{}), notify: make(chan struct{}), ring: newRing(m.ringSize),
		emu: vt.New(req.Cols, req.Rows), cols: req.Cols, rows: req.Rows, firstOutput: make(chan struct{}),
		state: api.TerminalRunning, lastUsed: now, controller: api.ControllerClient, watchers: map[*Watcher]struct{}{},
		shared: m.shared, detachedSince: now,
	}
	if s.shared {
		s.controller = api.ControllerPerson
	}
	m.sessions[id] = s
	m.wg.Add(1)
	m.mu.Unlock()
	// The caller authenticated before it got here, and the owner can have been
	// revoked since, with CloseOwner already past this session. Asking after
	// the session is registered closes that gap: either the revoke came first
	// and the owner is invalid now, or CloseOwner comes after and finds it.
	if m.ownerValid != nil && !m.ownerValid(req.Owner) {
		s.End("its token was revoked or has expired")
		m.forget(s)
		close(s.done) // run never starts
		m.wg.Done()
		return nil, ErrOwnerGone
	}
	go s.run()

	t := time.NewTimer(m.startTimeout)
	defer t.Stop()
	select {
	case <-s.firstOutput:
	case <-t.C:
	case <-ctx.Done():
		s.End("the request that opened it was cancelled")
		return nil, ctx.Err()
	}
	s.mu.Lock()
	failed := s.state == api.TerminalEnded && s.ring.end == 0
	reason := s.reason
	s.mu.Unlock()
	if failed {
		m.forget(s)
		return nil, engine.Unavailable("the shell could not be started: %s", reason)
	}
	return s, nil
}

func clamp(v, lo, hi int) int { return min(max(v, lo), hi) }

func newID(prefix string) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return prefix + "_" + hex.EncodeToString(b[:]), nil
}

func (m *Manager) forget(s *Session) {
	m.mu.Lock()
	delete(m.sessions, s.id)
	m.mu.Unlock()
}

// Get returns a session of owner. A handle that doesn't exist and one that
// belongs to somebody else give the same error.
func (m *Manager) Get(owner, id string) (*Session, error) {
	s, err := m.GetAny(id)
	if err != nil || s.owner != owner {
		return nil, ErrNotFound
	}
	return s, nil
}

// GetAny returns a session whoever owns it, for callers that are trusted with
// all of them: the people who run the daemon.
func (m *Manager) GetAny(id string) (*Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.sessions[id]; s != nil {
		return s, nil
	}
	return nil, ErrNotFound
}

// List returns the sessions of owner, oldest first, ended ones included until
// they are forgotten.
func (m *Manager) List(owner string) []api.TerminalSessionInfo { return m.list(&owner) }

// ListAll returns every session.
func (m *Manager) ListAll() []api.TerminalSessionInfo { return m.list(nil) }

func (m *Manager) list(owner *string) []api.TerminalSessionInfo {
	m.mu.Lock()
	ss := make([]*Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		if owner == nil || s.owner == *owner {
			ss = append(ss, s)
		}
	}
	m.mu.Unlock()
	out := make([]api.TerminalSessionInfo, 0, len(ss))
	for _, s := range ss {
		out = append(out, s.Info())
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Count returns how many sessions are running.
func (m *Manager) Count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, s := range m.sessions {
		if s.Running() {
			n++
		}
	}
	return n
}

// Close ends a session of owner. It stays listed, ended, for the keep time.
func (m *Manager) Close(owner, id string) error {
	s, err := m.Get(owner, id)
	if err != nil {
		return err
	}
	s.End("closed")
	return nil
}

// CloseAny is Close for the people who run the daemon.
func (m *Manager) CloseAny(id string) error {
	s, err := m.GetAny(id)
	if err != nil {
		return err
	}
	s.End("closed by a person")
	return nil
}

func (m *Manager) snapshot(match func(*Session) bool) []*Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*Session
	for _, s := range m.sessions {
		if match(s) {
			out = append(out, s)
		}
	}
	return out
}

// CloseOwner ends all the sessions of owner: its token was revoked, or its
// login ended.
func (m *Manager) CloseOwner(owner, reason string) int {
	ss := m.snapshot(func(s *Session) bool { return s.owner == owner && s.Running() })
	for _, s := range ss {
		s.End(reason)
	}
	return len(ss)
}

// CloseMachine ends the sessions of a machine; an empty machine means every
// machine of the environment.
func (m *Manager) CloseMachine(env, machine, reason string) {
	ss := m.snapshot(func(s *Session) bool { return s.env == env && (machine == "" || s.machine == machine) && s.Running() })
	for _, s := range ss {
		s.End(reason)
	}
}

// RingSize is how much output of each session is kept.
func (m *Manager) RingSize() int { return m.ringSize }

// Shutdown ends every session and waits for their shells' connections to
// close, up to ctx.
func (m *Manager) Shutdown(ctx context.Context) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	close(m.stop)
	m.mu.Unlock()
	for _, s := range m.snapshot(func(*Session) bool { return true }) {
		s.End("the daemon is stopping")
	}
	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
	// A watcher is told why the session ended before its connection is cut,
	// which is the caller's next step: give them the time to say so.
	for ctx.Err() == nil {
		n := 0
		for _, s := range m.snapshot(func(*Session) bool { return true }) {
			s.mu.Lock()
			n += len(s.watchers)
			s.mu.Unlock()
		}
		if n == 0 {
			return
		}
		select {
		case <-time.After(5 * time.Millisecond):
		case <-ctx.Done():
		}
	}
}

// sweep closes idle sessions and forgets the ended ones that were kept long
// enough.
func (m *Manager) sweep() {
	defer m.wg.Done()
	// Often enough that a token's expiry ends its terminals promptly.
	every := min(max(m.idle/4, 10*time.Millisecond), 2*time.Second)
	if k := max(m.keep/4, 10*time.Millisecond); k < every {
		every = k
	}
	if m.shared {
		every = min(every, max(m.detach/4, 10*time.Millisecond))
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-m.stop:
			return
		case <-tick.C:
		}
		now := m.now()
		gone := map[string]bool{}
		for _, s := range m.snapshot(func(*Session) bool { return true }) {
			if m.ownerValid != nil && s.Running() {
				v, ok := gone[s.owner]
				if !ok {
					v = !m.ownerValid(s.owner)
					gone[s.owner] = v
				}
				if v {
					s.End("its token expired or was revoked")
				}
			}
			s.mu.Lock()
			switch {
			case s.shared && s.state == api.TerminalRunning && len(s.watchers) == 0 && now.Sub(s.detachedSince) >= m.detach:
				// Nobody looks at it, and nobody came back in time. A shell
				// that someone looks at is never idle: it may be a long build.
				s.endLocked("nobody came back in " + durationWords(m.detach))
				s.mu.Unlock()
				s.cancel(context.Canceled)
				continue
			case !s.shared && s.state == api.TerminalRunning && s.waiters == 0 && now.Sub(s.lastUsed) >= m.idle:
				s.endLocked("idle for " + m.idle.Round(time.Second).String())
				s.mu.Unlock()
				s.cancel(context.Canceled)
				continue
			case s.state != api.TerminalRunning && !now.Before(s.keptTill):
				s.mu.Unlock()
				m.forget(s)
				continue
			}
			s.mu.Unlock()
		}
	}
}

// Watch ends the sessions of machines that stop, are suspended or go away,
// following the engine until ctx ends. Machines is the engine the manager
// opens terminals with; it must also be an engine.Engine for this.
func (m *Manager) Watch(ctx context.Context, eng engine.Engine) {
	engine.WatchStops(ctx, eng, func() []engine.MachineKey {
		var keys []engine.MachineKey
		for _, s := range m.snapshot(func(s *Session) bool { return s.Running() }) {
			keys = append(keys, engine.MachineKey{Env: s.env, Machine: s.machine})
		}
		return keys
	}, func(k engine.MachineKey, reason string) { m.CloseMachine(k.Env, k.Machine, reason) })
}
