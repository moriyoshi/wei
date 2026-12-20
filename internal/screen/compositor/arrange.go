package compositor

import (
	"errors"
	"fmt"
	"time"
)

// Errors of Arrange. ErrNoWindow is in capture.go.
var (
	// ErrFixedSize means the window's application allows one size only.
	ErrFixedSize = errors.New("the window has a fixed size")
	// ErrUserBusy means a person is moving or resizing the window with the
	// pointer; they win.
	ErrUserBusy = errors.New("a person is moving or resizing the window")
	// ErrBusyInput means the input method's steps did not finish in time for
	// Switch to take its turn.
	ErrBusyInput = errors.New("the text input did not finish in time")
	// ErrBadArrange means the request makes no sense.
	ErrBadArrange = errors.New("bad request")
)

// ArrangeRequest changes the size and position of a toplevel. Width, Height,
// X and Y are those of WindowInfo.Rect: what a person sees as the window, with
// the frame when we draw one and without an application's own shadows. What is
// left out stays.
type ArrangeRequest struct {
	ID                  uint32
	Width, Height, X, Y *int
	Maximize, Restore   bool
	// Wait is how long to wait for the client to draw at the new size; zero
	// means four seconds.
	Wait time.Duration
}

// ArrangeResult is the window as it is when Arrange returns. Pending is set
// when the client had not answered the new size in time.
type ArrangeResult struct {
	Window  WindowInfo
	Pending bool
}

const (
	arrangeDefaultWait = 4 * time.Second
	arrangePoll        = 5 * time.Millisecond
	// reach is how much of a window stays on the desktop sideways.
	reach = 40
)

// fixedSize reports that the client allows exactly one size.
func (w *Window) fixedSize() bool {
	return w.minW > 0 && w.minH > 0 && w.minW == w.maxW && w.minH == w.maxH
}

// reachable moves the visible rectangle at x, y, of size vw by vh, inwards
// until a person can reach its title: the whole top edge is on the desktop and
// at least a title bar's height of it, and a few pixels of the width.
func (c *Compositor) reachable(x, y, vw int) (int, int) {
	y = min(max(y, 0), max(c.h-titleH, 0))
	x = min(max(x, reach-vw), c.w-reach)
	return x, y
}

// Arrange resizes, moves, maximizes or restores a window and waits until the
// client has acknowledged the new size and committed a buffer for it. A
// client that does not answer within req.Wait gets Pending in the result.
// Resizing or moving a maximized or fullscreen window restores it first.
func (c *Compositor) Arrange(req ArrangeRequest) (ArrangeResult, error) {
	if req.Maximize && req.Restore {
		return ArrangeResult{}, fmt.Errorf("%w: maximize and restore cannot be combined", ErrBadArrange)
	}
	resize := req.Width != nil || req.Height != nil
	move := req.X != nil || req.Y != nil
	if req.Maximize && (resize || move) {
		return ArrangeResult{}, fmt.Errorf("%w: maximize cannot be combined with width, height, x or y", ErrBadArrange)
	}
	if !resize && !move && !req.Maximize && !req.Restore {
		return ArrangeResult{}, fmt.Errorf("%w: nothing to do", ErrBadArrange)
	}
	for _, v := range []*int{req.Width, req.Height} {
		if v != nil && *v < 1 {
			return ArrangeResult{}, fmt.Errorf("%w: width and height must be positive", ErrBadArrange)
		}
	}
	wait := req.Wait
	if wait <= 0 {
		wait = arrangeDefaultWait
	}

	var serial uint32
	var asked bool
	var err error
	if !c.Do(func() { serial, asked, err = c.startArrange(req, resize, move) }) {
		return ArrangeResult{}, ErrEnded
	}
	if err != nil {
		return ArrangeResult{}, err
	}

	deadline := time.Now().Add(wait)
	var res ArrangeResult
	for {
		var done bool
		if !c.Do(func() {
			w := c.findWindow(req.ID)
			if w == nil {
				err = ErrNoWindow
				done = true
				return
			}
			answered := !asked || int32(w.drawnSerial-serial) >= 0
			if !answered && time.Now().Before(deadline) {
				return
			}
			done = true
			if answered && move {
				w.keepReachable()
			}
			res = ArrangeResult{Window: w.info(), Pending: !answered}
		}) {
			return ArrangeResult{}, ErrEnded
		}
		if done {
			return res, err
		}
		time.Sleep(arrangePoll)
	}
}

func (c *Compositor) findWindow(id uint32) *Window {
	for _, q := range c.windows {
		if q.id == id && q.mapped {
			return q
		}
	}
	return nil
}

// keepReachable moves the window inwards when its position would hide the
// title (after the client chose a size other than the one asked for).
func (w *Window) keepReachable() {
	r := w.visibleRect()
	x, y := w.c.reachable(r.X0, r.Y0, r.W())
	w.moveVisible(x, y)
}

// moveVisible puts the top left corner of the visible rectangle at x, y.
func (w *Window) moveVisible(x, y int) {
	r := w.visibleRect()
	nx, ny := w.x+x-r.X0, w.y+y-r.Y0
	if nx == w.x && ny == w.y {
		return
	}
	old := w.frameRect()
	w.x, w.y = nx, ny
	w.c.dmg.Add(old)
	w.c.dmg.Add(w.frameRect())
	w.c.scheduleFrame()
}

// startArrange does the compositor's part, and returns the serial of the
// configure that the client has to answer (asked is false when it was not
// necessary to ask).
func (c *Compositor) startArrange(req ArrangeRequest, resize, move bool) (serial uint32, asked bool, err error) {
	w := c.findWindow(req.ID)
	if w == nil {
		return 0, false, ErrNoWindow
	}
	if g := c.seat.grab; g.kind != grabNone && g.win == w {
		return 0, false, ErrUserBusy
	}
	if (resize || req.Maximize) && w.fixedSize() {
		what := "resized"
		if req.Maximize {
			what = "maximized"
		}
		return 0, false, fmt.Errorf("%w: it cannot be %s", ErrFixedSize, what)
	}
	if !w.xs.configured {
		return 0, false, ErrNoWindow
	}

	old := w.frameRect()
	changed := false // a state changed, which the client must be told
	switch {
	case req.Maximize:
		if w.maximized && !w.fullscreen {
			return 0, false, nil
		}
		keep, wasFull := w.restore, w.fullscreen
		if wasFull {
			w.applyFullscreen(false)
		}
		w.applyMaximized(true)
		if wasFull && keep.W() > 0 {
			w.restore = keep // the size before the full screen, not the full screen's
		}
		changed = true
	case req.Restore || resize || move:
		if w.fullscreen {
			w.applyFullscreen(false)
			changed = true
		}
		if w.maximized {
			w.applyMaximized(false)
			changed = true
		}
	}
	if !resize && !move && !changed {
		return 0, false, nil // already as asked
	}

	// the size of the content, as the client counts it
	vis := w.visibleRect()
	if changed && !req.Maximize {
		// the window has not drawn at the restored size yet: its size is the one we asked for
		if w.cfgW > 0 && w.cfgH > 0 {
			vis = Rect{vis.X0, vis.Y0, vis.X0 + w.cfgW, vis.Y0 + w.cfgH}
			if w.hasFrame() {
				vis = Rect{vis.X0, vis.Y0, vis.X0 + w.cfgW + 2*borderW, vis.Y0 + w.cfgH + titleH + 2*borderW}
			}
		}
	}
	vw, vh := vis.W(), vis.H()
	if req.Width != nil {
		vw = *req.Width
	}
	if req.Height != nil {
		vh = *req.Height
	}
	if resize {
		cw, ch := vw, vh
		if w.hasFrame() {
			cw, ch = vw-2*borderW, vh-titleH-2*borderW
		}
		cw, ch = w.clampSize(cw, ch)
		if w.hasFrame() {
			vw = cw + 2*borderW
		} else {
			vw = cw
		}
		if changed || !(len(w.cfgs) == 0 && (cw == w.w && ch == w.h || cw == w.cfgW && ch == w.cfgH)) {
			w.cfgW, w.cfgH = cw, ch
			changed = true
		}
	}
	if move {
		x, y := vis.X0, vis.Y0
		if req.X != nil {
			x = *req.X
		}
		if req.Y != nil {
			y = *req.Y
		}
		if !w.maximized && !w.fullscreen {
			x, y = c.reachable(x, y, vw)
			w.moveVisible(x, y)
		}
	}
	if changed {
		w.sendConfigure()
		w.c.dmg.Add(old)
		w.c.dmg.Add(w.frameRect())
		w.c.scheduleFrame()
		return w.xs.lastSerial, true, nil
	}
	return 0, false, nil
}
