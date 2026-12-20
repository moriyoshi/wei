// Package screentest is a SPICE display for tests and fakes: a headless
// compositor with its SPICE server, so that a fake Incus console or a fake
// desktop shows a real first picture over real SPICE. It is not used by the
// product.
package screentest

import (
	"context"
	"net"
	"sync"

	"github.com/moriyoshi/wei/internal/screen/compositor"
	"github.com/moriyoshi/wei/internal/screen/spiceserver"
)

// Display is one headless screen with a SPICE server.
type Display struct {
	comp   *compositor.Compositor
	srv    *spiceserver.Server
	sound  *Sound
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
}

// New starts a display of w by h pixels.
func New(w, h int) *Display {
	comp := compositor.New(compositor.Config{Width: w, Height: h}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	snd := &Sound{}
	d := &Display{comp: comp, srv: spiceserver.New(comp, spiceserver.Options{Audio: snd}), sound: snd, cancel: cancel, done: make(chan struct{})}
	go func() { _ = comp.Run(ctx); close(d.done) }()
	return d
}

// Sound is the display's fake sound device (off until enabled).
func (d *Display) Sound() *Sound { return d.sound }

// ServeConn serves one SPICE channel on c until it closes.
func (d *Display) ServeConn(c net.Conn) { d.srv.ServeConn(c) }

// Close stops the display. Connections still being served end with it.
func (d *Display) Close() {
	d.once.Do(func() {
		d.closeWindows()
		d.cancel()
		<-d.done
	})
}
