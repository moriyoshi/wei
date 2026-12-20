// Package usbsession is the daemon's side of USB redirection into a virtual machine: a person's USB device, in their browser (WebUSB),
// presented to a machine through QEMU's usbredir (.agents/docs/design/usb-redirect.md, "Option A").
//
// A redirection is a session of its own. It is made by a person's grant (one device, one machine, the interfaces that go and the ones
// that don't), has one WebSocket that carries usbredir and nothing else, and ends when that WebSocket does (it does not survive a reload
// of the page), when the machine's USB channel ends, when the person ends it, or when the login or the machine does. It does not need
// a screen viewer, and a viewer does not need it: the two are on the same SPICE client of the machine's console (internal/sharedconsole),
// and neither ends the other.
//
// The daemon is the SPICE client, one for a machine's console that every holder shares (QEMU serves one client at a time, and a new main
// channel ends the old client's channels): each redirection holds one of the machine's three usbredir channels on it, so the browser
// never speaks SPICE for a device and the screen relay goes on refusing channel type 9. Between the WebSocket and the SPICE
// channel sits a usbredir.Guard, which reads both directions and lets only whole, allowed packets through: QEMU stops the whole machine
// when a usb-host sends a packet of the wrong length, so a browser's bytes never reach it unchecked, and the machine never gets a device
// other than the one that was granted.
package usbsession

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/screensession"
	"github.com/moriyoshi/wei/internal/sharedconsole"
	"github.com/moriyoshi/wei/internal/usbredir"
)

// Conn is the WebSocket of a redirection: binary messages of raw usbredir bytes.
type Conn = screensession.Conn

// WebSocket close codes.
const (
	CloseNormal      = 1000
	CloseGoingAway   = 1001
	CloseUnsupported = 1003
	ClosePolicy      = 1008
	CloseInternal    = 1011
)

// Close reasons that are part of the contract (api/openapi.yaml, usb-redirects/{id}/channel). A reason from the machine's side (it
// stopped, the console was taken over) is in words and varies.
const (
	ReasonTextMessage  = "binary messages only"
	ReasonNoHello      = "the machine's USB channel did not say hello in time"
	ReasonMachineBad   = "the machine's USB channel sent a bad packet"
	ReasonDeviceGivenB = "the device was given back"
	ReasonSessionEnd   = "session closed"
)

// ErrEnded: the redirection is over.
var ErrEnded = errors.New("the USB redirection has ended")

// Options tune a Manager; the zero value is the contract's numbers.
type Options struct {
	Log *slog.Logger
	// Hub holds the daemon's SPICE client of each machine's console, which the redirections share with the screen viewers. Open opens the
	// machine's console (the engine's OpenScreen of kind console); it is asked for once per machine, by the first holder, and the
	// client lets go of the console when the last holder does.
	Hub  *sharedconsole.Hub
	Open func(ctx context.Context, env, machine string) (engine.Screen, error)
	// Changes receives the change log's entries; nil: none.
	Changes interface{ Add(api.ChangeEntry) }
	Limits  usbredir.Limits
	// Unguarded lets the bytes through unread. It exists for the one test that shows what the Guard is for (a scripted QEMU stops the machine
	// on a wrong length); no caller outside tests sets it.
	Unguarded bool
	// Slots is how many redirections one machine has (3); Max is the daemon's (64).
	Slots, Max int
	// FirstConnect is how long a new redirection waits for its WebSocket (30 s); LinkTimeout how long the console has to link its
	// channels (10 s); HelloTimeout how long the machine has to say hello (10 s).
	FirstConnect, LinkTimeout, HelloTimeout time.Duration
	// AckWait is how long a redirection that was closed by the browser waits for the machine to acknowledge the disconnect (1 s).
	AckWait time.Duration
	Now     func() time.Time
}

func (o *Options) defaults() {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Slots <= 0 {
		o.Slots = api.USBRedirectSlots
	}
	if o.Max <= 0 {
		o.Max = 64
	}
	if o.FirstConnect <= 0 {
		o.FirstConnect = api.USBRedirectFirstConnectTimeout
	}
	if o.LinkTimeout <= 0 {
		o.LinkTimeout = 10 * time.Second
	}
	if o.HelloTimeout <= 0 {
		o.HelloTimeout = 10 * time.Second
	}
	if o.AckWait <= 0 {
		o.AckWait = time.Second
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Hub == nil {
		o.Hub = sharedconsole.New(sharedconsole.Options{Log: o.Log, LinkTimeout: o.LinkTimeout})
	}
	if o.Open == nil {
		o.Open = func(context.Context, string, string) (engine.Screen, error) {
			return nil, engine.ConflictCode(api.CodeScreenUnavailable, "The machine's console is not available here.")
		}
	}
	// The default packet cap is raised for this channel: QEMU's xHCI does a transfer per millisecond frame, a thousand round trips and
	// two thousand packets a second, measured on a real Incus; the limit is a safety cap above that.
	if o.Limits.PacketsPerSec <= 0 {
		o.Limits.PacketsPerSec = usbredir.DefaultPacketsPerSec
	}
}

// Manager owns the redirections.
type Manager struct {
	o Options

	mu       sync.Mutex
	sessions map[string]*Session
	closed   bool
	eng      engine.Engine
}

// New returns a Manager with no redirections.
func New(o Options) *Manager {
	o.defaults()
	return &Manager{o: o, sessions: map[string]*Session{}}
}

// Session is one redirection.
type Session struct {
	m       *Manager
	id      string
	env     string
	machine string
	owner   string
	by      string
	req     api.USBRedirectRequest
	grant   usbredir.Grant
	ticket  [sha256.Size]byte
	created time.Time
	done    chan struct{}

	mu       sync.Mutex
	state    string
	slot     int
	ended    bool
	why      string
	timer    *time.Timer
	link     *Link
	attached bool
	running  bool // Run has the link: it closes it
	guard    filter
}

func random(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("usbsession: no randomness: " + err.Error()) // like crypto/rand's own contract
	}
	return b
}

// grantOf turns the request into the grant the usbredir package works with. The serial number is not in it.
func grantOf(r api.USBRedirectRequest) usbredir.Grant {
	var v, p uint16
	_, _ = fmt.Sscanf(r.VendorID, "%04x", &v)
	_, _ = fmt.Sscanf(r.ProductID, "%04x", &p)
	g := usbredir.Grant{VendorID: v, ProductID: p, Class: uint8(r.ClassID), Configuration: uint8(r.Configuration)}
	for _, i := range r.Interfaces {
		g.Interfaces = append(g.Interfaces, usbredir.GrantInterface{Number: uint8(i.Number), Class: uint8(i.ClassID), SubClass: uint8(i.SubClassID), Protocol: uint8(i.ProtocolID)})
	}
	for _, h := range r.Hidden {
		g.Hidden = append(g.Hidden, uint8(h))
	}
	return g
}

// Create makes a redirection from a person's grant. A machine has three slots; a fourth is refused, naming the field. by is who
// made it (web or socket) and owner the login that did ("" for the Unix socket).
func (m *Manager) Create(by, owner, env, machine string, req api.USBRedirectRequest) (api.USBRedirectCreated, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return api.USBRedirectCreated{}, ErrEnded
	}
	used := 0
	for _, s := range m.sessions {
		if s.env == env && s.machine == machine {
			used++
		}
	}
	if used >= m.o.Slots {
		m.mu.Unlock()
		m.refused(by, env, machine, req, "all of the machine's USB slots are in use")
		return api.USBRedirectCreated{}, &engine.Error{Kind: engine.KindConflict, Code: api.CodeUSBRedirectSlots,
			Message: fmt.Sprintf("The machine has %d USB slots (QEMU's usb-redir devices) and all are in use: disconnect a device first.", m.o.Slots),
			Fields:  api.FieldErrors{{Pointer: "/machine/usb_slots", Reason: fmt.Sprintf("at most %d devices at once", m.o.Slots), Code: api.CodeUSBRedirectSlots}}}
	}
	if len(m.sessions) >= m.o.Max {
		m.mu.Unlock()
		return api.USBRedirectCreated{}, engine.ConflictCode(api.CodeUSBRedirectSlots, "The daemon already has the most USB redirections it allows (%d).", m.o.Max)
	}
	id := hex.EncodeToString(random(16))
	ticket := base64.RawURLEncoding.EncodeToString(random(32))
	s := &Session{m: m, id: id, env: env, machine: machine, owner: owner, by: by, req: cleanRequest(req), grant: grantOf(req),
		ticket: sha256.Sum256([]byte(ticket)), created: m.o.Now().UTC(), done: make(chan struct{}), state: api.USBRedirectWaiting, slot: -1}
	s.timer = time.AfterFunc(m.o.FirstConnect, func() { s.end("no channel was opened in time") })
	m.sessions[id] = s
	m.mu.Unlock()
	m.o.Log.Info("usb redirection made", "session", id, "environment", env, "machine", machine, "device", req.Subject())
	return api.USBRedirectCreated{USBRedirect: s.view(), Ticket: ticket, ExpiresAt: m.o.Now().Add(m.o.FirstConnect).UTC()}, nil
}

// cleanRequest cleans what came from hardware: the name.
func cleanRequest(r api.USBRedirectRequest) api.USBRedirectRequest {
	var b strings.Builder
	for _, c := range r.Name {
		if c < 0x20 || c == 0x7f || (c >= 0x80 && c < 0xa0) {
			c = ' '
		}
		b.WriteRune(c)
	}
	r.Name = strings.TrimSpace(b.String())
	return r
}

func (m *Manager) change(e api.ChangeEntry) {
	if m.o.Changes != nil {
		m.o.Changes.Add(e)
	}
}

// refused writes a refusal to the change log.
func (m *Manager) refused(by, env, machine string, req api.USBRedirectRequest, why string) {
	m.change(api.ChangeEntry{Environment: env, Kind: api.ChangeUSB, Action: api.ChangeUSBRefused, Subject: req.Subject(), Machines: []string{machine},
		By: by, Outcome: api.OutcomeRefused, Detail: "redirection from the browser: " + why})
}

// Refused is for a refusal that the caller decided (a container, a stopped machine).
func (m *Manager) Refused(by, env, machine string, req api.USBRedirectRequest, why string) {
	m.refused(by, env, machine, req, why)
}

// List returns a machine's redirections.
func (m *Manager) List(env, machine string) []api.USBRedirect {
	out := []api.USBRedirect{}
	for _, s := range m.snapshot() {
		if s.env == env && s.machine == machine {
			out = append(out, s.view())
		}
	}
	return out
}

// Used is how many slots of the machine are taken.
func (m *Manager) Used(env, machine string) int { return len(m.List(env, machine)) }

// Slots is how many slots a machine has.
func (m *Manager) Slots() int { return m.o.Slots }

// Get finds a live redirection of that machine.
func (m *Manager) Get(id, env, machine string) (*Session, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[id]
	if s == nil || s.env != env || s.machine != machine {
		return nil, false
	}
	return s, true
}

// Delete ends a redirection on request. A non-empty owner may only end its own; the Unix socket passes "". It reports whether one was
// ended.
func (m *Manager) Delete(id, env, machine, owner string) bool {
	s, ok := m.Get(id, env, machine)
	if !ok || (owner != "" && s.owner != owner) {
		return false
	}
	s.end(ReasonSessionEnd)
	return true
}

// CloseOwner ends the redirections a login made, when the login ends.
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

// CloseMachine ends a machine's redirections (stopped, removed); machine "" is the whole environment.
func (m *Manager) CloseMachine(env, machine, reason string) {
	for _, s := range m.snapshot() {
		if s.env == env && (machine == "" || s.machine == machine) {
			s.end(reason)
		}
	}
}

// Close ends every redirection and refuses new ones: the daemon is leaving.
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	for _, s := range m.snapshot() {
		s.end("the daemon is shutting down")
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		m.mu.Lock()
		n := len(m.sessions)
		m.mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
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

// ID is the redirection's id.
func (s *Session) ID() string { return s.id }

// Owner is the login that made it ("" for the Unix socket).
func (s *Session) Owner() string { return s.owner }

// Delete ends the redirection (its channel could not be opened, say).
func (s *Session) Delete() { s.end(ReasonSessionEnd) }

// Done is closed when the redirection has ended.
func (s *Session) Done() <-chan struct{} { return s.done }

// CheckTicket compares ticket with the redirection's in constant time (both sides are hashed first).
func (s *Session) CheckTicket(ticket string) bool {
	h := sha256.Sum256([]byte(ticket))
	return subtle.ConstantTimeCompare(h[:], s.ticket[:]) == 1
}

// Reason says why a redirection ended ("" while it lives).
func (s *Session) Reason() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.why
}

func (s *Session) view() api.USBRedirect {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := api.USBRedirect{ID: s.id, VendorID: s.req.VendorID, ProductID: s.req.ProductID, Name: s.req.Name, ClassID: s.req.ClassID,
		Interfaces: append([]api.USBRedirectInterface{}, s.req.Interfaces...), Hidden: append([]int{}, s.req.Hidden...), State: s.state,
		CreatedAt: s.created, By: s.by}
	if s.slot >= 0 {
		n := s.slot
		v.Slot = &n
	}
	if s.guard != nil {
		c := s.guard.Counters()
		v.Stats = api.USBRedirectStats{PacketsToMachine: int64(c.PacketsToGuest), PacketsFromMachine: int64(c.PacketsToHost),
			BytesToMachine: int64(c.BytesToGuest), BytesFromMachine: int64(c.BytesToHost),
			ThrottledMsToMachine: c.ThrottledToGuest.Milliseconds(), ThrottledMsFromMachine: c.ThrottledToHost.Milliseconds()}
	}
	return v
}

// end ends the redirection once: it stops the timer, forgets it, and tells the link, which closes the WebSocket with the reason and
// lets go of the console.
func (s *Session) end(reason string) {
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	s.ended = true
	s.why = reason
	if s.timer != nil {
		s.timer.Stop()
	}
	l := s.link
	attached := s.attached
	running := s.running
	close(s.done)
	s.mu.Unlock()

	s.m.mu.Lock()
	delete(s.m.sessions, s.id)
	s.m.mu.Unlock()
	if l == nil {
		// Never linked: nothing holds the console.
		s.m.o.Log.Info("usb redirection ended", "session", s.id, "environment", s.env, "machine", s.machine, "reason", reason)
		return
	}
	if !running {
		l.abort() // Run, when there is one, gives the device back first and then lets go
	}
	if attached {
		s.m.change(api.ChangeEntry{Environment: s.env, Kind: api.ChangeUSB, Action: api.ChangeUSBUnredirect, Subject: s.req.Subject(), Machines: []string{s.machine},
			By: s.by, Outcome: api.OutcomeOK, Detail: "redirection from the browser ended: " + reason})
	}
	s.m.o.Log.Info("usb redirection ended", "session", s.id, "environment", s.env, "machine", s.machine, "reason", reason)
}

// Watch ends the redirections of a machine that stops, is suspended or goes away, following the engine's state until ctx ends. The
// console's own end is the first sign, but it can lag for seconds (found on a real Incus: the console's control socket stays open for
// at least three seconds after a stop).
func (m *Manager) Watch(ctx context.Context, eng engine.Engine) {
	m.mu.Lock()
	m.eng = eng
	m.mu.Unlock()
	for ctx.Err() == nil {
		st, err := eng.WatchState(ctx)
		if err == nil {
			for {
				ev, err := st.Next(ctx)
				if err != nil {
					break
				}
				switch ev.Kind {
				case api.StateKindSnapshot:
					m.reconcile(ev.Environments)
				case api.StateKindEnvironment:
					if ev.Environment != nil {
						m.checkEnvironment(*ev.Environment)
					}
				case api.StateKindEnvironmentRemoved:
					m.CloseMachine(string(ev.Name), "", "the environment was removed")
				}
			}
			st.Close()
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

func (m *Manager) reconcile(envs []api.Environment) {
	running := map[[2]string]bool{}
	for _, e := range envs {
		for _, mc := range e.Machines {
			running[[2]string{string(e.Name), string(mc.Name)}] = mc.State == api.StateRunning
		}
	}
	for _, s := range m.snapshot() {
		if !running[[2]string{s.env, s.machine}] {
			s.end("the machine stopped")
		}
	}
}

func (m *Manager) checkEnvironment(e api.Environment) {
	have := map[string]bool{}
	for _, mc := range e.Machines {
		have[string(mc.Name)] = true
		if mc.State != api.StateRunning {
			m.CloseMachine(string(e.Name), string(mc.Name), "the machine stopped")
		}
	}
	for _, s := range m.snapshot() {
		if s.env == string(e.Name) && !have[s.machine] {
			s.end("the machine was removed")
		}
	}
}

// Link is a redirection's channel to the machine, linked and not yet carrying: Run carries.
type Link struct {
	s     *Session
	hold  *sharedconsole.USBHold
	guard filter

	mu      sync.Mutex
	usb     *sharedconsole.Conn
	aborted bool
}

// bind and bindUSB attach what Attach made to the link, unless the link was aborted meanwhile (the redirection ended): then the caller
// lets go of it itself.
func (l *Link) bind(h *sharedconsole.USBHold) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.aborted {
		return false
	}
	l.hold = h
	return true
}

func (l *Link) bindUSB(u *sharedconsole.Conn) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.aborted {
		return false
	}
	l.usb = u
	return true
}

// Attach joins the machine's SPICE client (making it, and opening the machine's console, when the machine has none) and links one free
// usbredir channel on it, so that every refusal that can be an HTTP error is one. The channel id comes from the console's own channel
// list, never from the browser. On an error the redirection has ended.
func (s *Session) Attach(ctx context.Context) (*Link, error) {
	m := s.m
	s.mu.Lock()
	switch {
	case s.ended:
		s.mu.Unlock()
		return nil, ErrEnded
	case s.state != api.USBRedirectWaiting:
		s.mu.Unlock()
		return nil, engine.Conflict("The channel of this USB redirection is already open: a redirection has one.")
	}
	s.state = api.USBRedirectConnecting
	if s.timer != nil {
		s.timer.Stop()
	}
	s.mu.Unlock()

	fail := func(err error) (*Link, error) {
		s.end("the machine's USB channel could not be opened")
		return nil, err
	}
	l := &Link{s: s}
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return nil, ErrEnded
	}
	s.link = l
	s.mu.Unlock()

	open := func(ctx context.Context) (engine.Screen, error) { return m.o.Open(ctx, s.env, s.machine) }
	hold, err := m.o.Hub.USB(ctx, s.env, s.machine, open)
	var (
		nse *sharedconsole.NoSlotError
		ce  *sharedconsole.ConsoleError
	)
	switch {
	case errors.As(err, &nse):
		m.refused(s.by, s.env, s.machine, s.req, "the machine has no free USB channel")
		return fail(&engine.Error{Kind: engine.KindConflict, Code: api.CodeUSBRedirectSlots,
			Message: "The machine has no free USB channel (its console lists " + fmt.Sprint(nse.Channels) + ").",
			Fields:  api.FieldErrors{{Pointer: "/machine/usb_slots", Reason: "no free USB channel", Code: api.CodeUSBRedirectSlots}}})
	case errors.As(err, &ce):
		m.refused(s.by, s.env, s.machine, s.req, "the machine's console could not be opened")
		return fail(ce.Err)
	case err != nil:
		return fail(engine.ConflictCode(api.CodeScreenUnavailable, "The machine's USB channel could not be opened: %s", err))
	}
	if !l.bind(hold) {
		hold.Release() // the redirection ended while the client was being made
		return nil, ErrEnded
	}
	// The machine's console ending ends the redirection, with the machine's reason.
	go func() {
		select {
		case <-hold.Done():
			if why := hold.Reason(); why != "" {
				s.end(why)
			}
		case <-s.done:
		}
	}()
	usb, err := hold.Dial(ctx, m.o.LinkTimeout)
	if err != nil {
		l.abort()
		return fail(engine.ConflictCode(api.CodeScreenUnavailable, "The machine's USB channel could not be opened: %s", err))
	}
	if !l.bindUSB(usb) {
		usb.Close() // the redirection ended while the channel was being linked
		return nil, ErrEnded
	}
	if m.o.Unguarded {
		l.guard = &passthrough{}
	} else {
		l.guard = usbredir.NewGuard(s.grant, m.o.Limits)
	}
	s.mu.Lock()
	s.slot = hold.Slot()
	s.guard = l.guard
	s.mu.Unlock()
	return l, nil
}

func (m *Manager) logf(format string, args ...any) { m.o.Log.Debug(fmt.Sprintf(format, args...)) }

// abort closes the redirection's usbredir channel and gives its slot back; the last holder of the machine's client to let go closes the
// client and lets go of the console.
func (l *Link) abort() {
	l.mu.Lock()
	if l.aborted {
		l.mu.Unlock()
		return
	}
	l.aborted = true
	u, h := l.usb, l.hold
	l.mu.Unlock()
	if u != nil {
		u.Close()
	}
	if h != nil {
		h.Release()
	}
}

// filter is what Run asks of the usbredir.Guard: the whole packets of each direction that are allowed, and an error for the first that is not.
type filter interface {
	FromGuest(b []byte) ([]usbredir.Packet, error)
	FromHost(b []byte) ([]usbredir.Packet, error)
	Connected() bool
	Counters() usbredir.Counters
	Delay(d usbredir.Dir) time.Duration
	AddThrottled(d usbredir.Dir, t time.Duration)
}

// passthrough reads nothing: see Options.Unguarded.
type passthrough struct{}

func (passthrough) FromGuest(b []byte) ([]usbredir.Packet, error) {
	return []usbredir.Packet{{Raw: b}}, nil
}
func (passthrough) FromHost(b []byte) ([]usbredir.Packet, error) {
	return []usbredir.Packet{{Raw: b}}, nil
}
func (passthrough) Delay(usbredir.Dir) time.Duration         { return 0 }
func (passthrough) AddThrottled(usbredir.Dir, time.Duration) {}
func (passthrough) Connected() bool                          { return false }
func (passthrough) Counters() usbredir.Counters              { return usbredir.Counters{} }
