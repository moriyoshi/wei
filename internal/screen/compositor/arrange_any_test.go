package compositor

import (
	"testing"
	"time"
)

// "Any window" can be moved and resized: these are the kinds that are not a
// plain window of a program that follows every configure.

// A program that asks to be minimized stays where it is (there is no taskbar,
// so a minimized window would be lost): it is listed and can be arranged.
func TestArrangeMinimizedWindow(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	_, _, id := arrangeWindow(t, c, path, true, true, 300, 200)
	c.Do(func() { c.minimize(c.findWindow(id)) })
	res, err := c.Arrange(ArrangeRequest{ID: id, X: ip(60), Y: ip(70), Width: ip(400)})
	if err != nil || res.Pending || res.Window.Rect.Min.X != 60 || res.Window.Rect.Min.Y != 70 || res.Window.Rect.Dx() != 400 {
		t.Fatalf("%+v %v", res, err)
	}
}

// Moving a maximized window restores it first, to the size it had, at the place asked.
func TestArrangeMoveOfAMaximizedWindow(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	_, _, id := arrangeWindow(t, c, path, true, true, 300, 200)
	before := winInfo(t, c, id).Rect
	if res, err := c.Arrange(ArrangeRequest{ID: id, Maximize: true}); err != nil || !res.Window.Maximized {
		t.Fatalf("%+v %v", res, err)
	}
	res, err := c.Arrange(ArrangeRequest{ID: id, X: ip(100), Y: ip(80)})
	if err != nil || res.Pending || res.Window.Maximized || res.Window.Rect.Min.X != 100 || res.Window.Rect.Min.Y != 80 ||
		res.Window.Rect.Dx() != before.Dx() || res.Window.Rect.Dy() != before.Dy() {
		t.Fatalf("%+v %v (it was %v)", res, err, before)
	}
}

// A dialog of another window is a window like any other for this.
func TestArrangeChildDialog(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	cl, parent, pid := arrangeWindow(t, c, path, true, true, 400, 300)
	dlg, err := cl.OpenWindow("Dialog", "t.app", 200, 120, 0x993366)
	if err != nil {
		t.Fatal(err)
	}
	dlg.Follow(nil)
	dlg.SetParent(parent)
	if err := cl.Sync(); err != nil {
		t.Fatal(err)
	}
	ws := c.Windows()
	did := ws[len(ws)-1].ID
	if winInfo(t, c, did).ParentID != pid {
		t.Fatalf("not a dialog of the first: %+v", winInfo(t, c, did))
	}
	res, err := c.Arrange(ArrangeRequest{ID: did, X: ip(10), Y: ip(20), Width: ip(260), Height: ip(180)})
	if err != nil || res.Pending || res.Window.Rect.Min.X != 10 || res.Window.Rect.Min.Y != 20 || res.Window.Rect.Dx() != 260 || res.Window.Rect.Dy() != 180 {
		t.Fatalf("%+v %v", res, err)
	}
	// its parent is not moved with it
	if r := winInfo(t, c, pid).Rect; r.Min.X == 10 && r.Min.Y == 20 {
		t.Fatalf("the parent moved too: %v", r)
	}
}

// A window that the screen's shrinking left outside is listed where it is, and
// moving it brings it back whichever way it is asked for. Windows that were
// left with no part to grab are brought within reach when the screen changes, so
// that nobody has to ask.
func TestArrangeWindowLeftOutsideByAShrinkingScreen(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	_, _, id := arrangeWindow(t, c, path, true, true, 300, 200)
	if _, err := c.Arrange(ArrangeRequest{ID: id, X: ip(480), Y: ip(380)}); err != nil {
		t.Fatal(err)
	}
	c.Resize(400, 250) // the viewer's screen got smaller: the window is mostly out
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if w, h := c.Size(); w == 400 && h == 250 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	r := winInfo(t, c, id).Rect
	if r.Min.X > 400-reach || r.Min.Y > 250-titleH {
		t.Fatalf("the window is out of reach after the screen shrank: %v", r)
	}
	// and a request moves it: back to a place asked for
	res, err := c.Arrange(ArrangeRequest{ID: id, X: ip(20), Y: ip(30)})
	if err != nil || res.Window.Rect.Min.X != 20 || res.Window.Rect.Min.Y != 30 {
		t.Fatalf("%+v %v", res, err)
	}
	// a size alone, for a window that is not within the screen, keeps it within reach too
	if _, err := c.Arrange(ArrangeRequest{ID: id, X: ip(390), Y: ip(240)}); err != nil {
		t.Fatal(err)
	}
	res, err = c.Arrange(ArrangeRequest{ID: id, Restore: true})
	if err != nil || res.Window.Rect.Min.X > 400-reach {
		t.Fatalf("%+v %v", res, err)
	}
}
