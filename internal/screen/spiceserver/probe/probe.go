// Package probe is a minimal SPICE client (Go, native) used to test the
// server: it links the main, display, inputs and cursor channels, keeps the
// ack protocol, rebuilds the screen from DRAW_COPY and counts bytes.
package probe

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

// Client is one viewer session.
type Client struct {
	Dial func() (net.Conn, error)
	// NoAck makes the display channel never acknowledge (for flow-control tests).
	NoAck bool
	// NoPong makes the display channel acknowledge messages but never answer pings.
	NoPong bool
	// AckDelay delays every acknowledgement (a slow client).
	AckDelay time.Duration
	// PreferRaw sends ImageCompressionOff.
	PreferRaw bool
	// Lossy announces the capability to draw JPEG (spice.DisplayCapLossyPicture) and sends Picture as the setting.
	Lossy   bool
	Picture uint8
	// OnDraw is called with every DRAW_COPY, after it was applied (on the display goroutine; it must not block).
	OnDraw func(dc spice.DrawCopy)
	// AgentCaps are the agent capability bits the client announces (default:
	// monitors config and reply).
	AgentCaps []int
	// AgentIn receives every complete agent message from the guest.
	AgentIn chan AgentMsg
	// AgentTokens is what StartAgent hands the guest (default 10).
	AgentTokens int
	mainW       sync.Mutex
	mainSerial  uint64
	agentBuf    []byte
	agentNeed   int

	sessionID uint32
	main      net.Conn
	inputs    net.Conn
	mu        sync.Mutex // protects fb
	fb        *image.RGBA
	W, H      int
	inputsW   sync.Mutex
	inSerial  uint64
	inMini    bool

	BytesIn                          atomic.Int64
	DrawCopy                         atomic.Int64
	LZ4Images                        atomic.Int64
	JPEGImages, RefineImages         atomic.Int64 // JPEG draws; LZ4 draws flagged as making a lossy area exact
	JPEGBytes, LZ4Bytes, RefineBytes atomic.Int64
	dispConn                         net.Conn
	dispMini                         bool
	dispW                            sync.Mutex
	dispSer                          uint64
	RawImages                        atomic.Int64
	Surfaces                         atomic.Int64
	Streams                          atomic.Int64 // display stream messages seen (the server must never send any)
	Pings                            atomic.Int64 // pings answered on the display channel
	// Notices are the texts of NOTIFY messages the guest sent on the main channel.
	Notices   chan string
	Cursors   atomic.Int64
	Msgs      atomic.Int64
	LastDraw  atomic.Int64 // unix nanoseconds
	conns     []net.Conn
	closed    atomic.Bool
	Errs      chan error
	CursorImg atomic.Pointer[spice.Cursor]
}

type counting struct {
	net.Conn
	c *Client
}

func (c *counting) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.c.BytesIn.Add(int64(n))
	return n, err
}

func (c *Client) link(connID uint32, typ uint8, caps []uint32) (net.Conn, bool, error) {
	conn, err := c.Dial()
	if err != nil {
		return nil, false, err
	}
	lm := spice.LinkMess{ConnectionID: connID, ChannelType: typ, CommonCaps: spice.CapWords(spice.CommonCapAuthSpice, spice.CommonCapMiniHeader), ChannelCaps: caps}
	if _, err := conn.Write(lm.Encode()); err != nil {
		return nil, false, err
	}
	rep, err := spice.ReadLinkReply(conn)
	if err != nil {
		return nil, false, err
	}
	if rep.Error != 0 {
		return nil, false, fmt.Errorf("link error %d", rep.Error)
	}
	ct, err := spice.EncryptTicket(rep.PubKey, "")
	if err != nil {
		return nil, false, err
	}
	if _, err := conn.Write(ct); err != nil {
		return nil, false, err
	}
	var res [4]byte
	if _, err := io.ReadFull(conn, res[:]); err != nil {
		return nil, false, err
	}
	if binary.LittleEndian.Uint32(res[:]) != 0 {
		return nil, false, errors.New("ticket refused")
	}
	mini := spice.HasCap(rep.CommonCaps, spice.CommonCapMiniHeader)
	c.conns = append(c.conns, conn)
	return &counting{Conn: conn, c: c}, mini, nil
}

func (c *Client) send(w io.Writer, mini bool, typ uint16, body []byte, mu *sync.Mutex, serial *uint64) {
	if mu != nil {
		mu.Lock()
		defer mu.Unlock()
		*serial++
	}
	var s uint64
	if serial != nil {
		s = *serial
	}
	_, _ = w.Write(spice.Marshal(typ, body, s, mini))
}

// Connect links all channels. It returns once the display has its first surface.
func (c *Client) Connect() error {
	c.Errs = make(chan error, 8)
	mc, mini, err := c.link(0, spice.ChannelMain, nil)
	if err != nil {
		return err
	}
	c.main = mc
	h, body, err := spice.ReadMessage(mc, mini)
	if err != nil {
		return err
	}
	// SET_ACK first
	if h.Type == spice.MsgSetAck {
		sa, _ := spice.DecodeSetAck(body)
		c.send(mc, mini, spice.MsgcAckSync, sa.EncodeAckSync(), nil, nil)
		h, body, err = spice.ReadMessage(mc, mini)
		if err != nil {
			return err
		}
	}
	if h.Type != spice.MsgMainInit {
		return fmt.Errorf("expected MAIN_INIT, got %d", h.Type)
	}
	mi, err := spice.DecodeMainInit(body)
	if err != nil {
		return err
	}
	c.sessionID = mi.SessionID
	c.send(mc, mini, spice.MsgcMainAttachChannels, nil, nil, nil)
	go c.mainLoop(mc, mini)

	dcaps := []int{spice.DisplayCapMonitorsConfig, spice.DisplayCapLZ4Compression, spice.DisplayCapPrefCompression, spice.DisplayCapSizedStream}
	if c.Lossy {
		dcaps = append(dcaps, spice.DisplayCapLossyPicture)
	}
	dc, dmini, err := c.link(c.sessionID, spice.ChannelDisplay, spice.CapWords(dcaps...))
	if err != nil {
		return err
	}
	c.dispConn, c.dispMini = dc, dmini
	ic, imini, err := c.link(c.sessionID, spice.ChannelInputs, nil)
	if err != nil {
		return err
	}
	c.inputs = ic
	cc, cmini, err := c.link(c.sessionID, spice.ChannelCursor, nil)
	if err != nil {
		return err
	}
	_ = imini
	c.inMini = imini
	go c.displayLoop(dc, dmini)
	go c.drain(ic, imini)
	go c.drain(cc, cmini)
	var w sync.Mutex
	var ser uint64
	if c.PreferRaw {
		c.send(dc, dmini, spice.MsgcDisplayPreferredCompression, spice.EncodePreferredCompression(spice.ImageCompressionOff), &w, &ser)
	} else {
		c.send(dc, dmini, spice.MsgcDisplayPreferredCompression, spice.EncodePreferredCompression(spice.ImageCompressionLz4), &w, &ser)
	}
	if c.Lossy {
		c.send(dc, dmini, spice.MsgcDisplayPicture, spice.EncodePicture(c.Picture, 0), &w, &ser)
	}
	c.send(dc, dmini, spice.MsgcDisplayInit, spice.DisplayInit{PixmapCacheID: 1, PixmapCacheSize: 1 << 20, GlzDictionaryID: 1, GlzDictionaryWindow: 1 << 20}.Encode(), &w, &ser)
	for i := 0; i < 100; i++ {
		c.mu.Lock()
		ok := c.fb != nil
		c.mu.Unlock()
		if ok {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return errors.New("no display surface")
}

// AgentMsg is one agent message received from the guest.
type AgentMsg struct {
	Type uint32
	Data []byte
}

func (c *Client) mainLoop(conn net.Conn, mini bool) {
	var ws sync.Mutex
	var ser uint64
	var window uint32
	var n uint32
	for {
		h, body, err := spice.ReadMessage(conn, mini)
		if err != nil {
			c.fail(err)
			return
		}
		n++
		if h.Type == spice.MsgSetAck {
			sa, _ := spice.DecodeSetAck(body)
			window = sa.Window
			n = 0
			c.send(conn, mini, spice.MsgcAckSync, sa.EncodeAckSync(), &ws, &ser)
		}
		if window > 0 && n >= window {
			n = 0
			c.send(conn, mini, spice.MsgcAck, nil, &ws, &ser)
		}
		switch h.Type {
		case spice.MsgMainChannelsList:
		case spice.MsgNotify:
			if n, err := spice.DecodeNotify(body); err == nil && c.Notices != nil {
				select {
				case c.Notices <- n.Message:
				default:
				}
			}
		case spice.MsgMainAgentData:
			c.send(conn, mini, spice.MsgcMainAgentToken, spice.EncodeU32(1), &c.mainW, &c.mainSerial)
			c.agentChunk(body)
		}
	}
}

// agentChunk reassembles agent messages (mainLoop goroutine only).
func (c *Client) agentChunk(b []byte) {
	if c.agentNeed == 0 {
		hd, err := spice.DecodeAgentHeader(b)
		if err != nil || hd.Size > spice.MaxClipboardText+64 {
			c.fail(fmt.Errorf("bad agent header: %v", err))
			return
		}
		c.agentNeed = spice.AgentHeaderLen + int(hd.Size)
		c.agentBuf = c.agentBuf[:0]
	}
	c.agentBuf = append(c.agentBuf, b...)
	if len(c.agentBuf) < c.agentNeed {
		return
	}
	hd, _ := spice.DecodeAgentHeader(c.agentBuf)
	data := append([]byte(nil), c.agentBuf[spice.AgentHeaderLen:]...)
	c.agentNeed = 0
	if hd.Type == spice.AgentMsgAnnounceCapabilities {
		if req, _, _ := spice.DecodeAgentCaps(data); req {
			c.SendAgent(spice.AgentMsgAnnounceCapabilities, spice.EncodeAgentCaps(false, c.caps()))
		}
	}
	if c.AgentIn != nil {
		select {
		case c.AgentIn <- AgentMsg{hd.Type, data}:
		default:
			c.fail(errors.New("agent message queue of the probe is full"))
		}
	}
}

func (c *Client) caps() []uint32 {
	if c.AgentCaps == nil {
		return spice.CapWords(spice.AgentCapMonitorsConfig, spice.AgentCapReply)
	}
	return spice.CapWords(c.AgentCaps...)
}

// SendAgent sends one agent message (chunked) on the main channel.
func (c *Client) SendAgent(typ uint32, data []byte) {
	c.sendAgent(c.main, true, &c.mainW, &c.mainSerial, typ, data)
}

func (c *Client) sendAgent(conn net.Conn, mini bool, mu *sync.Mutex, ser *uint64, typ uint32, data []byte) {
	if mu == &c.mainW {
		mu.Lock()
		defer mu.Unlock()
		mu, ser = nil, &c.mainSerial
	}
	msg := spice.AgentMessage(typ, data)
	for len(msg) > 0 {
		n := min(len(msg), spice.AgentMaxData)
		c.send(conn, mini, spice.MsgcMainAgentData, msg[:n], mu, ser)
		msg = msg[n:]
	}
}

// StartAgent announces the client to the (virtual) agent; call before Resize.
func (c *Client) StartAgent() {
	n := c.AgentTokens
	if n == 0 {
		n = 10
	}
	c.send(c.main, true, spice.MsgcMainAgentStart, spice.EncodeU32(uint32(n)), &c.mainW, &c.mainSerial)
}

// Resize asks for a new screen size like a browser tab that was resized.
func (c *Client) Resize(w, h int) {
	c.SendAgent(spice.AgentMsgMonitorsConfig, spice.EncodeAgentMonitorsConfig(0, []spice.AgentMonitor{{Width: uint32(w), Height: uint32(h), Depth: 32}}))
}

func (c *Client) fail(err error) {
	if c.closed.Load() {
		return
	}
	select {
	case c.Errs <- err:
	default:
	}
}

func (c *Client) drain(conn net.Conn, mini bool) {
	var ws sync.Mutex
	var ser uint64
	var window, n uint32
	for {
		h, body, err := spice.ReadMessage(conn, mini)
		if err != nil {
			c.fail(err)
			return
		}
		n++
		switch h.Type {
		case spice.MsgSetAck:
			sa, _ := spice.DecodeSetAck(body)
			window, n = sa.Window, 0
			c.send(conn, mini, spice.MsgcAckSync, sa.EncodeAckSync(), &ws, &ser)
		case spice.MsgCursorSet, spice.MsgCursorInit:
			c.Cursors.Add(1)
			if h.Type == spice.MsgCursorSet {
				if cs, err := spice.DecodeCursorSet(body); err == nil {
					cur := cs.Cursor
					c.CursorImg.Store(&cur)
				}
			}
		}
		if window > 0 && n >= window {
			n = 0
			c.send(conn, mini, spice.MsgcAck, nil, &ws, &ser)
		}
	}
}

func (c *Client) displayLoop(conn net.Conn, mini bool) {
	var ws sync.Mutex
	var ser uint64
	var window, n uint32
	for {
		h, body, err := spice.ReadMessage(conn, mini)
		if err != nil {
			c.fail(err)
			return
		}
		c.Msgs.Add(1)
		if h.Type >= spice.MsgDisplayStreamCreate && h.Type <= spice.MsgDisplayStreamCreate+5 {
			c.Streams.Add(1)
		}
		n++
		switch h.Type {
		case spice.MsgSetAck:
			sa, _ := spice.DecodeSetAck(body)
			window, n = sa.Window, 0
			c.send(conn, mini, spice.MsgcAckSync, sa.EncodeAckSync(), &ws, &ser)
		case spice.MsgDisplaySurfaceCreate:
			sc, err := spice.DecodeSurfaceCreate(body)
			if err != nil {
				c.fail(err)
				return
			}
			c.mu.Lock()
			c.W, c.H = int(sc.Width), int(sc.Height)
			c.fb = image.NewRGBA(image.Rect(0, 0, c.W, c.H))
			c.mu.Unlock()
			c.Surfaces.Add(1)
		case spice.MsgPing:
			if !c.NoAck && !c.NoPong {
				if pg, err := spice.DecodePing(body); err == nil {
					c.Pings.Add(1)
					c.send(conn, mini, spice.MsgcPong, pg.EncodePong(), &ws, &ser)
				}
			}
		case spice.MsgDisplaySurfaceDestroy:
		case spice.MsgDisplayDrawCopy:
			dc, err := spice.DecodeDrawCopy(body)
			if err != nil {
				c.fail(err)
				return
			}
			if err := c.draw(dc); err != nil {
				c.fail(err)
				return
			}
			c.DrawCopy.Add(1)
			if c.OnDraw != nil {
				c.OnDraw(dc)
			}
			c.LastDraw.Store(time.Now().UnixNano())
		}
		if window > 0 && n >= window && !c.NoAck {
			n = 0
			if c.AckDelay > 0 {
				time.Sleep(c.AckDelay)
			}
			c.send(conn, mini, spice.MsgcAck, nil, &ws, &ser)
		}
	}
}

func (c *Client) draw(dc spice.DrawCopy) error {
	im := dc.Image
	if im == nil {
		return errors.New("draw without image")
	}
	var rgba []byte
	var err error
	switch im.Type {
	case spice.ImageBitmap:
		c.RawImages.Add(1)
		rgba, err = im.ToRGBA()
	case spice.ImageLZ4:
		c.LZ4Images.Add(1)
		if im.Flags&spice.ImageFlagRefine != 0 {
			c.RefineImages.Add(1)
			c.RefineBytes.Add(int64(len(im.Data)))
		} else {
			c.LZ4Bytes.Add(int64(len(im.Data)))
		}
		rgba, err = spice.DecodeLZ4Image(im.Data, int(im.Width), int(im.Height))
	case spice.ImageJPEG:
		if !c.Lossy {
			return errors.New("the server sent JPEG to a viewer that did not announce it")
		}
		c.JPEGImages.Add(1)
		c.JPEGBytes.Add(int64(len(im.Data)))
		img, jerr := jpeg.Decode(bytes.NewReader(im.Data))
		if jerr != nil {
			return jerr
		}
		b := img.Bounds()
		if b.Dx() != int(im.Width) || b.Dy() != int(im.Height) {
			return errors.New("jpeg size differs from the draw")
		}
		rgba = make([]byte, b.Dx()*b.Dy()*4)
		for y := 0; y < b.Dy(); y++ {
			for x := 0; x < b.Dx(); x++ {
				r, g, bl, _ := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
				o := (y*b.Dx() + x) * 4
				rgba[o], rgba[o+1], rgba[o+2], rgba[o+3] = byte(r>>8), byte(g>>8), byte(bl>>8), 255
			}
		}
	default:
		return fmt.Errorf("image type %d", im.Type)
	}
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fb == nil {
		return errors.New("draw before surface")
	}
	b := dc.Base.Box
	w, h := int(im.Width), int(im.Height)
	for y := 0; y < h; y++ {
		dy := int(b.Top) + y
		if dy < 0 || dy >= c.H {
			continue
		}
		for x := 0; x < w; x++ {
			dx := int(b.Left) + x
			if dx < 0 || dx >= c.W {
				continue
			}
			o := (dy*c.W + dx) * 4
			s := (y*w + x) * 4
			c.fb.Pix[o], c.fb.Pix[o+1], c.fb.Pix[o+2], c.fb.Pix[o+3] = rgba[s], rgba[s+1], rgba[s+2], 255
		}
	}
	return nil
}

func (c *Client) inputSend(typ uint16, body []byte) {
	c.inputsW.Lock()
	defer c.inputsW.Unlock()
	c.inSerial++
	_, _ = c.inputs.Write(spice.Marshal(typ, body, c.inSerial, c.inMini))
}

// Mouse moves the pointer; Button presses (down) or releases.
func (c *Client) Mouse(x, y int) {
	c.inputSend(spice.MsgcInputsMousePosition, spice.MousePosition{X: uint32(x), Y: uint32(y)}.Encode())
}
func (c *Client) Button(b uint8, down bool) {
	t := spice.MsgcInputsMouseRelease
	if down {
		t = spice.MsgcInputsMousePress
	}
	c.inputSend(t, spice.MouseButton{Button: b}.Encode())
}

// Key sends a DOM KeyboardEvent.code (e.g. "KeyA").
func (c *Client) Key(code string, down bool) {
	sc, ok := spice.Scancode(code)
	if !ok {
		return
	}
	if down {
		c.inputSend(spice.MsgcInputsKeyDown, spice.EncodeKey(spice.KeyDownCode(sc)))
	} else {
		c.inputSend(spice.MsgcInputsKeyUp, spice.EncodeKey(spice.KeyUpCode(sc)))
	}
}

// Size reports the surface size.
func (c *Client) Size() (int, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.W, c.H
}

// Image returns a copy of the current screen.
func (c *Client) Image() *image.RGBA {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fb == nil {
		return nil
	}
	cp := image.NewRGBA(c.fb.Rect)
	copy(cp.Pix, c.fb.Pix)
	return cp
}

// SavePNG writes the current screen.
func (c *Client) SavePNG(path string) error {
	img := c.Image()
	if img == nil {
		return errors.New("no screen")
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return png.Encode(f, img)
}

// Close drops all channels.
func (c *Client) Close() {
	c.closed.Store(true)
	for _, cn := range c.conns {
		cn.Close()
	}
}

// SetPicture sends the Picture setting (spice.PictureSharp ...), with the flag that asks for the whole picture again if
// resync is set.
func (c *Client) SetPicture(mode uint8, resync bool) {
	var flags uint8
	if resync {
		flags = spice.PictureFlagResync
	}
	c.send(c.dispConn, c.dispMini, spice.MsgcDisplayPicture, spice.EncodePicture(mode, flags), &c.dispW, &c.dispSer)
}
