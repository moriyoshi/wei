package compositor

import (
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// wire builds Wayland requests by hand: the tests do not use the server's
// own generated code to speak, so they would notice a wrong table.
type wire struct{ b []byte }

func (w *wire) msg(obj uint32, op uint16, args ...any) *wire {
	start := len(w.b)
	w.b = binary.LittleEndian.AppendUint32(w.b, obj)
	w.b = binary.LittleEndian.AppendUint32(w.b, 0) // patched below
	for _, a := range args {
		switch v := a.(type) {
		case uint32:
			w.b = binary.LittleEndian.AppendUint32(w.b, v)
		case int:
			w.b = binary.LittleEndian.AppendUint32(w.b, uint32(int32(v)))
		case string:
			w.b = binary.LittleEndian.AppendUint32(w.b, uint32(len(v)+1))
			w.b = append(w.b, v...)
			w.b = append(w.b, 0)
			for len(w.b)%4 != 0 {
				w.b = append(w.b, 0)
			}
		default:
			panic(fmt.Sprintf("arg %T", a))
		}
	}
	binary.LittleEndian.PutUint32(w.b[start+4:], uint32(len(w.b)-start)<<16|uint32(op))
	return w
}

// Object ids used by the helper.
const (
	idReg   = 2
	idCb    = 3
	idComp  = 4
	idShm   = 5
	idWm    = 6
	idFirst = 10
)

func (c *Compositor) globalName(iface string) uint32 {
	for _, g := range c.globals {
		if g.iface == iface {
			return g.name
		}
	}
	panic("no global " + iface)
}

// setup is the connection preamble: registry, bind compositor, shm and wm_base.
func (c *Compositor) setupWire(w *wire) {
	w.msg(1, 1, uint32(idReg)) // get_registry
	w.msg(idReg, 0, c.globalName("wl_compositor"), "wl_compositor", uint32(4), uint32(idComp))
	w.msg(idReg, 0, c.globalName("wl_shm"), "wl_shm", uint32(1), uint32(idShm))
	w.msg(idReg, 0, c.globalName("xdg_wm_base"), "xdg_wm_base", uint32(2), uint32(idWm))
}

// windowWire makes a toplevel with ids base..base+4 and a w*h buffer in the
// pool fd (which the caller sends with the message that holds create_pool).
// Returns the part before the pool and the part after separately.
func windowWire(base uint32, wd, ht int) (pre, post *wire) {
	surf, xs, tl, pool, buf := base, base+1, base+2, base+3, base+4
	pre = &wire{}
	pre.msg(idComp, 0, surf)   // create_surface
	pre.msg(idWm, 2, xs, surf) // get_xdg_surface
	pre.msg(xs, 1, tl)         // get_toplevel
	pre.msg(tl, 2, "win")      // set_title
	pre.msg(surf, 6)           // commit (initial, no buffer)
	pre.msg(idShm, 0, pool)    // create_pool(id, fd, size): fd travels out of band
	pre.b = binary.LittleEndian.AppendUint32(pre.b, uint32(wd*ht*4))
	patchSize(pre)
	post = &wire{}
	post.msg(pool, 0, buf, 0, wd, ht, wd*4, 1) // create_buffer XRGB
	post.msg(surf, 1, buf, 0, 0)               // attach
	post.msg(surf, 2, 0, 0, wd, ht)            // damage
	post.msg(surf, 6)                          // commit
	return
}

// patchSize fixes the header length of the last message after a raw append.
func patchSize(w *wire) {
	// find the start of the last message
	off := 0
	last := 0
	for off+8 <= len(w.b) {
		last = off
		sz := int(binary.LittleEndian.Uint32(w.b[off+4:]) >> 16)
		if sz < 8 {
			break
		}
		off += sz
	}
	op := binary.LittleEndian.Uint32(w.b[last+4:]) & 0xffff
	binary.LittleEndian.PutUint32(w.b[last+4:], uint32(len(w.b)-last)<<16|op)
}

func memfd(t testing.TB, size int) *os.File {
	fd, err := unix.MemfdCreate("pool", unix.MFD_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(fd), "pool")
	if err := f.Truncate(int64(size)); err != nil {
		t.Fatal(err)
	}
	return f
}

// testClient is a real socket client.
type testClient struct {
	t    testing.TB
	conn *net.UnixConn
	rbuf []byte
	errs []string      // protocol errors seen
	evs  []wlEvent     // every event received
	wait time.Duration // roundtrip's limit; 5 s when zero
}

type wlEvent struct {
	obj  uint32
	op   uint32
	body []byte
}

func dialClient(t testing.TB, path string) *testClient {
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	return &testClient{t: t, conn: conn.(*net.UnixConn)}
}

func (tc *testClient) write(b []byte, fds ...int) {
	var oob []byte
	if len(fds) > 0 {
		oob = syscall.UnixRights(fds...)
	}
	if _, _, err := tc.conn.WriteMsgUnix(b, oob, nil); err != nil {
		tc.t.Helper()
		tc.t.Fatalf("write: %v", err)
	}
}

// roundtrip sends wl_display.sync and reads until its callback fires or the
// connection closes. It reports false when the server closed the connection.
func (tc *testClient) roundtrip() bool {
	var w wire
	w.msg(1, 0, uint32(idCb))
	if _, err := tc.conn.Write(w.b); err != nil {
		return false
	}
	limit := tc.wait
	if limit == 0 {
		limit = 5 * time.Second
	}
	deadline := time.Now().Add(limit)
	for {
		tc.conn.SetReadDeadline(deadline)
		for len(tc.rbuf) >= 8 {
			obj := binary.LittleEndian.Uint32(tc.rbuf)
			h := binary.LittleEndian.Uint32(tc.rbuf[4:])
			sz := int(h >> 16)
			if sz < 8 || sz > len(tc.rbuf) {
				break
			}
			op := h & 0xffff
			body := tc.rbuf[8:sz]
			tc.rbuf = tc.rbuf[sz:]
			tc.evs = append(tc.evs, wlEvent{obj, op, append([]byte(nil), body...)})
			switch {
			case obj == idCb && op == 0:
				return true
			case obj == 1 && op == 0 && len(body) >= 12:
				n := binary.LittleEndian.Uint32(body[8:])
				if int(n) <= len(body)-12 && n > 0 {
					tc.errs = append(tc.errs, fmt.Sprintf("code %d: %s", binary.LittleEndian.Uint32(body[4:]), body[12:12+n-1]))
				}
			}
			if obj == idWm && op == 0 && len(body) >= 4 { // ping -> pong
				var p wire
				p.msg(idWm, 3, binary.LittleEndian.Uint32(body))
				tc.conn.Write(p.b)
			}
		}
		buf := make([]byte, 65536)
		n, err := tc.conn.Read(buf)
		if n > 0 {
			tc.rbuf = append(tc.rbuf, buf[:n]...)
		}
		if err != nil {
			return false
		}
	}
}

func (tc *testClient) close() { tc.conn.Close() }

// startCompositor runs a compositor on a temp socket.
func startCompositor(t testing.TB) (*Compositor, string, func()) {
	dir, err := os.MkdirTemp("", "wlt")
	if err != nil {
		t.Fatal(err)
	}
	c := New(Config{Width: 800, Height: 600, Fonts: []string{}, Logf: func(f string, a ...any) { t.Logf(f, a...) }}, nil)
	path := filepath.Join(dir, "wayland-test")
	if err := c.Listen(path); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := ctxWithCancel()
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	return c, path, func() { cancel(); <-done; os.RemoveAll(dir) }
}
