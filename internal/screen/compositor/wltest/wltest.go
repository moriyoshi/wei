// Package wltest is a small Wayland client for tests: it connects to a
// compositor, opens windows filled with one colour, and opens popups. It
// speaks the wire protocol by hand, so a test notices when the compositor's
// own tables are wrong. It is not used outside tests.
package wltest

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Client is one connection.
type Client struct {
	conn *net.UnixConn

	mu      sync.Mutex
	cond    *sync.Cond
	globals map[string]global
	serials map[uint32]uint32 // xdg_surface id -> last configure serial
	byTop   map[uint32]*Window
	byXS    map[uint32]*Window
	synced  map[uint32]bool // wl_callback ids that fired
	errs    []string
	dead    error
	next    uint32

	reg, comp, shm, wm, decoMgr             uint32
	seat, tiMgr, kbd, activation, dialogMgr uint32
	handlers                                map[uint32]func(op uint32, body []byte) // by object id, called with c.mu held
	mods                                    []string
	nkeymaps                                int
	order                                   []string // keys and text, as they arrived
	named                                   map[string]*Window
	kbFocus                                 bool // the keyboard entered one of our surfaces and has not left

	fds []int // descriptors received and not yet taken (see clipboard.go)

	// Decorate makes OpenWindow ask for server-side decorations, as a client
	// that draws no title bar of its own does.
	Decorate bool
}

type global struct{ name, version uint32 }

// Window is an open toplevel (or popup) with a buffer of its own.
type Window struct {
	c             *Client
	surf, xs, top uint32
	pool, buf     uint32
	w, h          int
	mem           *os.File
	dialog        uint32 // xdg_dialog_v1 object, once made
	closeReqs     int    // xdg_toplevel.close events (guarded by Client.mu)
	popupDone     bool   // xdg_popup.popup_done arrived (guarded by Client.mu)

	// set while Follow is on, guarded by Client.mu
	follow          bool
	snap            func(w, h int) (int, int)
	col             uint32
	cfgW, cfgH      int  // the size of the last toplevel.configure (0: any)
	cfgMax          bool // ... and whether it said maximized
	cfgFull         bool
	nconf, nanswers int
	answering       sync.Mutex // one answer at a time, in order
}

func (c *Client) bind(iface string, ver uint32) (uint32, error) {
	c.mu.Lock()
	g, ok := c.globals[iface]
	c.mu.Unlock()
	if !ok {
		return 0, fmt.Errorf("the compositor has no %s", iface)
	}
	id := c.id()
	c.send(c.reg, 0, g.name, iface, min(ver, g.version), id)
	return id, nil
}

// Dial connects to the Wayland socket at path and binds what the helpers need.
func Dial(path string) (*Client, error) {
	nc, err := net.Dial("unix", path)
	if err != nil {
		return nil, err
	}
	c := &Client{conn: nc.(*net.UnixConn), globals: map[string]global{}, serials: map[uint32]uint32{}, handlers: map[uint32]func(uint32, []byte){}, byTop: map[uint32]*Window{}, byXS: map[uint32]*Window{}, synced: map[uint32]bool{}, next: 2}
	c.cond = sync.NewCond(&c.mu)
	go c.read()
	c.reg = c.id()
	c.send(1, 1, c.reg) // wl_display.get_registry
	if err := c.sync(); err != nil {
		return nil, err
	}
	bind := c.bind
	var comp, shm, wm uint32
	if comp, err = bind("wl_compositor", 4); err != nil {
		return nil, err
	}
	if shm, err = bind("wl_shm", 1); err != nil {
		return nil, err
	}
	if wm, err = bind("xdg_wm_base", 2); err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.comp, c.shm, c.wm = comp, shm, wm // the reading goroutine looks at wm
	c.mu.Unlock()
	return c, c.sync()
}

// Close ends the connection; the compositor removes the windows.
func (c *Client) Close() {
	_ = c.conn.Close()
	c.mu.Lock()
	for _, fd := range c.fds {
		syscall.Close(fd)
	}
	c.fds = nil
	c.mu.Unlock()
}

// Err returns the protocol errors the compositor reported.
func (c *Client) Err() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.errs...)
}

func (c *Client) id() uint32 { return atomic.AddUint32(&c.next, 1) - 1 }

func pad(b []byte) []byte {
	for len(b)%4 != 0 {
		b = append(b, 0)
	}
	return b
}

func (c *Client) send(obj uint32, op uint16, args ...any) { c.sendFD(-1, obj, op, args...) }

func (c *Client) sendFD(fd int, obj uint32, op uint16, args ...any) {
	b := binary.LittleEndian.AppendUint32(nil, obj)
	b = binary.LittleEndian.AppendUint32(b, 0)
	for _, a := range args {
		switch v := a.(type) {
		case uint32:
			b = binary.LittleEndian.AppendUint32(b, v)
		case int:
			b = binary.LittleEndian.AppendUint32(b, uint32(int32(v)))
		case string:
			b = binary.LittleEndian.AppendUint32(b, uint32(len(v)+1))
			b = pad(append(append(b, v...), 0))
		default:
			panic(fmt.Sprintf("wltest: argument of type %T", a))
		}
	}
	binary.LittleEndian.PutUint32(b[4:], uint32(len(b))<<16|uint32(op))
	var oob []byte
	if fd >= 0 {
		oob = syscall.UnixRights(fd)
	}
	if _, _, err := c.conn.WriteMsgUnix(b, oob, nil); err != nil {
		c.mu.Lock()
		if c.dead == nil {
			c.dead = err
		}
		c.cond.Broadcast()
		c.mu.Unlock()
	}
}

func (c *Client) read() {
	var buf []byte
	tmp := make([]byte, 64<<10)
	oob := make([]byte, 512)
	for {
		n, oobn, _, _, err := c.conn.ReadMsgUnix(tmp, oob)
		if oobn > 0 { // descriptors that came with the events (a data source's send)
			if msgs, perr := syscall.ParseSocketControlMessage(oob[:oobn]); perr == nil {
				c.mu.Lock()
				for i := range msgs {
					if fds, ferr := syscall.ParseUnixRights(&msgs[i]); ferr == nil {
						c.fds = append(c.fds, fds...)
					}
				}
				c.mu.Unlock()
			}
		}
		if n < 0 {
			n = 0
		}
		buf = append(buf, tmp[:n]...)
		for len(buf) >= 8 {
			obj := binary.LittleEndian.Uint32(buf)
			h := binary.LittleEndian.Uint32(buf[4:])
			sz, op := int(h>>16), h&0xffff
			if sz < 8 || sz > len(buf) {
				break
			}
			c.event(obj, op, buf[8:sz])
			buf = buf[sz:]
		}
		if err != nil {
			c.mu.Lock()
			if c.dead == nil {
				c.dead = err
			}
			c.cond.Broadcast()
			c.mu.Unlock()
			return
		}
	}
}

func (c *Client) event(obj, op uint32, body []byte) {
	u32 := func(i int) uint32 {
		if len(body) < i+4 {
			return 0
		}
		return binary.LittleEndian.Uint32(body[i:])
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	defer c.cond.Broadcast()
	if h := c.handlers[obj]; h != nil {
		h(op, body)
		return
	}
	switch {
	case obj == 1 && op == 0: // wl_display.error
		n := u32(8)
		msg := ""
		if n > 0 && int(n) <= len(body)-12 {
			msg = string(body[12 : 12+n-1])
		}
		c.errs = append(c.errs, fmt.Sprintf("code %d: %s", u32(4), msg))
	case obj == c.reg && op == 0 && c.reg != 0: // wl_registry.global
		n := int(u32(4))
		off := 8 + (n+3)&^3
		if n > 0 && n <= len(body)-8 && off+4 <= len(body) {
			c.globals[string(body[8:8+n-1])] = global{u32(0), u32(off)}
		}
	case obj == c.wm && op == 0 && c.wm != 0: // xdg_wm_base.ping
		serial := u32(0)
		go c.send(c.wm, 3, serial)
	case op == 1 && c.byTop[obj] != nil: // xdg_toplevel.close
		c.byTop[obj].closeReqs++
	case op == 0 && len(body) >= 12 && c.byTop[obj] != nil: // xdg_toplevel.configure
		win := c.byTop[obj]
		win.cfgW, win.cfgH, win.cfgMax, win.cfgFull = int(int32(u32(0))), int(int32(u32(4))), false, false
		if n := int(u32(8)); n >= 0 && 12+n <= len(body) {
			for i := 0; i+4 <= n; i += 4 {
				switch u32(12 + i) {
				case 1:
					win.cfgMax = true
				case 2:
					win.cfgFull = true
				}
			}
		}
	case op == 0 && len(body) == 4 && c.synced != nil: // xdg_surface.configure, or wl_callback.done
		c.serials[obj] = u32(0)
		c.synced[obj] = true
		if win := c.byXS[obj]; win != nil {
			win.nconf++
			if win.follow {
				go win.answer(u32(0), win.cfgW, win.cfgH)
			}
		}
	}
}

// sync waits until the compositor has handled everything sent so far.
func (c *Client) sync() error {
	cb := c.id()
	c.send(1, 0, cb)
	return c.wait(func() bool { return c.synced[cb] })
}

func (c *Client) wait(cond func() bool) error {
	deadline := time.AfterFunc(5*time.Second, func() { c.mu.Lock(); c.cond.Broadcast(); c.mu.Unlock() })
	defer deadline.Stop()
	start := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	for !cond() {
		if c.dead != nil {
			return c.dead
		}
		if time.Since(start) > 5*time.Second {
			return errors.New("the compositor did not answer in 5 s")
		}
		c.cond.Wait()
	}
	return nil
}

func (c *Client) newBuffer(w *Window) error {
	f, err := unix.MemfdCreate("wltest", unix.MFD_CLOEXEC)
	if err != nil {
		return err
	}
	w.mem = os.NewFile(uintptr(f), "wltest")
	if err := w.mem.Truncate(int64(w.w * w.h * 4)); err != nil {
		return err
	}
	w.pool, w.buf = c.id(), c.id()
	c.sendFD(f, c.shm, 0, w.pool, w.w*w.h*4)
	c.send(w.pool, 0, w.buf, 0, w.w, w.h, w.w*4, 1)
	return nil
}

// Paint fills the window with colour col (0xRRGGBB) and shows it.
func (w *Window) Paint(col uint32) error {
	b := make([]byte, w.w*w.h*4)
	for i := 0; i < w.w*w.h; i++ {
		binary.LittleEndian.PutUint32(b[i*4:], 0xff000000|col)
	}
	if _, err := w.mem.WriteAt(b, 0); err != nil {
		return err
	}
	w.c.send(w.surf, 1, w.buf, 0, 0)
	w.c.send(w.surf, 2, 0, 0, w.w, w.h)
	w.c.send(w.surf, 6)
	return w.c.sync()
}

// PaintPixels shows the window's own pixels: w*h*4 bytes, one row after the other, in the order a
// little-endian xRGB word has them (blue, green, red, then a byte that is ignored).
func (w *Window) PaintPixels(px []byte) error {
	if len(px) != w.w*w.h*4 {
		return fmt.Errorf("wltest: %d bytes for a window of %dx%d", len(px), w.w, w.h)
	}
	if _, err := w.mem.WriteAt(px, 0); err != nil {
		return err
	}
	w.c.send(w.surf, 1, w.buf, 0, 0)
	w.c.send(w.surf, 2, 0, 0, w.w, w.h)
	w.c.send(w.surf, 6)
	return w.c.sync()
}

// PaintPixelsDamage is PaintPixels that tells the compositor that only rows y0 up to y1 changed, as a terminal does with
// the lines it redrew.
func (w *Window) PaintPixelsDamage(px []byte, y0, y1 int) error {
	if len(px) != w.w*w.h*4 {
		return fmt.Errorf("wltest: %d bytes for a window of %dx%d", len(px), w.w, w.h)
	}
	if _, err := w.mem.WriteAt(px, 0); err != nil {
		return err
	}
	w.c.send(w.surf, 1, w.buf, 0, 0)
	w.c.send(w.surf, 2, 0, y0, w.w, y1-y0)
	w.c.send(w.surf, 6)
	return w.c.sync()
}

// OpenWindow opens a toplevel of w by h pixels filled with col, and returns
// when it is shown.
func (c *Client) OpenWindow(title, appID string, w, h int, col uint32) (*Window, error) {
	win := &Window{c: c, w: w, h: h, col: col}
	win.surf, win.xs, win.top = c.id(), c.id(), c.id()
	c.mu.Lock()
	c.byTop[win.top], c.byXS[win.xs] = win, win
	c.mu.Unlock()
	c.send(c.comp, 0, win.surf)
	c.send(c.wm, 2, win.xs, win.surf)
	c.send(win.xs, 1, win.top)
	c.send(win.top, 2, title)
	c.send(win.top, 3, appID)
	if c.Decorate {
		if c.decoMgr == 0 {
			var err error
			if c.decoMgr, err = c.bind("zxdg_decoration_manager_v1", 1); err != nil {
				return nil, err
			}
		}
		d := c.id()
		c.send(c.decoMgr, 1, d, win.top) // get_toplevel_decoration
		c.send(d, 1, uint32(2))          // set_mode: server side
	}
	c.send(win.surf, 6) // the first commit asks for the configure
	if err := c.wait(func() bool { return c.serials[win.xs] != 0 }); err != nil {
		return nil, err
	}
	c.mu.Lock()
	serial := c.serials[win.xs]
	c.mu.Unlock()
	c.send(win.xs, 4, serial)
	if err := c.newBuffer(win); err != nil {
		return nil, err
	}
	if err := win.Paint(col); err != nil {
		return nil, err
	}
	return win, nil
}

// OpenPopup opens a popup of win whose top left corner is at (x, y) from the
// window's geometry origin.
func (win *Window) OpenPopup(x, y, w, h int, col uint32) (*Window, error) {
	return win.openPopup(x, y, w, h, col, false)
}

// OpenPopupGrab is OpenPopup with a grab: the popup takes the keyboard, as a
// menu does, until it is dismissed (PopupDone).
func (win *Window) OpenPopupGrab(x, y, w, h int, col uint32) (*Window, error) {
	return win.openPopup(x, y, w, h, col, true)
}

func (win *Window) openPopup(x, y, w, h int, col uint32, grab bool) (*Window, error) {
	c := win.c
	p := &Window{c: c, w: w, h: h}
	p.surf, p.xs, p.top = c.id(), c.id(), c.id() // top is the xdg_popup
	pos := c.id()
	c.send(c.wm, 1, pos)       // create_positioner
	c.send(pos, 1, w, h)       // set_size
	c.send(pos, 2, x, y, 1, 1) // set_anchor_rect
	c.send(pos, 3, uint32(5))  // set_anchor: top left
	c.send(pos, 4, uint32(8))  // set_gravity: bottom right
	c.send(c.comp, 0, p.surf)
	c.send(c.wm, 2, p.xs, p.surf)
	c.send(p.xs, 2, p.top, win.xs, pos) // get_popup
	c.mu.Lock()
	c.handlers[p.top] = func(op uint32, body []byte) {
		if op == 1 { // popup_done
			p.popupDone = true
		}
	}
	c.mu.Unlock()
	if grab {
		if err := c.bindSeat(); err != nil {
			return nil, err
		}
		c.send(p.top, 1, c.seat, uint32(1)) // grab
	}
	c.send(p.surf, 6)
	if err := c.wait(func() bool { return c.serials[p.xs] != 0 }); err != nil {
		return nil, err
	}
	c.mu.Lock()
	serial := c.serials[p.xs]
	c.mu.Unlock()
	c.send(p.xs, 4, serial)
	if err := c.newBuffer(p); err != nil {
		return nil, err
	}
	if err := p.Paint(col); err != nil {
		return nil, err
	}
	return p, nil
}

// Follow makes the window answer every configure the way a real client does:
// it acknowledges, draws a new buffer of the size asked for (or of the size
// snap makes of it: a terminal snaps to whole cells), and commits. A size of 0
// in the configure means the window keeps its size. Without Follow, a window
// never answers a configure after the first.
func (win *Window) Follow(snap func(w, h int) (int, int)) {
	win.c.mu.Lock()
	win.follow, win.snap = true, snap
	win.c.mu.Unlock()
}

func (win *Window) answer(serial uint32, w, h int) {
	c := win.c
	win.answering.Lock()
	defer win.answering.Unlock()
	c.mu.Lock()
	if w <= 0 {
		w = win.w
	}
	if h <= 0 {
		h = win.h
	}
	if win.snap != nil {
		w, h = win.snap(w, h)
	}
	resize := w != win.w || h != win.h
	win.w, win.h = w, h
	col := win.col
	c.mu.Unlock()
	c.send(win.xs, 4, serial)
	if resize {
		if err := c.newBuffer(win); err != nil {
			return
		}
	}
	_ = win.Paint(col)
	c.mu.Lock()
	win.nanswers++
	c.cond.Broadcast()
	c.mu.Unlock()
}

// SetMinMax sets the size limits the window announces (0: none).
func (win *Window) SetMinMax(minW, minH, maxW, maxH int) error {
	win.c.send(win.top, 8, minW, minH)
	win.c.send(win.top, 7, maxW, maxH)
	win.c.send(win.surf, 6)
	return win.c.sync()
}

// Size is the size of the buffer the window last drew.
func (win *Window) Size() (int, int) {
	win.c.mu.Lock()
	defer win.c.mu.Unlock()
	return win.w, win.h
}

// Configure describes the last xdg_toplevel.configure the window got.
func (win *Window) Configure() (w, h int, maximized, fullscreen bool) {
	win.c.mu.Lock()
	defer win.c.mu.Unlock()
	return win.cfgW, win.cfgH, win.cfgMax, win.cfgFull
}

// Answers counts the configures that a following window has answered.
func (win *Window) Answers() int {
	win.c.mu.Lock()
	defer win.c.mu.Unlock()
	return win.nanswers
}

// Order lists what the client received from the seat, in the order it came:
// "key 28 down" for the keyboard and what a text input was told ("preedit
// ...", "commit ...") when the done event applied it.
func (c *Client) Order() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.order...)
}

// Mods lists the modifier events the keyboard got, "depressed latched locked
// group" each, and Keymaps counts the keymaps it was sent.
func (c *Client) Mods() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.mods...)
}

func (c *Client) Keymaps() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.nkeymaps
}

func (c *Client) logOrder(format string, a ...any) {
	c.order = append(c.order, fmt.Sprintf(format, a...))
}

// Keyboard binds the seat's keyboard; its key events show up in Order.
func (c *Client) Keyboard() error {
	if err := c.bindSeat(); err != nil {
		return err
	}
	c.kbd = c.id()
	c.mu.Lock()
	c.handlers[c.kbd] = func(op uint32, body []byte) {
		switch op {
		case 1:
			c.kbFocus = true
		case 2:
			c.kbFocus = false
		}
		if op == 4 && len(body) >= 20 { // modifiers: serial, depressed, latched, locked, group
			c.mods = append(c.mods, fmt.Sprintf("%d %d %d %d", binary.LittleEndian.Uint32(body[4:]), binary.LittleEndian.Uint32(body[8:]), binary.LittleEndian.Uint32(body[12:]), binary.LittleEndian.Uint32(body[16:])))
		}
		if op == 0 {
			c.nkeymaps++
		}
		if op == 3 && len(body) >= 16 { // key: serial, time, key, state
			c.logOrder("key %d %s", binary.LittleEndian.Uint32(body[8:]), map[uint32]string{0: "up", 1: "down"}[binary.LittleEndian.Uint32(body[12:])])
		}
	}
	c.mu.Unlock()
	c.send(c.seat, 1, c.kbd) // get_keyboard
	return c.sync()
}

func (c *Client) bindSeat() error {
	if c.seat != 0 {
		return nil
	}
	var err error
	c.seat, err = c.bind("wl_seat", 5)
	return err
}

// TextInput is a zwp_text_input_v3 that behaves like a toolkit's: it applies
// what the done event says to a text of its own, and answers with the new
// surrounding text in a commit request.
type TextInput struct {
	c  *Client
	id uint32

	// Latency is how long the client takes to answer a done event with a
	// commit; a negative one never answers.
	Latency time.Duration
	// DropStale makes the client ignore the commit string of a done event whose
	// serial is not the number of commits it has sent, as a client that reads
	// "it should not change the current state" strictly does.
	DropStale bool
	// ReEnable makes the client enable text input each time the keyboard enters
	// a surface of it, as toolkits do: a text input is disabled when it leaves.
	ReEnable bool

	// guarded by Client.mu
	text, preedit         string
	pendPre, pendCommit   string
	sent                  uint32
	dones, stale, dropped int
}

// OpenTextInput binds the text input manager and makes a text input.
func (c *Client) OpenTextInput() (*TextInput, error) {
	if err := c.bindSeat(); err != nil {
		return nil, err
	}
	if c.tiMgr == 0 {
		var err error
		if c.tiMgr, err = c.bind("zwp_text_input_manager_v3", 1); err != nil {
			return nil, err
		}
	}
	ti := &TextInput{c: c, id: c.id()}
	c.mu.Lock()
	c.handlers[ti.id] = ti.event
	c.mu.Unlock()
	c.send(c.tiMgr, 1, ti.id, c.seat)
	return ti, c.sync()
}

func cstr(body []byte, off int) (string, int) {
	if len(body) < off+4 {
		return "", off
	}
	n := int(binary.LittleEndian.Uint32(body[off:]))
	if n == 0 {
		return "", off + 4
	}
	if n < 0 || off+4+n > len(body) {
		return "", len(body)
	}
	return string(body[off+4 : off+4+n-1]), off + 4 + (n+3)&^3
}

// event runs with Client.mu held.
func (ti *TextInput) event(op uint32, body []byte) {
	c := ti.c
	switch op {
	case 0: // enter
		if ti.ReEnable {
			go func() {
				c.mu.Lock()
				ti.sent++
				c.mu.Unlock()
				c.send(ti.id, 1) // enable
				c.send(ti.id, 6, 10, 10, 2, 16)
				c.send(ti.id, 7)
			}()
		}
	case 2: // preedit_string
		ti.pendPre, _ = cstr(body, 0)
	case 3: // commit_string
		ti.pendCommit, _ = cstr(body, 0)
	case 5: // done
		if len(body) < 4 {
			return
		}
		serial := binary.LittleEndian.Uint32(body)
		ti.dones++
		stale := serial != ti.sent
		if stale {
			ti.stale++
		}
		ti.preedit = ""
		if ti.pendCommit != "" {
			if stale && ti.DropStale {
				ti.dropped++
				c.logOrder("dropped %q (done %d, sent %d)", ti.pendCommit, serial, ti.sent)
			} else {
				ti.text += ti.pendCommit
				c.logOrder("commit %q", ti.pendCommit)
			}
		}
		if ti.pendPre != "" {
			ti.preedit = ti.pendPre
			c.logOrder("preedit %q", ti.pendPre)
		}
		ti.pendPre, ti.pendCommit = "", ""
		if ti.Latency >= 0 {
			text := ti.text
			lat := ti.Latency
			go func() {
				time.Sleep(lat)
				c.mu.Lock()
				ti.sent++
				c.mu.Unlock()
				c.send(ti.id, 3, text, len(text), len(text)) // set_surrounding_text
				c.send(ti.id, 7)                             // commit
			}()
		}
	}
	c.cond.Broadcast()
}

// Enable asks for text input on the focused surface, with a cursor rectangle.
func (ti *TextInput) Enable() error {
	ti.c.mu.Lock()
	ti.sent++
	ti.c.mu.Unlock()
	ti.c.send(ti.id, 1) // enable
	ti.c.send(ti.id, 6, 10, 10, 2, 16)
	ti.c.send(ti.id, 7)
	return ti.c.sync()
}

// Text is what the client has inserted so far, and the composing text.
func (ti *TextInput) Text() (text, preedit string) {
	ti.c.mu.Lock()
	defer ti.c.mu.Unlock()
	return ti.text, ti.preedit
}

// Stats are the done events received, how many of them had a serial that was
// not the number of commits sent, and how many commit strings were dropped
// for that.
func (ti *TextInput) Stats() (dones, stale, dropped int) {
	ti.c.mu.Lock()
	defer ti.c.mu.Unlock()
	return ti.dones, ti.stale, ti.dropped
}

// Disable ends text input on the surface.
func (ti *TextInput) Disable() error {
	ti.c.mu.Lock()
	ti.sent++
	ti.c.mu.Unlock()
	ti.c.send(ti.id, 2) // disable
	ti.c.send(ti.id, 7)
	return ti.c.sync()
}

// SetParent makes the window a dialog of parent (nil: of nothing).
func (win *Window) SetParent(parent *Window) {
	var p uint32
	if parent != nil {
		p = parent.top
	}
	win.c.send(win.top, 1, p)
}

// CloseRequests is how many times the compositor asked the window to close.
func (win *Window) CloseRequests() int {
	win.c.mu.Lock()
	defer win.c.mu.Unlock()
	return win.closeReqs
}

// PopupDone reports whether the compositor dismissed the popup.
func (win *Window) PopupDone() bool {
	win.c.mu.Lock()
	defer win.c.mu.Unlock()
	return win.popupDone
}

// Destroy destroys the toplevel, as a program does when it closes a window.
func (win *Window) Destroy() error {
	c := win.c
	c.send(win.top, 0)
	c.send(win.xs, 0)
	c.send(win.surf, 0)
	return c.sync()
}

// HasKeyboard reports whether the keyboard has entered one of the client's
// windows and not left it (Keyboard must have been called).
func (c *Client) HasKeyboard() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.kbFocus
}

// Activate asks for the window to be shown with an activation token, as a
// toolkit does at startup when XDG_ACTIVATION_TOKEN is set.
func (win *Window) Activate(token string) error {
	c := win.c
	if c.activation == 0 {
		var err error
		if c.activation, err = c.bind("xdg_activation_v1", 1); err != nil {
			return err
		}
	}
	c.send(c.activation, 2, token, win.surf) // activate
	return c.sync()
}

// Sync waits until the compositor has handled everything sent so far.
func (c *Client) Sync() error { return c.sync() }

// SetModal tells the compositor that the window is a modal dialog of its
// parent (xdg_dialog_v1), or no longer is.
func (win *Window) SetModal(modal bool) error {
	c := win.c
	if c.dialogMgr == 0 {
		var err error
		if c.dialogMgr, err = c.bind("xdg_wm_dialog_v1", 1); err != nil {
			return err
		}
	}
	if win.dialog == 0 {
		win.dialog = c.id()
		c.send(c.dialogMgr, 1, win.dialog, win.top) // get_xdg_dialog
	}
	if modal {
		c.send(win.dialog, 1)
	} else {
		c.send(win.dialog, 2)
	}
	return c.sync()
}

// NameWindow remembers a window under a title for WindowByTitle.
func (c *Client) NameWindow(win *Window, title string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.named == nil {
		c.named = map[string]*Window{}
	}
	c.named[title] = win
}

// WindowByTitle returns the window remembered with NameWindow.
func (c *Client) WindowByTitle(title string) *Window {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.named[title]
}
