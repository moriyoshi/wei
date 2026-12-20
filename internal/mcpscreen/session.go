package mcpscreen

import (
	"context"
	"errors"
	"fmt"
	"image"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/engine"
	scrclient "github.com/moriyoshi/wei/internal/screen/client"
	"github.com/moriyoshi/wei/internal/screenwatch"
)

// EndKind is the sort of end a session had, which decides how the people
// watching it are told (api.ScreenClose*).
type EndKind int

const (
	// EndOther is an end that the viewers are told in words: the machine
	// stopped, the daemon is stopping, the screen ended.
	EndOther EndKind = iota
	// EndFinished: the client no longer holds the screen (it closed it, idled
	// out, lost its token, a person closed it, another client took it).
	EndFinished
	// EndPersonTook: a person took the screen over.
	EndPersonTook
	// EndLost: the connection to the screen failed.
	EndLost
)

// Session is one screen held for a client.
//
// Locking: mu guards the fields below it and is never held while calling the
// viewer, whose callbacks (damaged) take it.
type Session struct {
	m                 *Manager
	id, owner, client string
	env, machine      string
	kind              api.ScreenKind
	created           time.Time
	ctx               context.Context
	cancel            context.CancelCauseFunc
	done              chan struct{}
	opMu              sync.Mutex // one input call at a time
	viewer            *scrclient.Client
	aud               *audioSink                       // the machine's sound, collected while CaptureAudio runs
	audMu             sync.Mutex                       // one capture at a time
	vw                atomic.Pointer[scrclient.Client] // viewer, for the watchers' hub, which may look before attach
	hub               *screenwatch.Hub
	keymap            string
	released          atomic.Int64 // how often ReleaseAll ran, for tests

	mu         sync.Mutex
	screen     engine.Screen
	channels   int
	ended      bool
	reason     string // ours
	detail     string // from the engine or the connection: text to fence
	keptTill   time.Time
	lastUsed   time.Time
	seq        uint64 // pictures so far: each change of the screen counts
	lastChange time.Time
	// acted is when this client last did something to the screen (input, or
	// a window call): the picture answers a moment later, so it is stillness
	// since then that means "what I did has been drawn".
	acted     time.Time
	changed   chan struct{}
	shots     map[string]Shot
	shotOrder []string
	shotN     int

	guarded    bool       // the clipboard bar was asked for (see guardClipboard)
	clipReadAt *time.Time // when this client last read the clipboard
}

// ID is the handle.
func (s *Session) ID() string { return s.id }

// Kind is console or desktop.
func (s *Session) Kind() api.ScreenKind { return s.kind }

// Machine is the environment and machine.
func (s *Session) Machine() (env, machine string) { return s.env, s.machine }

// Keymap is the desktop's keyboard layout (xkb's name, "us", "de(nodeadkeys)"); "" for a console,
// which is taken to be US.
func (s *Session) Keymap() string { return s.keymap }

// Done is closed when the session ends.
func (s *Session) Done() <-chan struct{} { return s.done }

// Runs is how many lists of actions have run on the screen (each ends with
// the keys and buttons released), for tests.
func (s *Session) Runs() int64 { return s.released.Load() }

func (s *Session) isOpen() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.ended
}

func (s *Session) timing() (open bool, last, kept time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.ended, s.lastUsed, s.keptTill
}

// Touch counts as use for the idle limit.
func (s *Session) Touch() {
	s.mu.Lock()
	s.lastUsed = s.m.o.Now()
	s.mu.Unlock()
}

// Reason says why a session ended, in words of ours ("" while it lives).
func (s *Session) Reason() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reason
}

// Detail is what the engine or the connection said about the end, which came
// from outside: it is for display in a fence, not a sentence of ours.
func (s *Session) Detail() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.detail
}

// Ended says whether the session has ended.
func (s *Session) Ended() bool { return !s.isOpen() }

func (s *Session) changedCh() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changed
}

// markAction records that the client has just acted on the screen.
func (s *Session) markAction() {
	s.mu.Lock()
	s.acted = s.m.o.Now()
	s.mu.Unlock()
}

// quietSinceLocked is how long the screen has been still, counted from the
// later of its last change and the client's last action: the effect of an
// action reaches the picture after a delay, and until then the old picture's
// stillness says nothing about the new state.
func (s *Session) quietSinceLocked(now time.Time) time.Duration {
	last := s.lastChange
	if s.acted.After(last) {
		last = s.acted
	}
	return now.Sub(last)
}

// notifyLocked wakes everything waiting for a change.
func (s *Session) notifyLocked() {
	close(s.changed)
	s.changed = make(chan struct{})
}

// damaged is the viewer's note that the picture changed.
func (s *Session) damaged() {
	s.mu.Lock()
	s.seq++
	s.lastChange = s.m.o.Now()
	s.notifyLocked()
	s.mu.Unlock()
}

// Frame is the number of changes of the picture seen since the screen was
// opened. A picture says which frame it shows.
func (s *Session) Frame() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seq
}

func (s *Session) ready() bool {
	w, h := s.viewer.Size()
	s.mu.Lock()
	defer s.mu.Unlock()
	return w > 0 && h > 0 && s.seq > 0
}

// attach connects the viewer to the engine's screen.
func (s *Session) attach(scr engine.Screen) error {
	s.mu.Lock()
	s.screen = scr
	s.changed = make(chan struct{})
	s.mu.Unlock()
	opts := scrclient.Options{
		Dial:         s.dial,
		Password:     scr.Password(),
		TextInput:    s.kind == api.ScreenDesktop,
		OnDamage:     s.damaged,
		OnDamageRect: s.hub.Damage,
		OnPointer:    s.hub.SetPointer,
		OnCursor: func(c scrclient.CursorState) {
			if c.ShapeChanged {
				s.hub.SetCursorShape(c.RGBA, c.Width, c.Height, c.HotX, c.HotY)
			}
			s.hub.SetCursorVisible(c.Visible)
		},
		OnResize: func(int, int) { s.damaged(); s.hub.Resized() },
		Logf: func(format string, args ...any) {
			s.m.o.Log.Debug("MCP screen viewer: "+fmt.Sprintf(format, args...), "screen", s.id)
		},
	}
	s.audioOptions(&opts)
	s.viewer = scrclient.New(opts)
	s.vw.Store(s.viewer)
	if err := s.viewer.Run(s.ctx); err != nil {
		scr.Close()
		return err
	}
	go func() {
		select {
		case <-scr.Done():
			// The engine's screen and the viewer's connection end together when the machine goes away, and
			// either may be noticed first: both say why the same way, from what the engine knows of the machine.
			s.endConnection(scr.Reason())
		case <-s.viewer.Done():
			detail := ""
			if err := s.viewer.Err(); err != nil {
				_, detail = scrclient.Classify(err)
			}
			s.endConnection(detail)
		case <-s.done:
		}
	}()
	if s.kind == api.ScreenDesktop {
		if infos, err := s.m.o.Engine.ScreenInfos(s.ctx, s.env, s.machine); err == nil {
			for _, i := range infos {
				if i.Kind == api.ScreenDesktop {
					s.keymap = i.Keymap
				}
			}
		}
	}
	return nil
}

// endConnection ends the session because the connection to the screen ended. When the machine is going away
// that is said in its words (and its watchers are told it is not the client's end); else the connection was lost.
// detail is what came from outside.
func (s *Session) endConnection(detail string) {
	why := s.whyConnectionEnded()
	kind := EndOther
	if why == lostWords {
		kind = EndLost
	}
	s.endAs(kind, why, detail)
}

// whyConnectionEnded says why the connection to the screen ended. When the
// machine is going away (its state says it stopped, or a stop was asked for
// and the guest is still shutting down: engine.WaitGone) that is the reason,
// as it is for a person's screen and a shell, and not a connection that was
// lost; else it was lost.
func (s *Session) whyConnectionEnded() string {
	if r, ok := s.m.o.Engine.(engine.MachineReader); ok {
		if why := engine.WaitGone(s.ctx, r, s.env, s.machine, time.Second, 50*time.Millisecond); why != "" {
			return why
		}
	}
	return lostWords
}

const lostWords = "the connection to the screen was lost"

// end ends the session for a reason that says the client is done with it.
func (s *Session) end(reason, detail string) { s.endAs(EndFinished, reason, detail) }

// endAs ends the session once: the viewer and the engine's screen are closed,
// and the people watching are told. reason is in words of ours; detail is what
// came from outside.
func (s *Session) endAs(kind EndKind, reason, detail string) {
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	s.ended = true
	s.reason, s.detail = reason, oneLine(detail, 300)
	s.keptTill = s.m.o.Now().Add(s.m.o.Keep)
	scr := s.screen
	s.notifyLocked()
	close(s.done)
	s.mu.Unlock()
	s.m.unguard(s)

	s.hub.End(watchEnd(kind, reason))

	// Everything that was held goes up first: a key or a button left down
	// would stay down in the guest.
	if s.viewer != nil && s.viewer.InputReady() {
		_ = s.viewer.ReleaseAll()
		s.released.Add(1)
	}
	s.cancel(errors.New(reason))
	if s.viewer != nil {
		s.viewer.Close()
	}
	if scr != nil {
		scr.Close()
	}
	s.m.o.Log.Info("MCP screen ended", "screen", s.id, "environment", s.env, "machine", s.machine, "reason", reason)
}

// Info describes the session for people.
func (s *Session) Info() api.MCPScreenInfo {
	var w, h int
	if s.viewer != nil {
		w, h = s.viewer.Size()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	i := api.MCPScreenInfo{
		ID: s.id, Environment: api.Name(s.env), Machine: api.Name(s.machine), Kind: s.kind, Owner: s.owner, Client: s.client,
		State: api.MCPScreenOpen, Width: w, Height: h, CreatedAt: s.created.UTC(), LastUsedAt: s.lastUsed.UTC(),
		Watchers: s.hub.Watchers(),
	}
	if s.ended {
		i.State = api.MCPScreenEnded
		i.Reason = s.reason
		if s.detail != "" {
			i.Reason += ": " + s.detail
		}
		k := s.keptTill.UTC()
		i.KeptUntil = &k
	}
	if s.clipReadAt != nil {
		t := *s.clipReadAt
		i.ClipboardReadAt = &t
	}
	return i
}

// Size is the screen's size in pixels.
func (s *Session) Size() (w, h int) { return s.viewer.Size() }

// Grab copies a rectangle of the screen (all of it when r is empty) and says
// which frame it is and how big the screen is. The rectangle must lie inside
// the screen.
func (s *Session) Grab(r image.Rectangle) (img *image.RGBA, frame uint64, sw, sh int, err error) {
	if s.Ended() {
		return nil, 0, 0, 0, ErrEnded
	}
	// The frame number first: a change that lands while copying makes the
	// picture newer than its number, never older.
	frame = s.Frame()
	s.viewer.Frame(func(pix []byte, w, h int) {
		sw, sh = w, h
		if w == 0 || h == 0 {
			return
		}
		if r.Empty() {
			r = image.Rect(0, 0, w, h)
		}
		if r.Min.X < 0 || r.Min.Y < 0 || r.Max.X > w || r.Max.Y > h {
			return
		}
		img = image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
		for y := 0; y < r.Dy(); y++ {
			copy(img.Pix[y*img.Stride:(y+1)*img.Stride], pix[((r.Min.Y+y)*w+r.Min.X)*4:])
		}
	})
	switch {
	case sw == 0:
		return nil, 0, 0, 0, errors.New("the screen shows nothing yet")
	case img == nil:
		return nil, 0, sw, sh, fmt.Errorf("the region is not inside the screen (%dx%d)", sw, sh)
	}
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 255 // the screen has no transparency
	}
	return img, frame, sw, sh, nil
}

// Windows lists the desktop's windows, the lowest first. A console has none.
func (s *Session) Windows(ctx context.Context) (*agentapi.DesktopWindows, error) {
	if !s.HasWindows() {
		return nil, ErrNoWindows
	}
	w, err := s.m.o.Engine.DesktopWindows(ctx, s.env, s.machine)
	if err != nil {
		return nil, err
	}
	return w, nil
}

// HasWindows says whether the machine can list this screen's windows and act
// on them, as the engine tells it: a desktop can, and the console of a guest
// whose agent reports windows will. It is not a question of the screen's kind.
func (s *Session) HasWindows() bool {
	s.mu.Lock()
	scr := s.screen
	s.mu.Unlock()
	return scr != nil && scr.HasWindows()
}

// ErrNoWindows is what windows and window pictures of a console get: a console
// is a picture and nothing else.
var ErrNoWindows = errors.New("a VM console shows pixels only and has no windows")

// WaitStill waits until nothing on the screen changed for still, or limit
// runs out, and reports which. The frame is the last one seen, and since says
// how long ago it changed or, if later, how long ago this client last acted on
// the screen: stillness is counted from the action at the earliest, so that a
// picture that was still before a click and has not answered it yet is not
// reported as the result.
func (s *Session) WaitStill(ctx context.Context, still, limit time.Duration) (isStill bool, frame uint64, since time.Duration) {
	deadline := time.NewTimer(limit)
	defer deadline.Stop()
	for {
		s.mu.Lock()
		now := s.m.o.Now()
		since = s.quietSinceLocked(now)
		frame = s.seq
		ch := s.changed
		ended := s.ended
		s.mu.Unlock()
		if ended || since >= still {
			return since >= still, frame, since
		}
		wake := time.NewTimer(still - since)
		select {
		case <-ch:
		case <-wake.C:
		case <-deadline.C:
			wake.Stop()
			s.mu.Lock()
			frame, since = s.seq, s.quietSinceLocked(s.m.o.Now())
			s.mu.Unlock()
			return since >= still, frame, since
		case <-ctx.Done():
			wake.Stop()
			s.mu.Lock()
			frame, since = s.seq, s.quietSinceLocked(s.m.o.Now())
			s.mu.Unlock()
			return false, frame, since
		}
		wake.Stop()
	}
}

// Remember records a picture that was handed out, so that coordinates of it
// can be used later. The oldest ones are forgotten.
func (s *Session) Remember(sh Shot) Shot {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.shotN++
	sh.ID = fmt.Sprintf("shot_%d", s.shotN)
	s.shots[sh.ID] = sh
	s.shotOrder = append(s.shotOrder, sh.ID)
	for len(s.shotOrder) > maxShots {
		delete(s.shots, s.shotOrder[0])
		s.shotOrder = s.shotOrder[1:]
	}
	return sh
}

const maxShots = 16

// Shot finds a picture that was handed out.
func (s *Session) Shot(id string) (Shot, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sh, ok := s.shots[id]
	return sh, ok
}

// inputWait is how long to wait for the inputs channel after the first picture.
const inputWait = 5 * time.Second

// waitInputs waits until input can be sent, for at most d, the call being
// cancelled, or the session ending. It does not fail: whoever needs the inputs
// finds out when it sends.
func (s *Session) waitInputs(ctx context.Context, d time.Duration) {
	if s.viewer == nil || s.viewer.InputReady() {
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for !s.viewer.InputReady() {
		select {
		case <-tick.C:
		case <-t.C:
			return
		case <-s.done:
			return
		case <-ctx.Done():
			return
		}
	}
}

// WaitChange waits until the screen changes after frame since (a value of
// Frame), at most limit, and says whether it did. A cancelled call or an ended
// screen ends the wait.
func (s *Session) WaitChange(ctx context.Context, since uint64, limit time.Duration) bool {
	deadline := time.NewTimer(limit)
	defer deadline.Stop()
	for {
		s.mu.Lock()
		changed, ch, ended := s.seq != since, s.changed, s.ended
		s.mu.Unlock()
		if changed {
			return true
		}
		if ended {
			return false
		}
		select {
		case <-ch:
		case <-deadline.C:
			return false
		case <-ctx.Done():
			return false
		}
	}
}

// watchEnd is what the watchers of a session that ended are told: the close
// code (api.ScreenClose*, 0 for the ordinary one) and the words.
func watchEnd(kind EndKind, reason string) (int, string) {
	switch kind {
	case EndFinished:
		return api.ScreenCloseClientFinished, "The AI client has finished with the screen (" + reason + ")."
	case EndPersonTook:
		return api.ScreenClosePersonTookOver, "A person took the screen over."
	case EndLost:
		return 0, "The connection to the screen was lost."
	}
	return 0, upperFirst(reason) + "."
}

func upperFirst(s string) string {
	if s != "" && s[0] >= 'a' && s[0] <= 'z' {
		return string(rune(s[0]-'a'+'A')) + s[1:]
	}
	return s
}

// Size and CopyRect make a Session the feed of its watchers' hub.
type feed struct{ s *Session }

func (f feed) Size() (int, int) {
	if v := f.s.vw.Load(); v != nil {
		return v.Size()
	}
	return 0, 0
}

func (f feed) CopyRect(dst []byte, x, y, w, h int) int {
	if v := f.s.vw.Load(); v != nil {
		return v.CopyRect(dst, x, y, w, h)
	}
	return 0
}
