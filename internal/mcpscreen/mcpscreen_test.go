package mcpscreen

import (
	"context"
	"errors"
	"image"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/engine/enginetest"
	"github.com/moriyoshi/wei/internal/operation"
	"github.com/moriyoshi/wei/internal/state"
)

type rig struct {
	t   *testing.T
	eng *enginetest.Fake
	m   *Manager
	ppl *people
}

// people stands for the web UI's viewers.
type people struct {
	mu       sync.Mutex
	inUse    bool
	released []string
	began    []string // takeovers begun, finished or not
	// active is a person who used the keyboard or mouse just now.
	active bool
	asked  []time.Duration
	// onFinish runs when a takeover is finished with success.
	onFinish func()
}

func (p *people) RecentInput(env, machine string, kind api.ScreenKind, d time.Duration) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asked = append(p.asked, d)
	return p.active
}

func (p *people) InUse(env, machine string, kind api.ScreenKind) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.inUse
}

func (p *people) BeginTakeover(env, machine string, kind api.ScreenKind, reason string) func(bool) {
	p.mu.Lock()
	p.began = append(p.began, reason)
	p.mu.Unlock()
	return func(ok bool) {
		if !ok {
			return
		}
		if p.onFinish != nil {
			p.onFinish()
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		p.released = append(p.released, reason)
		p.inUse = false
	}
}

func newRig(t *testing.T, mut ...func(*Options)) *rig {
	t.Helper()
	st, err := state.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	ops, err := operation.Open(operation.Options{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	// An operation a test leaves running (a halt it didn't wait for) writes into the store's folder; it ends before the folder is removed,
	// as the daemon stops its operations before it exits. Cleanups run last in, first out, and this one is registered after the folder's.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = ops.Shutdown(ctx)
	})
	fake := enginetest.New(enginetest.Options{Operations: ops})
	ppl := &people{}
	o := Options{Engine: fake, People: ppl}
	for _, f := range mut {
		f(&o)
	}
	m := New(o)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		m.Shutdown(ctx)
	})
	vm := api.NewMachineSpec("vm", "images:debian/13/cloud")
	vm.Type = api.MachineVM
	spec := api.EnvironmentSpec{ProjectPath: "/p", Owner: api.Owner{UID: 1000, GID: 1000},
		Machines: []api.MachineSpec{api.NewMachineSpec("web", "images:debian/13/cloud"), vm}}
	if _, err := fake.PutEnvironment(context.Background(), "shop", spec); err != nil {
		t.Fatal(err)
	}
	op, err := fake.Up(context.Background(), "shop", api.ProvisioningRequest{Machines: []api.Name{"web", "vm"}, Provision: "never"})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if o, err := ops.Get(op.ID); err == nil && o.Status != api.OpRunning {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return &rig{t: t, eng: fake, m: m, ppl: ppl}
}

func (r *rig) open(owner string, kind api.ScreenKind, take bool) (*Session, error) {
	machine := "web"
	if kind == api.ScreenConsole {
		machine = "vm"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return r.m.Open(ctx, OpenRequest{Owner: owner, Client: "test client", Env: "shop", Machine: machine, Kind: kind, TakeOver: take})
}

func (r *rig) mustOpen(owner string, kind api.ScreenKind) *Session {
	r.t.Helper()
	s, err := r.open(owner, kind, false)
	if err != nil {
		r.t.Fatal(err)
	}
	return s
}

func TestOpenGrabAndScale(t *testing.T) {
	r := newRig(t)
	s := r.mustOpen("o", api.ScreenDesktop)
	w, h := s.Size()
	if w != 1280 || h != 720 || s.Frame() == 0 {
		t.Fatalf("%dx%d frame %d", w, h, s.Frame())
	}
	c, err := s.Capture(context.Background(), CaptureSpec{})
	if err != nil {
		t.Fatal(err)
	}
	if c.Image.Bounds().Dx() != 1280 || c.Shot.SrcW != 1280 || c.Shot.ScreenH != 720 {
		t.Fatalf("%+v", c.Shot)
	}
	b, sh, err := s.Publish(c, 640)
	if err != nil || len(b) == 0 || sh.W != 640 || sh.H != 360 || sh.ID == "" {
		t.Fatalf("%+v %v", sh, err)
	}
	if sc := sh.Scale(); sc < 0.499 || sc > 0.501 {
		t.Fatalf("scale %v", sc)
	}
	// A point of the scaled picture is the middle of the pixels it stands for.
	x, y := sh.ToScreen(100, 50)
	if x != 201 || y != 101 {
		t.Fatalf("(%d,%d)", x, y)
	}
	if px, py, ok := sh.FromScreen(x, y); !ok || px != 100 || py != 50 {
		t.Fatalf("(%d,%d,%v)", px, py, ok)
	}
	// A region of the screen, and one in the coordinates of the picture.
	rc, err := s.Capture(context.Background(), CaptureSpec{Region: &image.Rectangle{Min: image.Pt(100, 100), Max: image.Pt(300, 200)}})
	if err != nil || rc.Image.Bounds().Dx() != 200 || rc.Shot.X != 100 {
		t.Fatalf("%v", err)
	}
	rs, err := s.Capture(context.Background(), CaptureSpec{Shot: sh.ID, Region: &image.Rectangle{Min: image.Pt(50, 50), Max: image.Pt(150, 100)}})
	if err != nil || rs.Shot.X != 100 || rs.Shot.Y != 100 || rs.Shot.SrcW < 199 || rs.Shot.SrcW > 201 {
		t.Fatalf("%+v %v", rs, err)
	}
	if _, err := s.Capture(context.Background(), CaptureSpec{Region: &image.Rectangle{Max: image.Pt(5000, 5000)}}); err == nil {
		t.Fatal("a region outside the screen")
	}
	if _, err := s.Capture(context.Background(), CaptureSpec{Window: 1, Region: &image.Rectangle{Max: image.Pt(5, 5)}}); err == nil {
		t.Fatal("window and region")
	}
	if got := FitSizeFor(t, 1920, 1080, 0); got != "1280x720" {
		t.Fatal(got)
	}
}

func FitSizeFor(t *testing.T, w, h, max int) string {
	nw, nh := FitSize(w, h, max)
	return strings.Join([]string{itoa(nw), itoa(nh)}, "x")
}

func itoa(n int) string {
	var b []byte
	if n == 0 {
		return "0"
	}
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

func TestWindowsAndWindowPictures(t *testing.T) {
	r := newRig(t)
	s := r.mustOpen("o", api.ScreenDesktop)
	ctx := context.Background()
	id, err := r.eng.OpenDesktopWindow("shop", "web", "Files", "org.example.Files", 400, 300, 0x3366cc)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := s.Windows(ctx)
	if err != nil || len(ws.Windows) != 1 || ws.Windows[0].ID != id || ws.Windows[0].Title != "Files" || ws.Width != 1280 {
		t.Fatalf("%+v %v", ws, err)
	}
	c, err := s.Capture(ctx, CaptureSpec{Window: id})
	if err != nil {
		t.Fatal(err)
	}
	if c.Shot.Window != id || c.Shot.SrcW < 400 || c.Image.Bounds().Dx() != c.Shot.SrcW {
		t.Fatalf("%+v", c.Shot)
	}
	// The picture carries where it is, so coordinates map to the screen.
	x, y := c.Shot.ToScreen(0, 0)
	if x != c.Shot.X || y != c.Shot.Y {
		t.Fatalf("(%d,%d) for %+v", x, y, c.Shot)
	}
	if _, err := s.Capture(ctx, CaptureSpec{Window: id + 100}); err == nil {
		t.Fatal("a window that isn't there")
	}

	// A console has no windows, by name.
	vm := r.mustOpen("o", api.ScreenConsole)
	if _, err := vm.Windows(ctx); !errors.Is(err, ErrNoWindows) {
		t.Fatalf("%v", err)
	}
	if _, err := vm.Capture(ctx, CaptureSpec{Window: 1}); !errors.Is(err, ErrNoWindows) {
		t.Fatalf("%v", err)
	}
}

func windowFocused(t *testing.T, s *Session, id uint32) bool {
	t.Helper()
	ws, err := s.Windows(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range ws.Windows {
		if w.ID == id {
			return w.Focused
		}
	}
	t.Fatalf("no window %d", id)
	return false
}

func TestInputReachesTheGuest(t *testing.T) {
	r := newRig(t)
	s := r.mustOpen("o", api.ScreenDesktop)
	a, err := r.eng.OpenDesktopWindow("shop", "web", "A", "a", 300, 200, 0xaa0000)
	if err != nil {
		t.Fatal(err)
	}
	b, err := r.eng.OpenDesktopWindow("shop", "web", "B", "b", 300, 200, 0x00aa00)
	if err != nil {
		t.Fatal(err)
	}
	ws, _ := s.Windows(context.Background())
	pos := map[uint32]agentapi.DesktopWindow{}
	for _, w := range ws.Windows {
		pos[w.ID] = w
	}
	// Clicking a window gives it the focus: pointer position and button
	// both arrived. Do it in the pixels of a scaled screenshot.
	c, _ := s.Capture(context.Background(), CaptureSpec{})
	_, sh, err := s.Publish(c, 640)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []uint32{a, b, a} {
		w := pos[id]
		// The corner that the other window doesn't cover.
		cx, cy := w.X+10, w.Y+10
		if id == b {
			cx, cy = w.X+w.Width-10, w.Y+w.Height-10
		}
		px, py, ok := sh.FromScreen(cx, cy)
		if !ok {
			t.Fatalf("window %d is off the screen", id)
		}
		rep, err := s.Run(context.Background(), sh.ID, []Action{{Action: "click", X: &px, Y: &py}})
		if err != nil || rep.Done != 1 {
			t.Fatalf("%+v %v", rep, err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for !windowFocused(t, s, id) {
			if time.Now().After(deadline) {
				t.Fatalf("clicking window %d did not focus it", id)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	if n := s.viewer.PressedKeys(); n != 0 {
		t.Fatalf("%d keys held", n)
	}
}

func TestInputIsCheckedBeforeAnythingHappens(t *testing.T) {
	r := newRig(t)
	s := r.mustOpen("o", api.ScreenDesktop)
	vm := r.mustOpen("o", api.ScreenConsole)
	n := func(v int) *int { return &v }
	for name, tc := range map[string]struct {
		s       *Session
		shot    string
		actions []Action
		field   string
	}{
		"none":             {s, "", nil, ""},
		"unknown action":   {s, "", []Action{{Action: "poke"}}, "action"},
		"no coordinates":   {s, "", []Action{{Action: "click"}}, "x"},
		"outside":          {s, "", []Action{{Action: "click", X: n(5000), Y: n(1)}}, "x"},
		"bad button":       {s, "", []Action{{Action: "click", X: n(1), Y: n(1), Button: "fourth"}}, "button"},
		"unknown key":      {s, "", []Action{{Action: "keys", Keys: []string{"hyper-x"}}}, "keys"},
		"bad modifier":     {s, "", []Action{{Action: "click", X: n(1), Y: n(1), Hold: []string{"fn"}}}, "hold"},
		"wheel without":    {s, "", []Action{{Action: "wheel"}}, "amount"},
		"too much wheel":   {s, "", []Action{{Action: "wheel", Amount: 1000}}, "amount"},
		"no text":          {s, "", []Action{{Action: "type"}}, "text"},
		"drag without end": {s, "", []Action{{Action: "drag", X: n(1), Y: n(1)}}, "to_x"},
		"wait too long":    {s, "", []Action{{Action: "wait", Ms: 999999}}, "ms"},
		"unknown shot":     {s, "shot_99", []Action{{Action: "move", X: n(1), Y: n(1)}}, ""},
		"console letter":   {vm, "", []Action{{Action: "type", Text: "café"}}, "text"},
		"second is bad":    {s, "", []Action{{Action: "move", X: n(1), Y: n(1)}, {Action: "click", X: n(-1), Y: n(1)}}, "x"},
	} {
		t.Run(name, func(t *testing.T) {
			before := tc.s.Frame()
			_, err := tc.s.Run(context.Background(), tc.shot, tc.actions)
			if err == nil {
				t.Fatal("accepted")
			}
			var ie *InputError
			if tc.field != "" && (!errors.As(err, &ie) || ie.Field != tc.field) {
				t.Fatalf("want a refusal naming %q: %v", tc.field, err)
			}
			if name == "second is bad" && ie.Index != 1 {
				t.Fatalf("index %d", ie.Index)
			}
			if name == "console letter" && !strings.Contains(err.Error(), "U+00E9") {
				t.Fatalf("the character is not named: %v", err)
			}
			_ = before
		})
	}
}

func TestTypingOnADesktopAndOnAConsole(t *testing.T) {
	r := newRig(t)
	vm := r.mustOpen("o", api.ScreenConsole)
	// ASCII goes as keys on a console.
	if rep, err := vm.Run(context.Background(), "", []Action{{Action: "type", Text: "Hello, World!\n"}, {Action: "keys", Keys: []string{"ctrl-alt-f2", "enter", "super"}}}); err != nil || rep.Done != 2 {
		t.Fatalf("%+v %v", rep, err)
	}
	if n := vm.viewer.PressedKeys(); n != 0 {
		t.Fatalf("%d keys still held", n)
	}
	// Characters outside the layout: refused on a console (above), committed
	// on a desktop whose guest takes text, refused when it doesn't.
	d := r.mustOpen("o", api.ScreenDesktop)
	_, err := d.Run(context.Background(), "", []Action{{Action: "type", Text: "naïve 日本"}})
	if d.viewer.TextInputSupported() {
		if err != nil {
			t.Fatal(err)
		}
	} else if err == nil || !strings.Contains(err.Error(), "U+00EF") {
		t.Fatalf("%v", err)
	}
}

// Keys and buttons come up whatever way a call ends.
func TestEverythingHeldIsReleasedWhenACallEnds(t *testing.T) {
	r := newRig(t)
	s := r.mustOpen("o", api.ScreenDesktop)
	n := func(v int) *int { return &v }
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(150 * time.Millisecond); cancel() }()
	// A slow drag with ctrl held, cancelled in the middle.
	_, err := s.Run(ctx, "", []Action{{Action: "drag", X: n(10), Y: n(10), ToX: n(1200), ToY: n(700), Hold: []string{"ctrl"}}})
	if err == nil {
		t.Fatal("the call was not cancelled")
	}
	if k := s.viewer.PressedKeys(); k != 0 {
		t.Fatalf("%d keys held after a cancelled call", k)
	}
	if s.released.Load() == 0 {
		t.Fatal("ReleaseAll was not called")
	}
	// And on close.
	before := s.released.Load()
	ready := s.viewer.InputReady()
	s.end("test", "")
	if s.released.Load() <= before && ready {
		t.Fatalf("ReleaseAll was not called when the session ended (%q, %q)", s.Reason(), s.Detail())
	}
}

func TestInUseAndTakeOver(t *testing.T) {
	r := newRig(t)
	// A person has it open.
	r.ppl.inUse = true
	_, err := r.open("o", api.ScreenDesktop, false)
	var iu *InUseError
	if !errors.As(err, &iu) || iu.By != "a person" {
		t.Fatalf("%v", err)
	}
	if r.m.Count() != 0 {
		t.Fatalf("a refused open left %d screens", r.m.Count())
	}
	if len(r.ppl.released) != 0 {
		t.Fatal("the person lost the screen without a take over")
	}
	s, err := r.open("o", api.ScreenDesktop, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.ppl.released) != 1 || !strings.Contains(r.ppl.released[0], "took the desktop over") || !strings.Contains(r.ppl.released[0], "test client") {
		t.Fatalf("the person isn't told why: %q", r.ppl.released)
	}
	// Another client, and the same client again, get the same refusal.
	if _, err := r.open("o", api.ScreenDesktop, false); !errors.As(err, &iu) || !iu.Own || iu.Handle != s.ID() {
		t.Fatalf("%v", err)
	}
	if _, err := r.open("p", api.ScreenDesktop, false); !errors.As(err, &iu) || iu.Own {
		t.Fatalf("%v", err)
	}
	// Taking over from a client ends its session, with the reason.
	s2, err := r.open("p", api.ScreenDesktop, true)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Ended() || !strings.Contains(s.Reason(), "took the screen over") {
		t.Fatalf("%q", s.Reason())
	}
	// The one that lost it is told when it next calls.
	if _, err := s.Run(context.Background(), "", []Action{{Action: "wait", Ms: 1}}); !errors.Is(err, ErrEnded) {
		t.Fatalf("%v", err)
	}
	// Holder and Release are how the people's side asks.
	if c, ok := r.m.Holder("shop", "web", api.ScreenDesktop); !ok || c != "test client" {
		t.Fatalf("%q %v", c, ok)
	}
	r.m.Release("shop", "web", api.ScreenDesktop, "a person took over")
	if !s2.Ended() || s2.Reason() != "a person took over" {
		t.Fatalf("%q", s2.Reason())
	}
}

func TestConsoleInUseElsewhereNeedsTakeOver(t *testing.T) {
	r := newRig(t)
	// Somebody else (not this manager) holds the console, as a person in the
	// web UI would through the engine.
	other, err := r.eng.OpenScreen(context.Background(), "shop", "vm", api.ScreenRequest{Kind: api.ScreenConsole})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	var iu *InUseError
	if _, err := r.open("o", api.ScreenConsole, false); !errors.As(err, &iu) {
		t.Fatalf("%v", err)
	}
	if _, err := r.open("o", api.ScreenConsole, true); err != nil {
		t.Fatal(err)
	}
	select {
	case <-other.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the other session was not ended")
	}
}

func TestLimitsOwnersAndLists(t *testing.T) {
	r := newRig(t, func(o *Options) { o.MaxPerOwner = 1 })
	a := r.mustOpen("o", api.ScreenDesktop)
	if _, err := r.open("o", api.ScreenConsole, false); !errors.Is(err, ErrTooMany) {
		t.Fatalf("%v", err)
	}
	if _, err := r.m.Get("p", a.ID()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("somebody else's handle: %v", err)
	}
	if _, err := r.m.Get("o", "scr_0000000000000000"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("%v", err)
	}
	b := r.mustOpen("p", api.ScreenConsole)
	if l := r.m.List("o"); len(l) != 1 || l[0].ID != a.ID() || l[0].Kind != api.ScreenDesktop || l[0].Width != 1280 || l[0].State != api.MCPScreenOpen || l[0].Client != "test client" {
		t.Fatalf("%+v", l)
	}
	if l := r.m.ListAll(); len(l) != 2 {
		t.Fatalf("%+v", l)
	}
	if err := r.m.Close("p", a.ID()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("%v", err)
	}
	if err := r.m.Close("o", a.ID()); err != nil {
		t.Fatal(err)
	}
	if l := r.m.List("o"); len(l) != 1 || l[0].State != api.MCPScreenEnded || l[0].Reason == "" || l[0].KeptUntil == nil {
		t.Fatalf("%+v", l)
	}
	// An ended screen doesn't count against the limit.
	r.mustOpen("o", api.ScreenDesktop)
	if err := r.m.CloseAny(b.ID()); err != nil || !b.Ended() || b.Reason() != "a person closed it" {
		t.Fatalf("%v %q", err, b.Reason())
	}
	if n := r.eng.OpenScreens(); n != 1 {
		t.Fatalf("%d engine screens are open", n)
	}
}

func TestIdleScreensCloseAndEndedOnesAreForgotten(t *testing.T) {
	r := newRig(t, func(o *Options) { o.Idle = 3 * time.Second; o.Keep = 300 * time.Millisecond })
	// (3 s, since opening counts as idle time too and takes longer than a moment on a busy computer with -race)
	s := r.mustOpen("o", api.ScreenDesktop)
	select {
	case <-s.Done():
	case <-time.After(20 * time.Second):
		t.Fatal("an idle screen stayed open")
	}
	if !strings.Contains(s.Reason(), "idle") {
		t.Fatalf("%q", s.Reason())
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(r.m.ListAll()) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("an ended screen was never forgotten")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if n := r.eng.OpenScreens(); n != 0 {
		t.Fatalf("%d engine screens are still open", n)
	}
}

func TestARevokeDuringOpenLeavesNoScreen(t *testing.T) {
	var revoked atomic.Bool
	r := newRig(t, func(o *Options) { o.OwnerValid = func(string) bool { return !revoked.Load() } })
	// The revoke comes while the screen is being opened: the token is gone and
	// CloseOwner has run before the session is complete.
	go func() {
		for r.m.Count() == 0 {
			time.Sleep(time.Millisecond)
		}
		revoked.Store(true)
		r.m.CloseOwner("token:a", "its token was revoked")
	}()
	_, err := r.open("token:a", api.ScreenDesktop, false)
	if err == nil {
		// CloseOwner may have caught it: then it is ended, not alive.
		if r.m.Count() != 0 {
			t.Fatal("a screen outlived its revoked token")
		}
		return
	}
	if r.m.Count() != 0 {
		t.Fatalf("%v, and %d screens are open", err, r.m.Count())
	}
}

func TestAnOwnerWhoseTokenExpiresLosesItsScreens(t *testing.T) {
	var expired atomic.Bool
	r := newRig(t, func(o *Options) {
		o.OwnerValid = func(owner string) bool { return owner != "token:a" || !expired.Load() }
	})
	a := r.mustOpen("token:a", api.ScreenDesktop)
	b := r.mustOpen("token:b", api.ScreenConsole)
	expired.Store(true)
	select {
	case <-a.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("a screen outlived its token")
	}
	if b.Ended() {
		t.Fatal("somebody else's screen ended")
	}
}

func TestAMachineThatStopsEndsItsScreens(t *testing.T) {
	r := newRig(t)
	s := r.mustOpen("o", api.ScreenConsole)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.m.Watch(ctx, r.eng)
	op, err := r.eng.Halt(context.Background(), "shop", api.StoppingRequest{Machines: []api.Name{"vm"}, Parallel: true})
	if err != nil {
		t.Fatal(err)
	}
	_ = op
	select {
	case <-s.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the screen outlived its machine")
	}
}

func TestShutdownEndsEverythingAndLeavesNothing(t *testing.T) {
	r := newRig(t)
	s1 := r.mustOpen("o", api.ScreenDesktop)
	s2 := r.mustOpen("o", api.ScreenConsole)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r.m.Shutdown(ctx)
	if !s1.Ended() || !s2.Ended() || s1.Reason() != "the daemon is stopping" {
		t.Fatalf("%q", s1.Reason())
	}
	deadline := time.Now().Add(5 * time.Second)
	for r.eng.OpenScreens() != 0 || r.eng.ScreenChannels() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("%d screens and %d channels are left", r.eng.OpenScreens(), r.eng.ScreenChannels())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := r.open("o", api.ScreenDesktop, false); err == nil {
		t.Fatal("opened after shutdown")
	}
}

func TestWaitStill(t *testing.T) {
	r := newRig(t)
	s := r.mustOpen("o", api.ScreenDesktop)
	still, frame, since := s.WaitStill(context.Background(), 100*time.Millisecond, 5*time.Second)
	if !still || frame == 0 || since < 100*time.Millisecond {
		t.Fatalf("%v %d %v", still, frame, since)
	}
	// A window appearing is a change. It is drawn some time after the call
	// returns (the screen is a separate connection), and the picture that was
	// still before it says nothing about it: wait for the change first.
	if _, err := r.eng.OpenDesktopWindow("shop", "web", "A", "a", 300, 200, 0xaa0000); err != nil {
		t.Fatal(err)
	}
	if !s.WaitChange(context.Background(), frame, 5*time.Second) {
		t.Fatal("the new window was never drawn")
	}
	still2, frame2, _ := s.WaitStill(context.Background(), 150*time.Millisecond, 5*time.Second)
	if !still2 || frame2 <= frame {
		t.Fatalf("a new window was not seen: %v %d (was %d)", still2, frame2, frame)
	}
	// With a limit shorter than the stillness asked for, it says it isn't.
	if still, _, _ := s.WaitStill(context.Background(), time.Hour, 50*time.Millisecond); still {
		t.Fatal("still for an hour")
	}
}

// What a client did to the screen is drawn a moment later; a picture that was
// still for longer than the settle time before the action must not be reported
// as the result of it. Stillness counts from the action at the earliest.
func TestStillnessIsCountedFromTheLastAction(t *testing.T) {
	r := newRig(t)
	s := r.mustOpen("o", api.ScreenDesktop)
	const settle = 300 * time.Millisecond
	// Long enough still that the old picture alone would satisfy the wait.
	if still, _, since := s.WaitStill(context.Background(), settle, 5*time.Second); !still || since < settle {
		t.Fatalf("%v %v", still, since)
	}
	time.Sleep(settle)
	x, y := 5, 5
	// The click is sent at the full size of the screen (no picture was handed out).
	if _, err := s.Run(context.Background(), "", []Action{{Action: "click", X: &x, Y: &y}}); err != nil {
		t.Fatal(err)
	}
	begin := time.Now()
	still, _, since := s.WaitStill(context.Background(), settle, 5*time.Second)
	if !still {
		t.Fatal("it never settled")
	}
	if took := time.Since(begin); took < settle/2 || since < settle {
		t.Errorf("returned after %v with %v of stillness: the old picture's stillness was counted, not the time since the click", took, since)
	}
}

// A take over is refused while the person is working on the screen, however
// it is asked; an idle person is told and taken from.
func TestTakeOverIsRefusedFromAPersonWhoIsWorking(t *testing.T) {
	r := newRig(t)
	other, err := r.open("p", api.ScreenDesktop, false)
	if err != nil {
		t.Fatal(err)
	}
	r.ppl.inUse, r.ppl.active = true, true
	_, err = r.open("o", api.ScreenDesktop, true)
	var iu *InUseError
	if !errors.As(err, &iu) || !iu.Active || iu.By != "a person" || !strings.Contains(err.Error(), "right now") {
		t.Fatalf("%v", err)
	}
	if len(r.ppl.released) != 0 {
		t.Fatal("the person lost the screen while working on it")
	}
	if other.Ended() || r.m.Count() != 1 {
		t.Errorf("a refused take over ended another client's screen, or left one: %d screens", r.m.Count())
	}
	if len(r.ppl.asked) == 0 || r.ppl.asked[0] != PersonWindow || PersonWindow != time.Minute {
		t.Errorf("the window asked about is %v", r.ppl.asked)
	}
	// Without take over it is the ordinary refusal.
	if _, err := r.open("o", api.ScreenDesktop, false); !errors.As(err, &iu) || iu.Active {
		t.Fatalf("%v", err)
	}
	// The person stopped working: now the take over works.
	r.ppl.active = false
	if _, err := r.open("o", api.ScreenDesktop, true); err != nil {
		t.Fatal(err)
	}
	if len(r.ppl.released) != 1 {
		t.Fatalf("the person isn't told: %q", r.ppl.released)
	}
}

// slowChannels is an engine whose screens link their channels one after the
// other, the later ones late, as a loaded machine does: the first picture can
// arrive before the inputs channel is up.
type slowChannels struct {
	Engine
}

type slowScreen struct {
	engine.Screen
	n atomic.Int32
}

func (s *slowScreen) Channel(ctx context.Context, rw io.ReadWriteCloser) error {
	if n := s.n.Add(1); n > 2 {
		select {
		case <-time.After(time.Duration(n-2) * 400 * time.Millisecond):
		case <-ctx.Done():
		}
	}
	return s.Screen.Channel(ctx, rw)
}

func (e slowChannels) OpenScreen(ctx context.Context, env, machine string, req api.ScreenRequest) (engine.Screen, error) {
	scr, err := e.Engine.OpenScreen(ctx, env, machine, req)
	if err != nil {
		return nil, err
	}
	return &slowScreen{Screen: scr}, nil
}

// An input right after Open must work: Open does not return before the inputs
// channel is linked (within its limit).
func TestAnInputRightAfterOpenWorksEvenWhenTheInputsChannelIsLate(t *testing.T) {
	r := newRig(t, func(o *Options) { o.Engine = slowChannels{o.Engine} })
	s := r.mustOpen("o", api.ScreenDesktop)
	if !s.viewer.InputReady() {
		t.Fatal("Open returned before the inputs channel was linked")
	}
	x, y := 100, 100
	if _, err := s.Run(context.Background(), "", []Action{{Action: "move", X: &x, Y: &y}}); err != nil {
		t.Fatal(err)
	}
}

// A control character in typed text used to go to the guest as committed
// text, which the guest takes for a protocol violation and answers by dropping
// the connection: one NUL in a script's text ended the whole screen.
func TestAControlCharacterInTextIsRefusedAndTheScreenSurvives(t *testing.T) {
	r := newRig(t)
	d := r.mustOpen("o", api.ScreenDesktop)
	for _, text := range []string{"a\x00b", "a\x01b", "a\x1bb", "a\x7fb"} {
		_, err := d.Run(context.Background(), "", []Action{{Action: "type", Text: text}})
		var ie *InputError
		if !errors.As(err, &ie) || ie.Field != "text" || !strings.Contains(err.Error(), "keys") {
			t.Errorf("%q: %v", text, err)
		}
	}
	if d.Ended() {
		t.Fatalf("the screen ended: %s", d.Reason())
	}
	if _, err := d.Run(context.Background(), "", []Action{{Action: "type", Text: "tab\there\nnew line"}}); err != nil {
		t.Fatal(err)
	}
}

// A guest that is slow to shut down: the viewer's connection ends at once and
// the machine still reads as running for longer than a second. The screen's
// end is said to be the machine's, not a lost connection, because a stop was
// asked for (engine.WaitGone).
func TestAScreenOfAMachineThatIsSlowToStopEndsWithTheMachineStopped(t *testing.T) {
	r := newRig(t)
	s := r.mustOpen("o", api.ScreenDesktop)
	r.eng.SetSlowStop(2500 * time.Millisecond)
	op, err := r.eng.Halt(context.Background(), "shop", api.StoppingRequest{Machines: []api.Name{"web"}, Parallel: true})
	if err != nil {
		t.Fatal(err)
	}
	_ = op
	select {
	case <-s.Done():
	case <-time.After(15 * time.Second):
		t.Fatal("the screen outlived its machine")
	}
	if got := s.Reason(); got != "the machine stopped" {
		t.Fatalf("the screen ended with %q", got)
	}
}

// handsOff wraps an engine's screen so that its end can be made to come first: Done closes when the test says
// (the viewer's own connection is still up), as when the engine notices the machine's stop before the viewer does.
type handsOff struct {
	engine.Screen
	done chan struct{}
	once sync.Once
	why  string
}

func (h *handsOff) Done() <-chan struct{} { return h.done }
func (h *handsOff) Reason() string        { return h.why }
func (h *handsOff) end(why string)        { h.once.Do(func() { h.why = why; close(h.done) }) }

type handsOffEngine struct {
	Engine
	mu      sync.Mutex
	screens []*handsOff
}

// The wrapper passes on what the engine says about a machine (engine.MachineReader and engine.LeavingReporter),
// which the session looks for in its engine.
func (e *handsOffEngine) GetMachine(ctx context.Context, env, machine string) (api.Machine, error) {
	return e.Engine.(engine.MachineReader).GetMachine(ctx, env, machine)
}

func (e *handsOffEngine) Leaving(env, machine string) engine.Leaving {
	return e.Engine.(engine.LeavingReporter).Leaving(env, machine)
}

func (e *handsOffEngine) OpenScreen(ctx context.Context, env, machine string, req api.ScreenRequest) (engine.Screen, error) {
	scr, err := e.Engine.OpenScreen(ctx, env, machine, req)
	if err != nil {
		return nil, err
	}
	h := &handsOff{Screen: scr, done: make(chan struct{})}
	e.mu.Lock()
	e.screens = append(e.screens, h)
	e.mu.Unlock()
	return h, nil
}

// The engine's screen ends before the viewer's connection does (the two end together when a machine goes away
// and either may be noticed first) while a stop is under way: the client's session, and the people watching it,
// are told the machine is stopping, not "the screen ended", and a watch is not told it is the client's end. It
// used to depend on which of the two the session looked at first.
func TestTheEngineScreenEndingFirstStillSaysTheMachineIsStopping(t *testing.T) {
	var he *handsOffEngine
	r := newRig(t, func(o *Options) { he = &handsOffEngine{Engine: o.Engine}; o.Engine = he })
	s := r.mustOpen("o", api.ScreenConsole)
	w, _, err := r.m.OpenWatch("shop", "vm", api.ScreenConsole)
	if err != nil {
		t.Fatal(err)
	}
	// A stop that is under way, with the viewer's own connection still up: only the engine's screen ends.
	old := engine.StopWait
	engine.StopWait = 300 * time.Millisecond
	defer func() { engine.StopWait = old }()
	r.eng.SetLeaving("shop", "vm", engine.Stopping)
	he.mu.Lock()
	he.screens[0].end("the console closed")
	he.mu.Unlock()
	select {
	case <-s.Done():
	case <-time.After(15 * time.Second):
		t.Fatal("the screen outlived its machine")
	}
	got := s.Reason()
	if got != "the machine is stopping" {
		t.Fatalf("the client's screen ended with %q", got)
	}
	select {
	case <-w.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the watch outlived the screen")
	}
	if w.EndCode() != 0 || !strings.Contains(w.Reason(), "machine is stopping") {
		t.Fatalf("the watch ended with code %d, %q", w.EndCode(), w.Reason())
	}
}

// openFails is an engine whose screens can't be opened.
type openFails struct{ Engine }

func (openFails) OpenScreen(context.Context, string, string, api.ScreenRequest) (engine.Screen, error) {
	return nil, errors.New("the display did not start")
}

// The person who has the screen is told that a client took it only if the
// client got it: a failed open leaves them be, and the order is that they
// are told once the client's session is registered.
func TestAFailedTakeOverLeavesThePersonTheirScreen(t *testing.T) {
	r := newRig(t, func(o *Options) { o.Engine = openFails{o.Engine} })
	r.ppl.inUse = true
	if _, err := r.open("o", api.ScreenDesktop, true); err == nil {
		t.Fatal("the open failed and was reported as a success")
	}
	if len(r.ppl.began) != 1 || len(r.ppl.released) != 0 {
		t.Fatalf("began %q, released %q", r.ppl.began, r.ppl.released)
	}
	if !r.ppl.inUse {
		t.Fatal("the person lost the screen")
	}
}

func TestATakeOverTellsThePersonOnlyOnceTheClientHoldsTheScreen(t *testing.T) {
	r := newRig(t)
	r.ppl.inUse = true
	held := false
	r.ppl.onFinish = func() { _, held = r.m.Holder("shop", "web", api.ScreenDesktop) }
	if _, err := r.open("o", api.ScreenDesktop, true); err != nil {
		t.Fatal(err)
	}
	if !held {
		t.Fatal("the person was told before the client's screen could be watched")
	}
}
