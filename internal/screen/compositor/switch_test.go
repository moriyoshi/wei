package compositor

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/screen/compositor/wltest"
)

// An application: a client with a keyboard and a window.
type swApp struct {
	cl  *wltest.Client
	win *wltest.Window
	id  uint32
}

func newSwApp(t *testing.T, c *Compositor, path, title string) *swApp {
	t.Helper()
	cl, err := wltest.Dial(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cl.Close)
	if err := cl.Keyboard(); err != nil {
		t.Fatal(err)
	}
	win, err := cl.OpenWindow(title, title+".app", 300, 200, 0x336699)
	if err != nil {
		t.Fatal(err)
	}
	ws := c.Windows()
	return &swApp{cl: cl, win: win, id: ws[len(ws)-1].ID}
}

// dialog opens a window of the same client that is a dialog of a.
func (a *swApp) dialog(t *testing.T, c *Compositor, title string) uint32 {
	t.Helper()
	d, err := a.cl.OpenWindow(title, "d.app", 200, 100, 0x993366)
	if err != nil {
		t.Fatal(err)
	}
	d.SetParent(a.win)
	a.cl.NameWindow(d, title)
	if err := a.cl.Sync(); err != nil {
		t.Fatal(err)
	}
	ws := c.Windows()
	return ws[len(ws)-1].ID
}

func ids(ws []WindowInfo) []uint32 {
	var out []uint32
	for _, w := range ws {
		out = append(out, w.ID)
	}
	return out
}

func waitFocus(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("%s did not happen", what)
}

func TestSwitchRaisesAndGivesTheKeyboard(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	a := newSwApp(t, c, path, "a")
	b := newSwApp(t, c, path, "b")
	if !(winInfo(t, c, b.id).Active) {
		t.Fatal("the newest window should have the keyboard")
	}
	before := winInfo(t, c, a.id).LastUse
	res, err := c.Switch(a.id)
	if err != nil {
		t.Fatal(err)
	}
	if res.Window.ID != a.id || res.Focus.ID != a.id || !res.Focus.Active || !reflect.DeepEqual(res.Raised, []uint32{a.id}) {
		t.Fatalf("%+v", res)
	}
	ws := c.Windows()
	if ws[len(ws)-1].ID != a.id {
		t.Fatalf("not on top: %v", ids(ws))
	}
	if winInfo(t, c, b.id).Active {
		t.Fatal("b still active")
	}
	waitFocus(t, "a has the keyboard", func() bool { return a.cl.HasKeyboard() && !b.cl.HasKeyboard() })
	if after := winInfo(t, c, a.id).LastUse; after <= before || after <= winInfo(t, c, b.id).LastUse {
		t.Fatalf("last use of a: %d then %d, b %d", before, after, winInfo(t, c, b.id).LastUse)
	}
	// keys follow the keyboard
	c.Key(30, true)
	c.Key(30, false)
	waitFocus(t, "keys at a", func() bool { return len(a.cl.Order()) == 2 })
	if len(b.cl.Order()) != 0 {
		t.Fatalf("b got %v", b.cl.Order())
	}
	// a window that is not there
	if _, err := c.Switch(999); !errors.Is(err, ErrNoWindow) {
		t.Fatalf("%v", err)
	}
}

// A modal dialog of the window gets the keyboard instead of it; a child that
// does not block its window never does. Both are raised with the window and
// listed.
func TestSwitchModalDialogAndOtherChildren(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	a := newSwApp(t, c, path, "a")
	find := a.dialog(t, c, "find bar") // a child that does not block
	ask := a.dialog(t, c, "Save changes?")
	askWin := func() *wltest.Window { // the client's windows, in the order they were opened
		return a.cl.WindowByTitle("Save changes?")
	}()
	if err := askWin.SetModal(true); err != nil {
		t.Fatal(err)
	}
	b := newSwApp(t, c, path, "b")
	if _, err := c.Switch(b.id); err != nil {
		t.Fatal(err)
	}
	res, err := c.Switch(a.id)
	if err != nil {
		t.Fatal(err)
	}
	if res.Window.ID != a.id || res.Focus.ID != ask || !res.Focus.Modal || !reflect.DeepEqual(res.Raised, []uint32{a.id, find, ask}) {
		t.Fatalf("%+v", res)
	}
	if got := ids(res.Children); !reflect.DeepEqual(got, []uint32{find, ask}) {
		t.Fatalf("children %v", got)
	}
	ws := c.Windows()
	if got := ids(ws[len(ws)-3:]); !reflect.DeepEqual(got, []uint32{a.id, find, ask}) {
		t.Fatalf("order %v", ids(ws))
	}
	if !winInfo(t, c, ask).Active || winInfo(t, c, a.id).Active {
		t.Fatal("the modal dialog should have the keyboard, not its window")
	}
	if winInfo(t, c, a.id).LastUse <= winInfo(t, c, ask).LastUse {
		t.Fatal("the window asked for is the one used last")
	}
	// the dialog says it is not modal any more: the window itself gets it
	if err := askWin.SetModal(false); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Switch(b.id); err != nil {
		t.Fatal(err)
	}
	res, err = c.Switch(a.id)
	if err != nil || res.Focus.ID != a.id || len(res.Children) != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	waitFocus(t, "the window has the keyboard", func() bool { return winInfo(t, c, a.id).Active })
	// asking for the child exactly: it gets the keyboard, under its window's order
	if _, err := c.Switch(b.id); err != nil {
		t.Fatal(err)
	}
	res, err = c.Switch(find)
	if err != nil || res.Focus.ID != find || res.Window.ID != find {
		t.Fatalf("%+v %v", res, err)
	}
	ws = c.Windows()
	if got := ids(ws[len(ws)-3:]); got[0] != a.id || got[1] != find && got[2] != find {
		t.Fatalf("the child %d is not above its window %d: %v", find, a.id, ids(ws))
	}
	// a window without children has none listed
	if res, err = c.Switch(b.id); err != nil || len(res.Children) != 0 || res.Focus.ID != b.id {
		t.Fatalf("%+v %v", res, err)
	}
	// modal at once, unset at the end: the toplevel that is destroyed first leaves nothing behind
	if err := askWin.Destroy(); err != nil {
		t.Fatal(err)
	}
}

// An open menu holds the keyboard; a switch closes it, and the keyboard moves.
func TestSwitchClosesMenus(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	a := newSwApp(t, c, path, "a")
	b := newSwApp(t, c, path, "b")
	if _, err := c.Switch(a.id); err != nil {
		t.Fatal(err)
	}
	menu, err := a.win.OpenPopupGrab(10, 10, 80, 60, 0xcccccc)
	if err != nil {
		t.Fatal(err)
	}
	waitFocus(t, "the menu has the keyboard", func() bool {
		var n int
		c.Do(func() { n = len(c.seat.popupGrabs) })
		return n == 1
	})
	res, err := c.Switch(b.id)
	if err != nil {
		t.Fatal(err)
	}
	if res.Popups != 1 || res.Focus.ID != b.id {
		t.Fatalf("%+v", res)
	}
	waitFocus(t, "popup_done", menu.PopupDone)
	waitFocus(t, "b has the keyboard", func() bool { return b.cl.HasKeyboard() && !a.cl.HasKeyboard() })
	c.Key(30, true)
	c.Key(30, false)
	waitFocus(t, "keys at b", func() bool { return len(b.cl.Order()) == 2 })
	if len(a.cl.Order()) != 0 {
		t.Fatalf("a got %v", a.cl.Order())
	}
}

// A person who is dragging wins.
func TestSwitchPersonDragging(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	a := newSwApp(t, c, path, "a")
	b := newSwApp(t, c, path, "b")
	c.Do(func() { c.seat.startMove(c.findWindow(b.id)) })
	if _, err := c.Switch(a.id); !errors.Is(err, ErrUserBusy) {
		t.Fatalf("%v", err)
	}
	if !winInfo(t, c, b.id).Active {
		t.Fatal("the focus moved")
	}
	c.Do(func() { c.seat.grab = grabState{} })
	if _, err := c.Switch(a.id); err != nil {
		t.Fatal(err)
	}
}

// A fullscreen window stays fullscreen; the window raised is above it.
func TestSwitchAboveFullscreen(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	a := newSwApp(t, c, path, "a")
	b := newSwApp(t, c, path, "b")
	c.Do(func() { c.findWindow(b.id).applyFullscreen(true) })
	if _, err := c.Switch(a.id); err != nil {
		t.Fatal(err)
	}
	ws := c.Windows()
	if ws[len(ws)-1].ID != a.id || !winInfo(t, c, b.id).Fullscreen {
		t.Fatalf("%v", ids(ws))
	}
	// and back: the fullscreen window covers the desktop again
	if _, err := c.Switch(b.id); err != nil {
		t.Fatal(err)
	}
	ws = c.Windows()
	if ws[len(ws)-1].ID != b.id || !winInfo(t, c, b.id).Active {
		t.Fatalf("%v", ids(ws))
	}
}

// Clicks count as uses, so that the order of use is the people's too.
func TestLastUseFollowsClicks(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	a := newSwApp(t, c, path, "a")
	b := newSwApp(t, c, path, "b")
	if winInfo(t, c, a.id).LastUse >= winInfo(t, c, b.id).LastUse {
		t.Fatal("the window that was opened later was used later")
	}
	// move the windows apart, then click on a
	x, y := 20, 20
	for _, id := range []uint32{a.id, b.id} {
		if _, err := c.Arrange(ArrangeRequest{ID: id, X: &x, Y: &y}); err != nil {
			t.Fatal(err)
		}
		x += 350
	}
	ra := winInfo(t, c, a.id).Rect
	c.PointerMotion(ra.Min.X+100, ra.Min.Y+100)
	c.PointerButton(0x110, true)
	c.PointerButton(0x110, false)
	waitFocus(t, "a used last", func() bool { return winInfo(t, c, a.id).LastUse > winInfo(t, c, b.id).LastUse })
}

// A commit that came before the switch is delivered to the window that had the
// keyboard; what is composed and not committed does not follow, and what comes
// after goes to the new window.
func TestSwitchTakesItsTurnWithText(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	type app struct {
		*swApp
		ti *wltest.TextInput
	}
	mk := func(title string) app {
		a := newSwApp(t, c, path, title)
		ti, err := a.cl.OpenTextInput()
		if err != nil {
			t.Fatal(err)
		}
		ti.Latency, ti.ReEnable = 25*time.Millisecond, true
		if err := ti.Enable(); err != nil {
			t.Fatal(err)
		}
		return app{a, ti}
	}
	a, b := mk("a"), mk("b")
	if _, err := c.Switch(a.id); err != nil {
		t.Fatal(err)
	}
	waitFocus(t, "text input at a", c.IMEActive)
	for i := 0; i < 5; i++ {
		c.IMEPreedit("に", 0, 3)
		c.IMECommit("日")
	}
	c.IMEPreedit("ほ", 0, 3) // composed, not committed
	res, err := c.Switch(b.id)
	if err != nil {
		t.Fatal(err)
	}
	if res.Focus.ID != b.id {
		t.Fatalf("%+v", res)
	}
	waitFocus(t, "five commits at a", func() bool { s, _ := a.ti.Text(); return s == "日日日日日" })
	if s, p := b.ti.Text(); s != "" || p != "" {
		t.Fatalf("b got %q %q", s, p)
	}
	waitFocus(t, "b has the text input", func() bool { return c.IMEActive() && b.cl.HasKeyboard() })
	c.IMECommit("本")
	waitFocus(t, "the commit at b", func() bool { s, _ := b.ti.Text(); return s == "本" })
	if s, _ := a.ti.Text(); s != "日日日日日" {
		t.Fatalf("a got %q", s)
	}
}

// Closing: the window goes, or a dialog comes, or nothing happens. Nothing is
// killed.
func TestCloseOutcomes(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()

	t.Run("closed", func(t *testing.T) {
		a := newSwApp(t, c, path, "a")
		go func() { // a program that closes its window when asked
			for a.win.CloseRequests() == 0 {
				time.Sleep(2 * time.Millisecond)
			}
			a.win.Destroy()
		}()
		res, err := c.Close(a.id, 2*time.Second)
		if err != nil || !res.Closed || len(res.Dialogs) != 0 {
			t.Fatalf("%+v %v", res, err)
		}
	})
	t.Run("dialog", func(t *testing.T) {
		a := newSwApp(t, c, path, "a")
		go func() { // "Save changes?"
			for a.win.CloseRequests() == 0 {
				time.Sleep(2 * time.Millisecond)
			}
			d, err := a.cl.OpenWindow("Save changes?", "a.app", 200, 100, 0x993366)
			if err == nil {
				d.SetParent(a.win)
				d.SetModal(true)
			}
		}()
		res, err := c.Close(a.id, 2*time.Second)
		if err != nil || res.Closed || len(res.Dialogs) != 1 || res.Dialogs[0].Title != "Save changes?" || res.Window.ID != a.id {
			t.Fatalf("%+v %v", res, err)
		}
		sw, err := c.Switch(a.id)
		if err != nil {
			t.Fatal(err)
		}
		if f := winInfo(t, c, res.Dialogs[0].ID); !f.Active || f.ParentID != a.id || sw.Focus.ID != f.ID || !f.Modal {
			t.Fatalf("the modal dialog should have the keyboard and be a dialog of the window: %+v %+v", f, sw)
		}
	})
	t.Run("nothing", func(t *testing.T) {
		a := newSwApp(t, c, path, "a")
		t0 := time.Now()
		res, err := c.Close(a.id, 300*time.Millisecond)
		if err != nil || res.Closed || len(res.Dialogs) != 0 || res.Window.ID != a.id {
			t.Fatalf("%+v %v", res, err)
		}
		if d := time.Since(t0); d < 250*time.Millisecond {
			t.Fatalf("returned after %v", d)
		}
		if a.win.CloseRequests() != 1 {
			t.Fatalf("%d close requests", a.win.CloseRequests())
		}
		if _, err := c.Close(12345, time.Second); !errors.Is(err, ErrNoWindow) {
			t.Fatalf("%v", err)
		}
	})
}

// The token that a program passes names its window, also before it is shown.
func TestActivationTokenNamesTheWindow(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	a := newSwApp(t, c, path, "a")
	tok := c.NewActivationToken()
	if len(tok) < 16 || len(c.TokenWindows(tok)) != 0 {
		t.Fatal(tok)
	}
	b := newSwApp(t, c, path, "b")
	if err := b.win.Activate(tok); err != nil {
		t.Fatal(err)
	}
	if got := c.TokenWindows(tok); !reflect.DeepEqual(got, []uint32{b.id}) {
		t.Fatalf("%v", got)
	}
	// the same window twice is listed once; a token nobody made names nothing
	if err := b.win.Activate(tok); err != nil {
		t.Fatal(err)
	}
	if err := a.win.Activate("unknown"); err != nil {
		t.Fatal(err)
	}
	if got := c.TokenWindows(tok); len(got) != 1 || len(c.TokenWindows("unknown")) != 0 {
		t.Fatalf("%v", got)
	}
	// activating raises, and counts as a use
	if err := a.win.Activate(tok); err != nil {
		t.Fatal(err)
	}
	if got := c.TokenWindows(tok); !reflect.DeepEqual(got, []uint32{b.id, a.id}) {
		t.Fatalf("%v", got)
	}
	// old tokens go: the table is bounded
	for i := 0; i < 300; i++ {
		c.NewActivationToken()
	}
	if len(c.TokenWindows(tok)) != 0 {
		t.Fatal("the table grows without bound")
	}
	var n int
	c.Do(func() { n = len(c.tokens) })
	if n > maxTokens {
		t.Fatalf("%d tokens", n)
	}
}
