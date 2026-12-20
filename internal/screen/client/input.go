package client

import (
	"errors"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

func (c *Client) handleInputs(ch *channel, typ uint16, body []byte) error {
	switch typ {
	case spice.MsgInputsInit, spice.MsgInputsKeyModifiers:
	case spice.MsgInputsMouseMotionAck:
		c.mu.Lock()
		c.motionInflight = max(0, c.motionInflight-motionBundle)
		dx, dy := c.pendDX, c.pendDY
		c.pendDX, c.pendDY = 0, 0
		c.mu.Unlock()
		if dx != 0 || dy != 0 {
			return c.MouseRel(int(dx), int(dy))
		}
	}
	return nil
}

const motionBundle = 4

func (c *Client) inputCh() (*channel, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.inputs == nil {
		return nil, errors.New("inputs channel not connected")
	}
	return c.inputs, nil
}

// MouseMode returns the current mouse mode (spice.MouseModeServer is
// relative, spice.MouseModeClient is absolute).
func (c *Client) MouseMode() uint16 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mouseMode
}

// Key sends a key event for a KeyboardEvent.code value. Unknown codes are
// reported as an error.
func (c *Client) Key(code string, down bool) error {
	sc, ok := spice.Scancode(code)
	if !ok {
		// Not the code: a key that cannot be sent is logged and counted, and what was typed could be a password.
		return errors.New("unmapped key")
	}
	ch, err := c.inputCh()
	if err != nil {
		return err
	}
	c.mu.Lock()
	if down {
		c.pressed[sc] = true
	} else {
		delete(c.pressed, sc)
	}
	c.mu.Unlock()
	if down {
		return c.sendKeyEvent(ch, spice.MsgcInputsKeyDown, spice.EncodeKey(spice.KeyDownCode(sc)))
	}
	return c.sendKeyEvent(ch, spice.MsgcInputsKeyUp, spice.EncodeKey(spice.KeyUpCode(sc)))
}

// ReleaseAll sends a key-up for every key still held (call it when the
// window loses focus) and releases the mouse buttons.
func (c *Client) ReleaseAll() error {
	ch, err := c.inputCh()
	if err != nil {
		return err
	}
	c.mu.Lock()
	var keys []uint16
	for sc := range c.pressed {
		keys = append(keys, sc)
	}
	clear(c.pressed)
	btn := c.buttons
	c.mu.Unlock()
	for _, sc := range keys {
		if err := c.sendKeyEvent(ch, spice.MsgcInputsKeyUp, spice.EncodeKey(spice.KeyUpCode(sc))); err != nil {
			return err
		}
	}
	for b, mask := range map[uint8]uint16{spice.ButtonLeft: spice.ButtonMaskLeft, spice.ButtonMiddle: spice.ButtonMaskMiddle, spice.ButtonRight: spice.ButtonMaskRight} {
		if btn&mask != 0 {
			if err := c.MouseButton(b, false); err != nil {
				return err
			}
		}
	}
	return nil
}

// PressedKeys returns the number of keys currently held.
func (c *Client) PressedKeys() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.pressed)
}

// CtrlAltDel sends the key chord.
func (c *Client) CtrlAltDel() error {
	for _, k := range []string{"ControlLeft", "AltLeft", "Delete"} {
		if err := c.Key(k, true); err != nil {
			return err
		}
	}
	for _, k := range []string{"Delete", "AltLeft", "ControlLeft"} {
		if err := c.Key(k, false); err != nil {
			return err
		}
	}
	return nil
}

// MouseAbs moves the pointer to display coordinates (tablet mode).
func (c *Client) MouseAbs(x, y int) error {
	ch, err := c.inputCh()
	if err != nil {
		return err
	}
	c.mu.Lock()
	btn := c.buttons
	c.lastAbsX, c.lastAbsY, c.haveAbs = uint32(max(x, 0)), uint32(max(y, 0)), true
	ux, uy := c.lastAbsX, c.lastAbsY
	c.mu.Unlock()
	if cb := c.opt.OnPointer; cb != nil {
		cb(int(ux), int(uy))
	}
	return ch.send(spice.MsgcInputsMousePosition, spice.MousePosition{X: ux, Y: uy, Buttons: btn}.Encode())
}

// MouseRel sends relative motion (server mouse mode). Motion is held back
// while too many messages are unacknowledged, and accumulated.
func (c *Client) MouseRel(dx, dy int) error {
	ch, err := c.inputCh()
	if err != nil {
		return err
	}
	c.mu.Lock()
	if c.motionInflight >= 2*motionBundle {
		c.pendDX += int32(dx)
		c.pendDY += int32(dy)
		c.mu.Unlock()
		return nil
	}
	c.motionInflight++
	btn := c.buttons
	c.mu.Unlock()
	return ch.send(spice.MsgcInputsMouseMotion, spice.MouseMotion{DX: int32(dx), DY: int32(dy), Buttons: btn}.Encode())
}

// MouseButton presses or releases button b (spice.ButtonLeft ...).
func (c *Client) MouseButton(b uint8, down bool) error {
	ch, err := c.inputCh()
	if err != nil {
		return err
	}
	var mask uint16
	switch b {
	case spice.ButtonLeft:
		mask = spice.ButtonMaskLeft
	case spice.ButtonMiddle:
		mask = spice.ButtonMaskMiddle
	case spice.ButtonRight:
		mask = spice.ButtonMaskRight
	}
	c.mu.Lock()
	if down {
		c.buttons |= mask
	} else {
		c.buttons &^= mask
	}
	state := c.buttons
	c.mu.Unlock()
	typ := spice.MsgcInputsMouseRelease
	if down {
		typ = spice.MsgcInputsMousePress
	}
	return ch.send(typ, spice.MouseButton{Button: b, Buttons: state}.Encode())
}

// Wheel sends n wheel steps (positive is down).
func (c *Client) Wheel(n int) error {
	b := spice.ButtonDown
	if n < 0 {
		b, n = spice.ButtonUp, -n
	}
	n = min(n, 10)
	for i := 0; i < n; i++ {
		if err := c.MouseButton(b, true); err != nil {
			return err
		}
		if err := c.MouseButton(b, false); err != nil {
			return err
		}
	}
	return nil
}

// ---- cursor channel ----

func (c *Client) handleCursor(ch *channel, typ uint16, body []byte) error {
	var st CursorState
	emit := false
	c.mu.Lock()
	st = c.cursorSt
	st.ShapeChanged = false
	st.RGBA = nil
	apply := func(cur spice.Cursor) {
		if cur.Flags&spice.CursorFlagNone != 0 {
			st.Visible = false
			return
		}
		if cur.Flags&spice.CursorFlagFromCache != 0 {
			cc, ok := c.cursors[cur.Unique]
			if !ok {
				return
			}
			cur = cc
		} else if cur.Flags&spice.CursorFlagCacheMe != 0 {
			if len(c.cursors) > 256 {
				clear(c.cursors)
			}
			c.cursors[cur.Unique] = cur
		}
		rgba, err := cur.RGBA()
		if err != nil {
			c.logf("cursor: %v", err)
			return
		}
		st.RGBA, st.Width, st.Height, st.HotX, st.HotY, st.ShapeChanged = rgba, int(cur.Width), int(cur.Height), int(cur.HotX), int(cur.HotY), true
	}
	var err error
	switch typ {
	case spice.MsgCursorInit:
		var m spice.CursorInit
		if m, err = spice.DecodeCursorInit(body); err == nil {
			st.X, st.Y, st.Visible = int(m.Position.X), int(m.Position.Y), m.Visible != 0
			apply(m.Cursor)
			emit = true
		}
	case spice.MsgCursorSet:
		var m spice.CursorSet
		if m, err = spice.DecodeCursorSet(body); err == nil {
			st.X, st.Y, st.Visible = int(m.Position.X), int(m.Position.Y), m.Visible != 0
			apply(m.Cursor)
			emit = true
		}
	case spice.MsgCursorMove:
		var p spice.Point16
		if p, err = spice.DecodeCursorMove(body); err == nil {
			st.X, st.Y = int(p.X), int(p.Y)
			emit = true
		}
	case spice.MsgCursorHide:
		st.Visible, emit = false, true
	case spice.MsgCursorReset:
		clear(c.cursors)
		st.Visible, emit = false, true
	case spice.MsgCursorInvalOne:
		var id uint64
		if id, err = spice.DecodeU64(body); err == nil {
			delete(c.cursors, id)
		}
	case spice.MsgCursorInvalAll:
		clear(c.cursors)
	}
	c.cursorSt = st
	c.cursorSt.RGBA = nil
	if st.ShapeChanged {
		c.cursorSt.ShapeChanged = false
	}
	c.mu.Unlock()
	if err != nil {
		return err
	}
	if emit && c.opt.OnCursor != nil {
		c.opt.OnCursor(st)
	}
	return nil
}

// RequestMouseMode asks the server for relative (spice.MouseModeServer) or
// absolute (spice.MouseModeClient) pointer mode.
func (c *Client) RequestMouseMode(mode uint16) error {
	c.mu.Lock()
	ch := c.mainCh
	sup := c.mouseSupported
	c.mu.Unlock()
	if ch == nil {
		return errors.New("not connected")
	}
	if sup&uint32(mode) == 0 {
		return errors.New("mouse mode not supported by the server")
	}
	return ch.send(spice.MsgcMainMouseModeRequest, spice.EncodeMouseModeRequest(mode))
}

// InputReady reports whether input can be sent: the inputs channel is linked.
func (c *Client) InputReady() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.inputs != nil
}
