package screensession

import (
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

// PersonWindow is how long a person who has used the keyboard or the mouse
// on a screen counts as using it. The daemon refuses an AI client's take-over
// of a screen in that time, whatever the client says the person agreed to.
const PersonWindow = 60 * time.Second

// inputSniffer finds out whether the bytes a viewer sent on an inputs channel
// hold a key or mouse event. It is not a SPICE parser: it follows only the
// framing (the ticket after the link message, then a header and a body, again
// and again) to see each message's type, because the channel also carries
// acknowledgements and pongs that a viewer sends by itself, and those are not
// a person.
type inputSniffer struct {
	mini bool
	// skip is the ticket still to come; after it, messages.
	skip int
	hdr  []byte
	body uint32 // bytes of the current message's body still to skip
	// lost is set when the framing makes no sense: from then on every message
	// from the viewer counts (a person who can't be told apart from noise is
	// treated as a person; the window is short).
	lost bool
}

func newInputSniffer(lm spice.LinkMess) *inputSniffer {
	return &inputSniffer{mini: spice.HasCap(lm.CommonCaps, spice.CommonCapMiniHeader), skip: spice.TicketBytes}
}

// isInput says whether a message type is a key or a mouse event. The
// modifiers message is not one: a viewer sends the lock keys' state by itself,
// when it gets the focus.
func isInput(t uint16) bool {
	switch t {
	case spice.MsgcInputsKeyDown, spice.MsgcInputsKeyUp, spice.MsgcInputsKeyScancode,
		spice.MsgcInputsMouseMotion, spice.MsgcInputsMousePosition, spice.MsgcInputsMousePress, spice.MsgcInputsMouseRelease:
		return true
	}
	return false
}

// feed takes the next bytes the viewer sent and says whether a message among
// them is an input event.
func (s *inputSniffer) feed(b []byte) bool {
	if s.lost {
		return len(b) > 0
	}
	found := false
	for len(b) > 0 {
		if s.skip > 0 {
			n := min(s.skip, len(b))
			s.skip -= n
			b = b[n:]
			continue
		}
		if s.body > 0 {
			n := int(min(uint32(len(b)), s.body))
			s.body -= uint32(n)
			b = b[n:]
			continue
		}
		need := spice.HeaderLen(s.mini) - len(s.hdr)
		n := min(need, len(b))
		s.hdr = append(s.hdr, b[:n]...)
		b = b[n:]
		if len(s.hdr) < spice.HeaderLen(s.mini) {
			break
		}
		h, err := spice.DecodeHeader(s.hdr, s.mini)
		s.hdr = s.hdr[:0]
		if err != nil || (!s.mini && h.SubList != 0) {
			s.lost = true
			return true
		}
		if isInput(h.Type) {
			found = true
		}
		s.body = h.Size
	}
	return found
}

// RecentInput says whether a person has been at a session of that kind on the
// machine within d: used the keyboard or the mouse, opened the session or
// connected a channel to it.
func (m *Manager) RecentInput(env, machine string, kind api.ScreenKind, d time.Duration) bool {
	now := m.o.Now()
	for _, s := range m.snapshot() {
		if s.watch || s.env != env || s.machine != machine || s.screen.Kind() != kind {
			continue
		}
		if t := s.lastInput.Load(); t != 0 && now.Sub(time.Unix(0, t)) < d {
			return true
		}
	}
	return false
}
