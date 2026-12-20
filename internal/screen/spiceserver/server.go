// Package spiceserver serves the compositor's screen over SPICE: main,
// display, inputs and cursor channels, in the server role. The wire format
// is package spice. One viewer at a time; a new viewer replaces the old one.
//
// Flow control: the display channel obeys the client's ack window (SET_ACK /
// ACK, counted in messages). Frames queue at most two jobs deep; when the
// queue is full Present returns false, the compositor keeps the damage and
// holds back frame callbacks, so a slow viewer slows the guest applications
// instead of growing memory.
package spiceserver

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moriyoshi/wei/internal/screen/compositor"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

// Options configure a Server.
type Options struct {
	Logf     func(string, ...any)
	Password string // empty: any ticket is accepted
	// AckWindow is the SET_ACK window in messages (default 24).
	AckWindow uint32
	// Encoder, if set, makes the LZ4 images (default spice.EncodeLZ4Image). A
	// daemon that serves one picture to several viewers shares the work of
	// encoding between their servers with it.
	Encoder func(pix []byte, format uint8) []byte
	// MaxQueuedJobs bounds queued display jobs (default 2).
	MaxQueuedJobs int
	// NoLZ4 sends raw bitmaps only.
	NoLZ4 bool
	// NoLossy never sends JPEG, whatever the viewer announces. A ReadOnly server never does either.
	NoLossy bool
	// Picture is the setting a viewer that announced JPEG starts with (spice.PictureSharp, PictureBalanced,
	// PictureFast); nil is Balanced. The viewer changes it with its own message.
	Picture *uint8
	// MaxPixels bounds a screen size a viewer may ask for (default 3840x2160).
	MaxPixels int
	// WriteTimeout is the deadline for one socket write (default 30 s).
	WriteTimeout time.Duration
	// ReadOnly makes a screen nobody can act on: the server announces no
	// agent, the mouse as the server's (a viewer draws the pointer where
	// MovePointer says), and drops every message of the inputs channel and
	// every agent message (clipboard, monitors config, text input) without
	// looking at it. The Source's input methods are never called.
	ReadOnly bool
	// Key is the server's RSA key for the ticket exchange; made when nil. A
	// program that serves many viewers can share one.
	Key *spice.ServerKey
	// Audio, when set and Available, gives the machine a sound device: the channel list names a playback channel.
	Audio AudioSource
}

// Stats are cumulative counters.
type Stats struct {
	BytesOut, BytesIn  int64
	DisplayBytes       int64
	DrawCopies         int64
	Frames             int64
	RawBytesEquivalent int64
	CursorSets         int64
	// Bytes of display messages by encoding: JPEG draws of areas that change like a photograph, the exact pictures that
	// make them sharp again (and their draws), and the rest (lossless images of the damage). EncodeNanos is the time
	// spent making JPEGs.
	LossyBytes, RefineBytes, ExactBytes int64
	LossyDraws, RefineDraws             int64
	EncodeNanos                         int64
}

// Server serves SPICE for one compositor.
type Server struct {
	comp Source
	opt  Options
	key  *spice.ServerKey

	mu       sync.Mutex
	px, py   int // the pointer, with ReadOnly
	sessions map[uint32]*session
	cur      *session

	evMu      sync.Mutex // the queue of post
	evQ       []func()
	evRunning bool

	tiMu    sync.Mutex
	tiState compositor.TextInputState

	lossyClock func() int64 // a test's clock for the lossy picture (see lossyState.nowFn); nil is the wall clock

	bytesOut, bytesIn, dispBytes, draws, frames, rawEq, cursorSets         atomic.Int64
	lossyBytes, refineBytes, exactBytes, lossyDraws, refineDraws, encNanos atomic.Int64
}

// New makes a server.
func New(comp Source, opt Options) *Server {
	if opt.Logf == nil {
		opt.Logf = func(string, ...any) {}
	}
	if opt.AckWindow == 0 {
		opt.AckWindow = 24
	}
	if opt.MaxQueuedJobs == 0 {
		opt.MaxQueuedJobs = 2
	}
	if opt.MaxPixels == 0 {
		opt.MaxPixels = 3840 * 2160
	}
	if opt.WriteTimeout == 0 {
		opt.WriteTimeout = 30 * time.Second
	}
	key := opt.Key
	if key == nil {
		var err error
		if key, err = spice.NewServerKey(); err != nil {
			panic(err)
		}
	}
	s := &Server{comp: comp, opt: opt, key: key, sessions: map[uint32]*session{}}
	// Guest events go to the newest viewer. Registered once, here, so that a
	// viewer that is replaced cannot unregister its successor's hooks.
	comp.OnClipboard(s.clipboardChanged)
	comp.OnTextInput(s.textInputChanged)
	return s
}

func (s *Server) clipboardChanged(ev compositor.ClipboardEvent) {
	s.post(func() {
		if m := s.curMain(); m != nil {
			m.clipboardEvent(ev)
		}
	})
}

func (s *Server) textInputChanged(st compositor.TextInputState) {
	s.tiMu.Lock()
	s.tiState = st
	s.tiMu.Unlock()
	s.post(func() {
		if m := s.curMain(); m != nil {
			m.sendCursorRect(st)
		}
	})
}

// post runs f on a goroutine of the server, after every earlier post: events
// of the guest (a program took the clipboard, a text field moved) reach the
// viewer in the order they happened, and the compositor never waits for the
// viewer's connection.
func (s *Server) post(f func()) {
	s.evMu.Lock()
	s.evQ = append(s.evQ, f)
	if s.evRunning {
		s.evMu.Unlock()
		return
	}
	s.evRunning = true
	s.evMu.Unlock()
	go func() {
		for {
			s.evMu.Lock()
			if len(s.evQ) == 0 {
				s.evRunning = false
				s.evQ = nil
				s.evMu.Unlock()
				return
			}
			f := s.evQ[0]
			s.evQ = s.evQ[1:]
			s.evMu.Unlock()
			f()
		}
	}()
}

// curMain returns the main channel of the newest viewer.
func (s *Server) curMain() *mainChan {
	s.mu.Lock()
	cur := s.cur
	s.mu.Unlock()
	if cur == nil {
		return nil
	}
	if ch := cur.channel(spice.ChannelMain); ch != nil {
		if m, ok := ch.h.(*mainChan); ok {
			return m
		}
	}
	return nil
}

func (s *Server) textInputState() compositor.TextInputState {
	s.tiMu.Lock()
	defer s.tiMu.Unlock()
	return s.tiState
}

// lossyAllowed says whether this server may send JPEG: not a read-only one (the daemon's watchers, whose picture is the
// source of screenshots), and not when it was told not to.
func (s *Server) lossyAllowed() bool { return !s.opt.ReadOnly && !s.opt.NoLossy }

// hasAudio reports whether this server offers a playback channel (never to a read-only viewer).
func (s *Server) hasAudio() bool {
	return s.opt.Audio != nil && !s.opt.ReadOnly && s.opt.Audio.Available()
}

// Stats returns the counters.
func (s *Server) Stats() Stats {
	return Stats{BytesOut: s.bytesOut.Load(), BytesIn: s.bytesIn.Load(), DisplayBytes: s.dispBytes.Load(),
		DrawCopies: s.draws.Load(), Frames: s.frames.Load(), RawBytesEquivalent: s.rawEq.Load(), CursorSets: s.cursorSets.Load(),
		LossyBytes: s.lossyBytes.Load(), RefineBytes: s.refineBytes.Load(), ExactBytes: s.exactBytes.Load(),
		LossyDraws: s.lossyDraws.Load(), RefineDraws: s.refineDraws.Load(), EncodeNanos: s.encNanos.Load()}
}

// Serve accepts connections until ctx ends or the listener fails.
func (s *Server) Serve(ctx context.Context, l net.Listener) error {
	go func() { <-ctx.Done(); l.Close() }()
	for {
		c, err := l.Accept()
		if err != nil {
			return err
		}
		go s.ServeConn(c)
	}
}

// ServeConn handles one channel connection until it closes.
func (s *Server) ServeConn(conn net.Conn) {
	defer conn.Close()
	cnt := &countConn{Conn: conn, s: s}
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	ch, sess, err := s.link(cnt)
	if err != nil {
		s.opt.Logf("spice link: %v", err)
		return
	}
	_ = conn.SetDeadline(time.Time{})
	defer s.channelClosed(ch, sess)
	ch.run()
}

type countConn struct {
	net.Conn
	s *Server
}

func (c *countConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.s.bytesIn.Add(int64(n))
	return n, err
}

func (c *countConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	c.s.bytesOut.Add(int64(n))
	return n, err
}

var (
	serverCommonCaps = spice.CapWords(spice.CommonCapAuthSpice, spice.CommonCapMiniHeader)
)

// link performs the handshake (RSA ticket included) and returns the channel.
func (s *Server) link(conn net.Conn) (*channel, *session, error) {
	lm, _, err := spice.ReadLinkMess(conn)
	if err != nil {
		return nil, nil, err
	}
	var chCaps []uint32
	switch lm.ChannelType {
	case spice.ChannelDisplay:
		chCaps = spice.CapWords(spice.DisplayCapMonitorsConfig, spice.DisplayCapLZ4Compression, spice.DisplayCapPrefCompression, spice.DisplayCapSizedStream)
		if s.lossyAllowed() {
			chCaps = spice.CapWords(spice.DisplayCapMonitorsConfig, spice.DisplayCapLZ4Compression, spice.DisplayCapPrefCompression, spice.DisplayCapSizedStream,
				spice.DisplayCapLossyPicture)
		}
	case spice.ChannelMain:
		chCaps = spice.CapWords(spice.MainCapAgentConnectedTokens)
	case spice.ChannelInputs, spice.ChannelCursor:
	case spice.ChannelPlayback:
		if !s.hasAudio() {
			_, _ = conn.Write(spice.LinkReply{Error: spice.LinkErrChannelNotAvailable, PubKey: s.key.DER}.Encode())
			return nil, nil, errors.New("no sound to offer")
		}
		chCaps = spice.CapWords(spice.PlaybackCapVolume)
	default:
		_, _ = conn.Write(spice.LinkReply{Error: spice.LinkErrChannelNotAvailable, PubKey: s.key.DER}.Encode())
		return nil, nil, fmt.Errorf("channel type %d not available", lm.ChannelType)
	}
	rep := spice.LinkReply{PubKey: s.key.DER, CommonCaps: serverCommonCaps, ChannelCaps: chCaps}
	if _, err := conn.Write(rep.Encode()); err != nil {
		return nil, nil, err
	}
	ticket := make([]byte, spice.TicketBytes)
	if _, err := io.ReadFull(conn, ticket); err != nil {
		return nil, nil, err
	}
	pw, derr := s.key.DecryptTicket(ticket)
	result := spice.LinkOK
	if derr != nil || (s.opt.Password != "" && pw != s.opt.Password) {
		result = spice.LinkErrPermissionDenied
	}
	var rb [4]byte
	binary.LittleEndian.PutUint32(rb[:], result)
	if _, err := conn.Write(rb[:]); err != nil {
		return nil, nil, err
	}
	if result != spice.LinkOK {
		return nil, nil, errors.New("ticket refused")
	}
	mini := spice.HasCap(lm.CommonCaps, spice.CommonCapMiniHeader)

	var sess *session
	s.mu.Lock()
	if lm.ChannelType == spice.ChannelMain {
		sess = s.newSessionLocked()
	} else {
		sess = s.sessions[lm.ConnectionID]
	}
	s.mu.Unlock()
	if sess == nil {
		return nil, nil, fmt.Errorf("unknown connection id %d", lm.ConnectionID)
	}
	ch := &channel{conn: conn, srv: s, sess: sess, mini: mini, typ: lm.ChannelType, id: lm.ChannelID, clientCaps: lm.ChannelCaps, commonCaps: lm.CommonCaps}
	ch.cond = sync.NewCond(&ch.amu)
	if err := sess.attach(ch); err != nil {
		return nil, nil, err
	}
	return ch, sess, nil
}

func (s *Server) newSessionLocked() *session {
	var id uint32
	for id == 0 || s.sessions[id] != nil {
		var b [4]byte
		rand.Read(b[:])
		id = binary.LittleEndian.Uint32(b[:])
	}
	if old := s.cur; old != nil {
		go old.close("Another viewer took over this desktop.")
	}
	sess := &session{srv: s, id: id, done: make(chan struct{})}
	s.sessions[id] = sess
	s.cur = sess
	return sess
}

func (s *Server) channelClosed(ch *channel, sess *session) {
	sess.detach(ch)
}

// Sink returns the compositor.Sink of the active display (nil if none): used
// by tests that drive the sink directly.
func (s *Server) removeSession(sess *session) {
	s.mu.Lock()
	delete(s.sessions, sess.id)
	if s.cur == sess {
		s.cur = nil
	}
	s.mu.Unlock()
}

// MovePointer tells the viewers where the pointer is, in screen pixels. Only
// meaningful with ReadOnly, where the pointer is the server's.
func (s *Server) MovePointer(x, y int) {
	s.mu.Lock()
	s.px, s.py = x, y
	cur := s.cur
	s.mu.Unlock()
	if cur != nil {
		cur.movePointer(x, y)
	}
}

// Viewers reports how many viewer sessions are connected.
func (s *Server) Viewers() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}
