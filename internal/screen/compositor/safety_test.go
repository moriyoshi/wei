package compositor

import (
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func openWindow(t testing.TB, c *Compositor, tc *testClient, base uint32, wd, ht int) *os.File {
	pre, post := windowWire(base, wd, ht)
	f := memfd(t, wd*ht*4)
	tc.write(append(pre.b, post.b...), int(f.Fd()))
	return f
}

func settle(c *Compositor) {
	for i := 0; i < 100; i++ {
		cl, _, _, _ := c.countsSync()
		if cl == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (c *Compositor) countsSync() (cl, s, w, p int) {
	return c.Counts()
}

// TestWindowLifecycleLeaks opens and closes 100 clients with a window each
// and checks that nothing stays behind: objects, surfaces, goroutines, heap.
func TestWindowLifecycleLeaks(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	// warm up so lazily created goroutines and caches do not count
	for i := 0; i < 5; i++ {
		tc := dialClient(t, path)
		var w wire
		c.setupWire(&w)
		tc.write(w.b)
		f := openWindow(t, c, tc, idFirst, 300, 200)
		tc.roundtrip()
		tc.close()
		f.Close()
	}
	settle(c)
	runtime.GC()
	var m0 runtime.MemStats
	runtime.ReadMemStats(&m0)
	g0 := runtime.NumGoroutine()

	var maxWin int
	for i := 0; i < 100; i++ {
		tc := dialClient(t, path)
		var w wire
		c.setupWire(&w)
		tc.write(w.b)
		f := openWindow(t, c, tc, idFirst, 400, 300)
		if !tc.roundtrip() {
			t.Fatalf("client %d: connection closed: %v", i, tc.errs)
		}
		if len(tc.errs) > 0 {
			t.Fatalf("client %d: protocol error %v", i, tc.errs)
		}
		_, _, win, _ := c.countsSync()
		maxWin = max(maxWin, win)
		tc.close()
		f.Close()
	}
	settle(c)
	cl, s, w, p := c.countsSync()
	if cl != 0 || s != 0 || w != 0 || p != 0 {
		t.Fatalf("left behind: clients=%d surfaces=%d windows=%d popups=%d", cl, s, w, p)
	}
	time.Sleep(200 * time.Millisecond)
	runtime.GC()
	var m1 runtime.MemStats
	runtime.ReadMemStats(&m1)
	g1 := runtime.NumGoroutine()
	t.Logf("windows open at once (max): %d; goroutines %d -> %d; heap %d KB -> %d KB", maxWin, g0, g1, m0.HeapAlloc/1024, m1.HeapAlloc/1024)
	if g1 > g0+2 {
		t.Errorf("goroutine leak: %d -> %d", g0, g1)
	}
	if m1.HeapAlloc > m0.HeapAlloc+2<<20 {
		t.Errorf("heap grew by %d KB", (m1.HeapAlloc-m0.HeapAlloc)/1024)
	}
}

// TestManyWindowsOneClient opens 100 windows on one connection, closes them
// one by one and checks the counters.
func TestManyWindowsOneClient(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	tc := dialClient(t, path)
	defer tc.close()
	var w wire
	c.setupWire(&w)
	tc.write(w.b)
	var files []*os.File
	for i := 0; i < 100; i++ {
		files = append(files, openWindow(t, c, tc, idFirst+uint32(i)*5, 200, 150))
	}
	if !tc.roundtrip() || len(tc.errs) > 0 {
		t.Fatalf("errors: %v", tc.errs)
	}
	_, s, win, _ := c.countsSync()
	if win != 100 || s != 100 {
		t.Fatalf("windows=%d surfaces=%d", win, s)
	}
	for i := 0; i < 100; i++ {
		base := idFirst + uint32(i)*5
		var d wire
		d.msg(base+2, 0) // toplevel.destroy
		d.msg(base+1, 0) // xdg_surface.destroy
		d.msg(base, 0)   // surface.destroy
		d.msg(base+4, 0) // buffer.destroy
		d.msg(base+3, 1) // pool.destroy
		tc.write(d.b)
		files[i].Close()
	}
	if !tc.roundtrip() || len(tc.errs) > 0 {
		t.Fatalf("errors: %v", tc.errs)
	}
	_, s, win, _ = c.countsSync()
	if win != 0 || s != 0 {
		t.Fatalf("after destroy: windows=%d surfaces=%d", win, s)
	}
}

// TestShmShrinkBeforeCommit: the client truncates its pool after creating
// the buffer. The compositor must answer with a protocol error (invalid_fd),
// not crash, and keep serving others.
func TestShmShrinkBeforeCommit(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	other := dialClient(t, path)
	defer other.close()
	{
		var w wire
		c.setupWire(&w)
		other.write(w.b)
	}
	tc := dialClient(t, path)
	var w wire
	c.setupWire(&w)
	tc.write(w.b)
	pre, post := windowWire(idFirst, 400, 300)
	f := memfd(t, 400*300*4)
	tc.write(pre.b, int(f.Fd()))
	tc.roundtrip()
	if err := f.Truncate(0); err != nil { // shrink to nothing
		t.Fatal(err)
	}
	tc.write(post.b)
	ok := tc.roundtrip()
	t.Logf("connection alive=%v, errors=%v", ok, tc.errs)
	if len(tc.errs) == 0 {
		t.Fatalf("expected a protocol error for a shrunk pool")
	}
	_, _, _, _ = c.countsSync()
	if !other.roundtrip() {
		t.Fatal("compositor stopped serving other clients")
	}
	stats := c.GetStats()
	if stats.ShmFaults == 0 {
		t.Errorf("ShmFaults counter not incremented")
	}
}

// TestShmFaultInCopy forces the real hardware fault: the size pre-check is
// skipped, the mapped page is gone (SIGBUS in C) and the Go runtime turns the
// fault into a panic that copyOut recovers.
func TestShmFaultInCopy(t *testing.T) {
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		debugSetPanicOnFault(true)
		f := memfd(t, 1<<20)
		defer f.Close()
		data, err := syscall.Mmap(int(f.Fd()), 0, 1<<20, syscall.PROT_READ, syscall.MAP_SHARED)
		if err != nil {
			done <- err
			return
		}
		defer syscall.Munmap(data)
		p := &shmPool{fd: int(f.Fd()), size: 1 << 20, data: data}
		b := &Buffer{pool: p, w: 512, h: 512, stride: 2048}
		dst := make([]uint32, 512*512)
		if err := b.copyOut(dst, Rect{0, 0, 512, 512}); err != nil {
			done <- err
			return
		}
		f.Truncate(0)
		testSkipSizeCheck = true
		defer func() { testSkipSizeCheck = false }()
		err = b.copyOut(dst, Rect{0, 0, 512, 512})
		if err == nil {
			done <- os.ErrInvalid
			return
		}
		_ = unsafe.Pointer(nil)
		done <- nil
		t.Logf("copyOut after truncate returned: %v", err)
	}()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// TestShmRaceTruncate: a client keeps shrinking and growing the pool while
// committing. Whatever the timing, the compositor lives.
func TestShmRaceTruncate(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	tc := dialClient(t, path)
	defer tc.close()
	var w wire
	c.setupWire(&w)
	tc.write(w.b)
	pre, _ := windowWire(idFirst, 600, 400)
	f := memfd(t, 600*400*4)
	tc.write(pre.b, int(f.Fd()))
	tc.roundtrip()
	var cb wire
	cb.msg(idFirst+3, 0, uint32(idFirst+4), 0, 600, 400, 2400, 1)
	tc.write(cb.b)
	stopc := make(chan struct{})
	go func() {
		for i := 0; ; i++ {
			select {
			case <-stopc:
				return
			default:
			}
			f.Truncate(int64(600 * 400 * 4 * (i % 2)))
			f.Truncate(600 * 400 * 4)
		}
	}()
	faults := 0
	for i := 0; i < 300; i++ {
		var m wire
		m.msg(idFirst, 1, uint32(idFirst+4), 0, 0)
		m.msg(idFirst, 2, 0, 0, 600, 400)
		m.msg(idFirst, 6)
		tc.write(m.b)
		if i%20 == 0 {
			if !tc.roundtrip() {
				break // the client was disconnected after an error: allowed
			}
		}
	}
	close(stopc)
	faults = len(tc.errs)
	t.Logf("protocol errors from shrinking: %d", faults)
	other := dialClient(t, path)
	defer other.close()
	var w2 wire
	c.setupWire(&w2)
	other.write(w2.b)
	if !other.roundtrip() {
		t.Fatal("compositor dead after shm race")
	}
}
