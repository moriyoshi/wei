package wltest

import (
	"fmt"
	"io"
	"os"
	"syscall"
	"time"
)

// The clipboard side of a client: a data source that it owns and serves, and
// the selection that it is offered. A client that uses these must not bind a
// keyboard (a keymap's descriptor would be taken for a source's).

// ClipServe is what a source does when asked for its data. It owns fd.
type ClipServe func(mime string, fd int)

// ServeText writes text and closes.
func ServeText(text string) ClipServe {
	return func(mime string, fd int) {
		f := os.NewFile(uintptr(fd), "clip-serve")
		_, _ = f.Write([]byte(text))
		f.Close()
	}
}

// ServeNothing never writes and holds the descriptor until the client ends.
func ServeNothing() ClipServe {
	return func(mime string, fd int) { /* leaked on purpose: the owner "hangs" */ _ = fd }
}

// ServeEndless writes until the reader goes away.
func ServeEndless() ClipServe {
	return func(mime string, fd int) {
		go func() {
			f := os.NewFile(uintptr(fd), "clip-endless")
			defer f.Close()
			b := make([]byte, 64<<10)
			for i := range b {
				b[i] = 'x'
			}
			for {
				if _, err := f.Write(b); err != nil {
					return
				}
			}
		}()
	}
}

// ServeThenStall writes some bytes and then holds the descriptor open.
func ServeThenStall(part string) ClipServe {
	return func(mime string, fd int) {
		f := os.NewFile(uintptr(fd), "clip-stall")
		_, _ = f.Write([]byte(part))
		_ = f // not closed
	}
}

// ClipSource is a data source (or a primary selection source) the client owns.
type ClipSource struct {
	c         *Client
	id        uint32
	primary   bool
	serve     ClipServe
	cancelled bool
	asked     int
}

// Cancelled says whether the compositor replaced the selection.
func (s *ClipSource) Cancelled() bool {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	return s.cancelled
}

// Asked is how often a program asked for the data.
func (s *ClipSource) Asked() int {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	return s.asked
}

func (s *ClipSource) event(op uint32, body []byte) { // c.mu held
	sendOp, cancelOp := uint32(1), uint32(2)
	if s.primary {
		sendOp, cancelOp = 0, 1
	}
	switch op {
	case sendOp:
		mime, _ := cstr(body, 0)
		s.asked++
		if len(s.c.fds) == 0 {
			return
		}
		fd := s.c.fds[0]
		s.c.fds = s.c.fds[1:]
		go s.serve(mime, fd)
	case cancelOp:
		s.cancelled = true
	}
}

func (c *Client) clipManagers(primary bool) (mgr uint32, err error) {
	if err := c.bindSeat(); err != nil {
		return 0, err
	}
	iface := "wl_data_device_manager"
	if primary {
		iface = "zwp_primary_selection_device_manager_v1"
	}
	return c.bind(iface, 3)
}

// OwnSelection makes the client the owner of the clipboard (or of the primary
// selection), offering mimes, and serving the data as serve does. The client
// needs the keyboard focus (a window in front) for the compositor to take it.
func (c *Client) OwnSelection(primary bool, mimes []string, serve ClipServe) (*ClipSource, error) {
	mgr, err := c.clipManagers(primary)
	if err != nil {
		return nil, err
	}
	dev, src := c.id(), c.id()
	s := &ClipSource{c: c, id: src, primary: primary, serve: serve}
	c.mu.Lock()
	c.handlers[src] = s.event
	c.mu.Unlock()
	if primary {
		c.send(mgr, 1, dev, c.seat) // get_device
		c.send(mgr, 0, src)         // create_source
		for _, m := range mimes {
			c.send(src, 0, m)
		}
		c.send(dev, 0, src, uint32(1)) // set_selection
	} else {
		c.send(mgr, 1, dev, c.seat)
		c.send(mgr, 0, src)
		for _, m := range mimes {
			c.send(src, 0, m)
		}
		c.send(dev, 1, src, uint32(1))
	}
	return s, c.sync()
}

// SelectionView is the selection that the compositor offers the client.
type SelectionView struct {
	c       *Client
	primary bool
	mimes   map[uint32][]string // by offer id
	current uint32
	has     bool
	changes int
}

// WatchSelection binds the device and records what the compositor offers.
func (c *Client) WatchSelection(primary bool) (*SelectionView, error) {
	mgr, err := c.clipManagers(primary)
	if err != nil {
		return nil, err
	}
	v := &SelectionView{c: c, primary: primary, mimes: map[uint32][]string{}}
	dev := c.id()
	c.mu.Lock()
	c.handlers[dev] = v.deviceEvent
	c.mu.Unlock()
	c.send(mgr, 1, dev, c.seat)
	return v, c.sync()
}

func (v *SelectionView) deviceEvent(op uint32, body []byte) { // c.mu held
	dataOffer, selection := uint32(0), uint32(5)
	if v.primary {
		selection = 1
	}
	switch {
	case op == dataOffer && len(body) >= 4:
		id := leU32(body, 0)
		v.mimes[id] = nil
		v.c.handlers[id] = func(op uint32, b []byte) {
			if op == 0 {
				m, _ := cstr(b, 0)
				v.mimes[id] = append(v.mimes[id], m)
			}
		}
	case op == selection && len(body) >= 4:
		id := leU32(body, 0)
		v.current, v.has = id, id != 0
		v.changes++
	}
}

func leU32(b []byte, i int) uint32 {
	return uint32(b[i]) | uint32(b[i+1])<<8 | uint32(b[i+2])<<16 | uint32(b[i+3])<<24
}

// Offered is what the selection offers (its types), or nil when there is none.
func (v *SelectionView) Offered() []string {
	v.c.mu.Lock()
	defer v.c.mu.Unlock()
	if !v.has {
		return nil
	}
	return append([]string{}, v.mimes[v.current]...)
}

// Changes is how many times the compositor has announced the selection.
func (v *SelectionView) Changes() int {
	v.c.mu.Lock()
	defer v.c.mu.Unlock()
	return v.changes
}

// WaitChange waits until the selection has been announced more often than n times.
func (v *SelectionView) WaitChange(n int, d time.Duration) bool {
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if v.Changes() > n {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

// WaitFor waits until the selection offers something (or nothing, with want
// false) and returns true, or false after d.
func (v *SelectionView) WaitFor(want bool, d time.Duration) bool {
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		v.c.mu.Lock()
		ok := v.has == want
		v.c.mu.Unlock()
		if ok {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

// Paste asks the selection's owner for mime, as ctrl-v does, and reads what it
// sends up to limit bytes within d.
func (v *SelectionView) Paste(mime string, limit int, d time.Duration) (string, error) {
	v.c.mu.Lock()
	id, has := v.current, v.has
	v.c.mu.Unlock()
	if !has {
		return "", fmt.Errorf("nothing is offered")
	}
	var p [2]int
	if err := syscall.Pipe2(p[:], syscall.O_CLOEXEC); err != nil {
		return "", err
	}
	if v.primary {
		v.c.sendFD(p[1], id, 0, mime) // zwp_primary_selection_offer_v1.receive
	} else {
		v.c.sendFD(p[1], id, 1, mime) // wl_data_offer.receive
	}
	syscall.Close(p[1])
	f := os.NewFile(uintptr(p[0]), "paste")
	defer f.Close()
	_ = f.SetReadDeadline(time.Now().Add(d))
	b, err := io.ReadAll(io.LimitReader(f, int64(limit)))
	return string(b), err
}
