package guest

import (
	"errors"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// A Windows desktop with geometry: monitors with a scale, windows with the
// invisible borders the system adds around the visible frame (8 pixels at
// 100 percent on the sides and the bottom, scaled with the monitor), programs
// that don't answer, that have a minimum size, that belong to an administrator.

type monitor struct {
	box
	scale int // percent
}

type fwin struct {
	outer, normal                               box
	minimized, maximized, fixed, elevated, hung bool
	dragging                                    bool
	minW, minH                                  int
	placed                                      []box
	shows                                       []showCmd
}

type arrangeWorld struct {
	f    *fakeSys
	mons []monitor
	wins map[uint64]*fwin
}

func (a *arrangeWorld) borders(w *fwin) (l, t, r, b int) {
	sc := a.mons[0].scale
	for _, m := range a.mons {
		if w.outer.X >= m.X && w.outer.X < m.X+m.W {
			sc = m.scale
		}
	}
	px := 8 * sc / 100
	return px, 0, px, px
}

func (a *arrangeWorld) frame(w *fwin) box {
	if w.minimized {
		return w.normal
	}
	if w.maximized {
		return a.mons[0].box
	}
	l, t, r, b := a.borders(w)
	return box{w.outer.X + l, w.outer.Y + t, w.outer.W - l - r, w.outer.H - t - b}
}

// sync writes what the system would list into the fake's windows.
func (a *arrangeWorld) sync(h uint64) {
	w := a.wins[h]
	fr := a.frame(w)
	for i := range a.f.wins {
		if a.f.wins[i].HWND == h {
			a.f.wins[i].X, a.f.wins[i].Y, a.f.wins[i].W, a.f.wins[i].H = fr.X, fr.Y, fr.W, fr.H
			a.f.wins[i].Minimized, a.f.wins[i].Maximized = w.minimized, w.maximized
		}
	}
}

func (f *fakeSys) VirtualScreen() (int, int, int, int) {
	if f.arr == nil {
		return 0, 0, 1920, 1080
	}
	x0, y0, x1, y1 := 1<<30, 1<<30, -1<<30, -1<<30
	for _, m := range f.arr.mons {
		x0, y0 = min(x0, m.X), min(y0, m.Y)
		x1, y1 = max(x1, m.X+m.W), max(y1, m.Y+m.H)
	}
	return x0, y0, x1 - x0, y1 - y0
}

func (f *fakeSys) Geometry(h uint64) (geom, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w := f.arr.wins[h]
	if w == nil {
		return geom{}, errNoWindow
	}
	g := geom{Frame: f.arr.frame(w), Outer: w.outer, Minimized: w.minimized, Maximized: w.maximized,
		Fixed: w.fixed, Elevated: w.elevated, Hung: w.hung, Dragging: w.dragging}
	if w.minimized {
		g.Outer = g.Frame
	}
	return g, nil
}

func (f *fakeSys) Place(h uint64, outer box) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	w := f.arr.wins[h]
	if w == nil {
		return errNoWindow
	}
	if w.elevated {
		return errAccessDenied
	}
	w.placed = append(w.placed, outer)
	if w.hung {
		return nil // queued, never taken
	}
	w.outer = outer
	// A program's own minimum, on the frame.
	if fr := f.arr.frame(w); fr.W < w.minW || fr.H < w.minH {
		w.outer.W += max(0, w.minW-fr.W)
		w.outer.H += max(0, w.minH-fr.H)
	}
	f.arr.sync(h)
	return nil
}

func (f *fakeSys) Responds(h uint64, _ time.Duration) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	w := f.arr.wins[h]
	return w != nil && !w.hung
}

func (f *fakeSys) ShowWindow(h uint64, c showCmd) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	w := f.arr.wins[h]
	if w == nil {
		return errNoWindow
	}
	w.shows = append(w.shows, c)
	if w.hung {
		return nil
	}
	switch c {
	case showMaximize:
		w.normal, w.minimized, w.maximized = w.outer, false, true
	case showRestore:
		if w.minimized || w.maximized {
			w.minimized, w.maximized = false, false
		}
	}
	f.arr.sync(h)
	return nil
}

// arrangeDesk is a desktop of one 1920x1080 monitor at 100 percent with one
// window, 800x600 at 100,100.
func arrangeDesk(t *testing.T, scale int) (*deskModel, *fakeSys, *fwin, uint32) {
	t.Helper()
	w0, p0, s0 := arrangeWait, arrangePoll, arrangeSettle
	pa0 := arrangeProbeAfter
	arrangeWait, arrangePoll, arrangeSettle, arrangeProbeAfter = 400*time.Millisecond, time.Millisecond, 30*time.Millisecond, 60*time.Millisecond
	t.Cleanup(func() { arrangeWait, arrangePoll, arrangeSettle, arrangeProbeAfter = w0, p0, s0, pa0 })
	f := &fakeSys{}
	f.arr = &arrangeWorld{f: f, mons: []monitor{{box{0, 0, 1920, 1080}, scale}}, wins: map[uint64]*fwin{}}
	f.set(win(7, "Editor", 20, `C:\x\edit.exe`))
	fw := &fwin{}
	f.arr.wins[7] = fw
	// The visible frame 100,100 800x600.
	l, tp, r, b := 8*scale/100, 0, 8*scale/100, 8*scale/100
	fw.outer = box{100 - l, 100 - tp, 800 + l + r, 600 + tp + b}
	f.arr.sync(7)
	m := newDeskModel(f)
	s, err := m.look()
	if err != nil {
		t.Fatal(err)
	}
	var id uint32
	for i, h := range s.hwnd {
		if h == 7 {
			id = i
		}
	}
	return m, f, fw, id
}

func ip(n int) *int { return &n }

func arrCode(err error) string {
	var c errCoded
	if errors.As(err, &c) {
		return c.code
	}
	return ""
}

func TestArrangeMovesAndResizesTheFrame(t *testing.T) {
	m, _, fw, id := arrangeDesk(t, 100)
	got, err := m.arrange(api.WindowArrange{ID: id, Width: ip(500), Height: ip(300), X: ip(40), Y: ip(50)})
	if err != nil {
		t.Fatal(err)
	}
	if got.X != 40 || got.Y != 50 || got.Width != 500 || got.Height != 300 || got.Pending {
		t.Fatalf("%+v", got)
	}
	// The rectangle the system was asked for is the frame plus its borders.
	if len(fw.placed) != 1 || fw.placed[0] != (box{32, 50, 516, 308}) {
		t.Fatalf("placed %+v", fw.placed)
	}
	// What is left out stays.
	got, err = m.arrange(api.WindowArrange{ID: id, X: ip(60)})
	if err != nil || got.X != 60 || got.Y != 50 || got.Width != 500 || got.Height != 300 {
		t.Fatalf("%+v %v", got, err)
	}
}

// At 150 percent the borders are 12 pixels, not 8: asked and listed frames are
// still the visible one, in both directions.
func TestArrangeAtOneHundredFiftyPercentScale(t *testing.T) {
	m, f, fw, id := arrangeDesk(t, 150)
	// Listed: the frame, not the rectangle of 824 by 612.
	s, _ := m.look()
	if w := s.byID(id); w.X != 100 || w.Y != 100 || w.Width != 800 || w.Height != 600 {
		t.Fatalf("listed %+v", w)
	}
	got, err := m.arrange(api.WindowArrange{ID: id, Width: ip(1000), Height: ip(700), X: ip(200), Y: ip(20)})
	if err != nil {
		t.Fatal(err)
	}
	if got.X != 200 || got.Y != 20 || got.Width != 1000 || got.Height != 700 {
		t.Fatalf("%+v", got)
	}
	if want := (box{188, 20, 1024, 712}); fw.placed[0] != want {
		t.Fatalf("asked the system for %+v, want %+v", fw.placed[0], want)
	}
	_ = f
}

// A window moved to a monitor of another scale has other borders afterwards:
// the rectangle is worked out again once, and the frame is what was asked.
func TestArrangeAcrossMonitorsOfOtherScales(t *testing.T) {
	m, f, fw, id := arrangeDesk(t, 150)
	f.arr.mons = append(f.arr.mons, monitor{box{1920, 0, 1920, 1080}, 100})
	got, err := m.arrange(api.WindowArrange{ID: id, X: ip(2100), Y: ip(100)})
	if err != nil {
		t.Fatal(err)
	}
	if got.X != 2100 || got.Y != 100 || got.Width != 800 || got.Height != 600 || got.Pending {
		t.Fatalf("%+v (placed %+v)", got, fw.placed)
	}
	if len(fw.placed) != 2 {
		t.Fatalf("placed %+v: want the first try and one correction", fw.placed)
	}
}

func TestArrangeFixedSizeWindowMovesButDoesNotResize(t *testing.T) {
	m, _, fw, id := arrangeDesk(t, 100)
	fw.fixed = true
	for _, req := range []api.WindowArrange{
		{ID: id, Width: ip(300)}, {ID: id, Height: ip(300)}, {ID: id, Maximize: true},
	} {
		if _, err := m.arrange(req); arrCode(err) != api.CodeFixedSize {
			t.Errorf("%+v: %v", req, err)
		}
	}
	if len(fw.placed) != 0 || len(fw.shows) != 0 {
		t.Fatalf("the system was asked: %+v %+v", fw.placed, fw.shows)
	}
	got, err := m.arrange(api.WindowArrange{ID: id, X: ip(300), Y: ip(200)})
	if err != nil || got.X != 300 || got.Y != 200 || got.Width != 800 {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestArrangeElevatedWindowIsRefusedWithoutTrying(t *testing.T) {
	m, _, fw, id := arrangeDesk(t, 100)
	fw.elevated = true
	for _, req := range []api.WindowArrange{{ID: id, X: ip(1)}, {ID: id, Maximize: true}, {ID: id, Restore: true}} {
		if _, err := m.arrange(req); arrCode(err) != api.CodeElevatedWindow {
			t.Errorf("%+v: %v", req, err)
		}
	}
	if len(fw.placed) != 0 || len(fw.shows) != 0 {
		t.Fatalf("the system was asked: %+v %+v", fw.placed, fw.shows)
	}
}

// What was not known to be elevated beforehand (the process could be read) but
// the system refuses all the same is told the same.
func TestArrangeAccessDeniedByTheSystemIsElevated(t *testing.T) {
	m, f, _, id := arrangeDesk(t, 100)
	g := &accessDenies{fakeSys: f}
	m.sys = g
	if _, err := m.arrange(api.WindowArrange{ID: id, X: ip(1)}); arrCode(err) != api.CodeElevatedWindow {
		t.Fatalf("%v", err)
	}
}

type accessDenies struct{ *fakeSys }

func (accessDenies) Place(uint64, box) error { return errAccessDenied }

func TestArrangeWindowThatDoesNotAnswerIsPendingAndDoesNotHoldTheCall(t *testing.T) {
	m, _, fw, id := arrangeDesk(t, 100)
	fw.hung = true
	start := time.Now()
	got, err := m.arrange(api.WindowArrange{ID: id, Width: ip(300), X: ip(5)})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Pending || got.Width != 800 || got.X != 100 {
		t.Fatalf("%+v", got)
	}
	if d := time.Since(start); d > 2*arrangeWait {
		t.Fatalf("took %v", d)
	}
}

func TestArrangeMinimizedAndMaximizedWindowsAreRestoredFirst(t *testing.T) {
	for _, state := range []string{"minimized", "maximized"} {
		t.Run(state, func(t *testing.T) {
			m, _, fw, id := arrangeDesk(t, 100)
			fw.normal = fw.outer
			if state == "minimized" {
				fw.minimized = true
			} else {
				fw.maximized = true
			}
			m.sys.(*fakeSys).arr.sync(7)
			got, err := m.arrange(api.WindowArrange{ID: id, X: ip(300), Y: ip(40)})
			if err != nil {
				t.Fatal(err)
			}
			if len(fw.shows) != 1 || fw.shows[0] != showRestore {
				t.Fatalf("shows %v", fw.shows)
			}
			if got.X != 300 || got.Y != 40 || got.Maximized || fw.minimized {
				t.Fatalf("%+v", got)
			}
		})
	}
}

func TestArrangeMaximizeAndRestore(t *testing.T) {
	m, _, fw, id := arrangeDesk(t, 100)
	got, err := m.arrange(api.WindowArrange{ID: id, Maximize: true})
	if err != nil || !got.Maximized || got.Width != 1920 || got.Pending {
		t.Fatalf("%+v %v", got, err)
	}
	got, err = m.arrange(api.WindowArrange{ID: id, Restore: true})
	if err != nil || got.Maximized || got.Width != 800 || got.X != 100 {
		t.Fatalf("%+v %v", got, err)
	}
	// Restoring what is not minimized or maximized changes nothing.
	n := len(fw.shows)
	if got, err = m.arrange(api.WindowArrange{ID: id, Restore: true}); err != nil || got.Width != 800 || len(fw.shows) != n {
		t.Fatalf("%+v %v %v", got, err, fw.shows)
	}
}

func TestArrangeKeepsTheTitleReachable(t *testing.T) {
	m, _, _, id := arrangeDesk(t, 100)
	for _, c := range []struct{ x, y, wantX, wantY int }{
		{5000, 5000, 1920 - winReach, 1080 - winTitleH},
		{-5000, -300, winReach - 800, 0},
		{100, 100, 100, 100},
	} {
		got, err := m.arrange(api.WindowArrange{ID: id, X: ip(c.x), Y: ip(c.y)})
		if err != nil || got.X != c.wantX || got.Y != c.wantY {
			t.Errorf("(%d,%d): %+v %v, want (%d,%d)", c.x, c.y, got, err, c.wantX, c.wantY)
		}
	}
}

// A program that has a minimum answers with its own size: that is told as it
// is, not as pending.
func TestArrangeProgramsOwnSizeIsNotPending(t *testing.T) {
	m, _, fw, id := arrangeDesk(t, 100)
	fw.minW, fw.minH = 400, 300
	start := time.Now()
	got, err := m.arrange(api.WindowArrange{ID: id, Width: ip(100), Height: ip(100)})
	if err != nil || got.Pending || got.Width != 400 || got.Height != 300 {
		t.Fatalf("%+v %v", got, err)
	}
	if time.Since(start) > arrangeWait {
		t.Fatal("waited for the whole time")
	}
}

func TestArrangeRefusals(t *testing.T) {
	m, f, fw, id := arrangeDesk(t, 100)
	if _, err := m.arrange(api.WindowArrange{ID: 999, X: ip(1)}); !errors.Is(err, errNoWindow) {
		t.Errorf("no window: %v", err)
	}
	// A person is dragging this window: they win; another one is not theirs.
	fw.dragging = true
	f.fg = 7
	if _, err := m.arrange(api.WindowArrange{ID: id, X: ip(1)}); arrCode(err) != api.CodeUserBusy {
		t.Errorf("dragging: %v", err)
	}
	f.fg = 99
	if _, err := m.arrange(api.WindowArrange{ID: id, X: ip(1)}); err != nil {
		t.Errorf("dragging another window: %v", err)
	}
	fw.dragging = false
	f.secure = true
	if _, err := m.arrange(api.WindowArrange{ID: id, X: ip(1)}); arrCode(err) != api.CodeSecureDesktop {
		t.Errorf("secure desktop: %v", err)
	}
	f.secure = false
	// The window is gone between the look and the change.
	delete(f.arr.wins, 7)
	if _, err := m.arrange(api.WindowArrange{ID: id, X: ip(1)}); !errors.Is(err, errNoWindow) {
		t.Errorf("gone: %v", err)
	}
}

func TestArrangeThroughTheHelperProtocolValidates(t *testing.T) {
	m, _, _, id := arrangeDesk(t, 100)
	if _, err := helperDo(m, helperReq{Op: "arrange"}); err == nil {
		t.Error("missing body accepted")
	}
	if _, err := helperDo(m, helperReq{Op: "arrange", Arrange: &api.WindowArrange{ID: id}}); err == nil {
		t.Error("nothing to do accepted")
	}
	res, err := helperDo(m, helperReq{Op: "arrange", Arrange: &api.WindowArrange{ID: id, X: ip(50)}})
	if err != nil || res.(*api.DesktopWindow).X != 50 {
		t.Fatalf("%+v %v", res, err)
	}
}

// A program at its minimum size, asked for less, keeps its frame: it answered
// (a probe is taken), so the answer is the size it has, not "pending", and it
// does not take the whole of ArrangeWait.
func TestArrangeProgramAtItsMinimumIsNotPendingButAHungOneIs(t *testing.T) {
	m, f, fw, id := arrangeDesk(t, 100)
	fw.minW, fw.minH = 800, 600 // what it has already
	start := time.Now()
	got, err := m.arrange(api.WindowArrange{ID: id, Width: ip(200), Height: ip(200)})
	if err != nil || got.Pending || got.Width != 800 || got.Height != 600 {
		t.Fatalf("at its minimum: %+v %v", got, err)
	}
	if d := time.Since(start); d >= arrangeWait {
		t.Fatalf("took %v: it waited for the whole time", d)
	}
	// The same asked of a program that does not take its messages is pending.
	fw.hung = true
	got, err = m.arrange(api.WindowArrange{ID: id, Width: ip(200), Height: ip(200)})
	if err != nil || !got.Pending || got.Width != 800 {
		t.Fatalf("hung: %+v %v", got, err)
	}
	// And one that was hung and answers again by the probe is not.
	fw.hung = false
	g := &answersLater{fakeSys: f, after: time.Now().Add(150 * time.Millisecond)}
	m.sys = g
	got, err = m.arrange(api.WindowArrange{ID: id, Width: ip(200), Height: ip(200)})
	if err != nil || got.Pending {
		t.Fatalf("answering late: %+v %v", got, err)
	}
}

type answersLater struct {
	*fakeSys
	after time.Time
}

func (a *answersLater) Responds(uint64, time.Duration) bool { return time.Now().After(a.after) }
