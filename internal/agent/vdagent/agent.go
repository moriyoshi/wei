package vdagent

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"sync"
	"time"
	"unicode/utf8"
)

// ClipState says what the machine's clipboard holds.
type ClipState int

const (
	ClipEmpty   ClipState = iota
	ClipText              // text that may be shared
	ClipPrivate           // text that must not be (a password manager says so)
	ClipOther             // something that is not text
)

// Backend is the machine's screen and clipboard, as the agent reaches them. Its
// methods may take seconds; the agent never calls two of the same kind at once.
// An error says "not now" (nobody is signed in, the lock screen is up): the
// agent tells the viewer so and goes on.
type Backend interface {
	// SetScreen asks for a screen of w by h pixels and returns the size the
	// machine has afterwards, which is the closest it takes when it does not
	// take that one.
	SetScreen(w, h int) (gotW, gotH int, err error)
	// Pointer moves the pointer to x,y (pixels of the machine's screen, already checked to be on it) and sets the buttons
	// to the mask (the Button* bits). It is called in order, from one goroutine, with moves of the same buttons joined.
	Pointer(x, y int, buttons uint32) error
	// ClipSeq is a number that changes whenever the clipboard does.
	ClipSeq() (uint32, error)
	// ClipRead returns the text on the clipboard (with \n line ends) when it is shareable text.
	ClipRead() (string, ClipState, error)
	// ClipWrite puts text (with \n line ends) on the clipboard.
	ClipWrite(text string) error
}

// Options configure an Agent.
type Options struct {
	Backend Backend
	// Clipboard says whether the machine can share its clipboard; it is announced as a capability only then.
	Clipboard bool
	// Logf logs what is worth a line of a log. It is never given clipboard text or keys.
	Logf func(format string, args ...any)
	// PollEvery is how often the clipboard is looked at while the viewer shares it (default 500 ms).
	PollEvery time.Duration
}

// Agent is one guest agent. Serve runs it on one open port.
type Agent struct {
	o    Options
	logs sync.Map // what was logged once
}

// New returns an Agent.
func New(o Options) *Agent {
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	if o.PollEvery <= 0 {
		o.PollEvery = 500 * time.Millisecond
	}
	return &Agent{o: o}
}

func (a *Agent) once(key, format string, args ...any) {
	if _, dup := a.logs.LoadOrStore(key, true); !dup {
		a.o.Logf(format, args...)
	}
}

func (a *Agent) ourCaps() []int {
	bits := []int{CapMonitorsConfig, CapReply, CapFileXferDisabled, CapResizeHint}
	if a.o.Clipboard {
		bits = append(bits, CapClipboardByDemand)
	}
	return bits
}

// conn is the state of one open port.
type conn struct {
	a      *Agent
	port   io.ReadWriteCloser
	out    chan [][]byte
	err    error // why a writer ended the connection
	cancel context.CancelFunc

	mu          sync.Mutex
	clientCaps  []uint32
	pendingText bool // we asked the viewer for its text and it has not come
	grabbed     bool // the viewer was told that we have text
	seq         uint32
	seqKnown    bool
	resize      chan resizeReq
	mouseWake   chan struct{}
	mouseMu     sync.Mutex
	mouseQ      []pointerEvent
	clip        chan func()
	seen        int // messages logged
}

// send queues a message for the port. The port may take nothing for a long
// while (the host reads only when a viewer is connected), so nothing here
// waits for it: a full queue drops the message and says so once.
func (c *conn) send(typ uint32, body []byte) error {
	select {
	case c.out <- encode(typ, body):
		return nil
	default:
		c.a.once("outfull", "the console's agent channel is not being read: messages are being dropped")
		return errors.New("the port is not taking messages")
	}
}

// writer gives the queued messages to the port, one whole message at a time.
func (c *conn) writer(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case chunks := <-c.out:
			for _, ch := range chunks {
				if _, err := c.port.Write(ch); err != nil {
					c.fail(err)
					return
				}
			}
		}
	}
}

// fail ends the connection: the reader gets an error from the closed port.
func (c *conn) fail(err error) {
	c.mu.Lock()
	if c.err == nil {
		c.err = err
	}
	c.mu.Unlock()
	c.cancel()
}

func (c *conn) reply(typ uint32, ok bool) {
	c.mu.Lock()
	want := hasCap(c.clientCaps, CapReply)
	c.mu.Unlock()
	if !want {
		return
	}
	e := uint32(replyError)
	if ok {
		e = replySuccess
	}
	_ = c.send(MsgReply, u32s(typ, e))
}

func (c *conn) clipEnabled() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.a.o.Clipboard && hasCap(c.clientCaps, CapClipboardByDemand)
}

// Serve speaks the protocol on the port until the port fails, ctx ends, or the
// stream stops making sense; it always closes the port. The error is why.
func (a *Agent) Serve(ctx context.Context, port io.ReadWriteCloser) error {
	ctx, cancel := context.WithCancel(ctx)
	c := &conn{a: a, port: port, cancel: cancel, resize: make(chan resizeReq, 1), mouseWake: make(chan struct{}, 1), clip: make(chan func(), 8), out: make(chan [][]byte, 64)}
	var wg sync.WaitGroup
	defer func() {
		cancel()
		port.Close()
		wg.Wait()
	}()
	go func() { <-ctx.Done(); port.Close() }()
	wg.Add(5)
	go func() { defer wg.Done(); c.mouseWorker(ctx) }()
	go func() { defer wg.Done(); c.writer(ctx) }()
	go func() { defer wg.Done(); c.resizeWorker(ctx) }()
	go func() { defer wg.Done(); c.clipWorker(ctx) }()
	go func() { defer wg.Done(); c.poller(ctx) }()

	// Say that we are here, and ask what the viewer can do. (A viewer that connects later asks us.)
	if err := c.send(MsgAnnounceCapabilities, capsBody(true, a.ourCaps()...)); err != nil {
		return err
	}
	br := bufio.NewReaderSize(port, 4096) // the port is read in larger pieces than a header
	var asm [3]assembler
	nchunks := 0
	var hdr [chunkHeaderLen]byte
	data := make([]byte, maxChunkIn)
	for {
		p, n, err := readChunk(br, &hdr, data)
		if err != nil {
			c.mu.Lock()
			werr := c.err
			c.mu.Unlock()
			if werr != nil {
				return werr
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		if nchunks < 20 {
			nchunks++
			a.o.Logf("SPICE agent: chunk for port %d, %d bytes", p, n)
		}
		if p != portClient && p != portServer {
			continue // a port that is none of ours
		}
		msgs, err := asm[p].feed(data[:n])
		for _, m := range msgs {
			c.handle(m)
		}
		if err != nil {
			return err
		}
	}
}

func (c *conn) handle(m message) {
	a := c.a
	// What arrives on the channel, by type and size only, for the first ones of a connection: a console that
	// does not work is found out from this line.
	if c.seen < 40 {
		c.seen++
		a.o.Logf("SPICE agent: message type %d, %d bytes", m.typ, len(m.body))
	}
	switch m.typ {
	case MsgAnnounceCapabilities:
		req, words, err := parseCaps(m.body)
		if err != nil {
			return
		}
		a.o.Logf("SPICE agent: the viewer announced capabilities %x (asks for ours: %v)", words, req)
		c.mu.Lock()
		was := c.a.o.Clipboard && hasCap(c.clientCaps, CapClipboardByDemand)
		c.clientCaps = words
		now := c.a.o.Clipboard && hasCap(words, CapClipboardByDemand)
		if now && !was {
			c.seqKnown = false // what is on the clipboard now is not offered: only what changes after the viewer asked for sharing
		}
		if was && !now {
			c.pendingText, c.grabbed = false, false
		}
		c.mu.Unlock()
		if req {
			_ = c.send(MsgAnnounceCapabilities, capsBody(false, a.ourCaps()...))
		}
	case MsgClientDisconnected:
		c.mu.Lock()
		c.clientCaps, c.pendingText, c.grabbed = nil, false, false
		c.mu.Unlock()
	case MsgMonitorsConfig:
		w, h, err := monitorsFirst(m.body)
		if err != nil {
			a.once("badmon", "the viewer sent a screen size that can't be used: %v", err)
			c.reply(MsgMonitorsConfig, false)
			return
		}
		c.askResize(resizeReq{w, h, true})
	case MsgResizeHint:
		w, h, err := hintSize(m.body)
		if err != nil {
			a.once("badhint", "the viewer sent a screen size that can't be used: %v", err)
			return
		}
		c.askResize(resizeReq{w, h, false})
	case MsgClipboardGrab:
		if !c.clipEnabled() {
			return
		}
		if len(m.body) < 4 {
			return
		}
		text := false
		for i := 0; i+4 <= len(m.body) && i < 128; i += 4 {
			if binary.LittleEndian.Uint32(m.body[i:]) == ClipboardUTF8Text {
				text = true
			}
		}
		if !text { // only text is shared
			return
		}
		c.mu.Lock()
		c.pendingText = true
		c.mu.Unlock()
		_ = c.send(MsgClipboardRequest, u32s(ClipboardUTF8Text))
	case MsgClipboard:
		if !c.clipEnabled() || len(m.body) < 4 {
			return
		}
		typ := binary.LittleEndian.Uint32(m.body)
		c.mu.Lock()
		want := c.pendingText
		c.mu.Unlock()
		if typ != ClipboardUTF8Text || !want {
			return
		}
		text := m.body[4:]
		if len(text) > MaxClipboardText || !utf8.Valid(text) {
			a.once("badclip", "clipboard text from the viewer refused: it is too long or not UTF-8")
			return
		}
		s := string(text)
		c.queueClip(func() { c.writeClip(s) })
	case MsgClipboardRequest:
		if len(m.body) < 4 {
			return
		}
		typ := binary.LittleEndian.Uint32(m.body)
		c.queueClip(func() { c.answerRequest(typ) })
	case MsgClipboardRelease:
		c.mu.Lock()
		c.pendingText = false
		c.mu.Unlock()
	case MsgDisplayConfig:
		c.reply(MsgDisplayConfig, false) // nothing of it is done here
	case MsgMouseState:
		// The server (spice-server) gives a client-mode pointer to the agent, whatever the agent says it can do, as
		// soon as an agent has the channel open: not doing it leaves the pointer dead.
		x, y, b, err := mouseState(m.body)
		if err != nil {
			a.once("badmouse", "a pointer position that can't be used was dropped: %v", err)
			return
		}
		c.askMouse(x, y, b)
	case MsgReply, MsgMaxClipboard, MsgAudioVolumeSync, MsgGraphicsDeviceInfo:
		// not ours to do; no answer is asked for
	case MsgFileXferStart, MsgFileXferStatus, MsgFileXferData:
		// File transfer is refused by the capability we announce (file transfer disabled); a viewer that sends it anyway is not answered.
		a.once("xfer", "the viewer sent a file transfer message: it is not supported here and was dropped")
	default:
		a.once("type", "an agent message of type %d was ignored", m.typ)
	}
}

// resizeReq is a size to apply; reply says whether the viewer waits for an answer (a monitors config does, a hint does not).
type resizeReq struct {
	w, h  int
	reply bool
}

// askResize hands a size to the worker. The last ask wins: one that is still waiting is replaced.
func (c *conn) askResize(r resizeReq) {
	select {
	case old := <-c.resize:
		if old.reply && !r.reply { // the answer owed to the replaced ask is not lost
			r.reply = true
		}
	default:
	}
	c.resize <- r
}

func (c *conn) queueClip(f func()) {
	select {
	case c.clip <- f:
	default:
		c.a.once("clipbusy", "clipboard requests are coming faster than the machine can deal with them: some were dropped")
	}
}

func (c *conn) clipWorker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case f := <-c.clip:
			f()
		}
	}
}

func (c *conn) resizeWorker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case rq := <-c.resize:
			gw, gh, err := c.a.o.Backend.SetScreen(rq.w, rq.h)
			c.a.o.Logf("SPICE agent: screen %dx%d asked, now %dx%d, error: %v", rq.w, rq.h, gw, gh, err)
			if err != nil {
				c.a.once("resize:"+err.Error(), "the screen size could not be changed: %v", err)
			} else if gw != rq.w || gh != rq.h {
				c.a.once("closest", "the machine takes only some screen sizes: it was given %dx%d for %dx%d", gw, gh, rq.w, rq.h)
			}
			if rq.reply {
				c.reply(MsgMonitorsConfig, err == nil)
			}
		}
	}
}

func (c *conn) writeClip(text string) {
	c.mu.Lock()
	c.pendingText = false
	c.mu.Unlock()
	if err := c.a.o.Backend.ClipWrite(text); err != nil {
		c.a.once("clipwrite:"+err.Error(), "the clipboard could not be set: %v", err)
		return
	}
	// What we set is not news to the viewer.
	if s, err := c.a.o.Backend.ClipSeq(); err == nil {
		c.mu.Lock()
		c.seq, c.seqKnown = s, true
		c.mu.Unlock()
	}
}

func (c *conn) answerRequest(typ uint32) {
	none := u32s(ClipboardNone)
	if typ != ClipboardUTF8Text || !c.clipEnabled() {
		_ = c.send(MsgClipboard, none)
		return
	}
	text, st, err := c.a.o.Backend.ClipRead()
	if err != nil || st != ClipText || len(text) > MaxClipboardText {
		_ = c.send(MsgClipboard, none)
		return
	}
	_ = c.send(MsgClipboard, append(u32s(ClipboardUTF8Text), text...))
}

// poller tells the viewer when the machine's clipboard changes, while it is shared.
func (c *conn) poller(ctx context.Context) {
	t := time.NewTicker(c.a.o.PollEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if !c.clipEnabled() {
			continue
		}
		s, err := c.a.o.Backend.ClipSeq()
		if err != nil {
			continue
		}
		c.mu.Lock()
		first, changed := !c.seqKnown, c.seqKnown && s != c.seq
		c.seq, c.seqKnown = s, true
		grabbed := c.grabbed
		c.mu.Unlock()
		if first || !changed {
			continue
		}
		_, st, err := c.a.o.Backend.ClipRead()
		switch {
		case err == nil && st == ClipText:
			c.mu.Lock()
			c.grabbed = true
			c.mu.Unlock()
			_ = c.send(MsgClipboardGrab, u32s(ClipboardUTF8Text))
		case grabbed:
			c.mu.Lock()
			c.grabbed = false
			c.mu.Unlock()
			_ = c.send(MsgClipboardRelease, nil)
		}
	}
}

// ---- keeping the port open ----

// ErrNoPort is what an opener returns when the machine has no such port (it is not a VM, or has no SPICE agent channel).
var ErrNoPort = errors.New("no SPICE agent port")

// Run opens the port with open and serves it until ctx ends, opening it again
// when it fails. A port that cannot be opened (another agent has it, or there
// is none) is logged once per reason and tried again every retry.
func (a *Agent) Run(ctx context.Context, open func() (io.ReadWriteCloser, error), retry time.Duration) {
	if retry <= 0 {
		retry = 30 * time.Second
	}
	for ctx.Err() == nil {
		port, err := open()
		if err != nil {
			if errors.Is(err, ErrNoPort) {
				a.once("noport", "no SPICE agent port: this machine has no screen to resize or clipboard to share through the console")
			} else {
				a.once("open:"+err.Error(), "the SPICE agent port can't be opened (another agent may have it): %v; standing aside and trying again every %s", err, retry)
			}
		} else {
			a.o.Logf("SPICE agent: serving the console's agent channel")
			err = a.Serve(ctx, port)
			if ctx.Err() != nil {
				return
			}
			a.o.Logf("SPICE agent: the channel ended: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(retry):
		}
	}
}

// pointerEvent is a position and the buttons held there.
type pointerEvent struct {
	x, y    int
	buttons uint32
}

// askMouse queues a pointer event. Events that differ only in position are joined into the last one waiting (a
// move is worth only its last position); one that changes the buttons is kept, so no click is lost. A full queue
// (the machine can't keep up) replaces its last event.
func (c *conn) askMouse(x, y int, buttons uint32) {
	e := pointerEvent{x, y, buttons}
	c.mouseMu.Lock()
	if n := len(c.mouseQ); n > 0 && c.mouseQ[n-1].buttons == buttons {
		c.mouseQ[n-1] = e
	} else if n >= maxMouseQueue {
		c.mouseQ[n-1] = e
	} else {
		c.mouseQ = append(c.mouseQ, e)
	}
	c.mouseMu.Unlock()
	select {
	case c.mouseWake <- struct{}{}:
	default:
	}
}

func (c *conn) mouseWorker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.mouseWake:
		}
		for {
			c.mouseMu.Lock()
			if len(c.mouseQ) == 0 {
				c.mouseMu.Unlock()
				break
			}
			e := c.mouseQ[0]
			c.mouseQ = c.mouseQ[1:]
			c.mouseMu.Unlock()
			if err := c.a.o.Backend.Pointer(e.x, e.y, e.buttons); err != nil {
				c.a.once("mouse:"+err.Error(), "the pointer could not be moved: %v", err)
			}
			if ctx.Err() != nil {
				return
			}
		}
	}
}
