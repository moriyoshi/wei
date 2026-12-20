package spiceserver

import (
	"github.com/moriyoshi/wei/internal/screen/compositor"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

type inputsChan struct {
	s       *session
	ch      *channel
	motions int
}

func (c *inputsChan) start() {
	_ = c.ch.send(spice.MsgInputsInit, spice.EncodeModifiers(spice.ModNumLock))
}

func (c *inputsChan) handle(typ uint16, body []byte) error {
	if c.s.srv.opt.ReadOnly {
		return nil // a viewer of a read-only screen has no hands
	}
	comp := c.s.srv.comp
	switch typ {
	case spice.MsgcInputsKeyDown, spice.MsgcInputsKeyUp:
		code, err := spice.DecodeKey(body)
		if err != nil {
			return err
		}
		if ev, ok := compositor.ScancodeToEvdev(code); ok {
			comp.Key(ev, typ == spice.MsgcInputsKeyDown)
		}
		c.s.keys.add()
	case spice.MsgcInputsKeyModifiers:
		m, err := spice.DecodeModifiers(body)
		if err != nil {
			return err
		}
		comp.SetLocks(m&spice.ModCapsLock != 0, m&spice.ModNumLock != 0)
	case spice.MsgcInputsMousePosition:
		m, err := spice.DecodeMousePosition(body)
		if err != nil {
			return err
		}
		comp.PointerMotion(int(min(m.X, 1<<16)), int(min(m.Y, 1<<16)))
		return c.motionAck()
	case spice.MsgcInputsMouseMotion:
		// relative motion belongs to server mouse mode, which isn't offered
		return c.motionAck()
	case spice.MsgcInputsMousePress, spice.MsgcInputsMouseRelease:
		m, err := spice.DecodeMouseButton(body)
		if err != nil {
			return err
		}
		press := typ == spice.MsgcInputsMousePress
		switch m.Button {
		case spice.ButtonLeft:
			comp.PointerButton(compositor.BtnLeft, press)
		case spice.ButtonMiddle:
			comp.PointerButton(compositor.BtnMiddle, press)
		case spice.ButtonRight:
			comp.PointerButton(compositor.BtnRight, press)
		case spice.ButtonSide:
			comp.PointerButton(compositor.BtnSide, press)
		case spice.ButtonExtra:
			comp.PointerButton(compositor.BtnExtra, press)
		case spice.ButtonUp:
			if press {
				comp.PointerScroll(0, -1)
			}
		case spice.ButtonDown:
			if press {
				comp.PointerScroll(0, 1)
			}
		}
	}
	return nil
}

// motionAck tells the client how many motion messages we consumed; spice
// clients stop sending positions after a few unacknowledged ones.
func (c *inputsChan) motionAck() error {
	c.motions++
	if c.motions%4 == 0 {
		return c.ch.send(spice.MsgInputsMouseMotionAck, nil)
	}
	return nil
}
