package sharedconsole

import (
	"errors"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

// The guest agent's channel (VD agent messages inside the main channel's AGENT_DATA) is a byte stream of framed messages. The daemon
// owns the machine's end of it, and a viewer's main channel gets its own end: so that a viewer that comes and goes does not leave the
// machine's agent in the middle of a message, and the machine's flow control (tokens) is the daemon's, not whichever viewer is there.

const (
	// agentWindow is how many AGENT_DATA messages each side may have outstanding to the other: the daemon's own window towards the machine
	// (it gives a token back the moment it has dealt with a message) and the window it gives a viewer.
	agentWindow = 10
	// maxAgentQueue bounds the bytes that wait for the machine's tokens (a viewer's clipboard that the agent has not taken yet).
	maxAgentQueue = 3 << 20
	// maxViewerQueue bounds what waits for a viewer to read it, and the number of messages: a viewer that does not read is ended, it
	// never holds the machine's main channel back.
	maxViewerQueue    = 4 << 20
	maxViewerMessages = 4096

	// agentMsgClientDisconnected is VD_AGENT_CLIENT_DISCONNECTED: what QEMU's SPICE server tells the guest's agent when its client goes.
	// The daemon's own client stays, so the daemon says it when a viewer leaves.
	agentMsgClientDisconnected uint32 = 13
)

var errAgentTooLarge = errors.New("the guest agent's message is too large")

// agentParser follows a stream of agent messages without keeping them: it knows where a message starts.
type agentParser struct {
	hdr    [spice.AgentHeaderLen]byte
	n      int    // bytes of the header read
	remain uint32 // bytes of the body to come
}

func (p *agentParser) idle() bool { return p.n == 0 && p.remain == 0 }

func (p *agentParser) reset() { p.n, p.remain = 0, 0 }

// feed takes the next bytes of the stream. first is the offset in b of the first byte that starts a message (-1 if none does).
func (p *agentParser) feed(b []byte) (first int, err error) {
	first = -1
	for i := 0; i < len(b); {
		if p.remain > 0 {
			k := min(uint32(len(b)-i), p.remain)
			i += int(k)
			p.remain -= k
			continue
		}
		if p.n == 0 && first < 0 {
			first = i
		}
		k := min(spice.AgentHeaderLen-p.n, len(b)-i)
		copy(p.hdr[p.n:], b[i:i+k])
		p.n += k
		i += k
		if p.n == spice.AgentHeaderLen {
			h, err := spice.DecodeAgentHeader(p.hdr[:])
			if err != nil || h.Size > spice.MaxAgentMessage {
				return first, errAgentTooLarge
			}
			p.remain = h.Size
			p.n = 0
		}
	}
	return first, nil
}

// agentAssembler puts a viewer's chunks together into whole messages, so that only whole ones reach the machine.
type agentAssembler struct {
	buf []byte
	hdr *spice.AgentHeader
}

// add takes a chunk and returns the messages (header and data) that it completed.
func (a *agentAssembler) add(chunk []byte) ([][]byte, error) {
	a.buf = append(a.buf, chunk...)
	var out [][]byte
	for {
		if a.hdr == nil {
			if len(a.buf) < spice.AgentHeaderLen {
				return out, nil
			}
			h, err := spice.DecodeAgentHeader(a.buf)
			if err != nil || h.Size > spice.MaxAgentMessage {
				return out, errAgentTooLarge
			}
			a.hdr = &h
		}
		total := spice.AgentHeaderLen + int(a.hdr.Size)
		if len(a.buf) < total {
			return out, nil
		}
		out = append(out, append([]byte(nil), a.buf[:total]...))
		a.buf = a.buf[total:]
		a.hdr = nil
		if len(a.buf) == 0 {
			a.buf = nil
		}
	}
}
