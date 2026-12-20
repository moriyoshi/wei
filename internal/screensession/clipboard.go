package screensession

import (
	"encoding/binary"
	"sync"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

// What the daemon knows about a person's clipboard sharing, and no more than
// the kind of message: the text itself is never looked at, kept or logged.
//
// A browser's viewer offers its clipboard to the machine as an agent message
// on the main channel (a "grab", and later the data when the machine asks). On
// a desktop the guest agent's compositor takes those offers and can tell a
// person's text from a program's. On a VM console the machine's own agent (in
// QEMU) takes them, and only says "text", so what the daemon can do is to
// remember whether a viewer offered something since the clipboard was last
// cleared, and clear it only then (mcpscreen.ClipboardWitness).

// PersonMayHaveOffered says whether a person's viewer of the machine's screen
// may have put text on the machine's clipboard since the clipboard was last
// cleared (ClipboardCleared). It says yes when the daemon does not know: no
// viewer has been seen since the daemon started and nothing was cleared.
func (m *Manager) PersonMayHaveOffered(env, machine string) bool {
	m.clipMu.Lock()
	defer m.clipMu.Unlock()
	k := env + "/" + machine
	// What the answer was based on: ClipboardCleared counts only if no viewer
	// offered since, so an offer during the clearing is not forgotten.
	m.clipAsked[k] = m.clipGen[k]
	return !m.clipClean[k]
}

// ClipboardCleared says that the machine's clipboard has been cleared, after a
// PersonMayHaveOffered. It counts unless a viewer offered text since.
func (m *Manager) ClipboardCleared(env, machine string) {
	m.clipMu.Lock()
	defer m.clipMu.Unlock()
	k := env + "/" + machine
	if m.clipGen[k] == m.clipAsked[k] {
		m.clipClean[k] = true
	}
}

// personOffered notes that a viewer of the machine offered a clipboard.
func (m *Manager) personOffered(env, machine string) {
	m.clipMu.Lock()
	defer m.clipMu.Unlock()
	k := env + "/" + machine
	m.clipGen[k]++
	m.clipClean[k] = false
}

type clipState struct {
	clipMu    sync.Mutex
	clipClean map[string]bool   // machine -> known clean since the last clearing
	clipGen   map[string]uint64 // machine -> offers seen
	clipAsked map[string]uint64 // machine -> offers seen when PersonMayHaveOffered last answered
}

// clipSniffer finds the clipboard offers in what a viewer sends on a main
// channel. Like inputSniffer it follows only the framing: the ticket after the
// link message, then a header and a body, again and again. In a message of the
// "agent data" type it follows the stream of the agent protocol (a 20-byte
// header and a body, which may be cut into several data messages) to see each
// message's type, and keeps nothing of any body.
type clipSniffer struct {
	mini bool
	skip int
	hdr  []byte
	// the body of the current channel message
	body  uint32
	agent bool // that body is agent data
	// the agent stream: the header of the current agent message, then its body still to skip
	ahdr  []byte
	abody uint32
	lost  bool
}

func newClipSniffer(lm spice.LinkMess) *clipSniffer {
	return &clipSniffer{mini: spice.HasCap(lm.CommonCaps, spice.CommonCapMiniHeader), skip: spice.TicketBytes}
}

// isOffer says whether an agent message type is a clipboard offer: the grab,
// or the data itself.
func isOffer(t uint32) bool {
	return t == spice.AgentMsgClipboardGrab || t == spice.AgentMsgClipboard
}

// feed takes the next bytes the viewer sent and says whether a clipboard offer
// is among them. When the framing makes no sense it says yes: no offer may go
// unseen.
func (s *clipSniffer) feed(b []byte) bool {
	if s.lost {
		return len(b) > 0
	}
	found := false
	for len(b) > 0 {
		switch {
		case s.skip > 0:
			n := min(s.skip, len(b))
			s.skip -= n
			b = b[n:]
		case s.body > 0:
			n := int(min(uint32(len(b)), s.body))
			if s.agent && s.agentFeed(b[:n], &found) {
				s.lost = true
				return true
			}
			s.body -= uint32(n)
			b = b[n:]
		default:
			need := spice.HeaderLen(s.mini) - len(s.hdr)
			n := min(need, len(b))
			s.hdr = append(s.hdr, b[:n]...)
			b = b[n:]
			if len(s.hdr) < spice.HeaderLen(s.mini) {
				return found
			}
			h, err := spice.DecodeHeader(s.hdr, s.mini)
			s.hdr = s.hdr[:0]
			if err != nil || (!s.mini && h.SubList != 0) {
				s.lost = true
				return true
			}
			s.body = h.Size
			s.agent = h.Type == spice.MsgcMainAgentData
		}
	}
	return found
}

// agentFeed follows the agent stream through a piece of agent data. It says
// whether the stream makes no sense.
func (s *clipSniffer) agentFeed(b []byte, found *bool) (lost bool) {
	for len(b) > 0 {
		if s.abody > 0 {
			n := int(min(uint32(len(b)), s.abody))
			s.abody -= uint32(n)
			b = b[n:]
			continue
		}
		n := min(spice.AgentHeaderLen-len(s.ahdr), len(b))
		s.ahdr = append(s.ahdr, b[:n]...)
		b = b[n:]
		if len(s.ahdr) < spice.AgentHeaderLen {
			return false
		}
		// protocol u32, type u32, opaque u64, size u32
		typ := binary.LittleEndian.Uint32(s.ahdr[4:])
		s.abody = binary.LittleEndian.Uint32(s.ahdr[16:])
		s.ahdr = s.ahdr[:0]
		if s.abody > 1<<26 { // the agent protocol's own limit is far below this
			return true
		}
		if isOffer(typ) {
			*found = true
		}
	}
	return false
}
