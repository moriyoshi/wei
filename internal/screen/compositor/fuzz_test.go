package compositor

import (
	"encoding/binary"
	"testing"

	"golang.org/x/sys/unix"
)

// fuzzEnv is a compositor with one connected, pre-bound client and no loop:
// requests are dispatched synchronously with Feed.
func newFuzzEnv(t testing.TB) (*Compositor, func(data []byte), func()) {
	c := New(Config{Width: 640, Height: 480}, nil)
	srv := c.Server()
	cl := srv.NewTestClient()
	f := memfd(t, 1<<16)
	feed := func(data []byte) {
		var fds []int
		for i := 0; i < 2; i++ { // two fds ready for create_pool, keymaps, data transfer
			d, err := unix.Dup(int(f.Fd()))
			if err != nil {
				t.Fatal(err)
			}
			fds = append(fds, d)
		}
		srv.Feed(cl, data, fds...)
		c.runLater()
		c.drainEvents()
	}
	// Bind every global at ids 10.. in registry order.
	var w wire
	w.msg(1, 1, uint32(idReg))
	for i, g := range c.globals {
		w.msg(idReg, 0, g.name, g.iface, g.version, uint32(10+i))
	}
	feed(w.b)
	return c, feed, func() { f.Close() }
}

// drainEvents runs queued events (posted by handlers) without blocking.
func (c *Compositor) drainEvents() {
	for {
		select {
		case ev := <-c.srv.Events():
			c.srv.Handle(ev)
			c.runLater()
		default:
			return
		}
	}
}

// FuzzRawWire feeds arbitrary bytes as the Wayland stream of a bound client.
func FuzzRawWire(f *testing.F) {
	pre, post := windowWire(60, 64, 48)
	f.Add(append(append([]byte{}, pre.b...), post.b...))
	var w wire
	w.msg(10, 0, uint32(61))
	f.Add(w.b)
	f.Add(roleReuseWire())
	f.Fuzz(func(t *testing.T, data []byte) {
		_, feed, done := newFuzzEnv(t)
		defer done()
		feed(data)
	})
}

// FuzzOps builds well-formed messages (header sizes right) to random objects
// among the bound globals with random small arguments, so the fuzzer reaches
// deep into the handlers instead of dying at the framing check.
func FuzzOps(f *testing.F) {
	f.Add([]byte{0, 0, 2, 1, 0, 0, 0, 2, 0, 0, 0})
	f.Add([]byte("\x04\x00\x01\x00\x00\x00\x3d\x04\x02\x02\x00\x00\x00\x3d\x00\x00\x00"))
	f.Fuzz(func(t *testing.T, data []byte) {
		c, feed, done := newFuzzEnv(t)
		defer done()
		var w wire
		for len(data) >= 3 && len(w.b) < 1<<16 {
			obj := uint32(10 + int(data[0])%60)
			op := uint16(data[1] % 14)
			n := int(data[2] % 9)
			data = data[3:]
			start := len(w.b)
			w.b = binary.LittleEndian.AppendUint32(w.b, obj)
			w.b = binary.LittleEndian.AppendUint32(w.b, 0)
			for i := 0; i < n && len(data) >= 2; i++ {
				v := uint32(data[0])
				if data[1]&0x80 != 0 {
					v = uint32(int8(data[0])) // negative and large values too
				} else {
					v = 10 + v%60
				}
				if data[1]&0x40 != 0 {
					v = uint32(data[0]) * 16
				}
				data = data[2:]
				w.b = binary.LittleEndian.AppendUint32(w.b, v)
			}
			binary.LittleEndian.PutUint32(w.b[start+4:], uint32(len(w.b)-start)<<16|uint32(op))
		}
		feed(w.b)
		_ = c
	})
}

// roleReuseWire is a stream for newFuzzEnv's bound globals: a surface that is
// a subsurface, gets its wl_subsurface destroyed and is a subsurface again,
// then becomes an xdg toplevel (refused) and so on, so the fuzzer starts at
// role reuse.
func roleReuseWire() []byte {
	c := New(Config{Width: 640, Height: 480}, nil)
	obj := func(iface string) uint32 {
		for i, g := range c.globals {
			if g.iface == iface {
				return uint32(10 + i)
			}
		}
		panic(iface)
	}
	comp, sub, wm := obj("wl_compositor"), obj("wl_subcompositor"), obj("xdg_wm_base")
	var w wire
	w.msg(comp, 0, uint32(100)) // parent
	w.msg(comp, 0, uint32(101)) // child
	w.msg(wm, 2, uint32(102), uint32(100))
	w.msg(102, 1, uint32(103)) // toplevel
	w.msg(100, 6)
	w.msg(sub, 1, uint32(104), uint32(101), uint32(100))
	w.msg(104, 0)
	w.msg(sub, 1, uint32(105), uint32(101), uint32(100))
	w.msg(105, 0)
	w.msg(wm, 2, uint32(106), uint32(101)) // another role: refused
	w.msg(103, 0).msg(102, 0)
	w.msg(wm, 2, uint32(107), uint32(100))
	w.msg(107, 1, uint32(108))
	w.msg(100, 6)
	return w.b
}
