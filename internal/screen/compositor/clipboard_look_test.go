package compositor

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/screen/compositor/wltest"
)

const plainMime = "text/plain;charset=utf-8"

// ownerClient opens a window (so that the client has the keyboard) and makes
// the client the owner of the selection.
func ownerClient(t *testing.T, c *Compositor, path string, primary bool, mimes []string, serve wltest.ClipServe) (*wltest.Client, *wltest.ClipSource) {
	t.Helper()
	cl, _, _ := arrangeWindow(t, c, path, false, true, 200, 100)
	src, err := cl.OwnSelection(primary, mimes, serve)
	if err != nil {
		t.Fatal(err)
	}
	return cl, src
}

func quickWait(t *testing.T, d time.Duration) {
	t.Helper()
	old := clipLookWait
	clipLookWait = d
	t.Cleanup(func() { clipLookWait = old })
}

func TestClipboardLookReadsTextAndCutsAtACharacter(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	ownerClient(t, c, path, false, []string{plainMime}, wltest.ServeText("héllo"))
	l := lookOf(t, c, false, 0)
	if l.Found != ClipFoundText || l.Text != "héllo" || l.Size != 6 || l.Cut || l.Unbounded {
		t.Fatalf("%+v", l)
	}
	// 3 bytes keeps "hé", 2 bytes cuts the é in the middle: it is dropped
	if l = lookOf(t, c, false, 3); l.Text != "hé" || !l.Cut || l.Size != 6 {
		t.Fatalf("%+v", l)
	}
	if l = lookOf(t, c, false, 2); l.Text != "h" || !l.Cut || l.Size != 6 {
		t.Fatalf("%+v", l)
	}
}

func TestClipboardLookOfAnEmptySelectionAndOfTheKindsThatAreNotText(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	if l := lookOf(t, c, false, 0); l.Found != ClipFoundEmpty {
		t.Fatalf("%+v", l)
	}
	for mime, want := range map[string]string{
		"image/png": ClipFoundPicture, "text/uri-list": ClipFoundFiles,
		"x-special/gnome-copied-files": ClipFoundFiles, "application/x-thing": ClipFoundOther,
	} {
		cl, src := ownerClient(t, c, path, false, []string{mime}, wltest.ServeText("SECRET CONTENT"))
		if l := lookOf(t, c, false, 0); l.Found != want || l.Text != "" {
			t.Fatalf("%s: %+v", mime, l)
		}
		if src.Asked() != 0 {
			t.Fatalf("%s: the content of what is not text was asked for", mime)
		}
		cl.Close()
	}
}

// A program that marks what it copied as private (a password manager) is not read at all.
func TestClipboardLookDoesNotReadWhatIsMarkedPrivate(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	_, src := ownerClient(t, c, path, false, []string{plainMime, "x-kde-passwordManagerHint"}, wltest.ServeText("hunter2"))
	l := lookOf(t, c, false, 0)
	if l.Found != ClipFoundPrivate || l.Text != "" || src.Asked() != 0 {
		t.Fatalf("%+v, asked %d times", l, src.Asked())
	}
}

// What a hostile owner can do: it ends within the limit of time and of size.
func TestClipboardLookOfAHostileOwner(t *testing.T) {
	quickWait(t, 400*time.Millisecond)
	for name, tc := range map[string]struct {
		serve wltest.ClipServe
		want  string
	}{
		"never answers":      {wltest.ServeNothing(), ClipFoundNoReply},
		"stalls after a bit": {wltest.ServeThenStall("abc"), ClipFoundNoReply},
		"not UTF-8":          {wltest.ServeText("ab\xff\xfecd"), ClipFoundBadText},
		"sends nothing":      {wltest.ServeText(""), ClipFoundEmpty},
	} {
		t.Run(name, func(t *testing.T) {
			c, path, stop := startCompositor(t)
			defer stop()
			ownerClient(t, c, path, false, []string{plainMime}, tc.serve)
			start := time.Now()
			l := lookOf(t, c, false, 0)
			if l.Found != tc.want || l.Text != "" {
				t.Fatalf("%+v", l)
			}
			if time.Since(start) > 3*time.Second {
				t.Fatalf("took %v", time.Since(start))
			}
		})
	}
}

func TestClipboardLookOfAnEndlessOwnerIsMoreThanTheLimit(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	ownerClient(t, c, path, false, []string{plainMime}, wltest.ServeEndless())
	l := lookOf(t, c, false, 100)
	if l.Found != ClipFoundText || !l.Unbounded || l.Size != 0 || len(l.Text) != 100 || !l.Cut || strings.Trim(l.Text, "x") != "" {
		t.Fatalf("found %s unbounded %v size %d len %d cut %v", l.Found, l.Unbounded, l.Size, len(l.Text), l.Cut)
	}
	l = lookOf(t, c, false, 0)
	if !l.Unbounded || len(l.Text) != MaxClipboard {
		t.Fatalf("unbounded %v len %d", l.Unbounded, len(l.Text))
	}
}

func TestClipboardLookOfThePrimarySelection(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	ownerClient(t, c, path, true, []string{plainMime}, wltest.ServeText("selected"))
	if l := lookOf(t, c, true, 0); l.Text != "selected" {
		t.Fatalf("%+v", l)
	}
	if l := lookOf(t, c, false, 0); l.Found != ClipFoundEmpty {
		t.Fatalf("the clipboard is not the primary selection: %+v", l)
	}
}

// What the client sets is what a program pastes, in either selection, also in
// a program that comes later, and it replaces what was there.
func TestClipboardPutCanBePastedAndReplacesAndStays(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	for _, primary := range []bool{false, true} {
		cl, old := ownerClient(t, c, path, primary, []string{plainMime}, wltest.ServeText("the guest's own"))
		view, err := cl.WatchSelection(primary)
		if err != nil {
			t.Fatal(err)
		}
		view.WaitFor(true, 2*time.Second)
		n := view.Changes()
		c.ClipboardPut("from the client ✓", primary)
		if !view.WaitChange(n, 2*time.Second) {
			t.Fatal("no selection offered")
		}
		got, err := view.Paste(plainMime, 1<<20, 2*time.Second)
		if err != nil || got != "from the client ✓" {
			t.Fatalf("primary=%v: %q %v", primary, got, err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for !old.Cancelled() && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if !old.Cancelled() {
			t.Fatal("the program's own text was not replaced")
		}
		// a program that starts later gets it too
		cl2, _, _ := arrangeWindow(t, c, path, false, true, 150, 90)
		view2, err := cl2.WatchSelection(primary)
		if err != nil {
			t.Fatal(err)
		}
		if !view2.WaitFor(true, 2*time.Second) {
			t.Fatal("a later program is offered nothing")
		}
		if got, err := view2.Paste(plainMime, 1<<20, 2*time.Second); err != nil || got != "from the client ✓" {
			t.Fatalf("later program: %q %v", got, err)
		}
		// and the compositor itself reads it back
		if l := lookOf(t, c, primary, 0); l.Text != "from the client ✓" {
			t.Fatalf("%+v", l)
		}
		c.ClipboardDrop(primary)
		if !view2.WaitFor(false, 2*time.Second) {
			t.Fatal("the selection stayed after a clear")
		}
		if l := lookOf(t, c, primary, 0); l.Found != ClipFoundEmpty {
			t.Fatalf("%+v", l)
		}
	}
}

// What a person's computer put on the clipboard is gone when an AI client holds the
// screen, whether the viewer is still there or not, and cannot get back while
// the bar lasts; what a program copied for itself stays.
func TestClipboardGuardRemovesAPersonsText(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	viewer := new(int)
	fetch := func() ([]byte, error) { return []byte("password from my computer"), nil }
	c.ClipboardOffer(viewer, fetch)
	if l := lookOf(t, c, false, 0); l.Text != "password from my computer" {
		t.Fatalf("setup: %+v", l)
	}
	if !guardOf(t, c, true, time.Minute) {
		t.Fatal("a person's text was there and was not reported as removed")
	}
	if l := lookOf(t, c, false, 0); l.Found != ClipFoundEmpty {
		t.Fatalf("still there: %+v", l)
	}
	// a viewer that offers while the bar is on gets nowhere
	c.ClipboardOffer(viewer, fetch)
	if l := lookOf(t, c, false, 0); l.Found != ClipFoundEmpty {
		t.Fatalf("a person's text got on while an AI client held the screen: %+v", l)
	}
	// a program's own copy is not touched by a renewal
	ownerClient(t, c, path, false, []string{plainMime}, wltest.ServeText("a program's own"))
	if guardOf(t, c, true, time.Minute) {
		t.Fatal("a program's own text was reported as a person's")
	}
	if l := lookOf(t, c, false, 0); l.Text != "a program's own" {
		t.Fatalf("%+v", l)
	}
	// the bar ends: a person's text can come again
	guardOf(t, c, false, 0)
	c.ClipboardOffer(viewer, fetch)
	if l := lookOf(t, c, false, 0); l.Text != "password from my computer" {
		t.Fatalf("%+v", l)
	}
}

// The bar is a lease: a daemon that goes away does not leave it on.
func TestClipboardBarRunsOut(t *testing.T) {
	c, _, stop := startCompositor(t)
	defer stop()
	viewer := new(int)
	guardOf(t, c, true, 150*time.Millisecond)
	time.Sleep(250 * time.Millisecond)
	c.ClipboardOffer(viewer, func() ([]byte, error) { return []byte("x"), nil })
	if l := lookOf(t, c, false, 0); l.Text != "x" {
		t.Fatalf("the bar did not run out: %+v", l)
	}
}

// A viewer that left earlier took its offer with it, and the guard has nothing to remove;
// a person's text that is still offered with no viewer behind it (the owner is only a tag)
// is removed.
func TestClipboardGuardAfterTheViewerLeft(t *testing.T) {
	c, _, stop := startCompositor(t)
	defer stop()
	viewer := new(int)
	c.ClipboardOffer(viewer, func() ([]byte, error) { return []byte("x"), nil })
	c.ClipboardRelease(viewer)
	if guardOf(t, c, true, time.Minute) {
		t.Fatal("nothing was left")
	}
	guardOf(t, c, false, 0)
	c.ClipboardOffer(viewer, func() ([]byte, error) { return nil, nil })
	// the viewer's link is gone but nobody released: the guard still removes it
	if !guardOf(t, c, true, time.Minute) {
		t.Fatal("the offer of a viewer that never released was left")
	}
}

// The viewer's request for the guest's clipboard shares the read: an owner that never
// answers used to hold it forever (a pipe that blocks has no deadline).
func TestClipboardGetOfAnOwnerThatNeverAnswersEnds(t *testing.T) {
	quickWait(t, 300*time.Millisecond)
	c, path, stop := startCompositor(t)
	defer stop()
	ownerClient(t, c, path, false, []string{plainMime}, wltest.ServeNothing())
	done := make(chan error, 1)
	go func() { _, err := c.ClipboardGet(false); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("no error for an owner that did not answer")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the read of the clipboard did not end")
	}
}

func lookOf(t *testing.T, c *Compositor, primary bool, max int) ClipLook {
	t.Helper()
	l, err := c.ClipboardLook(primary, max)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func guardOf(t *testing.T, c *Compositor, bar bool, lease time.Duration) bool {
	t.Helper()
	cleared, err := c.ClipboardGuard(bar, lease)
	if err != nil {
		t.Fatal(err)
	}
	return cleared
}

// A call into a compositor whose loop has ended answers at once, and says that
// the desktop has ended: it is not an empty clipboard, a guard that found nothing,
// or an empty list of windows.
func TestACallIntoAStoppedCompositorSaysTheDesktopHasEnded(t *testing.T) {
	c := New(Config{Width: 64, Height: 64}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	if c.Ended() {
		t.Fatal("a running compositor has ended")
	}
	if l, err := c.ClipboardLook(false, 0); err != nil || l.Found != ClipFoundEmpty {
		t.Fatalf("%v %+v", err, l)
	}
	cancel()
	<-done
	if !c.Ended() {
		t.Fatal("a compositor that has returned has not ended")
	}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		if c.Do(func() { t.Error("ran on a stopped loop") }) {
			t.Error("Do says f ran")
		}
		if l, err := c.ClipboardLook(false, 0); !errors.Is(err, ErrEnded) || l.Found != "" {
			t.Errorf("a read: %v %+v (never empty)", err, l)
		}
		if _, err := c.ClipboardGet(false); !errors.Is(err, ErrEnded) {
			t.Errorf("ClipboardGet: %v", err)
		}
		if _, err := c.ClipboardGuard(true, time.Minute); !errors.Is(err, ErrEnded) {
			t.Errorf("guard: %v", err)
		}
		if err := c.ClipboardPut("x", false); !errors.Is(err, ErrEnded) {
			t.Errorf("put: %v", err)
		}
		if err := c.ClipboardDrop(false); !errors.Is(err, ErrEnded) {
			t.Errorf("drop: %v", err)
		}
		if _, err := c.CaptureScreen(nil); !errors.Is(err, ErrEnded) {
			t.Errorf("capture: %v", err)
		}
		if _, err := c.CaptureWindow(1, nil); !errors.Is(err, ErrEnded) {
			t.Errorf("window capture: %v", err)
		}
		if _, err := c.Arrange(ArrangeRequest{ID: 1, Maximize: true}); !errors.Is(err, ErrEnded) {
			t.Errorf("arrange: %v", err)
		}
		if _, err := c.Close(1, time.Second); !errors.Is(err, ErrEnded) {
			t.Errorf("close: %v", err)
		}
	}()
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("a call into a stopped compositor waits for good")
	}
}

// Arrange and Close that are waiting for a program when the desktop ends stop
// with the same answer, and do not ask again for good (Arrange used to loop for
// ever on a loop that had ended).
func TestAnArrangeAndACloseThatWaitEndWhenTheDesktopDoes(t *testing.T) {
	c, path, stop := startCompositor(t)
	// a program that does not follow the sizes it is asked for, and does not close
	_, _, id := arrangeWindow(t, c, path, true, false, 300, 200)
	errs := make(chan error, 2)
	go func() {
		_, err := c.Arrange(ArrangeRequest{ID: id, Width: ip(500), Wait: time.Minute})
		errs <- err
	}()
	go func() {
		_, err := c.Close(id, time.Minute)
		errs <- err
	}()
	time.Sleep(300 * time.Millisecond) // both are waiting now
	stop()
	for i := 0; i < 2; i++ {
		select {
		case err := <-errs:
			if !errors.Is(err, ErrEnded) {
				t.Errorf("a wait that was on when the desktop ended: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("a wait does not end with the desktop")
		}
	}
}
