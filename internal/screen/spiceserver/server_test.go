package spiceserver_test

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/screen/compositor"
	"github.com/moriyoshi/wei/internal/screen/spiceserver"
	"github.com/moriyoshi/wei/internal/screen/spiceserver/probe"
)

func start(t *testing.T) (*compositor.Compositor, *spiceserver.Server, func() (net.Conn, error), func()) {
	dir, err := os.MkdirTemp("", "spt")
	if err != nil {
		t.Fatal(err)
	}
	comp := compositor.New(compositor.Config{Width: 800, Height: 600}, nil)
	srv := spiceserver.New(comp, spiceserver.Options{})
	sock := filepath.Join(dir, "spice")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { comp.Run(ctx); close(done) }()
	go srv.Serve(ctx, l)
	return comp, srv, func() (net.Conn, error) { return net.Dial("unix", sock) }, func() { cancel(); l.Close(); <-done; os.RemoveAll(dir) }
}

func TestLinkDrawResize(t *testing.T) {
	comp, _, dial, stop := start(t)
	defer stop()
	c := &probe.Client{Dial: dial}
	if err := c.Connect(); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	w, h := c.Size()
	if w != 800 || h != 600 {
		t.Fatalf("size %dx%d", w, h)
	}
	waitFor(t, "first frame", func() bool { return c.DrawCopy.Load() > 0 })
	img := c.Image()
	px := img.Pix[(10*800+10)*4:]
	if px[0] != 0x30 || px[1] != 0x3a || px[2] != 0x46 {
		t.Fatalf("background pixel = %x %x %x", px[0], px[1], px[2])
	}
	if c.LZ4Images.Load() == 0 {
		t.Errorf("LZ4 not used although the client announced it")
	}
	// input must be accepted without killing the session
	c.Mouse(100, 100)
	c.Button(1, true)
	c.Button(1, false)
	c.Key("KeyA", true)
	c.Key("KeyA", false)
	// resize like a browser tab: through the agent channel
	c.StartAgent()
	time.Sleep(100 * time.Millisecond)
	c.Resize(1024, 700)
	waitFor(t, "resized surface", func() bool { w, h := c.Size(); return w == 1024 && h == 700 })
	waitFor(t, "frame after resize", func() bool { return c.Surfaces.Load() >= 2 })
	cw, ch := 0, 0
	cw, ch = comp.Size()
	if cw != 1024 || ch != 700 {
		t.Fatalf("compositor size %dx%d", cw, ch)
	}
	select {
	case err := <-c.Errs:
		t.Fatalf("channel error: %v", err)
	default:
	}
}

// TestSlowClientBounded: a client that never acknowledges must stop the flow
// after the ack window instead of making the server queue frames.
func TestSlowClientBounded(t *testing.T) {
	comp, srv, dial, stop := start(t)
	defer stop()
	c := &probe.Client{Dial: dial, NoAck: true, PreferRaw: true}
	if err := c.Connect(); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	time.Sleep(200 * time.Millisecond)
	var m0 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	for i := 0; i < 400; i++ { // 400 full-screen changes
		comp.Refresh()
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	got := c.BytesIn.Load()
	st := srv.Stats()
	var m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m1)
	t.Logf("client received %d KB in total, server display bytes %d KB, heap %d KB -> %d KB", got/1024, st.DisplayBytes/1024, m0.HeapAlloc/1024, m1.HeapAlloc/1024)
	const frame = 800 * 600 * 4
	// ack window 24 messages, writer stops at 2x window: well under 100 frames
	if got > 60*frame {
		t.Errorf("sent %d bytes to a client that never acked (frame is %d)", got, frame)
	}
	if m1.HeapAlloc > m0.HeapAlloc+30<<20 {
		t.Errorf("server heap grew by %d KB", (m1.HeapAlloc-m0.HeapAlloc)/1024)
	}
	// once the client starts acking, the flow resumes (a fresh client)
	c2 := &probe.Client{Dial: dial}
	if err := c2.Connect(); err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	waitFor(t, "second viewer gets the screen", func() bool { return c2.DrawCopy.Load() > 0 })
}

func waitFor(t *testing.T, what string, f func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if f() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}
