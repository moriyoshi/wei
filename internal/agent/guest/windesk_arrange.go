package guest

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// Moving, resizing, maximizing and restoring the windows of a Windows machine
// (POST /v1/desktop/arrange). The calls into user32 are behind winSys; what
// is decided here is what the answers of api.WindowArrange promise.
// UNPROVEN: it has only run against the fake in windesk_arrange_test.go.

// box is a rectangle: top left corner and size.
type box struct{ X, Y, W, H int }

// geom is what the system says of one window for arranging it.
type geom struct {
	// Frame is the visible frame (what the window list shows), Outer the
	// window rectangle the system moves, which includes the invisible resize
	// borders the frame leaves out. A minimized window has the rectangle it
	// comes back to for both.
	Frame, Outer         box
	Minimized, Maximized bool
	Fixed                bool // no sizing border and no maximize box: the size is the program's
	Elevated             bool // the program runs with more rights than the helper
	Hung                 bool // the program does not take its messages
	Dragging             bool // a person is moving or sizing it with the pointer
}

// showCmd is what ShowWindow is asked.
type showCmd int

const (
	showMaximize showCmd = iota + 1
	showRestore
)

var (
	// errAccessDenied is what the system says when a window of a program with
	// more rights is changed (UIPI).
	errAccessDenied = errors.New("access denied")

	errFixedSize = errCoded{http.StatusConflict, api.CodeFixedSize, "the window has a fixed size: it can be moved, not resized or maximized"}
	errElevated  = errCoded{http.StatusConflict, api.CodeElevatedWindow, "the window belongs to a program running as administrator, which a program of the signed-in user can't change"}
	errUserBusy  = errCoded{http.StatusConflict, api.CodeUserBusy, "a person is moving or resizing the window"}
)

// The waits of arrange; tests shorten them.
var (
	arrangeWait   = api.ArrangeWait
	arrangePoll   = 10 * time.Millisecond
	arrangeSettle = 300 * time.Millisecond
	// arrangeProbeAfter is how long a frame may stay as it was before the
	// program is asked whether it is there at all (arrangeProbe is how long
	// it has to answer): one that answers has made its choice.
	arrangeProbeAfter = time.Second
	arrangeProbe      = 200 * time.Millisecond
)

const (
	// winTitleH is how much of the top of a window must stay on the screen,
	// and winReach how much of its width, after a move (the compositor's rule
	// of the Linux desktop).
	winTitleH = 28
	winReach  = 40
)

// reachableAt moves the frame at x, y of width w inwards until a person can
// reach its title: the whole top edge on the screen (of all monitors) and at
// least a title bar's height of it, and winReach pixels sideways.
func reachableAt(x, y, w int, vx, vy, vw, vh int) (int, int) {
	y = min(max(y, vy), max(vy+vh-winTitleH, vy))
	x = min(max(x, vx+winReach-w), vx+vw-winReach)
	return x, y
}

// outerFor is the window rectangle that gives the frame f when the window has
// the borders g has between its frame and its rectangle.
func outerFor(f box, g geom) box {
	l := g.Frame.X - g.Outer.X
	t := g.Frame.Y - g.Outer.Y
	r := (g.Outer.X + g.Outer.W) - (g.Frame.X + g.Frame.W)
	b := (g.Outer.Y + g.Outer.H) - (g.Frame.Y + g.Frame.H)
	return box{f.X - l, f.Y - t, f.W + l + r, f.H + t + b}
}

// mapSysErr turns what the system says into the answers of the API.
func mapSysErr(err error) error {
	switch {
	case errors.Is(err, errNoWindow):
		return errNoWindow
	case errors.Is(err, errAccessDenied):
		return errElevated
	}
	return err
}

// arrange does what req says and answers with the window as it is after.
func (m *deskModel) arrange(req api.WindowArrange) (*api.DesktopWindow, error) {
	s, err := m.look()
	if err != nil {
		return nil, err
	}
	h, ok := s.hwnd[req.ID]
	if !ok {
		return nil, errNoWindow
	}
	g, err := m.sys.Geometry(h)
	if err != nil {
		return nil, mapSysErr(err)
	}
	if g.Elevated {
		return nil, errElevated
	}
	if g.Dragging && m.sys.Foreground() == h {
		return nil, errUserBusy
	}
	if g.Fixed && (req.Maximize || req.Width != nil || req.Height != nil) {
		return nil, errFixedSize
	}

	pending := false
	switch {
	case req.Maximize:
		if !g.Maximized {
			if err := m.show(h, showMaximize); err != nil {
				return nil, err
			}
			if g, pending, err = m.settle(h, g.Frame, false, func(g geom) bool { return g.Maximized }); err != nil {
				return nil, err
			}
		}
	default:
		moving := req.X != nil || req.Y != nil || req.Width != nil || req.Height != nil
		if (req.Restore || moving) && (g.Minimized || g.Maximized) {
			if err := m.show(h, showRestore); err != nil {
				return nil, err
			}
			if g, pending, err = m.settle(h, g.Frame, false, func(g geom) bool { return !g.Minimized && !g.Maximized }); err != nil {
				return nil, err
			}
		}
		if moving && !pending {
			want := g.Frame
			if req.Width != nil {
				want.W = *req.Width
			}
			if req.Height != nil {
				want.H = *req.Height
			}
			if req.X != nil {
				want.X = *req.X
			}
			if req.Y != nil {
				want.Y = *req.Y
			}
			if req.X != nil || req.Y != nil {
				vx, vy, vw, vh := m.sys.VirtualScreen()
				want.X, want.Y = reachableAt(want.X, want.Y, want.W, vx, vy, vw, vh)
			}
			if g, pending, err = m.place(h, g, want); err != nil {
				return nil, err
			}
		}
	}
	_ = g
	after, err := m.look()
	if err != nil {
		return nil, err
	}
	w := after.byID(req.ID)
	if w == nil {
		return nil, errNoWindow
	}
	out := *w
	out.Pending = pending
	return &out, nil
}

func (m *deskModel) show(h uint64, c showCmd) error {
	if err := m.sys.ShowWindow(h, c); err != nil {
		return mapSysErr(fmt.Errorf("change the window: %w", err))
	}
	return nil
}

// place moves and sizes the window so that its frame is want, and waits until
// it is, or until the program has chosen another size, or ArrangeWait ends.
// The borders between frame and rectangle depend on the monitor's scale, and a
// window moved to another monitor has other ones afterwards: when the frame
// settles elsewhere, the rectangle is worked out again, once.
func (m *deskModel) place(h uint64, g geom, want box) (geom, bool, error) {
	deadline := time.Now().Add(arrangeWait)
	outer := outerFor(want, g)
	if err := m.sys.Place(h, outer); err != nil {
		return g, false, mapSysErr(fmt.Errorf("move the window: %w", err))
	}
	corrected := false
	for {
		var pending bool
		var err error
		g, pending, err = m.settleUntil(h, g.Frame, deadline, true, func(g geom) bool { return g.Frame == want })
		if err != nil {
			return g, false, err
		}
		if pending || g.Frame == want || corrected {
			return g, pending, nil
		}
		// The program (or another monitor's borders) put it elsewhere.
		next := outerFor(want, g)
		if next == outer || g.Minimized || g.Maximized {
			return g, false, nil
		}
		corrected, outer = true, next
		if err := m.sys.Place(h, outer); err != nil {
			return g, false, mapSysErr(fmt.Errorf("move the window: %w", err))
		}
	}
}

func (m *deskModel) settle(h uint64, before box, byFrame bool, want func(geom) bool) (geom, bool, error) {
	return m.settleUntil(h, before, time.Now().Add(arrangeWait), byFrame, want)
}

// settleUntil polls the window until want holds (and, when it does not name
// the frame itself, the frame has stopped changing), or until the frame has
// changed and then stayed where it is for arrangeSettle (the program chose its
// own rectangle), or deadline passes. The third result of the last case is
// pending: the program had not answered. A window that is gone is errNoWindow.
func (m *deskModel) settleUntil(h uint64, before box, deadline time.Time, byFrame bool, want func(geom) bool) (geom, bool, error) {
	// before is the frame when the request was made: the system may have
	// answered by the first look.
	var prev box
	var lastChange time.Time
	changed, first := false, true
	began := time.Now()
	var nextProbe time.Time
	for {
		g, err := m.sys.Geometry(h)
		if err != nil {
			return g, false, mapSysErr(err)
		}
		now := time.Now()
		switch {
		case first:
			prev, lastChange, first = g.Frame, now, false
			changed = g.Frame != before
		case g.Frame != prev:
			prev, lastChange = g.Frame, now
			changed = g.Frame != before
		}
		stable := now.Sub(lastChange) >= 2*arrangePoll
		if want(g) && (byFrame || stable) {
			return g, false, nil
		}
		if changed && now.Sub(lastChange) >= arrangeSettle {
			return g, false, nil
		}
		// A frame that has not changed for a while: a program at its minimum
		// (or maximum) does not change it, and one that does not answer does
		// not either. Only the second is pending.
		if !changed && now.Sub(began) >= arrangeProbeAfter && !now.Before(nextProbe) {
			if !g.Hung && m.sys.Responds(h, arrangeProbe) {
				return g, false, nil
			}
			nextProbe = time.Now().Add(100 * time.Millisecond)
		}
		if !now.Before(deadline) {
			return g, true, nil
		}
		time.Sleep(arrangePoll)
	}
}
