package spiceserver

import (
	"sync"

	"github.com/moriyoshi/wei/internal/screen/compositor"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

type cursorChan struct {
	s  *session
	ch *channel

	mu      sync.Mutex
	pending *compositor.Cursor
	has     bool
	px, py  int
	hasMove bool
	sig     chan struct{}
	stopped chan struct{}
	unique  uint64
}

func (c *cursorChan) start() {
	c.sig = make(chan struct{}, 1)
	c.stopped = make(chan struct{})
	cur := c.s.currentCursor()
	init := spice.CursorInit{Visible: 1, Position: c.s.srv.pointerPoint()}
	if cur == nil {
		init.Visible = 0
		init.Cursor = spice.Cursor{Flags: spice.CursorFlagNone}
	} else {
		init.Cursor = c.toSpice(cur)
	}
	_ = c.ch.send(spice.MsgCursorInit, init.Encode())
	go c.loop()
	c.s.setCursorChan(c)
}

func (c *cursorChan) stop() {
	c.s.setCursorChan(nil)
	if c.stopped != nil {
		select {
		case <-c.stopped:
		default:
			close(c.stopped)
		}
	}
}

func (c *cursorChan) handle(typ uint16, body []byte) error { return nil }

func (c *cursorChan) toSpice(cur *compositor.Cursor) spice.Cursor {
	c.unique++
	data := make([]byte, cur.W*cur.H*4)
	for i, p := range cur.Pix {
		data[i*4], data[i*4+1], data[i*4+2], data[i*4+3] = byte(p), byte(p>>8), byte(p>>16), byte(p>>24) // B G R A
	}
	return spice.Cursor{Unique: c.unique, Type: spice.CursorTypeAlpha, Width: uint16(cur.W), Height: uint16(cur.H),
		HotX: uint16(min(max(cur.HotX, 0), cur.W)), HotY: uint16(min(max(cur.HotY, 0), cur.H)), Data: data}
}

// update is called from the compositor goroutine and must not block.
func (c *cursorChan) update(cur *compositor.Cursor) {
	c.mu.Lock()
	c.pending, c.has = cur, true
	c.mu.Unlock()
	select {
	case c.sig <- struct{}{}:
	default:
	}
}

func (c *cursorChan) loop() {
	for {
		select {
		case <-c.sig:
		case <-c.stopped:
			return
		}
		c.mu.Lock()
		cur, has := c.pending, c.has
		px, py, mv := c.px, c.py, c.hasMove
		c.has, c.hasMove = false, false
		c.mu.Unlock()
		if mv {
			if err := c.ch.sendWindowed(spice.MsgCursorMove, spice.EncodeCursorMove(spice.Point16{X: int16(min(px, 32767)), Y: int16(min(py, 32767))})); err != nil {
				c.ch.conn.Close()
				return
			}
		}
		if !has {
			continue
		}
		var err error
		if cur == nil || cur.W == 0 || cur.H == 0 {
			err = c.ch.sendWindowed(spice.MsgCursorHide, nil)
		} else {
			err = c.ch.sendWindowed(spice.MsgCursorSet, spice.CursorSet{Visible: 1, Position: c.s.srv.pointerPoint(), Cursor: c.toSpice(cur)}.Encode())
			c.s.srv.cursorSets.Add(1)
		}
		if err != nil {
			c.ch.conn.Close()
			return
		}
	}
}

// session helpers for the cursor, which can arrive before the channel does.
func (s *session) currentCursor() *compositor.Cursor {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cursor
}

func (s *session) setCursorChan(c *cursorChan) {
	s.mu.Lock()
	s.curChan = c
	s.mu.Unlock()
}

func (s *session) setCursor(cur *compositor.Cursor) {
	s.mu.Lock()
	s.cursor = cur
	c := s.curChan
	s.mu.Unlock()
	if c != nil {
		c.update(cur)
	}
}

// movePointer queues a pointer move; only the newest position is sent.
func (c *cursorChan) movePointer(x, y int) {
	c.mu.Lock()
	c.px, c.py, c.hasMove = x, y, true
	c.mu.Unlock()
	select {
	case c.sig <- struct{}{}:
	default:
	}
}

func (s *session) movePointer(x, y int) {
	s.mu.Lock()
	c := s.curChan
	s.mu.Unlock()
	if c != nil {
		c.movePointer(x, y)
	}
}

// pointerPoint is the pointer as a SPICE point, for a cursor that is sent.
func (s *Server) pointerPoint() spice.Point16 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return spice.Point16{X: int16(min(max(s.px, 0), 32767)), Y: int16(min(max(s.py, 0), 32767))}
}
