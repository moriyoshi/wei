// Package mcpscreen holds the screens that MCP clients use: the daemon opens
// a console or a desktop as a SPICE viewer, as the browser does, and keeps it
// for a client that sends input and asks for pictures. Like a terminal
// session (internal/termsession) a screen session has an owner, a handle, a
// limit, an idle end and a list that people can read, and it ends when its
// token does.
//
// Who may use a screen: a console or a desktop that a person has open in the
// web UI is not taken by an AI client, and one that an AI client holds is not
// taken by a person (or by another client), unless the one asking says that
// it takes over. The one who loses it is told why.
package mcpscreen

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sort"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/screen/spice"
	"github.com/moriyoshi/wei/internal/screenwatch"
)

// Defaults.
const (
	DefaultMaxPerOwner = 4
	DefaultIdle        = 30 * time.Minute
	DefaultKeep        = 5 * time.Minute
	// OpenTimeout is how long Open waits for the first picture.
	OpenTimeout = 15 * time.Second
)

// Errors that the caller maps to words for the client.
var (
	ErrNotFound  = errors.New("no such screen")
	ErrTooMany   = errors.New("too many screens are open")
	ErrEnded     = errors.New("the screen has ended")
	ErrOwnerGone = errors.New("the token that opened this was revoked or has expired")
	ErrClosed    = errors.New("the daemon is stopping")
)

// InUseError says that somebody else holds the screen. Taking it needs an
// explicit take over.
type InUseError struct {
	// By says who: "a person", "another client", "your own session scr_...".
	By string
	// Own is true when the holder is the same owner (the handle is Handle).
	Own    bool
	Handle string
	Kind   api.ScreenKind
	// Active is true when the holder is a person who has used the keyboard or
	// the mouse, or opened the screen, within PersonWindow: no take over is accepted then.
	Active bool
}

func (e *InUseError) Error() string {
	if e.Active {
		return fmt.Sprintf("a person is using the %s right now", e.Kind)
	}
	return fmt.Sprintf("the %s is in use by %s", e.Kind, e.By)
}

// Engine is what the manager needs of the engine. The engine's own errors are
// passed on as they are.
type Engine interface {
	OpenScreen(ctx context.Context, env, machine string, req api.ScreenRequest) (engine.Screen, error)
	ScreenInfos(ctx context.Context, env, machine string) ([]api.ScreenInfo, error)
	DesktopWindows(ctx context.Context, env, machine string) (*agentapi.DesktopWindows, error)
	CaptureDesktop(ctx context.Context, env, machine string, req agentapi.DesktopCaptureRequest) (*agentapi.DesktopCapture, error)
	ArrangeDesktopWindow(ctx context.Context, env, machine string, req agentapi.WindowArrange) (*agentapi.DesktopWindow, error)
	DesktopClipboard(ctx context.Context, env, machine string, req agentapi.ClipboardRequest) (*agentapi.ClipboardReply, error)
	GuardDesktopClipboard(ctx context.Context, env, machine string, bar bool, lease time.Duration, personMayHaveOffered bool) (supported, cleared bool, err error)
	FindDesktopApps(ctx context.Context, env, machine string, q agentapi.DesktopAppsQuery) (*agentapi.DesktopApps, error)
	OpenDesktopApp(ctx context.Context, env, machine string, req agentapi.DesktopOpen) (*agentapi.DesktopOpened, error)
	SwitchDesktopWindow(ctx context.Context, env, machine string, req agentapi.WindowSwitch) (*agentapi.DesktopSwitched, error)
	CloseDesktopWindow(ctx context.Context, env, machine string, req agentapi.WindowClose) (*agentapi.DesktopClosed, error)
}

// People is the screens people hold, in the web UI.
type People interface {
	// InUse says whether a person has the screen open.
	InUse(env, machine string, kind api.ScreenKind) bool
	// BeginTakeover says that an AI client is taking the screen over from the
	// people who have it open, and returns the way to finish: finish(true)
	// ends their use of the screen with that reason (the viewers are told
	// that a client took it over), finish(false) leaves them alone, because
	// the client did not get the screen after all. A person whose connection
	// to the screen is cut by the takeover itself, between the two, is given
	// the same reason.
	BeginTakeover(env, machine string, kind api.ScreenKind, reason string) (finish func(ok bool))
	// RecentInput says whether a person has used the keyboard or the mouse on
	// the screen within d, or has opened it, taken it over or reconnected to it
	// (they have not typed yet, but they are there). A client's take over is refused while one has,
	// whatever the client says: it cannot be argued with, because a client may
	// be wrong about what the person agreed to.
	RecentInput(env, machine string, kind api.ScreenKind, d time.Duration) bool
}

// PersonWindow is how long after the last key or mouse event, or after
// opening or reconnecting to the screen, a person counts as using it.
const PersonWindow = 60 * time.Second

// Options configures a Manager. Zero values mean the defaults.
type Options struct {
	Engine Engine
	People People
	Log    *slog.Logger
	// MaxPerOwner screens per owner.
	MaxPerOwner int
	// Idle is how long a screen may go unused; Keep how long an ended one
	// stays listed.
	Idle, Keep time.Duration
	Now        func() time.Time
	// OwnerValid says whether an owner may still hold screens (a token that
	// was revoked or expired may not). Asked after Open registered the
	// screen, and by the housekeeping. Nil means all may.
	OwnerValid func(owner string) bool
	// OpenTimeout overrides the time Open waits for the first picture.
	OpenTimeout time.Duration
	// ClipboardLease is how long the guard of a held screen's clipboard lasts
	// without being renewed (the housekeeping renews it); zero means DefaultClipboardLease.
	ClipboardLease time.Duration
}

// Manager holds the screens.
type Manager struct {
	o Options

	guardMu  sync.Mutex // one guard call of the clipboard at a time
	mu       sync.Mutex
	sessions map[string]*Session
	closed   bool
	wg       sync.WaitGroup
	stop     chan struct{}

	keyOnce sync.Once
	key     *spice.ServerKey
}

// watchKey is the SPICE key every watcher's server shares (made once).
func (m *Manager) watchKey() *spice.ServerKey {
	m.keyOnce.Do(func() {
		k, err := spice.NewServerKey()
		if err == nil {
			m.key = k
		}
	})
	return m.key
}

// New returns a Manager and starts its housekeeping, which Shutdown stops.
func New(o Options) *Manager {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.MaxPerOwner <= 0 {
		o.MaxPerOwner = DefaultMaxPerOwner
	}
	if o.Idle <= 0 {
		o.Idle = DefaultIdle
	}
	if o.Keep <= 0 {
		o.Keep = DefaultKeep
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.OpenTimeout <= 0 {
		o.OpenTimeout = OpenTimeout
	}
	if o.ClipboardLease <= 0 {
		o.ClipboardLease = DefaultClipboardLease
	}
	m := &Manager{o: o, sessions: map[string]*Session{}, stop: make(chan struct{})}
	m.wg.Add(2)
	go m.sweep()
	go m.renewGuards()
	return m
}

// OpenRequest says what to open.
type OpenRequest struct {
	Owner, Client string
	Env, Machine  string
	Kind          api.ScreenKind
	// TakeOver ends what is in the way: a person's use of the screen, another
	// client's, or the console's other session.
	TakeOver bool
	// Width and Height are the size a desktop starts with; 0 for the default.
	Width, Height int
}

func newID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "scr_" + hex.EncodeToString(b[:]), nil
}

// Open attaches to the screen and waits for its first picture.
func (m *Manager) Open(ctx context.Context, req OpenRequest) (*Session, error) {
	if req.Kind != api.ScreenConsole && req.Kind != api.ScreenDesktop {
		return nil, fmt.Errorf("unknown kind %q", req.Kind)
	}
	id, err := newID()
	if err != nil {
		return nil, err
	}
	// Reserve the place first, so that two opens can't both pass the checks.
	s := &Session{m: m, id: id, owner: req.Owner, client: req.Client, env: req.Env, machine: req.Machine, kind: req.Kind,
		created: m.o.Now(), done: make(chan struct{}), changed: make(chan struct{}), shots: map[string]Shot{}}
	s.lastUsed = s.created
	s.ctx, s.cancel = context.WithCancelCause(context.Background())
	s.hub = screenwatch.NewHub(feed{s}, screenwatch.Options{Kind: req.Kind, HasWindows: s.HasWindows, Key: m.watchKey(), Log: m.o.Log})

	var take []*Session
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, ErrClosed
	}
	live := 0
	for _, o := range m.sessions {
		if !o.isOpen() {
			continue
		}
		if o.owner == req.Owner {
			live++
		}
		if o.env == req.Env && o.machine == req.Machine && o.kind == req.Kind {
			if !req.TakeOver {
				m.mu.Unlock()
				e := &InUseError{By: "another client", Kind: req.Kind}
				if o.owner == req.Owner {
					e.By, e.Own, e.Handle = "your own session "+o.id, true, o.id
				}
				return nil, e
			}
			take = append(take, o)
		}
	}
	if live-countOwner(take, req.Owner) >= m.o.MaxPerOwner {
		m.mu.Unlock()
		return nil, ErrTooMany
	}
	m.sessions[id] = s
	m.wg.Add(1)
	m.mu.Unlock()
	defer m.wg.Done()
	fail := func(err error) (*Session, error) {
		s.end("it could not be opened", "")
		m.forget(s)
		return nil, err
	}

	if req.TakeOver && m.o.People != nil && m.o.People.InUse(req.Env, req.Machine, req.Kind) && m.o.People.RecentInput(req.Env, req.Machine, req.Kind, PersonWindow) {
		return fail(&InUseError{By: "a person", Kind: req.Kind, Active: true})
	}
	for _, o := range take {
		o.end("another client took the screen over", "")
	}
	finishTakeover := func(bool) {}
	if m.o.People != nil && m.o.People.InUse(req.Env, req.Machine, req.Kind) {
		if !req.TakeOver {
			return fail(&InUseError{By: "a person", Kind: req.Kind})
		}
		// The people who have it are told that a client took it over only once
		// the client has the screen (its session is registered, and the engine
		// gave the screen out): if the open fails they are left alone, and a
		// watch they open at once finds the client's screen.
		finishTakeover = m.o.People.BeginTakeover(req.Env, req.Machine, req.Kind, "an AI client ("+oneLine(req.Client, 40)+") took the "+string(req.Kind)+" over")
	}

	scr, err := m.o.Engine.OpenScreen(ctx, req.Env, req.Machine, api.ScreenRequest{Kind: req.Kind, TakeOver: req.TakeOver && req.Kind == api.ScreenConsole, Width: req.Width, Height: req.Height})
	if err != nil {
		finishTakeover(false)
		var ee *engine.Error
		if errors.As(err, &ee) && ee.Code == api.CodeScreenInUse {
			return fail(&InUseError{By: "another viewer of the console (not an AI client of this daemon)", Kind: req.Kind})
		}
		return fail(err)
	}
	if err := s.attach(scr); err != nil {
		finishTakeover(false)
		return fail(fmt.Errorf("could not connect to the screen: %w", err))
	}
	// Before the client can read anything: what a person's computer put on the
	// clipboard is removed, and no more of it gets on while this screen is held.
	// It comes before the people are told: if it fails, the open fails and the
	// person is left their screen.
	if err := m.guardClipboard(ctx, s); err != nil {
		finishTakeover(false)
		return fail(err)
	}
	// The client has the screen and its session is registered: now the people
	// who had it are told (a watch they open next finds it).
	finishTakeover(true)

	// The first picture, within the time the daemon allows.
	t := time.NewTimer(m.o.OpenTimeout)
	defer t.Stop()
	for !s.ready() {
		select {
		case <-s.changedCh():
		case <-s.done:
			err := ErrEnded
			if r := s.Reason(); r != "" {
				err = fmt.Errorf("%w: %s", ErrEnded, r)
			}
			m.forget(s)
			return nil, err
		case <-t.C:
			return fail(errors.New("the screen showed no picture in time"))
		case <-ctx.Done():
			return fail(ctx.Err())
		}
	}

	// The first picture can come before the inputs channel is linked, and an
	// input right after the open must not fail for that: wait for it too,
	// within the same time limit's small share (a screen that never links its
	// inputs is still returned: a call that needs them says so then).
	s.waitInputs(ctx, inputWait)

	// The owner may have been revoked while this ran: its CloseOwner has
	// passed, and a screen that stayed would outlive the token. Asking now,
	// after the session is registered, closes the gap.
	if m.o.OwnerValid != nil && !m.o.OwnerValid(req.Owner) {
		s.end("its token was revoked or has expired", "")
		m.forget(s)
		return nil, ErrOwnerGone
	}
	m.o.Log.Info("MCP screen opened", "screen", id, "environment", req.Env, "machine", req.Machine, "kind", req.Kind, "caller", req.Owner)
	return s, nil
}

func countOwner(ss []*Session, owner string) int {
	n := 0
	for _, s := range ss {
		if s.owner == owner {
			n++
		}
	}
	return n
}

// dial is the viewer's way to the screen: one in-memory connection per
// channel, served by the engine's screen. The viewer asks for the main,
// display, inputs and cursor channels only.
func (s *Session) dial(ctx context.Context, typ, id uint8) (io.ReadWriteCloser, error) {
	s.mu.Lock()
	scr := s.screen
	if scr == nil || s.ended {
		s.mu.Unlock()
		return nil, io.ErrClosedPipe
	}
	if s.channels >= 8 {
		s.mu.Unlock()
		return nil, errors.New("too many channels")
	}
	s.channels++
	s.mu.Unlock()
	front, back := net.Pipe()
	go func() {
		_ = scr.Channel(s.ctx, back)
		s.mu.Lock()
		s.channels--
		s.mu.Unlock()
	}()
	return front, nil
}

func (m *Manager) forget(s *Session) {
	m.mu.Lock()
	delete(m.sessions, s.id)
	m.mu.Unlock()
}

// Get returns a screen of owner. A handle that doesn't exist and one that
// belongs to somebody else give the same error.
func (m *Manager) Get(owner, id string) (*Session, error) {
	s, err := m.GetAny(id)
	if err != nil || s.owner != owner {
		return nil, ErrNotFound
	}
	return s, nil
}

// GetAny returns a screen whoever owns it, for a person.
func (m *Manager) GetAny(id string) (*Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[id]
	if s == nil {
		return nil, ErrNotFound
	}
	return s, nil
}

// List is the screens of owner, oldest first.
func (m *Manager) List(owner string) []api.MCPScreenInfo { return m.list(&owner) }

// ListAll is every client's screens, for a person.
func (m *Manager) ListAll() []api.MCPScreenInfo { return m.list(nil) }

func (m *Manager) list(owner *string) []api.MCPScreenInfo {
	out := []api.MCPScreenInfo{}
	for _, s := range m.snapshot(func(s *Session) bool { return owner == nil || s.owner == *owner }) {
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

// Count is the number of screens that are open.
func (m *Manager) Count() int {
	n := 0
	for _, s := range m.snapshot(func(s *Session) bool { return s.isOpen() }) {
		_ = s
		n++
	}
	return n
}

// Close ends a screen of owner on request. An unknown handle is ErrNotFound;
// one that has ended is not an error.
func (m *Manager) Close(owner, id string) error {
	s, err := m.Get(owner, id)
	if err != nil {
		return err
	}
	s.end("closed by the client", "")
	return nil
}

// CloseAny ends a screen for a person.
func (m *Manager) CloseAny(id string) error {
	s, err := m.GetAny(id)
	if err != nil {
		return err
	}
	s.end("a person closed it", "")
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

// CloseOwner ends all the screens of owner: its token was revoked.
func (m *Manager) CloseOwner(owner, reason string) int {
	ss := m.snapshot(func(s *Session) bool { return s.owner == owner && s.isOpen() })
	for _, s := range ss {
		s.end(reason, "")
	}
	return len(ss)
}

// CloseMachine ends the screens of a machine; an empty machine means every
// machine of the environment.
func (m *Manager) CloseMachine(env, machine, reason string) {
	for _, s := range m.snapshot(func(s *Session) bool { return s.env == env && (machine == "" || s.machine == machine) && s.isOpen() }) {
		s.endAs(EndOther, reason, "")
	}
}

// Holder says whether a client holds the screen, and which, for the people's
// side to refuse or take over.
func (m *Manager) Holder(env, machine string, kind api.ScreenKind) (client string, ok bool) {
	for _, s := range m.snapshot(func(s *Session) bool {
		return s.env == env && s.machine == machine && s.kind == kind && s.isOpen()
	}) {
		return s.client, true
	}
	return "", false
}

// Release ends the clients' use of the screen, saying why.
func (m *Manager) Release(env, machine string, kind api.ScreenKind, reason string) {
	for _, s := range m.snapshot(func(s *Session) bool {
		return s.env == env && s.machine == machine && s.kind == kind && s.isOpen()
	}) {
		s.endAs(EndPersonTook, reason, "")
	}
}

// ErrNotHeld is what Watch says when no client holds the screen.
var ErrNotHeld = errors.New("no AI client holds that screen")

// OpenWatch opens a read-only view of the screen that a client holds, and says
// how the client is called (its own claim, cleaned and cut short). The
// client's session is not touched: a watch is a reader of the viewer the
// daemon already has, and is not use of the screen (it does not keep the
// client's session from its idle end, and the client is not told).
func (m *Manager) OpenWatch(env, machine string, kind api.ScreenKind) (*screenwatch.Watch, string, error) {
	var held *Session
	for _, s := range m.snapshot(func(s *Session) bool {
		return s.env == env && s.machine == machine && s.kind == kind && s.isOpen()
	}) {
		held = s
		break
	}
	if held == nil {
		return nil, "", ErrNotHeld
	}
	w, err := held.hub.NewWatch()
	switch {
	case errors.Is(err, screenwatch.ErrFull):
		return nil, "", err
	case err != nil:
		return nil, "", ErrNotHeld // it ended between the look and the watch
	}
	return w, oneLine(held.client, 64), nil
}

// Shutdown ends every screen and waits for the connections to close, up to ctx.
func (m *Manager) Shutdown(ctx context.Context) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	close(m.stop)
	m.mu.Unlock()
	guarded := map[[2]string]bool{}
	for _, s := range m.snapshot(func(*Session) bool { return true }) {
		if s.isOpen() && s.isGuarded() {
			guarded[[2]string{s.env, s.machine}] = true
		}
		s.endAs(EndOther, "the daemon is stopping", "")
	}
	// The bar on a person's text is lifted here, in the caller's time, and not
	// by the ending of each screen (which is in the background).
	m.guardMu.Lock()
	for k := range guarded {
		lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, _, _ = m.o.Engine.GuardDesktopClipboard(lctx, k[0], k[1], false, 0, false)
		cancel()
	}
	m.guardMu.Unlock()
	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// sweep ends the screens that nobody used for too long and forgets the ended
// ones that were kept long enough.
func (m *Manager) sweep() {
	defer m.wg.Done()
	every := min(max(m.o.Idle/4, 10*time.Millisecond), 2*time.Second)
	if k := max(m.o.Keep/4, 10*time.Millisecond); k < every {
		every = k
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-m.stop:
			return
		case <-tick.C:
		}
		now := m.o.Now()
		gone := map[string]bool{}
		for _, s := range m.snapshot(func(*Session) bool { return true }) {
			open, last, kept := s.timing()
			switch {
			case open:
				if m.o.OwnerValid != nil {
					v, ok := gone[s.owner]
					if !ok {
						v = !m.o.OwnerValid(s.owner)
						gone[s.owner] = v
					}
					if v {
						s.end("its token expired or was revoked", "")
						continue
					}
				}
				if now.Sub(last) >= m.o.Idle {
					s.end("idle for "+m.o.Idle.Round(time.Second).String(), "")
				}
			case !now.Before(kept):
				m.forget(s)
			}
		}
	}
}

// oneLine makes text from outside safe to put in a line.
func oneLine(s string, max int) string {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			r = ' '
		}
		out = append(out, r)
		if len(out) >= max {
			break
		}
	}
	return string(out)
}

// Watch ends the screens of machines that stop, are suspended or go away,
// following the engine until ctx ends.
func (m *Manager) Watch(ctx context.Context, eng engine.Engine) {
	engine.WatchStops(ctx, eng, func() []engine.MachineKey {
		var keys []engine.MachineKey
		for _, s := range m.snapshot(func(s *Session) bool { return s.isOpen() }) {
			keys = append(keys, engine.MachineKey{Env: s.env, Machine: s.machine})
		}
		return keys
	}, func(k engine.MachineKey, reason string) { m.CloseMachine(k.Env, k.Machine, reason) })
}
