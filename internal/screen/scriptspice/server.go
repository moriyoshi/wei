// Package scriptspice is a scripted SPICE server and a WebSocket front for it,
// for the tests of the screen client (Go and browser). It speaks the real
// protocol, records what the client sends, and draws and answers on request.
// It is test support, not part of the product.
package scriptspice

import (
	"errors"
	"fmt"
	"image"
	"io"
	"net"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

// Options configure a Server.
type Options struct {
	Width, Height int // the first surface; default 1024x768
	// Picture, when set, is drawn (scaled to the surface) instead of the four coloured quarters. For pictures of the
	// manuals: a believable desktop. Tests that read pixels leave it nil.
	Picture  image.Image
	Password string
	// NoAgent: no spice-vdagent in the guest.
	NoAgent bool
	// NoResize, NoClipboard: the agent doesn't announce those capabilities.
	NoResize, NoClipboard bool
	// AnnounceDelay: the agent connects at once and says what it can do this long afterwards (a guest that is busy starting up).
	AnnounceDelay time.Duration
	// IgnoreResize: the agent can resize, takes the request, and keeps the size it has (a guest that decides by itself).
	IgnoreResize bool
	// AgentMouse: the server does what spice-server does when a guest agent has the channel open and agent-mouse is on (QEMU's
	// default): in client mode every position, press and release goes to the agent as a mouse state message, and nothing
	// goes to the tablet. An agent that does not do the pointer leaves it dead. The events are "agent mouse x,y b=mask"
	// (the agent's button mask: left 2, middle 4, right 8, wheel up 16, wheel down 32).
	AgentMouse bool
	// HostResizes: the machine is a virtio-gpu one, as QEMU does it: the monitors config of the viewer is taken by
	// the device and not given to the agent, and the screen has the new size only when the agent applies it.
	// ResizeHint: the agent announces the private resize hint (cap 50) and applies the size it is told in it.
	HostResizes, ResizeHint bool
	// TextInput: the agent announces the private text-input capability.
	TextInput bool
	// NoTextOrder: the agent doesn't announce the text-order capability (bit 49). TextAckDelay holds the
	// acknowledgement of a commit back; NoTextAck never sends one (a guest that took the capability and failed it).
	NoTextOrder  bool
	TextAckDelay time.Duration
	NoTextAck    bool
	// TextDelay and KeyDelay make the agent channel and the inputs channel slow, to show that the two don't keep
	// their order between them: the text, or the key, is only dealt with this long after it arrived.
	TextDelay, KeyDelay time.Duration
	// RelativeOnly: the guest has no tablet; the server refuses absolute mode.
	RelativeOnly bool
	// LZ4: the server has LZ4 and sends pictures LZ4 compressed when the client asks for it (else raw).
	LZ4 bool
	// NoPrefCompression: the server can't be told how to compress (an old one): it doesn't announce that, and
	// sends raw pictures (LZ4 ones if LZ4 is set and the client announces it).
	//
	// Otherwise the server behaves as QEMU's does: it sends the whole first picture as soon as it has the display
	// init message, in the format the client asked for before it (raw for "off", lz and lz4), and in QUIC, which a
	// browser client can't decode, when the client asked for nothing it can use, or asked too late.
	NoPrefCompression bool
	// InputsDelay holds the inputs channel's link reply back, so the display channel is up and drawing long before
	// the keyboard and mouse can be used (the order the viewer links its channels in).
	InputsDelay time.Duration
	// Quic: every picture is QUIC, whatever the client asked for (a server that ignores the preference).
	Quic bool
	// Audio: the machine has a sound device, so the channel list names a playback channel. AudioOpus: the server can use
	// Opus, as QEMU's does when the client says it plays it.
	Audio, AudioOpus bool
	// USB: the machine has this many usbredir channels (QEMU's usb-redir devices that Incus gives a VM: three), type 9 of ids 0 to
	// USB-1 in the channel list, each with a scripted usb-guest (usbredir.FakeGuest) behind it. It aborts the machine, as QEMU does,
	// when a usb-host sends a packet of a length it does not expect.
	USB  int
	Logf func(format string, args ...any)
}

// agentMsgClientDisconnected is VD_AGENT_CLIENT_DISCONNECTED, which QEMU's SPICE server tells the guest's agent when its client goes.
const agentMsgClientDisconnected uint32 = 13

// MaxUSBChannels is how many usbredir channels QEMU's SPICE server has for a machine of Incus's: three, whatever an Options.USB says.
const MaxUSBChannels = 3

// Server is one scripted machine screen.
type Server struct {
	opt Options
	key *spice.ServerKey

	mu     sync.Mutex
	events []string
	notify chan struct{}
	nextID uint32
	sess   map[uint32]*session // the live clients: one, as in QEMU's SPICE server
	cur    *session
	conns  map[net.Conn]struct{}
	usb    map[uint8]*usbSlot
	aborts []string
}

type session struct {
	s      *Server
	id     uint32
	conns  []net.Conn // every channel of the client, the main one first (guarded by Server.mu)
	mu     sync.Mutex
	mx, my int // the last position given to the agent (agentMouse)
	main   *conn
	disp   *conn
	curs   *conn
	inputs *conn
	play   *conn
	w, h   int
	mode   uint16
	cx, cy int
	// guest clipboard text offered by GuestCopy
	guestText string
	agentBuf  []byte
	agentCaps []uint32
	opus      bool   // the playback channel was linked with the Opus capability on both sides
	quic      bool   // the pictures are sent in QUIC (the client said nothing it can use before the display init)
	keys      uint32 // key events seen on the inputs channel
	texts     uint32 // preedits and commits dealt with
}

type conn struct {
	c    net.Conn
	mini bool
	wmu  sync.Mutex
}

func (c *conn) send(typ uint16, body []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return spice.WriteMessage(c.c, typ, body, 0, c.mini)
}

// New makes a server.
func New(opt Options) (*Server, error) {
	if opt.Width == 0 {
		opt.Width, opt.Height = 1024, 768
	}
	key, err := spice.NewServerKey()
	if err != nil {
		return nil, err
	}
	if opt.Logf == nil {
		opt.Logf = func(string, ...any) {}
	}
	return &Server{opt: opt, key: key, notify: make(chan struct{}, 1), sess: map[uint32]*session{}, nextID: 100, conns: map[net.Conn]struct{}{}, usb: map[uint8]*usbSlot{}}, nil
}

func (s *Server) event(format string, args ...any) {
	e := fmt.Sprintf(format, args...)
	s.opt.Logf("event: %s", e)
	s.mu.Lock()
	s.events = append(s.events, e)
	s.mu.Unlock()
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

// Events returns what the client did so far, one line each, in order.
func (s *Server) Events() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.events...)
}

// ClearEvents forgets the events.
func (s *Server) ClearEvents() {
	s.mu.Lock()
	s.events = nil
	s.mu.Unlock()
}

// WaitEvent waits for an event that starts with prefix, starting at index
// from (use len(Events()) taken before the action), and returns it.
func (s *Server) WaitEvent(prefix string, from int, timeout time.Duration) (string, bool) {
	deadline := time.Now().Add(timeout)
	for {
		s.mu.Lock()
		for i := from; i < len(s.events); i++ {
			if len(s.events[i]) >= len(prefix) && s.events[i][:len(prefix)] == prefix {
				e := s.events[i]
				s.mu.Unlock()
				return e, true
			}
		}
		s.mu.Unlock()
		left := time.Until(deadline)
		if left <= 0 {
			return "", false
		}
		select {
		case <-s.notify:
		case <-time.After(min(left, 50*time.Millisecond)):
		}
	}
}

// join finds the client with that connection id and makes the connection one of its channels. QEMU's SPICE server serves one client
// at a time: the id of an earlier one, which a newer main channel ended, is nobody's.
func (s *Server) join(nc net.Conn, id uint32) *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	ss := s.sess[id]
	if ss != nil {
		ss.conns = append(ss.conns, nc)
	}
	return ss
}

// CloseInputs drops the current session's inputs channel and nothing else: what the viewer sends after that
// has nowhere to go.
func (s *Server) CloseInputs() error {
	ss := s.Current()
	if ss == nil {
		return errors.New("no session")
	}
	ss.mu.Lock()
	c := ss.inputs
	ss.mu.Unlock()
	if c == nil {
		return errors.New("no inputs channel")
	}
	s.event("inputs channel closed by the server")
	return c.c.Close()
}

// Current returns the newest session, or nil.
func (s *Server) Current() *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cur
}

// ServeConn serves one SPICE channel connection: the link, then the channel it asks for.
func (s *Server) ServeConn(nc net.Conn) error {
	defer nc.Close()
	s.mu.Lock()
	s.conns[nc] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.conns, nc)
		s.mu.Unlock()
	}()
	lm, _, err := spice.ReadLinkMess(nc)
	if err != nil {
		return err
	}
	rep := spice.LinkReply{PubKey: s.key.DER, CommonCaps: spice.CapWords(spice.CommonCapProtocolAuthSelection, spice.CommonCapMiniHeader)}
	if lm.ChannelType == spice.ChannelDisplay {
		var bits []int
		if !s.opt.NoPrefCompression {
			bits = append(bits, spice.DisplayCapPrefCompression)
		}
		if s.opt.LZ4 {
			bits = append(bits, spice.DisplayCapLZ4Compression)
		}
		rep.ChannelCaps = spice.CapWords(bits...)
	}
	if lm.ChannelType == spice.ChannelPlayback {
		if !s.opt.Audio {
			_, _ = nc.Write(spice.LinkReply{Error: spice.LinkErrChannelNotAvailable, PubKey: s.key.DER}.Encode())
			return errors.New("no playback channel")
		}
		bits := []int{spice.PlaybackCapVolume}
		if s.opt.AudioOpus && spice.HasCap(lm.ChannelCaps, spice.PlaybackCapOpus) {
			bits = append(bits, spice.PlaybackCapOpus)
		}
		rep.ChannelCaps = spice.CapWords(bits...)
	}
	if lm.ChannelType == spice.ChannelUSBRedir {
		if int(lm.ChannelID) >= min(s.opt.USB, MaxUSBChannels) {
			return fmt.Errorf("usbredir: no channel %d", lm.ChannelID) // the link reply never comes: EOF, as on a real machine
		}
		rep.ChannelCaps = spice.CapWords(spice.SpiceVMCCapDataCompressLZ4)
	}
	if _, err := nc.Write(rep.Encode()); err != nil {
		return err
	}
	if spice.HasCap(lm.CommonCaps, spice.CommonCapProtocolAuthSelection) {
		var b [4]byte
		if _, err := io.ReadFull(nc, b[:]); err != nil {
			return err
		}
	}
	tk := make([]byte, spice.TicketBytes)
	if _, err := io.ReadFull(nc, tk); err != nil {
		return err
	}
	pw, err := s.key.DecryptTicket(tk)
	result := uint32(spice.LinkOK)
	if err != nil || (s.opt.Password != "" && pw != s.opt.Password) {
		result = spice.LinkErrPermissionDenied
		s.event("link refused: bad password")
	}
	if lm.ChannelType == spice.ChannelInputs && s.opt.InputsDelay > 0 {
		time.Sleep(s.opt.InputsDelay)
	}
	if _, err := nc.Write(spice.EncodeU32(result)); err != nil || result != spice.LinkOK {
		return err
	}
	c := &conn{c: nc, mini: spice.HasCap(lm.CommonCaps, spice.CommonCapMiniHeader)}
	switch lm.ChannelType {
	case spice.ChannelMain:
		s.mu.Lock()
		s.nextID++
		ss := &session{s: s, id: s.nextID, w: s.opt.Width, h: s.opt.Height, mode: uint16(spice.MouseModeServer), main: c, conns: []net.Conn{nc}}
		// A new main channel is a new client, and the server serves one: every channel of the old client ends, with no message (as in
		// QEMU's SPICE server, found on a real Incus: a second redirection's main channel ended the first one's usbredir channel).
		var old []net.Conn
		for id, o := range s.sess {
			old = append(old, o.conns...)
			delete(s.sess, id)
		}
		s.sess[ss.id] = ss
		s.cur = ss
		s.mu.Unlock()
		s.event("channel main linked")
		if len(old) > 0 {
			s.event("the previous client ended: %d channels closed", len(old))
		}
		for _, o := range old {
			_ = o.Close()
		}
		return ss.serveMain(c)
	case spice.ChannelDisplay:
		ss := s.join(nc, lm.ConnectionID)
		if ss == nil {
			return fmt.Errorf("display: no session %d", lm.ConnectionID)
		}
		s.event("channel display linked lz4=%v", spice.HasCap(lm.ChannelCaps, spice.DisplayCapLZ4Compression))
		return ss.serveDisplay(c, s.opt.LZ4 && spice.HasCap(lm.ChannelCaps, spice.DisplayCapLZ4Compression), !s.opt.NoPrefCompression)
	case spice.ChannelInputs:
		ss := s.join(nc, lm.ConnectionID)
		if ss == nil {
			return fmt.Errorf("inputs: no session %d", lm.ConnectionID)
		}
		s.event("channel inputs linked")
		ss.mu.Lock()
		ss.inputs = c
		ss.mu.Unlock()
		return ss.serveInputs(c)
	case spice.ChannelPlayback:
		ss := s.join(nc, lm.ConnectionID)
		if ss == nil {
			return fmt.Errorf("playback: no session %d", lm.ConnectionID)
		}
		opus := s.opt.AudioOpus && spice.HasCap(lm.ChannelCaps, spice.PlaybackCapOpus)
		s.event("channel playback linked opus=%v", opus)
		ss.mu.Lock()
		ss.play, ss.opus = c, opus
		ss.mu.Unlock()
		err := ss.servePlayback(c)
		ss.mu.Lock()
		if ss.play == c {
			ss.play = nil
		}
		ss.mu.Unlock()
		s.event("channel playback closed")
		return err
	case spice.ChannelCursor:
		ss := s.join(nc, lm.ConnectionID)
		if ss == nil {
			return fmt.Errorf("cursor: no session %d", lm.ConnectionID)
		}
		s.event("channel cursor linked")
		return ss.serveCursor(c)
	case spice.ChannelUSBRedir:
		if s.join(nc, lm.ConnectionID) == nil {
			return fmt.Errorf("usbredir: no session %d", lm.ConnectionID)
		}
		return s.serveUSB(c, lm.ChannelID)
	}
	return fmt.Errorf("channel type %d", lm.ChannelType)
}

func b2u(b bool) uint32 {
	if b {
		return 1
	}
	return 0
}

func (ss *session) agentCapsSent() []uint32 {
	bits := []int{spice.AgentCapReply}
	if !ss.s.opt.NoResize {
		bits = append(bits, spice.AgentCapMonitorsConfig)
	}
	if !ss.s.opt.NoClipboard {
		bits = append(bits, spice.AgentCapClipboardByDemand)
	}
	if ss.s.opt.ResizeHint {
		bits = append(bits, spice.AgentCapResizeHint)
	}
	if ss.s.opt.TextInput {
		bits = append(bits, spice.AgentCapTextInput)
		if !ss.s.opt.NoTextOrder {
			bits = append(bits, spice.AgentCapTextOrder)
		}
	}
	return spice.CapWords(bits...)
}

func (ss *session) sendAgent(typ uint32, data []byte) error {
	msg := spice.AgentMessage(typ, data)
	ss.mu.Lock()
	m := ss.main
	ss.mu.Unlock()
	for len(msg) > 0 {
		n := min(len(msg), spice.AgentMaxData)
		if err := m.send(spice.MsgMainAgentData, msg[:n]); err != nil {
			return err
		}
		msg = msg[n:]
	}
	return nil
}

func (ss *session) serveMain(c *conn) error {
	supported := uint32(3)
	if ss.s.opt.RelativeOnly {
		supported = 1
	}
	if err := c.send(spice.MsgMainInit, spice.MainInit{SessionID: ss.id, DisplayChannelsHint: 1, SupportedMouseModes: supported,
		CurrentMouseMode: uint32(spice.MouseModeServer), AgentConnected: b2u(!ss.s.opt.NoAgent), AgentTokens: 64 * b2u(!ss.s.opt.NoAgent)}.Encode()); err != nil {
		return err
	}
	consumed := 0
	for {
		h, body, err := spice.ReadMessage(c.c, c.mini)
		if err != nil {
			return err
		}
		switch h.Type {
		case spice.MsgcMainAttachChannels:
			l := spice.ChannelsList{Channels: []spice.ChannelID{{Type: spice.ChannelDisplay}, {Type: spice.ChannelInputs}, {Type: spice.ChannelCursor}}}
			if ss.s.opt.Audio {
				l.Channels = append(l.Channels, spice.ChannelID{Type: spice.ChannelPlayback})
			}
			for i := 0; i < ss.s.opt.USB; i++ {
				l.Channels = append(l.Channels, spice.ChannelID{Type: spice.ChannelUSBRedir, ID: uint8(i)})
			}
			if err := c.send(spice.MsgMainChannelsList, l.Encode()); err != nil {
				return err
			}
		case spice.MsgcMainAgentStart:
			ss.s.event("agent start")
			if d := ss.s.opt.AnnounceDelay; d > 0 {
				time.Sleep(d)
			}
			if err := ss.sendAgent(spice.AgentMsgAnnounceCapabilities, spice.EncodeAgentCaps(true, ss.agentCapsSent())); err != nil {
				return err
			}
		case spice.MsgcMainAgentData:
			ss.agentBuf = append(ss.agentBuf, body...)
			for len(ss.agentBuf) >= spice.AgentHeaderLen {
				ah, err := spice.DecodeAgentHeader(ss.agentBuf)
				if err != nil || int(ah.Size) > len(ss.agentBuf)-spice.AgentHeaderLen {
					break
				}
				data := ss.agentBuf[spice.AgentHeaderLen : spice.AgentHeaderLen+int(ah.Size)]
				if err := ss.agentMessage(ah.Type, data); err != nil {
					return err
				}
				ss.agentBuf = ss.agentBuf[spice.AgentHeaderLen+int(ah.Size):]
			}
			consumed++
			if consumed >= 8 {
				if err := c.send(spice.MsgMainAgentToken, spice.EncodeU32(uint32(consumed))); err != nil {
					return err
				}
				consumed = 0
			}
		case spice.MsgcMainMouseModeRequest:
			m, err := spice.DecodeMouseModeRequest(body)
			if err != nil {
				continue
			}
			ss.s.event("mouse mode request %d", m)
			if ss.s.opt.RelativeOnly && m == spice.MouseModeClient {
				continue
			}
			ss.mu.Lock()
			ss.mode = m
			ss.mu.Unlock()
			if err := c.send(spice.MsgMainMouseMode, spice.MouseMode{Supported: uint16(supported), Current: m}.Encode()); err != nil {
				return err
			}
		}
	}
}

func (ss *session) agentMessage(typ uint32, data []byte) error {
	switch typ {
	case spice.AgentMsgAnnounceCapabilities:
		req, caps, err := spice.DecodeAgentCaps(data)
		if err != nil {
			return nil
		}
		ss.agentCaps = caps
		ss.s.event("agent caps %v", caps)
		if req {
			return ss.sendAgent(spice.AgentMsgAnnounceCapabilities, spice.EncodeAgentCaps(false, ss.agentCapsSent()))
		}
	case spice.AgentMsgMonitorsConfig:
		_, mons, err := spice.DecodeAgentMonitorsConfig(data)
		if err == nil && len(mons) > 0 {
			if ss.s.opt.HostResizes {
				ss.s.event("host monitors %dx%d", mons[0].Width, mons[0].Height)
				return nil
			}
			ss.s.event("agent monitors %dx%d", mons[0].Width, mons[0].Height)
			if !ss.s.opt.IgnoreResize {
				ss.Resize(int(mons[0].Width), int(mons[0].Height))
			}
		}
	case spice.AgentMsgResizeHint:
		if w, h, err := spice.DecodeResizeHint(data); err == nil && ss.s.opt.ResizeHint {
			ss.s.event("agent resizehint %dx%d", w, h)
			if !ss.s.opt.IgnoreResize {
				ss.Resize(int(w), int(h))
			}
		}
	case spice.AgentMsgClipboardGrab:
		types, _ := spice.DecodeClipboardGrab(false, data)
		ss.s.event("agent clipboard grab %v", types)
	case spice.AgentMsgClipboardRequest:
		t, _ := spice.DecodeClipboardRequest(false, data)
		ss.s.event("agent clipboard request %d", t)
		ss.mu.Lock()
		text := ss.guestText
		ss.mu.Unlock()
		return ss.sendAgent(spice.AgentMsgClipboard, spice.EncodeClipboardData(false, spice.ClipboardUTF8Text, []byte(text)))
	case spice.AgentMsgClipboard:
		t, d, _ := spice.DecodeClipboardData(false, data)
		ss.s.event("agent clipboard data type=%d text=%q", t, string(d))
	case spice.AgentMsgClipboardRelease:
		ss.s.event("agent clipboard release")
	case agentMsgClientDisconnected:
		ss.s.event("agent client disconnected")
	case spice.AgentMsgTextPreedit:
		data = ss.textBody(data)
		b, e, t, err := spice.DecodeTextPreedit(data)
		ss.s.event("agent preedit %d,%d %q err=%v", b, e, t, err != nil)
		ss.textDone(false)
	case spice.AgentMsgTextCommit:
		data = ss.textBody(data)
		t, err := spice.DecodeTextCommit(data)
		ss.s.event("agent commit %q err=%v", t, err != nil)
		ss.textDone(true)
	}
	return nil
}

// ordered says whether the viewer and this guest agreed on the text order (cap 49).
func (ss *session) ordered() bool {
	return ss.s.opt.TextInput && !ss.s.opt.NoTextOrder && spice.HasCap(ss.agentCaps, spice.AgentCapTextOrder)
}

// textBody takes the key count off a text message and, like a guest, waits for that many keys (at most
// spice.TextOrderWait) before the text is dealt with.
func (ss *session) textBody(data []byte) []byte {
	if d := ss.s.opt.TextDelay; d > 0 {
		time.Sleep(d)
	}
	if !ss.ordered() {
		return data
	}
	keys, body, err := spice.DecodeTextOrdered(data)
	if err != nil {
		return nil
	}
	for end := time.Now().Add(spice.TextOrderWait); time.Now().Before(end); time.Sleep(time.Millisecond) {
		ss.mu.Lock()
		got := ss.keys
		ss.mu.Unlock()
		if int32(got-keys) >= 0 {
			break
		}
	}
	return body
}

// textDone counts a text message and, after a commit, acknowledges it.
func (ss *session) textDone(commit bool) {
	if !ss.ordered() {
		return
	}
	ss.mu.Lock()
	ss.texts++
	n := ss.texts
	ss.mu.Unlock()
	if !commit || ss.s.opt.NoTextAck {
		return
	}
	if d := ss.s.opt.TextAckDelay; d > 0 {
		time.Sleep(d)
	}
	_ = ss.sendAgent(spice.AgentMsgTextAck, spice.EncodeTextAck(n))
}

func (ss *session) serveInputs(c *conn) error {
	if err := c.send(spice.MsgInputsInit, spice.EncodeModifiers(0)); err != nil {
		return err
	}
	motions := 0
	for {
		h, body, err := spice.ReadMessage(c.c, c.mini)
		if err != nil {
			return err
		}
		switch h.Type {
		case spice.MsgcInputsKeyDown, spice.MsgcInputsKeyUp:
			code, _ := spice.DecodeKey(body)
			dir := "down"
			if h.Type == spice.MsgcInputsKeyUp {
				dir = "up"
			}
			if d := ss.s.opt.KeyDelay; d > 0 {
				time.Sleep(d)
			}
			ss.s.event("key %s %#x", dir, code)
			ss.mu.Lock()
			ss.keys++
			ss.mu.Unlock()
		case spice.MsgcInputsMousePosition:
			m, _ := spice.DecodeMousePosition(body)
			if ss.toAgent() {
				ss.agentMouse(int(m.X), int(m.Y), agentButtons(m.Buttons))
				break
			}
			ss.s.event("mouse pos %d,%d b=%d", m.X, m.Y, m.Buttons)
		case spice.MsgcInputsMouseMotion:
			m, _ := spice.DecodeMouseMotion(body)
			ss.s.event("mouse motion %d,%d b=%d", m.DX, m.DY, m.Buttons)
			ss.moveCursor(int(m.DX), int(m.DY))
			motions++
			if motions%4 == 0 {
				if err := c.send(spice.MsgInputsMouseMotionAck, nil); err != nil {
					return err
				}
			}
		case spice.MsgcInputsMousePress:
			m, _ := spice.DecodeMouseButton(body)
			if ss.toAgent() {
				b := agentButtons(m.Buttons)
				switch m.Button {
				case 4:
					b |= 1 << 4
				case 5:
					b |= 1 << 5
				}
				ss.agentMouse(-1, -1, b)
				break
			}
			ss.s.event("mouse press %d b=%d", m.Button, m.Buttons)
		case spice.MsgcInputsMouseRelease:
			m, _ := spice.DecodeMouseButton(body)
			if ss.toAgent() {
				ss.agentMouse(-1, -1, agentButtons(m.Buttons))
				break
			}
			ss.s.event("mouse release %d b=%d", m.Button, m.Buttons)
		}
	}
}

// toAgent says whether a client-mode pointer goes to the guest agent (see Options.AgentMouse).
func (ss *session) toAgent() bool { return ss.s.opt.AgentMouse && !ss.s.opt.NoAgent }

// agentButtons maps the buttons of a pointer message (left 1, middle 2, right 4) to the agent's mask.
func agentButtons(b uint16) uint32 { return uint32(b&7) << 1 }

// agentMouse is reds_handle_agent_mouse_event: the position of the last motion with the buttons of this event (a press
// or release keeps the position, x and y negative).
func (ss *session) agentMouse(x, y int, buttons uint32) {
	ss.mu.Lock()
	if x >= 0 {
		ss.mx, ss.my = x, y
	}
	x, y = ss.mx, ss.my
	ss.mu.Unlock()
	ss.s.event("agent mouse %d,%d b=%d", x, y, buttons)
}

func (ss *session) moveCursor(dx, dy int) {
	ss.mu.Lock()
	ss.cx = max(0, min(ss.w-1, ss.cx+dx))
	ss.cy = max(0, min(ss.h-1, ss.cy+dy))
	x, y, c := ss.cx, ss.cy, ss.curs
	ss.mu.Unlock()
	if c != nil {
		_ = c.send(spice.MsgCursorMove, spice.EncodeCursorMove(spice.Point16{X: int16(x), Y: int16(y)}))
	}
}

// arrow is the test pointer: a 16x16 red square with a transparent corner.
func arrow() spice.Cursor {
	const n = 16
	px := make([]byte, n*n*4)
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			if x+y < n+4 {
				o := (y*n + x) * 4
				px[o], px[o+1], px[o+2], px[o+3] = 0, 0, 255, 255 // BGRA: red
			}
		}
	}
	return spice.Cursor{Flags: spice.CursorFlagCacheMe, Unique: 1, Type: spice.CursorTypeAlpha, Width: n, Height: n, HotX: 2, HotY: 3, Data: px}
}

func (ss *session) serveCursor(c *conn) error {
	ss.mu.Lock()
	ss.curs = c
	ss.mu.Unlock()
	if err := c.send(spice.MsgCursorInit, spice.CursorInit{Visible: 1, Cursor: arrow()}.Encode()); err != nil {
		return err
	}
	for {
		if _, _, err := spice.ReadMessage(c.c, c.mini); err != nil {
			return err
		}
	}
}
