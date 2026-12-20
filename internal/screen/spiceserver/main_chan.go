package spiceserver

import (
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/moriyoshi/wei/internal/screen/compositor"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

const (
	// maxAgentMessage is the largest reassembled agent message: a clipboard of
	// the largest size and its header.
	maxAgentMessage = spice.MaxClipboardText + 64
	maxAgentQueue   = 4<<20 + 64 // bytes of agent messages waiting for client tokens
	clipRequestWait = 3 * time.Second
	clipTypeUTF8    = spice.ClipboardUTF8Text
)

var errAgentQueueFull = errors.New("agent message queue is full")

var guestAgentCaps = spice.CapWords(spice.AgentCapMonitorsConfig, spice.AgentCapReply, spice.AgentCapSparseMonitors,
	spice.AgentCapClipboard, spice.AgentCapClipboardByDemand, spice.AgentCapTextInput, spice.AgentCapTextOrder)

type mainChan struct {
	s  *session
	ch *channel

	// reader goroutine only
	agentBuf  []byte
	agentNeed int
	consumed  int

	amu         sync.Mutex // everything below
	agentOn     bool       // the client started its agent connection
	agentTokens int        // tokens the client gave us for agent data to it
	agentQ      [][]byte
	agentQBytes int
	clientCaps  []uint32 // agent capabilities the client announced
	texts       uint32   // preedit and commit messages dealt with in this agent connection (cap 49)

	clipWait chan []byte // the reply to the one outstanding clipboard request
	clipMu   sync.Mutex  // one request at a time
	tiLast   compositor.TextInputState
	tiSend   sync.Mutex // reading the state and sending it, as one step
}

func newMainChan(s *session, ch *channel) *mainChan { return &mainChan{s: s, ch: ch} }

func (m *mainChan) start() {
	mode, agent := spice.MouseModeClient, uint32(1)
	if m.s.srv.opt.ReadOnly {
		mode, agent = spice.MouseModeServer, 0
	}
	_ = m.ch.send(spice.MsgMainInit, spice.MainInit{
		SessionID:           m.s.id,
		DisplayChannelsHint: 1,
		SupportedMouseModes: uint32(mode),
		CurrentMouseMode:    uint32(mode),
		AgentConnected:      agent,
		AgentTokens:         agentTokensGranted,
		MultiMediaTime:      uint32(time.Now().UnixMilli()),
	}.Encode())
}

const agentTokensGranted = 64

func (m *mainChan) handle(typ uint16, body []byte) error {
	if m.s.srv.opt.ReadOnly {
		return m.handleReadOnly(typ)
	}
	switch typ {
	case spice.MsgcMainClientInfo, spice.MsgcMainMigrateConnected, spice.MsgcMainMigrateConnectError:
	case spice.MsgcMainAttachChannels:
		list := []spice.ChannelID{{Type: spice.ChannelDisplay}, {Type: spice.ChannelInputs}, {Type: spice.ChannelCursor}}
		if m.s.srv.hasAudio() {
			list = append(list, spice.ChannelID{Type: spice.ChannelPlayback})
		}
		return m.ch.send(spice.MsgMainChannelsList, spice.ChannelsList{Channels: list}.Encode())
	case spice.MsgcMainMouseModeRequest:
		// only client mode (absolute positions) is supported
		return m.ch.send(spice.MsgMainMouseMode, spice.MouseMode{Supported: spice.MouseModeClient, Current: spice.MouseModeClient}.Encode())
	case spice.MsgcMainAgentStart:
		n, err := spice.DecodeU32(body)
		if err != nil {
			return err
		}
		m.amu.Lock()
		m.agentOn = true
		m.texts = 0
		m.agentTokens = int(min(n, 1024))
		m.amu.Unlock()
		return m.sendAgent(spice.AgentMsgAnnounceCapabilities, spice.EncodeAgentCaps(true, guestAgentCaps))
	case spice.MsgcMainAgentToken:
		n, err := spice.DecodeU32(body)
		if err != nil {
			return err
		}
		m.amu.Lock()
		m.agentTokens = int(min(uint32(m.agentTokens)+n, 1024))
		err = m.pumpLocked()
		m.amu.Unlock()
		return err
	case spice.MsgcMainAgentData:
		return m.agentData(body)
	default:
		// unknown main messages are ignored (forward compatibility)
	}
	return nil
}

// handleReadOnly is the whole of what a read-only viewer can say on the main
// channel: it can ask what channels there are, and what mouse mode it is in.
// Everything else (the agent's clipboard, monitors config and text input
// included) is dropped unread.
func (m *mainChan) handleReadOnly(typ uint16) error {
	switch typ {
	case spice.MsgcMainAttachChannels:
		return m.ch.send(spice.MsgMainChannelsList, spice.ChannelsList{Channels: []spice.ChannelID{
			{Type: spice.ChannelDisplay}, {Type: spice.ChannelInputs}, {Type: spice.ChannelCursor}}}.Encode())
	case spice.MsgcMainMouseModeRequest:
		return m.ch.send(spice.MsgMainMouseMode, spice.MouseMode{Supported: spice.MouseModeServer, Current: spice.MouseModeServer}.Encode())
	}
	return nil
}

// clipboardOn reports whether the viewer turned the clipboard on for this
// session: it announced the capability, and it uses requests on demand.
func (m *mainChan) clipboardOn() bool {
	m.amu.Lock()
	defer m.amu.Unlock()
	return spice.HasCap(m.clientCaps, spice.AgentCapClipboard) && spice.HasCap(m.clientCaps, spice.AgentCapClipboardByDemand)
}

func (m *mainChan) textInputOn() bool {
	m.amu.Lock()
	defer m.amu.Unlock()
	return spice.HasCap(m.clientCaps, spice.AgentCapTextInput)
}

// textOrderOn reports whether the viewer asked for text and keys to be kept in order, on top of text input.
func (m *mainChan) textOrderOn() bool {
	m.amu.Lock()
	defer m.amu.Unlock()
	return spice.HasCap(m.clientCaps, spice.AgentCapTextInput) && spice.HasCap(m.clientCaps, spice.AgentCapTextOrder)
}

// textArrived counts a preedit or a commit that arrived and, when the viewer asked for order, takes off the count
// of keys that came before it and waits for them. It returns the body and the number of messages dealt with so
// far, which is zero when the order is not kept.
func (m *mainChan) textArrived(data []byte) (body []byte, texts uint32, err error) {
	if !m.textOrderOn() {
		return data, 0, nil
	}
	keys, body, err := spice.DecodeTextOrdered(data)
	if err != nil {
		return nil, 0, err
	}
	m.amu.Lock()
	m.texts++
	texts = m.texts
	m.amu.Unlock()
	m.s.keys.wait(keys, spice.TextOrderWait, m.s.done)
	return body, texts, nil
}

// agentData reassembles chunked VD agent messages (bounded) and runs them.
func (m *mainChan) agentData(chunk []byte) error {
	m.consumed++
	if m.consumed >= agentTokensGranted/2 {
		_ = m.ch.send(spice.MsgMainAgentToken, spice.EncodeU32(uint32(m.consumed)))
		m.consumed = 0
	}
	if m.agentNeed == 0 {
		h, err := spice.DecodeAgentHeader(chunk)
		if err != nil {
			return err
		}
		if h.Size > maxAgentMessage {
			return fmt.Errorf("agent message of %d bytes", h.Size)
		}
		m.agentNeed = spice.AgentHeaderLen + int(h.Size)
		m.agentBuf = m.agentBuf[:0]
	}
	if len(m.agentBuf)+len(chunk) > m.agentNeed {
		return fmt.Errorf("agent chunk overruns message")
	}
	m.agentBuf = append(m.agentBuf, chunk...)
	if len(m.agentBuf) < m.agentNeed {
		return nil
	}
	msg := m.agentBuf
	m.agentNeed = 0
	h, _ := spice.DecodeAgentHeader(msg)
	return m.agentMessage(h.Type, msg[spice.AgentHeaderLen:])
}

func (m *mainChan) agentMessage(typ uint32, data []byte) error {
	comp := m.s.srv.comp
	switch typ {
	case spice.AgentMsgAnnounceCapabilities:
		req, caps, err := spice.DecodeAgentCaps(data)
		if err != nil {
			return err
		}
		m.amu.Lock()
		m.clientCaps = caps
		m.amu.Unlock()
		if m.textInputOn() {
			m.sendCursorRect(m.s.srv.textInputState())
		}
		if req {
			return m.sendAgent(spice.AgentMsgAnnounceCapabilities, spice.EncodeAgentCaps(false, guestAgentCaps))
		}
	case spice.AgentMsgMonitorsConfig:
		_, mons, err := spice.DecodeAgentMonitorsConfig(data)
		if err != nil {
			return err
		}
		status := uint32(0)
		if len(mons) > 0 && mons[0].Width >= 320 && mons[0].Height >= 200 && mons[0].Width <= 7680 && mons[0].Height <= 4320 &&
			int(mons[0].Width)*int(mons[0].Height) <= m.s.srv.opt.MaxPixels {
			comp.Resize(int(mons[0].Width), int(mons[0].Height))
		} else {
			status = 1
		}
		var w spice.Writer
		w.U32(spice.AgentMsgMonitorsConfig)
		w.U32(status)
		return m.sendAgent(spice.AgentMsgReply, w.B)

	case spice.AgentMsgClipboardGrab:
		if !m.clipboardOn() {
			return nil // off unless the viewer announced it
		}
		if len(data)%4 != 0 || len(data) > 64 {
			return fmt.Errorf("bad clipboard grab")
		}
		text := false
		for i := 0; i+4 <= len(data); i += 4 {
			if binary.LittleEndian.Uint32(data[i:]) == clipTypeUTF8 {
				text = true
			}
		}
		if text {
			comp.ClipboardOffer(m, m.fetchClipboard)
		} else {
			comp.ClipboardRelease(m)
		}
	case spice.AgentMsgClipboardRelease:
		if m.clipboardOn() {
			comp.ClipboardRelease(m)
		}
	case spice.AgentMsgClipboard:
		if !m.clipboardOn() {
			return nil
		}
		if len(data) < 4 {
			return fmt.Errorf("short clipboard message")
		}
		if binary.LittleEndian.Uint32(data) != clipTypeUTF8 {
			return nil
		}
		text := data[4:]
		if len(text) > spice.MaxClipboardText || !utf8.Valid(text) {
			text = nil // too large or not text: the waiting program gets nothing
		}
		m.amu.Lock()
		w := m.clipWait
		m.amu.Unlock()
		select {
		case w <- append([]byte(nil), text...):
		default:
		}
	case spice.AgentMsgClipboardRequest:
		if !m.clipboardOn() {
			return nil
		}
		if len(data) < 4 || binary.LittleEndian.Uint32(data) != clipTypeUTF8 {
			return m.sendAgent(spice.AgentMsgClipboardRelease, nil)
		}
		go m.sendGuestClipboard()

	case spice.AgentMsgTextPreedit:
		if !m.textInputOn() {
			return nil
		}
		data, _, err := m.textArrived(data)
		if err != nil {
			return fmt.Errorf("bad text input preedit: %w", err)
		}
		if len(data) < 8 || len(data)-8 > spice.MaxTextInput {
			return fmt.Errorf("bad text input preedit")
		}
		text := data[8:]
		b, e := int32(binary.LittleEndian.Uint32(data)), int32(binary.LittleEndian.Uint32(data[4:]))
		if !validIMEText(text) || b < -1 || e < -1 || int(b) > len(text) || int(e) > len(text) || (b >= 0 && e >= 0 && b > e) {
			return fmt.Errorf("bad text input preedit")
		}
		comp.IMEPreedit(string(text), b, e)
	case spice.AgentMsgTextCommit:
		if !m.textInputOn() {
			return nil
		}
		data, texts, err := m.textArrived(data)
		if err != nil {
			return fmt.Errorf("bad text input commit: %w", err)
		}
		if len(data) > spice.MaxTextInput || !validIMEText(data) {
			return fmt.Errorf("bad text input commit")
		}
		comp.IMECommit(string(data))
		if texts > 0 {
			// the commit is in the compositor's queue: a key that the viewer sends from now on comes after it
			return m.sendAgent(spice.AgentMsgTextAck, spice.EncodeTextAck(texts))
		}
	default:
		// display config, file transfer, ...: not offered
	}
	return nil
}

// validIMEText accepts UTF-8 without NUL and other control characters except
// white space.
func validIMEText(b []byte) bool {
	if !utf8.Valid(b) {
		return false
	}
	for _, r := range string(b) {
		if r == 0 || (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f {
			return false
		}
	}
	return true
}

// fetchClipboard asks the viewer for its clipboard text, for a program that
// pastes. It waits a few seconds and no longer.
func (m *mainChan) fetchClipboard() ([]byte, error) {
	m.clipMu.Lock()
	defer m.clipMu.Unlock()
	if !m.clipboardOn() {
		return nil, errors.New("clipboard is off")
	}
	ch := make(chan []byte, 1)
	m.amu.Lock()
	m.clipWait = ch
	m.amu.Unlock()
	defer func() { m.amu.Lock(); m.clipWait = nil; m.amu.Unlock() }()
	var w spice.Writer
	w.U32(clipTypeUTF8)
	if err := m.sendAgent(spice.AgentMsgClipboardRequest, w.B); err != nil {
		return nil, err
	}
	select {
	case b := <-ch:
		if b == nil {
			return nil, errors.New("no text")
		}
		return b, nil
	case <-time.After(clipRequestWait):
		return nil, errors.New("the viewer did not send its clipboard")
	}
}

// sendGuestClipboard answers a request for the guest's clipboard.
func (m *mainChan) sendGuestClipboard() {
	text, err := m.s.srv.comp.ClipboardGet(false)
	if err != nil || len(text) > spice.MaxClipboardText {
		_ = m.sendAgent(spice.AgentMsgClipboardRelease, nil)
		return
	}
	var w spice.Writer
	w.U32(clipTypeUTF8)
	w.B = append(w.B, text...)
	if err := m.sendAgent(spice.AgentMsgClipboard, w.B); err != nil {
		m.s.srv.opt.Logf("spice clipboard: %v", err)
	}
}

// clipboardEvent tells the viewer that a guest program took the clipboard.
func (m *mainChan) clipboardEvent(ev compositor.ClipboardEvent) {
	if ev.Primary || !m.clipboardOn() {
		return
	}
	if ev.HasText {
		var w spice.Writer
		w.U32(clipTypeUTF8)
		_ = m.sendAgent(spice.AgentMsgClipboardGrab, w.B)
	} else {
		_ = m.sendAgent(spice.AgentMsgClipboardRelease, nil)
	}
}

// sendCursorRect tells the viewer where the text cursor is, if it can use it.
func (m *mainChan) sendCursorRect(_ compositor.TextInputState) {
	if !m.textInputOn() {
		return
	}
	// whatever state is passed, the newest one is sent: calls may overtake each other
	m.tiSend.Lock()
	defer m.tiSend.Unlock()
	st := m.s.srv.textInputState()
	m.amu.Lock()
	same := st == m.tiLast
	m.tiLast = st
	m.amu.Unlock()
	if same {
		return
	}
	var w spice.Writer
	en := uint32(0)
	if st.Enabled {
		en = 1
	}
	w.U32(en)
	w.U32(uint32(int32(st.X)))
	w.U32(uint32(int32(st.Y)))
	w.U32(uint32(int32(st.W)))
	w.U32(uint32(int32(st.H)))
	_ = m.sendAgent(spice.AgentMsgTextCursorRect, w.B)
}

// sendAgent queues one agent message and sends what the client's tokens allow.
// Nothing is sent before the client has started its agent connection.
func (m *mainChan) sendAgent(typ uint32, data []byte) error {
	msg := spice.AgentMessage(typ, data)
	m.amu.Lock()
	defer m.amu.Unlock()
	if !m.agentOn {
		return nil
	}
	if m.agentQBytes+len(msg) > maxAgentQueue {
		return errAgentQueueFull
	}
	for len(msg) > 0 {
		n := min(len(msg), spice.AgentMaxData)
		m.agentQ = append(m.agentQ, msg[:n:n])
		m.agentQBytes += n
		msg = msg[n:]
	}
	return m.pumpLocked()
}

func (m *mainChan) pumpLocked() error {
	for len(m.agentQ) > 0 && m.agentTokens > 0 {
		c := m.agentQ[0]
		if err := m.ch.send(spice.MsgMainAgentData, c); err != nil {
			return err
		}
		m.agentQ = m.agentQ[1:]
		m.agentQBytes -= len(c)
		m.agentTokens--
	}
	if len(m.agentQ) == 0 {
		m.agentQ = nil
	}
	return nil
}

// notifyEnd tells the viewer why the session is ending, best effort.
func (m *mainChan) notifyEnd(why string) {
	_ = m.ch.conn.SetWriteDeadline(time.Now().Add(time.Second))
	_ = m.ch.send(spice.MsgNotify, spice.Notify{Timestamp: uint64(time.Now().UnixMicro()), Severity: spice.NotifyWarn, Message: why}.Encode())
	_ = m.ch.send(spice.MsgDisconnecting, spice.Disconnecting{Timestamp: uint64(time.Now().UnixMicro())}.Encode())
}
