package screensession

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

// Typing for a person: the daemon sends key events on the inputs channel of the person's own viewer, as if the
// person pressed the keys. It is how a password the browser never sees is typed on a console that has no clipboard
// sharing (the sign-in screen). The text is never kept, logged or looked at beyond mapping each character to a key.

var (
	// ErrNoViewer is returned when no person's viewer has its inputs channel connected.
	ErrNoViewer = errors.New("no viewer of this screen has its keyboard connected")
	// ErrBusy is returned when the viewer is in the middle of a message, or the screen is slow: try again.
	ErrBusy = errors.New("the keyboard is busy: try again")
)

// injector is the way into one inputs channel: the viewer's bytes and ours go through mu, one whole message
// at a time, so the two never mix.
type injector struct {
	mu     sync.Mutex
	sn     *inputSniffer
	mini   bool
	front  net.Conn
	serial uint64

	// The framing is the server's choice: the mini header is used when both sides offer it, and the server's
	// reply says what it offers. The reply comes before the viewer's ticket, so the sniffer is still at the start.
	clientMini bool
	clientAuth bool
	learned    bool // only the down pump touches learned and rb
	replyMini  atomic.Int32
	rb         []byte
}

// learn reads the server's link reply (on its way to the viewer) once, to know the header the inputs channel uses.
// It takes no lock the viewer's pump holds (that one waits for the screen, which may be waiting for this pump): the
// answer is handed over in an atomic and used by the next thing that holds mu.
func (j *injector) learn(b []byte) {
	if j.learned {
		return
	}
	j.rb = append(j.rb, b...)
	if len(j.rb) < 16 {
		return
	}
	size := int(binary.LittleEndian.Uint32(j.rb[12:16]))
	if size < 4+spice.PubKeyBytes+12 || size > 1<<16 { // not a reply (too short for one)
		j.learned, j.rb = true, nil
		return
	}
	if len(j.rb) < 16+size {
		return
	}
	if r, err := spice.DecodeLinkReply(j.rb[16 : 16+size]); err == nil {
		v := int32(8)
		if j.clientMini && spice.HasCap(r.CommonCaps, spice.CommonCapMiniHeader) {
			v |= 1
		}
		// With auth selection the viewer sends the chosen mechanism (4 bytes) before the ticket.
		if j.clientAuth && spice.HasCap(r.CommonCaps, spice.CommonCapProtocolAuthSelection) {
			v |= 2
		}
		j.replyMini.Store(v)
	}
	j.learned, j.rb = true, nil
}

// apply takes over what learn found out. mu is held.
func (j *injector) apply() {
	if v := j.replyMini.Swap(0); v != 0 {
		j.mini = v&1 != 0
		j.sn.mini = j.mini
		if v&2 != 0 && j.sn.skip == spice.TicketBytes {
			j.sn.skip += 4
		}
	}
}

// forward passes what the viewer sent on to the screen.
func (j *injector) forward(front net.Conn, b []byte, seen func([]byte)) error {
	if j == nil {
		seen(b)
		_, err := front.Write(b)
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.apply()
	seen(b)
	_, err := front.Write(b)
	return err
}

// idle says whether the viewer's stream is between two messages.
func (j *injector) idle() bool {
	s := j.sn
	return s.skip == 0 && s.body == 0 && len(s.hdr) == 0 && !s.lost
}

func (j *injector) send(typ uint16, body []byte) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.apply()
	if !j.idle() || j.front == nil {
		return ErrBusy
	}
	j.serial++
	// A screen that stops reading must not hold the viewer's own keys: the write has a deadline.
	_ = j.front.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_, err := j.front.Write(spice.Marshal(typ, body, j.serial, j.mini))
	_ = j.front.SetWriteDeadline(time.Time{})
	return err
}

// typeKeys is what a key press needs: the physical key and whether Shift is held.
type typeKey struct {
	code  string
	shift bool
}

// KeysFor maps a character to the key that types it on the US, JIS and German layouts alike. It knows the
// characters of the console sign-in password and no others (ok is false for any other).
func KeysFor(c rune) (code string, shift, ok bool) {
	switch {
	case c >= 'a' && c <= 'x':
		return "Key" + string(c-32), false, true
	case c >= 'A' && c <= 'X':
		return "Key" + string(c), true, true
	case c >= '0' && c <= '9':
		return "Digit" + string(c), false, true
	case c == '.':
		return "Period", false, true
	}
	return "", false, false
}

// TypeText types text as the person's keystrokes into the viewer's inputs channel, with every key released at the
// end. The text is not kept. It fails with ErrNoViewer when no person's viewer has its keyboard connected.
func (s *Session) TypeText(text string, gap time.Duration) (err error) {
	j := s.inj.Load()
	if j == nil || s.watch {
		return ErrNoViewer
	}
	var keys []typeKey
	for _, c := range text {
		code, shift, ok := KeysFor(c)
		if !ok {
			return errors.New("a character that cannot be typed on every layout")
		}
		keys = append(keys, typeKey{code, shift})
	}
	var held []uint16
	defer func() { // whatever happens, nothing stays pressed
		for i := len(held) - 1; i >= 0; i-- {
			if e := j.send(spice.MsgcInputsKeyUp, spice.EncodeKey(spice.KeyUpCode(held[i]))); e != nil && err == nil && !errors.Is(e, io.ErrClosedPipe) {
				err = e
			}
		}
	}()
	press := func(code string, down bool) error {
		sc, ok := spice.Scancode(code)
		if !ok {
			return errors.New("an unmapped key")
		}
		if down {
			if err := j.send(spice.MsgcInputsKeyDown, spice.EncodeKey(spice.KeyDownCode(sc))); err != nil {
				return err
			}
			held = append(held, sc)
			return nil
		}
		if err := j.send(spice.MsgcInputsKeyUp, spice.EncodeKey(spice.KeyUpCode(sc))); err != nil {
			return err
		}
		held = held[:len(held)-1]
		return nil
	}
	for _, k := range keys {
		// A busy channel is waited out, a little: the viewer sends its own messages between ours.
		try := func(f func() error) error {
			var e error
			for n := 0; n < 50; n++ {
				if e = f(); !errors.Is(e, ErrBusy) {
					return e
				}
				time.Sleep(5 * time.Millisecond)
			}
			return e
		}
		if k.shift {
			if err := try(func() error { return press("ShiftLeft", true) }); err != nil {
				return err
			}
		}
		if err := try(func() error { return press(k.code, true) }); err != nil {
			return err
		}
		if err := try(func() error { return press(k.code, false) }); err != nil {
			return err
		}
		if k.shift {
			if err := try(func() error { return press("ShiftLeft", false) }); err != nil {
				return err
			}
		}
		time.Sleep(gap)
	}
	return nil
}
