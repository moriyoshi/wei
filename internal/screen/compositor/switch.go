package compositor

import (
	"slices"
	"sync/atomic"
	"time"
)

// SwitchResult is what Switch did. Window is the window asked for and Focus the
// one that has the keyboard now. Raised are the windows that were put on top,
// the lowest first, Children the windows that are open below Window (its
// dialogs and theirs), and Popups how many open menus were closed.
type SwitchResult struct {
	Window, Focus WindowInfo
	Raised        []uint32
	Children      []WindowInfo
	Popups        int
}

const (
	switchWait    = 5 * time.Second // the longest Switch waits for the input method's steps that are still on their way
	closePoll     = 10 * time.Millisecond
	closeSettle   = 40 * time.Millisecond // after a dialog appeared: time for its siblings
	maxFamilyWalk = 32
)

// LastWindowID is the ID of the newest window that was created. A window
// whose ID is larger appeared after this call.
func (c *Compositor) LastWindowID() uint32 {
	var id uint32
	c.Do(func() { id = c.lastWinID })
	return id
}

// parentOf returns the window that w is a dialog of, if it is shown.
func (w *Window) parentOf() *Window {
	if p := w.parent; p != nil && p.mapped {
		return p
	}
	return nil
}

// isBelow reports whether w is d or one of its dialogs, at any depth.
func (w *Window) isBelow(d *Window) bool {
	for i, p := 0, w; p != nil && i < maxFamilyWalk; i, p = i+1, p.parentOf() {
		if p == d {
			return true
		}
	}
	return false
}

// Switch raises a window with its dialogs and gives it the keyboard. The
// window asked for gets the keyboard, exactly, unless it has an open dialog
// that is modal (the program said so with xdg_dialog_v1: a "Save changes?"
// that blocks its parent): then the topmost modal dialog gets it, as a person
// would find it. Children that do not block their parent (a find bar, a tool
// palette, a second document) never take the keyboard from the window that was
// asked for; they are listed in Children so that the caller sees them, and
// are raised with it. A window that is itself a dialog is raised with the
// window it belongs to, under it.
//
// Open menus (popups with a grab) are closed first, because they hold the
// keyboard. Switch refuses with ErrUserBusy while a person is moving or
// resizing a window. It takes its turn with the input method's steps and the
// keys: text that was committed before the call goes to the window that has
// the keyboard now, and what comes after goes to the new one. A composition
// that is not committed is lost with the focus change, as it is for a person
// who clicks elsewhere.
//
// A fullscreen window stays fullscreen: the window raised is above it, as far
// as the order of windows goes (the last one is on top).
func (c *Compositor) Switch(id uint32) (SwitchResult, error) {
	type answer struct {
		r   SwitchResult
		err error
	}
	ch := make(chan answer, 1)
	var abandoned atomic.Bool
	c.Post(func() {
		c.seat.kbDefer(func() {
			if abandoned.Load() {
				return
			}
			r, err := c.doSwitch(id)
			ch <- answer{r, err}
		})
	})
	select {
	case a := <-ch:
		return a.r, a.err
	case <-time.After(switchWait):
		abandoned.Store(true)
		return SwitchResult{}, ErrBusyInput
	}
}

func (c *Compositor) doSwitch(id uint32) (SwitchResult, error) {
	w := c.findWindow(id)
	if w == nil {
		return SwitchResult{}, ErrNoWindow
	}
	if c.seat.grab.kind != grabNone {
		return SwitchResult{}, ErrUserBusy
	}
	var res SwitchResult
	if n := len(c.seat.popupGrabs); n > 0 {
		res.Popups = n
		c.seat.dismissPopups()
	}
	// the window that the family hangs from, and the chain between it and w
	root := w
	chain := []*Window{w}
	for i := 0; i < maxFamilyWalk; i++ {
		p := root.parentOf()
		if p == nil || slices.Contains(chain, p) {
			break
		}
		root = p
		chain = append([]*Window{p}, chain...)
	}
	var others, mine []*Window // the family of root in the order of the windows: not under w, and w with its dialogs
	for _, q := range c.windows {
		if !q.mapped || q == root || !q.isBelow(root) {
			continue
		}
		if q.isBelow(w) {
			mine = append(mine, q)
		} else if !slices.Contains(chain, q) {
			others = append(others, q)
		}
	}
	order := []*Window{root}
	order = append(order, others...)
	order = append(order, chain[1:]...) // the windows between root and w (w itself is in mine or chain)
	for _, q := range mine {
		if !slices.Contains(order, q) {
			order = append(order, q)
		}
	}
	target := w
	for _, q := range mine {
		if q != w {
			res.Children = append(res.Children, q.info())
			if q.modal {
				target = q // the topmost modal dialog below w
			}
		}
	}
	for _, q := range order {
		c.raise(q)
		res.Raised = append(res.Raised, q.id)
	}
	c.seat.focusWindow(target)
	if target != w {
		c.useSeq++
		w.useSeq = c.useSeq // the window asked for is the one used, not its dialog
	}
	res.Window, res.Focus = w.info(), target.info()
	return res, nil
}

// CloseResult says what asking a window to close did. Closed: the window is
// gone. Otherwise Window is it, as it is, and Dialogs are the windows of the
// same program that appeared meanwhile (usually the question that stops the
// closing).
type CloseResult struct {
	Closed  bool
	Window  WindowInfo
	Dialogs []WindowInfo
}

// Close asks a window to close, as its close button does, and waits up to wait
// (three seconds when zero) for the outcome: the window went away, or the
// program opened a window of its own instead (a "Save changes?" dialog), or
// nothing happened. It never destroys anything: a program that does not
// answer keeps its window.
func (c *Compositor) Close(id uint32, wait time.Duration) (CloseResult, error) {
	if wait <= 0 {
		wait = 3 * time.Second
	}
	var base uint32
	var err error
	var cl any
	if !c.Do(func() {
		w := c.findWindow(id)
		if w == nil {
			err = ErrNoWindow
			return
		}
		base, cl = c.lastWinID, w.s.cl
		w.close()
	}) {
		return CloseResult{}, ErrEnded
	}
	if err != nil {
		return CloseResult{}, err
	}
	deadline := time.Now().Add(wait)
	var settleAt time.Time
	for {
		var res CloseResult
		var done bool
		if !c.Do(func() {
			w := c.findWindow(id)
			if w == nil {
				res.Closed, done = true, true
				return
			}
			res.Window = w.info()
			for _, q := range c.windows {
				if q != w && q.mapped && q.id > base && (any(q.s.cl) == cl || q.isBelow(w)) {
					res.Dialogs = append(res.Dialogs, q.info())
				}
			}
			switch {
			case len(res.Dialogs) > 0:
				if settleAt.IsZero() {
					settleAt = time.Now().Add(closeSettle)
				}
				done = !time.Now().Before(settleAt)
			default:
				done = !time.Now().Before(deadline)
			}
		}) {
			return CloseResult{}, ErrEnded
		}
		if done {
			return res, nil
		}
		time.Sleep(closePoll)
	}
}
