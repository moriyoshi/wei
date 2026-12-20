// Package client is a SPICE client engine that runs natively and in
// WebAssembly. It is given a function that opens one connection per channel
// (a WebSocket in the browser), keeps a framebuffer of the primary surface,
// reports damaged rectangles and sends keyboard and pointer input.
package client

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

// DialFunc opens a new connection for a channel. The returned connection
// carries the SPICE byte stream starting with the link message.
type DialFunc func(ctx context.Context, channelType, channelID uint8) (io.ReadWriteCloser, error)

// Options configures a Client.
type Options struct {
	Dial DialFunc
	// Logf receives diagnostics. May be nil.
	Logf func(format string, args ...any)

	// PreferredCompression is what the server is asked to compress pictures with
	// (spice.ImageCompression*): off, lz or lz4. 0 means the default, lz4 if the server has
	// it and NoLZ4 is not set, lz if not. It is always sent, and before the display init
	// message, because the server sends the whole first picture as soon as it has that
	// message, in its own default format (QUIC for anything like a photograph) when it
	// has been told nothing. QUIC, GLZ and the "auto" modes (which pick QUIC or GLZ for
	// some content) can't be decoded here, so Run refuses them. A server without the
	// capability to be told is not sent a preference.
	PreferredCompression uint8
	// NoLZ4 stops advertising the LZ4 capability.
	NoLZ4 bool
	// Lossy announces the private capability (spice.DisplayCapLossyPicture) that says this viewer draws JPEG
	// images, which a server of this product then sends for areas that change like a photograph (video) and
	// follows with the exact picture once they are still. Without it the server never sends JPEG. Picture is
	// the setting sent with it (spice.PictureSharp, PictureBalanced, PictureFast); SetPicture changes it later.
	// A viewer that does not announce it (the daemon's own, which an AI client's screenshots come from) always
	// gets the exact picture.
	Lossy   bool
	Picture uint8
	// JPEGDecode, if set, decodes JPEG pictures of 64k pixels and more (data is a JFIF stream whose header is w by h,
	// already checked against the surface) into out as RGBA with alpha 255, somewhere faster than this client: the
	// browser's decoder. It is called with the client's lock released and blocks until it is done, so the draws that
	// follow are applied after it, in order. An error makes the client decode the stream itself.
	JPEGDecode func(data []byte, w, h int, out []byte) error
	// VideoCodecs are the codecs of display streams (CodecMJPEG ...) the sink can show, in the order of preference. With none, or
	// without Streams, no codec is advertised: a server then sends the picture as images, never as video.
	VideoCodecs []uint8
	// Streams receives the video streams of the server. The decoding is its business: the client has no decoder.
	Streams StreamSink
	// Audio receives the machine's sound once SetAudio(true) is called; nil: no audio channel is ever opened (and none is
	// advertised). AudioModes are what the sink plays: spice.AudioModeRaw always, AudioModeOpus where the browser decodes it.
	Audio      AudioSink
	AudioModes []uint16
	// OnAudioAvailable says whether the machine offers sound at all (called once, when the channel list arrives).
	OnAudioAvailable func(available bool)
	// OnAudioEnd is called when the sound channel fails or the machine refuses it; the session goes on without sound.
	OnAudioEnd func(err error)
	// PixmapCachePixels is the image cache size reported to the server
	// (in pixels). 0 means the default of 4M pixels; negative disables it.
	PixmapCachePixels int64

	// Password is the SPICE password (the ticket); "" if there is none.
	Password string
	// Clipboard starts the session with clipboard sharing on. It can be
	// turned on and off later with SetClipboard.
	Clipboard bool
	// TextInput announces the private text-input capability (desktop
	// screens). The guest must announce it too.
	TextInput bool

	// Callbacks. They run on the goroutine of the channel that produced the
	// event and must not block.
	OnDamage func() // framebuffer changed (TakeDamage)
	// OnDamageRect receives each changed rectangle (x, y, w, h) as it is drawn,
	// with the client's lock held: it must be quick and must not call the
	// client. It is for a second reader of the framebuffer that TakeDamage's
	// single consumer can't serve.
	OnDamageRect func(x, y, w, h int)
	// OnPointer receives the position the client moved the pointer to with
	// MouseAbs (the server does not report it in client mouse mode).
	OnPointer   func(x, y int)
	OnResize    func(w, h int)       // primary surface (re)created
	OnCursor    func(c CursorState)  // shape, position or visibility changed
	OnMouseMode func(mode uint16)    // spice.MouseModeServer/Client
	OnStatus    func(status string)  // coarse state changes
	OnAgent     func(connected bool) // guest agent presence, and capability changes
	// OnClipboard receives text the guest copied (sharing must be on).
	OnClipboard func(text string)
	// OnCursorRect receives the text cursor of the focused guest text field.
	OnCursorRect func(r spice.CursorRect)
	// OnNotice receives a one-line warning for the user, such as an
	// unsupported kind of drawing.
	OnNotice func(msg string)
}

// CursorState is the cursor as the server describes it.
type CursorState struct {
	Visible       bool
	X, Y          int
	HotX, HotY    int
	Width, Height int
	RGBA          []byte // set when the shape changed, nil otherwise
	ShapeChanged  bool
}

// Stats are counters for diagnostics and the trial report.
type Stats struct {
	BytesIn, BytesOut    atomic.Int64
	Messages             sync.Map // "chan/type" -> *atomic.Int64
	ImagesByType         sync.Map // image type name -> *atomic.Int64
	UnsupportedDraw      atomic.Int64
	Streams              atomic.Int64
	CacheHits, CacheMiss atomic.Int64
	DecodeErrors         atomic.Int64
	DecodeNanos          atomic.Int64 // time in the display handler for messages that changed pixels (decode and draw)
	LZ4Nanos             atomic.Int64 // of which: decoding LZ4 images
	JPEGNanos            atomic.Int64 // of which: decoding JPEG images
	JPEGDrops            atomic.Int64 // JPEG draws that could not be decoded and were dropped (a new picture was asked for)
	BytesLZ4, BytesJPEG  atomic.Int64 // compressed bytes of images, by encoding
	BytesRefine          atomic.Int64 // of those, in lossless images the server sent to make a lossy area exact (a private image flag)
	DamagePx             atomic.Int64 // pixels of the damage rectangles, as drawn (before they are joined)
	DamagedMsgs          atomic.Int64 // messages that changed pixels
	Draws                atomic.Int64
	AudioBytes           atomic.Int64 // sound bytes taken from the playback channel (never the sound itself)
}

func (s *Stats) inc(m *sync.Map, key string) {
	v, _ := m.LoadOrStore(key, new(atomic.Int64))
	v.(*atomic.Int64).Add(1)
}

// Snapshot returns the counters as a plain map.
func (s *Stats) Snapshot() map[string]int64 {
	out := map[string]int64{
		"bytesIn": s.BytesIn.Load(), "bytesOut": s.BytesOut.Load(),
		"unsupportedDraw": s.UnsupportedDraw.Load(), "streams": s.Streams.Load(),
		"cacheHits": s.CacheHits.Load(), "cacheMiss": s.CacheMiss.Load(),
		"decodeErrors": s.DecodeErrors.Load(), "decodeNanos": s.DecodeNanos.Load(), "draws": s.Draws.Load(),
		"jpegNanos": s.JPEGNanos.Load(), "jpegDrops": s.JPEGDrops.Load(), "bytesLZ4": s.BytesLZ4.Load(), "bytesJPEG": s.BytesJPEG.Load(),
		"bytesRefine": s.BytesRefine.Load(),
		"audioBytes":  s.AudioBytes.Load(), "lz4Nanos": s.LZ4Nanos.Load(), "damagePx": s.DamagePx.Load(), "damagedMsgs": s.DamagedMsgs.Load(),
	}
	s.Messages.Range(func(k, v any) bool { out["msg:"+k.(string)] = v.(*atomic.Int64).Load(); return true })
	s.ImagesByType.Range(func(k, v any) bool { out["img:"+k.(string)] = v.(*atomic.Int64).Load(); return true })
	return out
}

// Client is one SPICE session (main, display, inputs, cursor channels).
type Client struct {
	opt   Options
	Stats Stats
	// Arrivals times the display channel's messages; it is off until somebody turns it on.
	Arrivals *Arrivals

	cancel context.CancelFunc
	ctx    context.Context

	mu            sync.Mutex // guards everything below, and the display state
	display       displayState
	dispCh        *channel  // the display channel, when the server takes the Picture setting
	picture       uint8     // the Picture setting last sent
	lastResync    time.Time // the last request for the whole picture
	cursorSt      CursorState
	cursors       map[uint64]spice.Cursor
	notifyText    string               // the last notify message of the server
	coded         error                // a close with a code of the daemon's own (4000 and up), if one was seen
	disconnecting bool                 // the server said it is ending the session
	drawTimes     [drawTimesKept]int64 // ring of the last decode+draw times, newest at drawTimesN-1
	drawTimesN    int
	damage        spice.Rect
	hasDamage     bool

	mainCh    *channel
	inputs    *channel
	sessionID uint32

	mouseMode      uint16
	mouseSupported uint32
	agentConnected bool
	agentGuestCaps []uint32
	agentCapsSeen  bool // the guest's agent has announced what it can do (it connects first, and says so a moment later)
	ord            textOrder
	agentTokens    uint32 // tokens we may use to send to the agent
	agentBuf       []byte
	agentHdr       *spice.AgentHeader
	agentQ         [][]byte // chunks waiting for tokens
	agentQBytes    int
	agentFlushMu   sync.Mutex
	clipboardOn    bool
	clipText       string // what we offered the guest
	clipOffered    bool

	extra               []*channel
	audioAvail          bool
	audioWanted         bool
	audioOpening        bool
	audioID             uint8
	audioCh             *channel
	audioMode           uint16
	audioStarted        bool
	audioChs, audioRate int
	pressed             map[uint16]bool
	buttons             uint16
	motionInflight      int
	pendDX, pendDY      int32
	lastAbsX, lastAbsY  uint32
	haveAbs             bool

	done     chan struct{}
	doneOnce sync.Once
	err      error
}

// New returns a Client; call Run to connect.
func New(opt Options) *Client {
	c := &Client{opt: opt, Arrivals: NewArrivals(), done: make(chan struct{}), pressed: map[uint16]bool{}, cursors: map[uint64]spice.Cursor{}}
	c.display.init()
	c.clipboardOn = opt.Clipboard
	return c
}

func (c *Client) logf(format string, args ...any) {
	if c.opt.Logf != nil {
		c.opt.Logf(format, args...)
	}
}

func (c *Client) status(s string) {
	c.logf("status: %s", s)
	if c.opt.OnStatus != nil {
		c.opt.OnStatus(s)
	}
}

// Done is closed when the session has ended.
func (c *Client) Done() <-chan struct{} { return c.done }

// Err returns the reason the session ended, if any.
func (c *Client) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *Client) fail(err error) {
	var ce *CloseError
	if errors.As(err, &ce) && ce.Code >= 4000 {
		// A close with a code of the daemon's own (api.ScreenClose*) says better
		// why than the server's "disconnecting" on another channel.
		c.mu.Lock()
		if c.coded == nil {
			c.coded = err
		}
		c.mu.Unlock()
	} else if code, _ := Classify(err); err != nil && code == CodeClosed && c.serverEnding() {
		// The server said it is disconnecting; the daemon's close code may be
		// on its way on another channel: give it a moment.
		for i := 0; i < 10 && !c.hasCoded(); i++ {
			time.Sleep(25 * time.Millisecond)
		}
		c.mu.Lock()
		if c.coded != nil {
			err = c.coded
		}
		c.mu.Unlock()
	}
	if code, _ := Classify(err); errors.As(err, &ce) && code == CodeClosed {
		// The server may be saying why on another channel ("Another viewer took over this desktop.", then
		// a disconnect) while this one is already closed: give that a moment to arrive.
		for i := 0; i < 10 && !c.serverEnding(); i++ {
			time.Sleep(25 * time.Millisecond)
		}
	}
	c.doneOnce.Do(func() {
		c.mu.Lock()
		if code, _ := Classify(err); err != nil && code == CodeClosed && c.disconnecting && c.notifyText != "" {
			// The server said why before it ended the session: that is the reason to show, not the transport's.
			err = &Error{Code: CodeClosed, Message: c.notifyText, Err: err}
		}
		c.err = err
		c.mu.Unlock()
		if c.cancel != nil {
			c.cancel()
		}
		close(c.done)
	})
}

func (c *Client) hasCoded() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.coded != nil
}

// serverEnding reports whether the server has said it is disconnecting.
func (c *Client) serverEnding() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.disconnecting
}

// noteNotify keeps the text of a SPICE notify message. Servers send one to say why they are about to end
// the session; most others are warnings about the connection ("keyboard channel is insecure"), which are
// not the reason for anything, so the text counts only once the server also says it is disconnecting.
func (c *Client) noteNotify(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	if len(text) > 300 {
		text = text[:300]
	}
	c.mu.Lock()
	c.notifyText = strings.ToValidUTF8(text, "")
	c.mu.Unlock()
}

// noteDisconnecting records that the server is ending the session.
func (c *Client) noteDisconnecting() {
	c.mu.Lock()
	c.disconnecting = true
	c.mu.Unlock()
}

// Close ends the session.
func (c *Client) Close() { c.fail(nil) }

// Run connects the main channel and starts the others. It returns once the
// main channel is up (Done reports the end of the session).
func (c *Client) Run(ctx context.Context) error {
	if err := c.opt.checkCompression(); err != nil {
		return err
	}
	ctx, c.cancel = context.WithCancel(ctx)
	c.ctx = ctx
	go func() { <-ctx.Done(); c.closeAll() }()
	m, err := c.openChannel(ctx, spice.ChannelMain, 0, 0)
	if err != nil {
		c.fail(err)
		return err
	}
	c.mu.Lock()
	c.mainCh = m
	c.mu.Unlock()
	go func() { c.fail(m.loop(c.handleMain)) }()
	return nil
}

func (c *Client) closeAll() {
	c.mu.Lock()
	chs := append([]*channel{c.mainCh}, c.extra...)
	c.mu.Unlock()
	for _, ch := range chs {
		if ch != nil {
			ch.close()
		}
	}
}

// channel is one linked SPICE channel connection.
type channel struct {
	c                   *Client
	typ, id             uint8
	conn                io.ReadWriteCloser
	rd                  *bufio.Reader
	mini                bool
	wmu                 sync.Mutex
	serial              uint64
	ackWindow, ackCount uint32
	caps                []uint32 // server channel caps
	closed              atomic.Bool
}

func (ch *channel) close() {
	if ch.closed.CompareAndSwap(false, true) {
		_ = ch.conn.Close()
	}
}

func (c *Client) channelCaps(typ uint8) []uint32 {
	switch typ {
	case spice.ChannelMain:
		return spice.CapWords(spice.MainCapAgentConnectedTokens)
	case spice.ChannelPlayback:
		return spice.CapWords(audioCaps(c.opt.AudioModes)...)
	case spice.ChannelDisplay:
		var bits []int
		bits = append(bits, spice.DisplayCapSizedStream, spice.DisplayCapMonitorsConfig, spice.DisplayCapPrefCompression)
		if !c.opt.NoLZ4 {
			bits = append(bits, spice.DisplayCapLZ4Compression)
		}
		if c.videoOn() {
			bits = append(bits, videoCaps(c.opt.VideoCodecs)...)
		}
		if c.opt.Lossy {
			bits = append(bits, spice.DisplayCapLossyPicture)
		}
		return spice.CapWords(bits...)
	}
	return nil
}

// openChannel dials, links and authenticates one channel.
func (c *Client) openChannel(ctx context.Context, typ, id uint8, connID uint32) (*channel, error) {
	conn, err := c.opt.Dial(ctx, typ, id)
	if err != nil {
		var ce *CloseError
		if errors.As(err, &ce) {
			return nil, err
		}
		return nil, &Error{Code: CodeNetwork, Message: "Could not connect to the screen: " + err.Error(), Err: err}
	}
	if as, ok := conn.(ArrivalSetter); ok && typ == spice.ChannelDisplay {
		as.SetArrivals(c.Arrivals)
	}
	ch := &channel{c: c, typ: typ, id: id, conn: conn, rd: bufio.NewReaderSize(&countReader{r: conn, n: &c.Stats.BytesIn}, 64<<10)}
	fail := func(err error) (*channel, error) {
		_ = conn.Close()
		var e *Error
		if errors.As(err, &e) {
			return nil, err
		}
		return nil, fmt.Errorf("channel %d/%d: %w", typ, id, err)
	}
	lm := spice.LinkMess{ConnectionID: connID, ChannelType: typ, ChannelID: id,
		CommonCaps:  spice.CapWords(spice.CommonCapProtocolAuthSelection, spice.CommonCapMiniHeader),
		ChannelCaps: c.channelCaps(typ)}
	if err := ch.writeRaw(lm.Encode()); err != nil {
		return fail(err)
	}
	reply, err := spice.ReadLinkReply(ch.rd)
	if err != nil {
		return fail(err)
	}
	if reply.Error != spice.LinkOK {
		return failLink(fail, reply.Error)
	}
	ch.mini = spice.HasCap(reply.CommonCaps, spice.CommonCapMiniHeader)
	ch.caps = reply.ChannelCaps
	// Authentication: select SPICE auth, then send the (ignored) ticket.
	var auth []byte
	if spice.HasCap(reply.CommonCaps, spice.CommonCapProtocolAuthSelection) {
		auth = append(auth, spice.EncodeU32(spice.AuthSpice)...)
	}
	ticket, err := spice.EncryptTicket(reply.PubKey, c.opt.Password)
	if err != nil {
		return fail(err)
	}
	if err := ch.writeRaw(append(auth, ticket...)); err != nil {
		return fail(err)
	}
	var res [4]byte
	if _, err := io.ReadFull(ch.rd, res[:]); err != nil {
		return fail(err)
	}
	if code := uint32(res[0]) | uint32(res[1])<<8 | uint32(res[2])<<16 | uint32(res[3])<<24; code != spice.LinkOK {
		return failLink(fail, code)
	}
	c.logf("channel %d/%d linked (mini=%v caps=%x)", typ, id, ch.mini, ch.caps)
	return ch, nil
}

// failLink reports a link or authentication result other than OK.
func failLink(fail func(error) (*channel, error), code uint32) (*channel, error) {
	if code == spice.LinkErrPermissionDenied {
		return fail(&Error{Code: CodePassword, Message: "The screen's password was refused."})
	}
	return fail(&Error{Code: CodeRefused, Message: fmt.Sprintf("The screen refused the connection (code %d).", code)})
}

// ArrivalSetter is implemented by a connection that can stamp the messages it receives (the browser's
// WebSocket does): the client gives it the recorder of the display channel.
type ArrivalSetter interface{ SetArrivals(a *Arrivals) }

type countReader struct {
	r io.Reader
	n *atomic.Int64
}

func (r *countReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	r.n.Add(int64(n))
	return n, err
}

func (ch *channel) writeRaw(b []byte) error {
	ch.wmu.Lock()
	defer ch.wmu.Unlock()
	ch.c.Stats.BytesOut.Add(int64(len(b)))
	_, err := ch.conn.Write(b)
	return err
}

// send writes one message.
func (ch *channel) send(typ uint16, body []byte) error {
	ch.wmu.Lock()
	defer ch.wmu.Unlock()
	ch.serial++
	b := spice.Marshal(typ, body, ch.serial, ch.mini)
	ch.c.Stats.BytesOut.Add(int64(len(b)))
	_, err := ch.conn.Write(b)
	return err
}

// loop reads messages until the connection ends. Common messages are
// handled here, the rest by h.
func (ch *channel) loop(h func(ch *channel, typ uint16, body []byte) error) error {
	for {
		hdr, body, err := spice.ReadMessage(ch.rd, ch.mini)
		if err != nil {
			if ch.closed.Load() || errors.Is(err, context.Canceled) {
				return nil
			}
			return fmt.Errorf("channel %d/%d: %w", ch.typ, ch.id, err)
		}
		ch.c.Stats.inc(&ch.c.Stats.Messages, fmt.Sprintf("%d/%d", ch.typ, hdr.Type))
		if ch.typ == spice.ChannelDisplay {
			ch.c.Arrivals.Message(hdr.Type)
		}
		if ch.ackWindow > 0 {
			ch.ackCount++
			if ch.ackCount >= ch.ackWindow {
				ch.ackCount = 0
				if err := ch.send(spice.MsgcAck, nil); err != nil {
					return err
				}
			}
		}
		switch hdr.Type {
		case spice.MsgSetAck:
			m, err := spice.DecodeSetAck(body)
			if err != nil {
				return err
			}
			ch.ackWindow, ch.ackCount = m.Window, 0
			if err := ch.send(spice.MsgcAckSync, m.EncodeAckSync()); err != nil {
				return err
			}
		case spice.MsgPing:
			m, err := spice.DecodePing(body)
			if err != nil {
				return err
			}
			if err := ch.send(spice.MsgcPong, m.EncodePong()); err != nil {
				return err
			}
		case spice.MsgNotify:
			if m, err := spice.DecodeNotify(body); err == nil {
				ch.c.logf("notify[%d/%d] sev=%d: %s", ch.typ, ch.id, m.Severity, m.Message)
				ch.c.noteNotify(m.Message)
			}
		case spice.MsgDisconnecting:
			ch.c.noteDisconnecting()
			return &Error{Code: CodeClosed, Message: "", Err: errors.New("server is disconnecting")}
		case spice.MsgWaitForChannels, spice.MsgMigrate, spice.MsgMigrateData, spice.MsgList:
			// not needed
		default:
			if err := h(ch, hdr.Type, body); err != nil {
				return fmt.Errorf("channel %d/%d message %d: %w", ch.typ, ch.id, hdr.Type, err)
			}
		}
	}
}

// ---- main channel ----

func (c *Client) handleMain(ch *channel, typ uint16, body []byte) error {
	switch typ {
	case spice.MsgMainInit:
		m, err := spice.DecodeMainInit(body)
		if err != nil {
			return err
		}
		c.mu.Lock()
		c.sessionID = m.SessionID
		c.mouseSupported = m.SupportedMouseModes
		c.mouseMode = uint16(m.CurrentMouseMode)
		c.mu.Unlock()
		c.logf("main init: session %d mouse modes %#x current %d agent %d tokens %d", m.SessionID, m.SupportedMouseModes, m.CurrentMouseMode, m.AgentConnected, m.AgentTokens)
		if err := ch.send(spice.MsgcMainAttachChannels, nil); err != nil {
			return err
		}
		if m.SupportedMouseModes&uint32(spice.MouseModeClient) != 0 && m.CurrentMouseMode != uint32(spice.MouseModeClient) {
			if err := ch.send(spice.MsgcMainMouseModeRequest, spice.EncodeMouseModeRequest(spice.MouseModeClient)); err != nil {
				return err
			}
		}
		if c.opt.OnMouseMode != nil {
			c.opt.OnMouseMode(uint16(m.CurrentMouseMode))
		}
		if m.AgentConnected != 0 {
			c.agentStart(ch, m.AgentTokens)
		}
	case spice.MsgMainChannelsList:
		m, err := spice.DecodeChannelsList(body)
		if err != nil {
			return err
		}
		go func() {
			if err := c.openChannels(m); err != nil {
				c.fail(err)
			}
		}()
	case spice.MsgMainMouseMode:
		m, err := spice.DecodeMouseMode(body)
		if err != nil {
			return err
		}
		c.mu.Lock()
		c.mouseMode = m.Current
		c.mu.Unlock()
		c.logf("mouse mode: supported %#x current %d", m.Supported, m.Current)
		if c.opt.OnMouseMode != nil {
			c.opt.OnMouseMode(m.Current)
		}
	case spice.MsgMainAgentConnected:
		c.agentStart(ch, 0)
	case spice.MsgMainAgentConnectedTokens:
		n, err := spice.DecodeU32(body)
		if err != nil {
			return err
		}
		c.agentStart(ch, n)
	case spice.MsgMainAgentDisconnected:
		c.mu.Lock()
		c.agentConnected = false
		c.agentGuestCaps = nil
		c.agentCapsSeen = false
		c.agentQ, c.agentQBytes = nil, 0
		c.mu.Unlock()
		c.resetTextOrder()
		c.logf("agent disconnected")
		if c.opt.OnAgent != nil {
			c.opt.OnAgent(false)
		}
	case spice.MsgMainAgentToken:
		n, err := spice.DecodeU32(body)
		if err != nil {
			return err
		}
		c.mu.Lock()
		c.agentTokens += n
		c.mu.Unlock()
		return c.agentFlush()
	case spice.MsgMainAgentData:
		return c.agentData(ch, body)
	case spice.MsgMainMultiMediaTime, spice.MsgMainName, spice.MsgMainUUID:
	default:
		c.logf("main: ignoring message %d", typ)
	}
	return nil
}

// openChannels opens display, inputs and cursor from the channel list.
// Playback is opened on demand (SetAudio); other types (record, USB, ...) are not requested.
func (c *Client) openChannels(l spice.ChannelsList) error {
	c.noteAudioChannel(l)
	c.mu.Lock()
	sid := c.sessionID
	have := c.inputs != nil
	c.mu.Unlock()
	if have {
		c.syncAudio()
		return nil
	}
	for _, e := range l.Channels {
		switch e.Type {
		case spice.ChannelDisplay, spice.ChannelInputs, spice.ChannelCursor:
		default:
			continue
		}
		if e.Type == spice.ChannelDisplay && e.ID != 0 {
			continue
		}
		ch, err := c.openChannel(c.ctx, e.Type, e.ID, sid)
		if err != nil {
			return err
		}
		c.mu.Lock()
		c.extra = append(c.extra, ch)
		if e.Type == spice.ChannelInputs {
			c.inputs = ch
		}
		c.mu.Unlock()
		switch e.Type {
		case spice.ChannelDisplay:
			if err := c.displayInit(ch); err != nil {
				return err
			}
			go func() { c.fail(ch.loop(c.handleDisplay)) }()
		case spice.ChannelInputs:
			go func() { c.fail(ch.loop(c.handleInputs)) }()
		case spice.ChannelCursor:
			go func() { c.fail(ch.loop(c.handleCursor)) }()
		}
	}
	c.status("connected")
	c.syncAudio()
	return nil
}

// checkCompression refuses a preference that the server would answer with pictures that can't be drawn.
func (o Options) checkCompression() error {
	switch o.PreferredCompression {
	case 0, spice.ImageCompressionOff, spice.ImageCompressionLz:
	case spice.ImageCompressionLz4:
		if o.NoLZ4 {
			return errors.New("PreferredCompression lz4 conflicts with NoLZ4")
		}
	default:
		return fmt.Errorf("PreferredCompression %d is not supported: this client decodes pictures that are raw (1), lz (6) or lz4 (7), not QUIC, GLZ or the automatic modes, which use them", o.PreferredCompression)
	}
	return nil
}

func (c *Client) displayInit(ch *channel) error {
	size := c.opt.PixmapCachePixels
	if size == 0 {
		size = 4 << 20
	}
	id := uint8(1)
	if size < 0 {
		size, id = 0, 0
	}
	c.display.cacheLimit = size
	// The server sends the whole picture as soon as it has the init message, so the
	// preference goes first. Without one, QEMU picks QUIC for anything like a photograph,
	// which this client can't decode: the first picture would be missing.
	if spice.HasCap(ch.caps, spice.DisplayCapPrefCompression) {
		pref := c.opt.PreferredCompression
		lz4 := !c.opt.NoLZ4 && spice.HasCap(ch.caps, spice.DisplayCapLZ4Compression)
		if pref == 0 || (pref == spice.ImageCompressionLz4 && !lz4) {
			pref = spice.ImageCompressionLz
			if lz4 {
				pref = spice.ImageCompressionLz4
			}
		}
		if err := ch.send(spice.MsgcDisplayPreferredCompression, spice.EncodePreferredCompression(pref)); err != nil {
			return err
		}
	}
	if c.opt.Lossy && spice.HasCap(ch.caps, spice.DisplayCapLossyPicture) {
		c.mu.Lock()
		c.dispCh, c.picture = ch, c.opt.Picture
		c.mu.Unlock()
		if err := ch.send(spice.MsgcDisplayPicture, spice.EncodePicture(c.opt.Picture, 0)); err != nil {
			return err
		}
	}
	if err := ch.send(spice.MsgcDisplayInit, spice.DisplayInit{PixmapCacheID: id, PixmapCacheSize: size}.Encode()); err != nil {
		return err
	}
	// No PREFERRED_VIDEO_CODEC_TYPE message: the SPICE server of the QEMU that Incus ships ended its whole process at it (with the
	// capability advertised, sent before the init message or after it). The server chooses among the codecs said in the capabilities.
	return nil
}

// SetPicture changes the Picture setting (spice.PictureSharp, PictureBalanced, PictureFast) of a viewer that announced
// Lossy; with a server that does not take it there is nothing to change and it is not an error.
func (c *Client) SetPicture(mode uint8) error {
	if mode > spice.PictureFast {
		return fmt.Errorf("picture mode %d is not known", mode)
	}
	c.mu.Lock()
	ch := c.dispCh
	c.picture = mode
	c.mu.Unlock()
	if ch == nil {
		return nil
	}
	return ch.send(spice.MsgcDisplayPicture, spice.EncodePicture(mode, 0))
}

// requestResync asks the server for the whole picture again, at most once a second: after a draw was dropped the
// area it covered is out of date, and the exact picture of the same area is what puts it right. c.mu is held.
func (c *Client) requestResync() {
	ch := c.dispCh
	if ch == nil || time.Since(c.lastResync) < maxResyncEvery {
		return
	}
	c.lastResync = time.Now()
	mode := c.picture
	go func() { _ = ch.send(spice.MsgcDisplayPicture, spice.EncodePicture(mode, spice.PictureFlagResync)) }()
}
