package client

import (
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

// ---- guest agent (spice-vdagent), spoken over the main channel ----

const (
	clientAgentTokens = 10
	// maxAgentQueue bounds the bytes waiting for the agent's tokens.
	maxAgentQueue = 3 << 20
)

func (c *Client) agentCaps() []uint32 {
	bits := []int{spice.AgentCapMonitorsConfig, spice.AgentCapReply, spice.AgentCapSparseMonitors, spice.AgentCapMonitorsConfigPosition}
	c.mu.Lock()
	clip := c.clipboardOn
	c.mu.Unlock()
	if clip {
		// By demand is what every viewer announces; the plain bit is what a server that was written from the
		// older text (the compositor's) wants to see beside it.
		bits = append(bits, spice.AgentCapClipboard, spice.AgentCapClipboardByDemand)
	}
	if c.opt.TextInput {
		bits = append(bits, spice.AgentCapTextInput, spice.AgentCapTextOrder)
	}
	return spice.CapWords(bits...)
}

func (c *Client) agentStart(ch *channel, serverTokens uint32) {
	c.mu.Lock()
	c.agentConnected = true
	c.agentCapsSeen = false
	c.agentTokens = serverTokens
	c.agentBuf, c.agentHdr = nil, nil
	c.agentQ, c.agentQBytes = nil, 0
	c.mu.Unlock()
	c.resetTextOrder()
	c.logf("agent connected, tokens %d", serverTokens)
	_ = ch.send(spice.MsgcMainAgentStart, spice.EncodeU32(clientAgentTokens))
	_ = c.agentSend(spice.AgentMsgAnnounceCapabilities, spice.EncodeAgentCaps(true, c.agentCaps()))
	if c.opt.OnAgent != nil {
		c.opt.OnAgent(true)
	}
}

// agentSend queues one agent message, chunked to AgentMaxData, and sends as
// many chunks as the server's tokens allow. The rest goes out as tokens arrive.
func (c *Client) agentSend(typ uint32, data []byte) error {
	msg := spice.AgentMessage(typ, data)
	c.mu.Lock()
	if !c.agentConnected {
		c.mu.Unlock()
		return errors.New("guest agent not connected")
	}
	if c.agentQBytes+len(msg) > maxAgentQueue {
		c.mu.Unlock()
		return errors.New("guest agent is not keeping up")
	}
	c.agentQBytes += len(msg)
	for len(msg) > 0 {
		n := min(len(msg), spice.AgentMaxData)
		c.agentQ = append(c.agentQ, msg[:n:n])
		msg = msg[n:]
	}
	c.mu.Unlock()
	return c.agentFlush()
}

func (c *Client) agentFlush() error {
	c.agentFlushMu.Lock()
	defer c.agentFlushMu.Unlock()
	for {
		c.mu.Lock()
		if len(c.agentQ) == 0 || c.agentTokens == 0 || c.mainCh == nil {
			c.mu.Unlock()
			return nil
		}
		chunk := c.agentQ[0]
		c.agentQ[0] = nil
		c.agentQ = c.agentQ[1:]
		c.agentQBytes = max(0, c.agentQBytes-len(chunk))
		c.agentTokens--
		ch := c.mainCh
		c.mu.Unlock()
		if err := ch.send(spice.MsgcMainAgentData, chunk); err != nil {
			return err
		}
	}
}

func (c *Client) agentData(ch *channel, chunk []byte) error {
	c.mu.Lock()
	c.agentBuf = append(c.agentBuf, chunk...)
	var done [][]byte
	var types []uint32
	for {
		if c.agentHdr == nil {
			if len(c.agentBuf) < spice.AgentHeaderLen {
				break
			}
			h, err := spice.DecodeAgentHeader(c.agentBuf)
			if err != nil || h.Size > spice.MaxAgentMessage {
				c.mu.Unlock()
				return &Error{Code: CodeProtocol, Message: "the guest agent sent a message that is too large", Err: err}
			}
			c.agentHdr = &h
			c.agentBuf = c.agentBuf[spice.AgentHeaderLen:]
		}
		if uint32(len(c.agentBuf)) < c.agentHdr.Size {
			break
		}
		done = append(done, append([]byte(nil), c.agentBuf[:c.agentHdr.Size]...))
		types = append(types, c.agentHdr.Type)
		c.agentBuf = c.agentBuf[c.agentHdr.Size:]
		c.agentHdr = nil
	}
	// A partial message that grows without end is cut off by the size check
	// above (the header gives the size); a buffer larger than that is a bug.
	c.mu.Unlock()
	// give the token back
	if err := ch.send(spice.MsgcMainAgentToken, spice.EncodeU32(1)); err != nil {
		return err
	}
	for i, d := range done {
		c.agentMessage(types[i], d)
	}
	return nil
}

func (c *Client) agentMessage(typ uint32, d []byte) {
	switch typ {
	case spice.AgentMsgAnnounceCapabilities:
		req, caps, err := spice.DecodeAgentCaps(d)
		if err != nil {
			return
		}
		c.mu.Lock()
		c.agentGuestCaps = caps
		c.agentCapsSeen = true
		c.mu.Unlock()
		c.logf("agent caps %x", caps)
		if req {
			_ = c.agentSend(spice.AgentMsgAnnounceCapabilities, spice.EncodeAgentCaps(false, c.agentCaps()))
		}
		if c.opt.OnAgent != nil {
			c.opt.OnAgent(true)
		}
	case spice.AgentMsgReply:
		c.logf("agent reply %x", d)
	case spice.AgentMsgClipboardGrab:
		c.guestGrab(d)
	case spice.AgentMsgClipboardRequest:
		c.guestRequest(d)
	case spice.AgentMsgClipboard:
		c.guestClipboard(d)
	case spice.AgentMsgClipboardRelease:
	case spice.AgentMsgTextAck:
		if n, err := spice.DecodeTextAck(d); err != nil {
			c.logf("bad text acknowledgement: %v", err)
		} else if c.textOrderOn() {
			c.textAcked(n)
		}
	case spice.AgentMsgTextCursorRect:
		if !c.opt.TextInput || !c.guestHas(spice.AgentCapTextInput) {
			return
		}
		r, err := spice.DecodeCursorRect(d)
		if err != nil {
			c.logf("bad cursor rect: %v", err)
			return
		}
		if c.opt.OnCursorRect != nil {
			c.opt.OnCursorRect(r)
		}
	default:
		c.logf("agent message type %d (%d bytes) ignored", typ, len(d))
	}
}

func (c *Client) guestHas(bit int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return spice.HasCap(c.agentGuestCaps, bit)
}

// AgentInfo reports whether a guest agent is connected and can resize.
func (c *Client) AgentInfo() (connected, canResize bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.agentConnected, c.agentConnected && (spice.HasCap(c.agentGuestCaps, spice.AgentCapMonitorsConfig) || spice.HasCap(c.agentGuestCaps, spice.AgentCapResizeHint))
}

// AgentCapsKnown says whether the guest's agent has announced what it can do. The agent is connected before that (the
// capabilities follow a moment later), and until then "can't resize" and "can't share the clipboard" are not yet true.
func (c *Client) AgentCapsKnown() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.agentConnected && c.agentCapsSeen
}

// The smallest display size Resize asks for: what the guest's SPICE server and compositor take (spiceserver/main_chan.go, 320 by
// 200), and what the page asks for as its minimum (web/src/screen/geometry.ts). minsize_test.go keeps the three equal.
const (
	MinResizeW = 320
	MinResizeH = 200
)

// Resize asks the guest (through spice-vdagent) to change the display size.
func (c *Client) Resize(w, h int) error {
	connected, can := c.AgentInfo()
	if !connected || !can {
		return errors.New("guest agent not available: cannot resize")
	}
	if w < MinResizeW || h < MinResizeH || w > spice.MaxSurfaceDim || h > spice.MaxSurfaceDim {
		return fmt.Errorf("resize %dx%d out of range", w, h)
	}
	// The position flag only means something to an agent that announced it; QEMU's vdagentd 0.22 doesn't.
	var flags uint32
	if c.guestHas(spice.AgentCapMonitorsConfigPosition) {
		flags = spice.AgentMonitorsFlagUsePos
	}
	c.logf("asking the guest agent for a %dx%d screen", w, h)
	body := spice.EncodeAgentMonitorsConfig(flags, []spice.AgentMonitor{{Width: uint32(w), Height: uint32(h), Depth: 32}})
	err := c.agentSend(spice.AgentMsgMonitorsConfig, body)
	// QEMU gives the monitors config of a virtio-gpu machine to the device and not to the agent: an agent that
	// announced the private hint is told the size as well, in a message that reaches it.
	if err == nil && c.guestHas(spice.AgentCapResizeHint) {
		err = c.agentSend(spice.AgentMsgResizeHint, spice.EncodeResizeHint(uint32(w), uint32(h)))
	}
	return err
}

// ---- clipboard (text only, off until the user turns it on) ----

// ErrNoClipboard says why the clipboard can't be shared.
var ErrNoClipboard = errors.New("the guest agent does not support clipboard sharing")

// ClipboardSupported reports whether the guest agent can share the clipboard.
func (c *Client) ClipboardSupported() bool {
	connected, _ := c.AgentInfo()
	return connected && c.guestHas(spice.AgentCapClipboardByDemand)
}

// TextInputSupported reports whether both sides announced the private
// text-input capability.
func (c *Client) TextInputSupported() bool {
	connected, _ := c.AgentInfo()
	return connected && c.opt.TextInput && c.guestHas(spice.AgentCapTextInput)
}

// SetClipboard turns clipboard sharing on or off for this session. Turning
// it on announces the capability to the guest; turning it off releases what
// the guest was told about and forgets the text.
func (c *Client) SetClipboard(on bool) error {
	c.mu.Lock()
	was := c.clipboardOn
	c.clipboardOn = on
	if !on {
		c.clipText, c.clipOffered = "", false
	}
	connected := c.agentConnected
	c.mu.Unlock()
	if was == on || !connected {
		return nil
	}
	if err := c.agentSend(spice.AgentMsgAnnounceCapabilities, spice.EncodeAgentCaps(false, c.agentCaps())); err != nil {
		return err
	}
	if !on && c.guestHas(spice.AgentCapClipboardByDemand) {
		return c.agentSend(spice.AgentMsgClipboardRelease, spice.EncodeClipboardRelease(c.clipSel()))
	}
	return nil
}

func (c *Client) clipSel() spice.ClipboardSel { return false } // we never announce the selection capability

// ClipboardSend offers text to the guest: the guest asks for it when
// something there pastes.
func (c *Client) ClipboardSend(text string) error {
	if len(text) > spice.MaxClipboardText || !utf8.ValidString(text) {
		return fmt.Errorf("clipboard text must be UTF-8 and at most %d bytes", spice.MaxClipboardText)
	}
	c.mu.Lock()
	on := c.clipboardOn
	c.mu.Unlock()
	if !on {
		return errors.New("clipboard sharing is off")
	}
	if !c.ClipboardSupported() {
		return ErrNoClipboard
	}
	c.mu.Lock()
	c.clipText, c.clipOffered = text, true
	c.mu.Unlock()
	return c.agentSend(spice.AgentMsgClipboardGrab, spice.EncodeClipboardGrab(c.clipSel(), spice.ClipboardUTF8Text))
}

// guestGrab: the guest has new clipboard contents. If it has text, ask for it.
func (c *Client) guestGrab(d []byte) {
	c.mu.Lock()
	on := c.clipboardOn
	c.mu.Unlock()
	if !on {
		return
	}
	types, err := spice.DecodeClipboardGrab(c.clipSel(), d)
	if err != nil {
		return
	}
	for _, t := range types {
		if t == spice.ClipboardUTF8Text {
			// The guest owns the clipboard now, so what we offered is stale.
			c.mu.Lock()
			c.clipText, c.clipOffered = "", false
			c.mu.Unlock()
			if err := c.agentSend(spice.AgentMsgClipboardRequest, spice.EncodeClipboardRequest(c.clipSel(), spice.ClipboardUTF8Text)); err != nil {
				c.logf("clipboard request: %v", err)
			}
			return
		}
	}
}

// guestRequest: something in the guest pastes our text.
func (c *Client) guestRequest(d []byte) {
	t, err := spice.DecodeClipboardRequest(c.clipSel(), d)
	if err != nil {
		return
	}
	c.mu.Lock()
	on, text, offered := c.clipboardOn, c.clipText, c.clipOffered
	c.mu.Unlock()
	if !on || !offered || t != spice.ClipboardUTF8Text {
		// nothing to give (or not that type): an empty answer of type none
		_ = c.agentSend(spice.AgentMsgClipboard, spice.EncodeClipboardData(c.clipSel(), spice.ClipboardNone, nil))
		return
	}
	if err := c.agentSend(spice.AgentMsgClipboard, spice.EncodeClipboardData(c.clipSel(), spice.ClipboardUTF8Text, []byte(text))); err != nil {
		c.logf("clipboard data: %v", err)
	}
}

// guestClipboard: text the guest sent after our request.
func (c *Client) guestClipboard(d []byte) {
	c.mu.Lock()
	on := c.clipboardOn
	c.mu.Unlock()
	if !on {
		return
	}
	typ, data, err := spice.DecodeClipboardData(c.clipSel(), d)
	if err != nil || typ != spice.ClipboardUTF8Text {
		return
	}
	if len(data) > spice.MaxClipboardText || !utf8.Valid(data) {
		c.logf("clipboard text from the guest refused: %d bytes or not UTF-8", len(data))
		return
	}
	if c.opt.OnClipboard != nil {
		c.opt.OnClipboard(string(data))
	}
}

// ---- private text input (desktop screens only) ----

func (c *Client) textInput() error {
	if !c.TextInputSupported() {
		return errors.New("the guest does not support text input")
	}
	return nil
}

// TextPreedit shows composition text in the focused guest text field. begin
// and end are byte offsets of the cursor in text (-1 hides it); empty text
// clears the preedit.
func (c *Client) TextPreedit(begin, end int, text string) error {
	if err := c.textInput(); err != nil {
		return err
	}
	b, err := spice.EncodeTextPreedit(int32(begin), int32(end), text)
	if err != nil {
		return err
	}
	return c.sendText(spice.AgentMsgTextPreedit, b)
}

// TextCommit inserts text into the focused guest text field.
func (c *Client) TextCommit(text string) error {
	if err := c.textInput(); err != nil {
		return err
	}
	b, err := spice.EncodeTextCommit(text)
	if err != nil {
		return err
	}
	return c.sendText(spice.AgentMsgTextCommit, b)
}
