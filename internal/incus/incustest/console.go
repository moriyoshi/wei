package incustest

import (
	"context"
	"io"
	"net"
	"net/http"
	"sync"

	"github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/screen/screentest"
)

// consoleInUse is Incus's message, which has no status of its own (it is a
// plain error, so a client sees a 500).
const consoleInUse = "This console is already connected. Force is required to take it over."

// vgaConsole is an attached vga console: a SPICE display that serves any
// number of connections (one per channel), until it ends.
type vgaConsole struct {
	f       *Fake
	name    string
	display *screentest.Display

	mu       sync.Mutex
	ended    bool
	done     chan struct{}
	channels map[net.Conn]struct{}
}

// OpenVGAConsole implements incus.API. It refuses what Incus refuses: a
// container, a stopped or frozen instance, and a second session without
// force; with force the first is ended.
func (f *Fake) OpenVGAConsole(ctx context.Context, name string, force bool) (incus.Console, error) {
	if err := f.begin("OpenVGAConsole", name); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	fi := f.insts[name]
	if fi == nil {
		return nil, notFound("Instance", name)
	}
	switch {
	case fi.inst.Type != "virtual-machine":
		return nil, incus.Errorf(http.StatusBadRequest, "VGA console is only supported by virtual machines")
	case fi.inst.StatusCode == api.Frozen:
		return nil, incus.Errorf(http.StatusBadRequest, "Instance is frozen")
	case fi.inst.StatusCode != api.Running:
		return nil, incus.Errorf(http.StatusBadRequest, "Instance is not running")
	}
	if old := f.consoles[name]; old != nil {
		if !force {
			return nil, incus.Errorf(http.StatusInternalServerError, "%s", consoleInUse)
		}
		old.endLocked()
	}
	c := &vgaConsole{f: f, name: name, display: screentest.New(1024, 768), done: make(chan struct{}), channels: map[net.Conn]struct{}{}}
	if f.consoles == nil {
		f.consoles = map[string]*vgaConsole{}
	}
	f.consoles[name] = c
	f.consoleOps++
	return c, nil
}

// OpenConsoles counts the console sessions that are open: Incus operations
// that a leak would leave behind.
func (f *Fake) OpenConsoles() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.consoles)
}

// ConsoleChannels counts the console connections that are open.
func (f *Fake) ConsoleChannels() int { return int(f.consoleConns.Load()) }

// ConsolesOpened counts every console session that was ever opened.
func (f *Fake) ConsolesOpened() int { f.mu.Lock(); defer f.mu.Unlock(); return f.consoleOps }

// endConsolesLocked ends the console sessions of an instance, as Incus does
// when the instance stops or goes away.
func (f *Fake) endConsolesLocked(name string) {
	if c := f.consoles[name]; c != nil {
		c.endLocked()
	}
}

// endLocked ends the session; f.mu is held. It closes the display and every
// connection, which is what makes Channel return.
func (c *vgaConsole) endLocked() {
	c.mu.Lock()
	if c.ended {
		c.mu.Unlock()
		return
	}
	c.ended = true
	conns := make([]net.Conn, 0, len(c.channels))
	for cc := range c.channels {
		conns = append(conns, cc)
	}
	c.mu.Unlock()
	if c.f.consoles[c.name] == c {
		delete(c.f.consoles, c.name)
	}
	close(c.done)
	for _, cc := range conns {
		_ = cc.Close()
	}
	go c.display.Close()
}

// Done implements incus.Console.
func (c *vgaConsole) Done() <-chan struct{} { return c.done }

// Close implements incus.Console.
func (c *vgaConsole) Close() {
	c.f.mu.Lock()
	c.endLocked()
	c.f.mu.Unlock()
}

// Channel implements incus.Console.
func (c *vgaConsole) Channel(ctx context.Context, rw io.ReadWriteCloser) error {
	defer rw.Close()
	c.mu.Lock()
	if c.ended {
		c.mu.Unlock()
		return io.ErrClosedPipe
	}
	a, b := net.Pipe()
	c.channels[a] = struct{}{}
	c.mu.Unlock()
	c.f.consoleConns.Add(1)
	defer func() {
		c.mu.Lock()
		delete(c.channels, a)
		c.mu.Unlock()
		_ = a.Close()
		c.f.consoleConns.Add(-1)
	}()
	go func() { c.display.ServeConn(b) }() // returns when b or a closes

	errc := make(chan error, 2)
	go func() { _, err := io.Copy(a, rw); errc <- err }()
	go func() { _, err := io.Copy(rw, a); errc <- err }()
	select {
	case err := <-errc:
		_ = a.Close()
		_ = rw.Close()
		<-errc //nolint:errcheck // waits for the goroutine; its error is of no use here
		if err == io.ErrClosedPipe {
			return nil
		}
		return err
	case <-c.done:
		// The session ended (Incus closes its websockets): a copy may be
		// blocked writing to rw, which closing a does not wake.
		_ = a.Close()
		_ = rw.Close()
		<-errc //nolint:errcheck // waits for the goroutine; its error is of no use here
		<-errc //nolint:errcheck // waits for the goroutine; its error is of no use here
		return nil
	case <-ctx.Done():
		_ = a.Close()
		_ = rw.Close()
		<-errc //nolint:errcheck // waits for the goroutine; its error is of no use here
		<-errc //nolint:errcheck // waits for the goroutine; its error is of no use here
		return ctx.Err()
	}
}

var _ incus.Console = (*vgaConsole)(nil)
