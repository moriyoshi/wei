package mcpscreen

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/engine/enginetest"
)

// witness stands for the web UI's knowledge of a person's offers.
type witness struct {
	*people
	mu      sync.Mutex
	offered map[string]bool
	cleared int
}

func (w *witness) PersonMayHaveOffered(env, machine string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.offered == nil || w.offered[env+"/"+machine]
}

func (w *witness) ClipboardCleared(env, machine string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.offered = map[string]bool{}
	w.cleared++
}

func (w *witness) offer(env, machine string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.offered == nil {
		w.offered = map[string]bool{}
	}
	w.offered[env+"/"+machine] = true
}

func guardsWait(t *testing.T, f *enginetest.Fake, env, machine string, n int) []enginetest.GuardCall {
	t.Helper()
	var g []enginetest.GuardCall
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if g = f.ClipboardGuards(env, machine); len(g) >= n {
			return g
		}
	}
	t.Fatalf("%d guard calls, want %d: %+v", len(g), n, g)
	return nil
}

// Opening a desktop bars a person's text and clears what is there, the screen
// is not handed out until that is done, and closing it lifts the bar.
func TestOpeningADesktopGuardsTheClipboardAndClosingLiftsIt(t *testing.T) {
	r := newRig(t)
	s := r.mustOpen("alice", api.ScreenDesktop)
	g := r.eng.ClipboardGuards("shop", "web")
	if len(g) != 1 || !g[0].Bar || g[0].Lease != DefaultClipboardLease {
		t.Fatalf("at open: %+v", g)
	}
	if err := r.m.Close("alice", s.ID()); err != nil {
		t.Fatal(err)
	}
	g = guardsWait(t, r.eng, "shop", "web", 2)
	if g[1].Bar {
		t.Fatalf("the bar was not lifted: %+v", g)
	}
	// a take-over of a held screen does not leave the bar off for the new holder
	a := r.mustOpen("alice", api.ScreenDesktop)
	b, err := r.open("bob", api.ScreenDesktop, true)
	if err != nil {
		t.Fatal(err)
	}
	if !a.Ended() {
		t.Fatal("take-over left the first holder")
	}
	time.Sleep(50 * time.Millisecond)
	g = r.eng.ClipboardGuards("shop", "web")
	if last := g[len(g)-1]; !last.Bar {
		t.Fatalf("the bar was lifted while the new holder has the screen: %+v", g)
	}
	_ = b
}

func TestAnOpenFailsWhenAPersonsTextCannotBeCleared(t *testing.T) {
	r := newRig(t)
	r.eng.GuardFails("shop", "web", errors.New("agent said no"))
	if _, err := r.open("alice", api.ScreenDesktop, false); err == nil || !strings.Contains(err.Error(), "not handed out") || !strings.Contains(err.Error(), "agent said no") {
		t.Fatalf("%v", err)
	}
	if n := len(r.m.List("alice")); n != 0 {
		t.Fatalf("%d screens are held after a failed open", n)
	}
	r.eng.GuardFails("shop", "web", nil)
	r.mustOpen("alice", api.ScreenDesktop)
}

func TestAnAgentThatCannotGuardDoesNotStopTheOpen(t *testing.T) {
	r := newRig(t)
	r.eng.NoClipboard("shop", "web", true)
	s := r.mustOpen("alice", api.ScreenDesktop)
	if _, err := s.Clipboard(context.Background(), agentapi.ClipboardRequest{Action: agentapi.ClipRead}); err == nil || !errors.Is(err, ErrClipboardUnsupported) {
		t.Fatalf("%v", err)
	}
}

// The bar is renewed while the screen is held, so that a daemon that goes away
// leaves it on for the lease at most.
func TestTheBarIsRenewedWhileTheScreenIsHeld(t *testing.T) {
	r := newRig(t, func(o *Options) { o.ClipboardLease = 90 * time.Millisecond })
	r.mustOpen("alice", api.ScreenDesktop)
	g := guardsWait(t, r.eng, "shop", "web", 4)
	for _, c := range g[1:] {
		if !c.Bar || c.PersonMayHaveOffered {
			t.Fatalf("a renewal bars and asks for no clearing: %+v", g)
		}
	}
}

// A VM console of a guest with no windows has no clipboard and is not guarded;
// a console that has windows (a Windows machine) is, and its guard is asked to
// clear only when a person's viewer may have offered text.
func TestAConsoleWithoutWindowsHasNoClipboardAndIsNotGuarded(t *testing.T) {
	r := newRig(t)
	s := r.mustOpen("alice", api.ScreenConsole)
	if g := r.eng.ClipboardGuards("shop", "vm"); len(g) != 0 {
		t.Fatalf("%+v", g)
	}
	if _, err := s.Clipboard(context.Background(), agentapi.ClipboardRequest{Action: agentapi.ClipRead}); !errors.Is(err, ErrNoClipboard) {
		t.Fatalf("%v", err)
	}
}

func TestAWindowsConsoleIsAskedToClearOnlyWhenAPersonMayHaveOffered(t *testing.T) {
	var w *witness
	r := newRig(t, func(o *Options) {
		p := &people{}
		w = &witness{people: p}
		o.People = w
	})
	r.eng.SetConsoleWindows(true)
	lifts := 0
	open := func() {
		t.Helper()
		s, err := r.open("alice", api.ScreenConsole, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.m.Close("alice", s.ID()); err != nil {
			t.Fatal(err)
		}
		lifts++
		// the bar is lifted in the background: wait for it
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			n := 0
			for _, c := range r.eng.ClipboardGuards("shop", "vm") {
				if !c.Bar {
					n++
				}
			}
			if n >= lifts {
				return
			}
		}
		t.Fatalf("the bar was not lifted (lift %d): %+v", lifts, r.eng.ClipboardGuards("shop", "vm"))
	}
	open() // nothing is known after a restart: a person may have offered
	open() // cleared since, and nobody offered
	w.offer("shop", "vm")
	open() // a viewer offered something in between
	open()
	var asked []bool
	for _, c := range guardsWait(t, r.eng, "shop", "vm", 8) {
		if c.Bar {
			asked = append(asked, c.PersonMayHaveOffered)
		}
	}
	want := []bool{true, false, true, false}
	if len(asked) != len(want) {
		t.Fatalf("%v", asked)
	}
	for i := range want {
		if asked[i] != want[i] {
			t.Fatalf("asked to clear: %v, want %v", asked, want)
		}
	}
	if w.cleared != 2 {
		t.Fatalf("%d clearings were reported", w.cleared)
	}
}

// What a client reads is remembered, and shows in the screen's info; a set or
// a clear does not.
func TestAReadIsRememberedAndCountsAsUse(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	r := newRig(t, func(o *Options) { o.Now = func() time.Time { return now } })
	s := r.mustOpen("alice", api.ScreenDesktop)
	ctx := context.Background()
	text := "x"
	for _, req := range []agentapi.ClipboardRequest{{Action: agentapi.ClipSet, Text: &text}, {Action: agentapi.ClipClear}} {
		if _, err := s.Clipboard(ctx, req); err != nil {
			t.Fatal(err)
		}
	}
	if s.Info().ClipboardReadAt != nil {
		t.Fatal("a set or a clear is not a read")
	}
	now = now.Add(5 * time.Minute)
	if _, err := s.Clipboard(ctx, agentapi.ClipboardRequest{Action: agentapi.ClipRead}); err != nil {
		t.Fatal(err)
	}
	if got := s.Info().ClipboardReadAt; got == nil || !got.Equal(now) {
		t.Fatalf("%v, want %v", got, now)
	}
	// the guard action is not for clients
	if _, err := s.Clipboard(ctx, agentapi.ClipboardRequest{Action: agentapi.ClipGuard}); err == nil {
		t.Fatal("a client lifted the guard")
	}
	// a bad request is refused before the machine is asked
	if _, err := s.Clipboard(ctx, agentapi.ClipboardRequest{Action: agentapi.ClipSet}); err == nil {
		t.Fatal("a set without text")
	}
}

// A daemon that stops lifts the bar before it returns, so that a person's
// sharing is not kept off for the rest of the lease.
func TestShutdownLiftsTheBar(t *testing.T) {
	r := newRig(t)
	r.mustOpen("alice", api.ScreenDesktop)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r.m.Shutdown(ctx)
	g := r.eng.ClipboardGuards("shop", "web")
	if len(g) < 2 || g[len(g)-1].Bar {
		t.Fatalf("%+v", g)
	}
}

// A guard that fails fails the open, and it comes before the people are told:
// the person who has the screen is left it, and may share their clipboard again.
func TestAFailedGuardLeavesThePersonTheirScreen(t *testing.T) {
	r := newRig(t)
	r.ppl.inUse = true
	r.eng.GuardFails("shop", "web", errors.New("agent said no"))
	if _, err := r.open("o", api.ScreenDesktop, true); err == nil || !strings.Contains(err.Error(), "agent said no") {
		t.Fatalf("%v", err)
	}
	if len(r.ppl.began) != 1 || len(r.ppl.released) != 0 || !r.ppl.inUse {
		t.Fatalf("began %q, released %q, person has it: %v", r.ppl.began, r.ppl.released, r.ppl.inUse)
	}
	// the bar the failed guard may have set is lifted again
	g := guardsWait(t, r.eng, "shop", "web", 2)
	if !g[0].Bar || g[len(g)-1].Bar {
		t.Fatalf("%+v", g)
	}
}

// The guard comes before the person's session ends: when they are told, the
// text is already gone and the bar is on.
func TestThePersonIsToldOnlyAfterTheirTextIsGone(t *testing.T) {
	r := newRig(t)
	r.ppl.inUse = true
	var guards int
	r.ppl.onFinish = func() { guards = len(r.eng.ClipboardGuards("shop", "web")) }
	if _, err := r.open("o", api.ScreenDesktop, true); err != nil {
		t.Fatal(err)
	}
	if guards != 1 {
		t.Fatalf("%d guard calls when the person was told, want 1", guards)
	}
}

// A watch is a reader of the client's screen and nothing else: it does not
// guard, bar or clear anything, and is no use of the clipboard.
func TestAWatchDoesNotTouchTheClipboard(t *testing.T) {
	r := newRig(t)
	s := r.mustOpen("o", api.ScreenDesktop)
	before := len(r.eng.ClipboardGuards("shop", "web"))
	w, _, err := r.m.OpenWatch("shop", "web", api.ScreenDesktop)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	time.Sleep(100 * time.Millisecond)
	if n := len(r.eng.ClipboardGuards("shop", "web")); n != before {
		t.Fatalf("a watch made %d guard calls", n-before)
	}
	if s.Info().ClipboardReadAt != nil {
		t.Fatal("a watch counts as a read")
	}
}
