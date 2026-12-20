package spiceserver

import (
	"errors"
	"fmt"
	"github.com/moriyoshi/wei/internal/screen/compositor"
	"net"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

// session groups the channels of one viewer.
type session struct {
	srv *Server
	id  uint32

	mu      sync.Mutex
	chans   map[uint8]*channel
	closed  bool
	done    chan struct{}
	display *displayChan
	cursor  *compositor.Cursor
	curChan *cursorChan
	keys    keyCount // key events the inputs channel handed on, for the order of text and keys
}

func (s *session) attach(ch *channel) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("session closed")
	}
	if s.chans == nil {
		s.chans = map[uint8]*channel{}
	}
	if s.chans[ch.typ] != nil {
		return fmt.Errorf("channel %d already linked", ch.typ)
	}
	if ch.typ != spice.ChannelMain && s.chans[spice.ChannelMain] == nil {
		return errors.New("main channel first")
	}
	s.chans[ch.typ] = ch
	switch ch.typ {
	case spice.ChannelMain:
		ch.h = newMainChan(s, ch)
	case spice.ChannelDisplay:
		ch.byteFlow, ch.maxUnacked = true, maxUnackedBytes
		d := newDisplayChan(s, ch)
		s.display = d
		ch.h = d
	case spice.ChannelInputs:
		s.keys.reset() // the viewer counts its key events from the start of the channel
		ch.h = &inputsChan{s: s, ch: ch}
	case spice.ChannelCursor:
		ch.h = &cursorChan{s: s, ch: ch}
	case spice.ChannelPlayback:
		ch.h = &playbackChan{s: s, ch: ch}
	}
	return nil
}

func (s *session) detach(ch *channel) {
	s.mu.Lock()
	if s.chans[ch.typ] == ch {
		delete(s.chans, ch.typ)
	}
	isMain := ch.typ == spice.ChannelMain
	s.mu.Unlock()
	if d, ok := ch.h.(*displayChan); ok {
		d.stop()
	}
	if c, ok := ch.h.(*cursorChan); ok {
		c.stop()
	}
	if c, ok := ch.h.(*playbackChan); ok {
		c.stop()
	}
	if isMain {
		s.close("main channel closed")
	}
}

func (s *session) close(why string) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	chans := make([]*channel, 0, len(s.chans))
	for _, c := range s.chans {
		chans = append(chans, c)
	}
	s.mu.Unlock()
	s.srv.opt.Logf("spice session %x closed: %s", s.id, why)
	if mc := chans2main(chans); mc != nil {
		s.srv.comp.ClipboardRelease(mc)
		if why != "" && why != "main channel closed" {
			mc.notifyEnd(why)
		}
	}
	for _, c := range chans {
		c.conn.Close()
	}
	s.srv.removeSession(s)
	s.srv.comp.ReleaseAllKeys()
	close(s.done)
}

func (s *session) channel(t uint8) *channel {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.chans[t]
}

// handler processes the messages of one channel type.
type handler interface {
	start()                               // after link, before the read loop
	handle(typ uint16, body []byte) error // channel-specific messages
}

// channel is one linked SPICE channel connection.
type channel struct {
	conn       net.Conn
	srv        *Server
	sess       *session
	mini       bool
	typ, id    uint8
	clientCaps []uint32
	commonCaps []uint32
	h          handler

	wmu    sync.Mutex
	serial uint64

	// message-count flow control (SET_ACK / ACK)
	amu       sync.Mutex
	cond      *sync.Cond
	window    uint32
	gen       uint32
	sentMsgs  int64
	ackedMsgs int64
	sizes     []int // sizes of unacked messages, oldest first
	outBytes  int64
	closed    bool

	// byte-based flow control with PING: the message-count window above
	// cannot bound memory when messages are large, and a client acknowledges
	// only every window messages. A ping after every pingEvery bytes lets the
	// writer wait until the viewer has really received what was sent.
	byteFlow   bool
	sentBytes  int64
	pongBytes  int64
	sincePing  int64
	pingID     uint32
	pings      map[uint32]int64
	maxUnacked int64
}

const (
	pingEvery       = 256 << 10
	maxUnackedBytes = 2 << 20
	maxPendingPings = 64
)

// send writes one message. It does not wait for the ack window.
func (c *channel) send(typ uint16, body []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.serial++
	buf := spice.Marshal(typ, body, c.serial, c.mini)
	_ = c.conn.SetWriteDeadline(time.Now().Add(c.srv.opt.WriteTimeout))
	_, err := c.conn.Write(buf)
	if err != nil {
		return err
	}
	c.amu.Lock()
	if c.window > 0 {
		c.sentMsgs++
		c.sizes = append(c.sizes, len(buf))
		c.outBytes += int64(len(buf))
	}
	c.sentBytes += int64(len(buf))
	var ping []byte
	if c.byteFlow {
		c.sincePing += int64(len(buf))
		if c.sincePing >= pingEvery && len(c.pings) < maxPendingPings {
			c.sincePing = 0
			c.pingID++
			c.serial++
			ping = spice.Marshal(spice.MsgPing, spice.Ping{ID: c.pingID, Timestamp: uint64(time.Now().UnixMicro())}.Encode(), c.serial, c.mini)
			c.sentBytes += int64(len(ping))
			if c.pings == nil {
				c.pings = map[uint32]int64{}
			}
			c.pings[c.pingID] = c.sentBytes
			if c.window > 0 {
				c.sentMsgs++
				c.sizes = append(c.sizes, len(ping))
				c.outBytes += int64(len(ping))
			}
		}
	}
	c.amu.Unlock()
	if ping != nil {
		if _, err := c.conn.Write(ping); err != nil {
			return err
		}
	}
	return nil
}

// onPong releases the bytes that were sent before the pinged moment.
func (c *channel) onPong(body []byte) {
	p, err := spice.DecodePing(body)
	if err != nil {
		return
	}
	c.amu.Lock()
	if cum, ok := c.pings[p.ID]; ok {
		if cum > c.pongBytes {
			c.pongBytes = cum
		}
		for id := range c.pings {
			if id <= p.ID {
				delete(c.pings, id)
			}
		}
	}
	c.cond.Broadcast()
	c.amu.Unlock()
	if d, ok := c.h.(*displayChan); ok {
		d.acked()
	}
}

// sendWindowed waits until the client's ack window has room, then sends.
func (c *channel) sendWindowed(typ uint16, body []byte) error {
	c.amu.Lock()
	deadline := time.Now().Add(60 * time.Second)
	for !c.closed && ((c.window > 0 && c.sentMsgs-c.ackedMsgs >= 2*int64(c.window)) ||
		(c.byteFlow && c.sentBytes-c.pongBytes >= c.maxUnacked)) {
		if time.Now().After(deadline) {
			c.amu.Unlock()
			return errors.New("client does not acknowledge")
		}
		timer := time.AfterFunc(time.Second, func() { c.cond.Broadcast() })
		c.cond.Wait()
		timer.Stop()
	}
	closed := c.closed
	c.amu.Unlock()
	if closed {
		return net.ErrClosed
	}
	return c.send(typ, body)
}

func (c *channel) onAck() {
	c.amu.Lock()
	n := int(c.window)
	for i := 0; i < n && len(c.sizes) > 0; i++ {
		c.outBytes -= int64(c.sizes[0])
		c.sizes = c.sizes[1:]
		c.ackedMsgs++
	}
	c.cond.Broadcast()
	c.amu.Unlock()
	if d, ok := c.h.(*displayChan); ok {
		d.acked()
	}
}

func (c *channel) startAck() error {
	c.amu.Lock()
	c.gen++
	g := c.gen
	c.amu.Unlock()
	if err := c.send(spice.MsgSetAck, spice.SetAck{Generation: g, Window: c.srv.opt.AckWindow}.Encode()); err != nil {
		return err
	}
	c.amu.Lock()
	c.window = c.srv.opt.AckWindow
	c.amu.Unlock()
	return nil
}

func (c *channel) run() {
	defer func() {
		c.amu.Lock()
		c.closed = true
		c.cond.Broadcast()
		c.amu.Unlock()
	}()
	if err := c.startAck(); err != nil {
		return
	}
	c.h.start()
	for {
		h, body, err := spice.ReadMessage(c.conn, c.mini)
		if err != nil {
			return
		}
		switch h.Type {
		case spice.MsgcAckSync:
		case spice.MsgcAck:
			c.onAck()
		case spice.MsgcPong:
			c.onPong(body)
		case spice.MsgcMigrateFlushMark, spice.MsgcMigrateData:
		case spice.MsgcDisconnecting:
			return
		default:
			if err := c.h.handle(h.Type, body); err != nil {
				c.srv.opt.Logf("spice channel %d: %v", c.typ, err)
				return
			}
		}
	}
}

func chans2main(chans []*channel) *mainChan {
	for _, c := range chans {
		if m, ok := c.h.(*mainChan); ok {
			return m
		}
	}
	return nil
}
