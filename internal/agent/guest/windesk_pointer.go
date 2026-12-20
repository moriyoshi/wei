package guest

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/moriyoshi/wei/internal/agent/vdagent"
)

// The pointer of a console. spice-server gives a client-mode console's mouse to the agent that has the channel open and
// to nothing else (no tablet), so the agent moves the pointer itself. It does that in a small process of its own
// (`input-helper`, input_windows.go) that runs as SYSTEM in the console session and attaches to whatever desktop has the
// input (the user's, the lock screen, a UAC prompt): the user's session helper is a medium-integrity program, and
// Windows (UIPI) does not let one send input to an elevated window, and no program of the user can send input to
// another desktop. That process does the pointer and nothing else; what the service says to it is the fixed-size message
// below, checked field by field, and a message that is not right ends it.

// pointerSys is what the input process needs of Windows.
type pointerSys interface {
	ScreenSize() (w, h int)
	// Pointer moves the pointer to x,y of the screen and then does the steps.
	Pointer(x, y int, steps []pointerStep) error
}

// pointerStep is a button going down or up, or a notch of the wheel (Wheel is +1 away from the user, -1 towards).
type pointerStep struct {
	Button int // 1 left, 2 middle, 3 right, 4 side, 5 extra; 0 for none
	Down   bool
	Wheel  int
}

var pointerButtons = []struct {
	mask   uint32
	button int
}{
	{vdagent.ButtonLeft, 1}, {vdagent.ButtonMiddle, 2}, {vdagent.ButtonRight, 3}, {vdagent.ButtonSide, 4}, {vdagent.ButtonExtra, 5},
}

const (
	heldButtons  = vdagent.ButtonLeft | vdagent.ButtonMiddle | vdagent.ButtonRight | vdagent.ButtonSide | vdagent.ButtonExtra
	knownButtons = heldButtons | vdagent.ButtonUp | vdagent.ButtonDown
	maxPointerXY = 65535 // a position beyond any screen is a bad message, not an edge
)

// pointerPad is the state of the pointer on the input process's side: the buttons that are down.
type pointerPad struct{ buttons uint32 }

// move gives x,y (clamped to the screen: a position past it is its edge) and the buttons as the steps that get there.
func (p *pointerPad) move(sys pointerSys, x, y int, buttons uint32) error {
	w, h := sys.ScreenSize()
	if w <= 0 || h <= 0 {
		return errors.New("pointer: the screen has no size")
	}
	x, y = min(max(x, 0), w-1), min(max(y, 0), h-1)
	prev, now := p.buttons, buttons
	p.buttons = now & heldButtons
	var steps []pointerStep
	for _, b := range pointerButtons {
		if prev&b.mask != now&b.mask {
			steps = append(steps, pointerStep{Button: b.button, Down: now&b.mask != 0})
		}
	}
	// A wheel notch is one event with the bit set (the bit is not held).
	if now&vdagent.ButtonUp != 0 {
		steps = append(steps, pointerStep{Wheel: 1})
	}
	if now&vdagent.ButtonDown != 0 {
		steps = append(steps, pointerStep{Wheel: -1})
	}
	return sys.Pointer(x, y, steps)
}

// ---- the message ----

// A request is 16 bytes, little endian: the magic, x and y (int32), the buttons (uint32). The answer is 8 bytes: the
// magic and a status (0 done, else a Windows error number, or statusRefused for a refusal that has none).
const (
	pointerMagic   = 0x31545057 // "WPT1"
	pointerReqSize = 16
	pointerAckSize = 8
	statusRefused  = 0xFFFFFFFF
)

type pointerMsg struct {
	X, Y    int
	Buttons uint32
}

func encodePointer(m pointerMsg) []byte {
	b := make([]byte, pointerReqSize)
	binary.LittleEndian.PutUint32(b[0:], pointerMagic)
	binary.LittleEndian.PutUint32(b[4:], uint32(int32(m.X)))
	binary.LittleEndian.PutUint32(b[8:], uint32(int32(m.Y)))
	binary.LittleEndian.PutUint32(b[12:], m.Buttons)
	return b
}

var errBadPointerMsg = errors.New("a pointer message that is not right")

func decodePointer(b []byte) (pointerMsg, error) {
	if len(b) != pointerReqSize || binary.LittleEndian.Uint32(b[0:]) != pointerMagic {
		return pointerMsg{}, errBadPointerMsg
	}
	m := pointerMsg{X: int(int32(binary.LittleEndian.Uint32(b[4:]))), Y: int(int32(binary.LittleEndian.Uint32(b[8:]))), Buttons: binary.LittleEndian.Uint32(b[12:])}
	if m.X < 0 || m.X > maxPointerXY || m.Y < 0 || m.Y > maxPointerXY || m.Buttons&^knownButtons != 0 {
		return pointerMsg{}, fmt.Errorf("%w: %d,%d buttons %#x", errBadPointerMsg, m.X, m.Y, m.Buttons)
	}
	return m, nil
}

func encodeAck(status uint32) []byte {
	b := make([]byte, pointerAckSize)
	binary.LittleEndian.PutUint32(b[0:], pointerMagic)
	binary.LittleEndian.PutUint32(b[4:], status)
	return b
}

func decodeAck(b []byte) (uint32, error) {
	if len(b) != pointerAckSize || binary.LittleEndian.Uint32(b[0:]) != pointerMagic {
		return 0, errors.New("the input process said something that is not an answer")
	}
	return binary.LittleEndian.Uint32(b[4:]), nil
}

// statusErr is an error that has a Windows error number.
type statusErr interface{ Status() uint32 }

// pointerServe answers messages until the input ends (nil) or one is not right (an error: the process ends).
func pointerServe(r io.Reader, w io.Writer, sys pointerSys) error {
	var pad pointerPad
	buf := make([]byte, pointerReqSize)
	for {
		if _, err := io.ReadFull(r, buf); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		m, err := decodePointer(buf)
		if err != nil {
			return err
		}
		status := uint32(0)
		if err := pad.move(sys, m.X, m.Y, m.Buttons); err != nil {
			status = statusRefused
			var s statusErr
			if errors.As(err, &s) {
				status = s.Status()
			}
		}
		if _, err := w.Write(encodeAck(status)); err != nil {
			return err
		}
	}
}
