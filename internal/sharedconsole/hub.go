// Package sharedconsole is the one SPICE client the daemon has of a virtual machine's console, and what shares it: the screen viewer of
// a person, the screen of an AI client, and the machine's USB redirections (.agents/docs/design/usb-redirect.md, "Viewer and USB on one
// session").
//
// QEMU's SPICE server serves one client at a time, and a channel that is not the main one belongs to the client whose connection id
// it names. So that the viewer and the USB redirections can be on a machine together, the daemon is the client, and carries the
// viewer's channels on its own connection id (client.go). The viewer is given a Screen (viewer.go) that speaks SPICE per channel as
// ever; only its main channel is virtual. A viewer never ends a redirection, a redirection never ends a viewer, and both end when the
// machine's console does, with the machine's reason.
package sharedconsole

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

const codeScreenInUse = api.CodeScreenInUse

// Reasons that the one that is ended is told. They are part of the contract (api/openapi.yaml, screens and usb-redirects).
const (
	// ReasonViewerTookOver is what a viewer is told when another viewer (or an AI client) took the machine's screen from it.
	ReasonViewerTookOver = "another viewer took the machine's screen over"
	// ReasonViewerSlow is what a viewer is told when it did not read what the machine's console said to it.
	ReasonViewerSlow = "the viewer did not keep up with the machine's console"
)

// OpenFunc opens the machine's console (the engine's OpenScreen of kind console). It is called only when the machine has no client of
// the daemon's yet; ctx is the caller's, without its cancellation, for the client is every holder's.
type OpenFunc func(ctx context.Context) (engine.Screen, error)

// Options tune a Hub; the zero value is the contract's numbers.
type Options struct {
	Log *slog.Logger
	// Engine says why a console ended (the machine's state); nil: the console's own word, or a general one.
	Engine engine.MachineReader
	// LinkTimeout is how long the console has to link the daemon's channels and list its own (10 s).
	LinkTimeout time.Duration
}

// Hub holds the daemon's client of each machine's console.
type Hub struct {
	o Options

	mu      sync.Mutex
	clients map[string]*Client
	eng     engine.MachineReader
	keyOnce sync.Once
	key     *spice.ServerKey
	keyErr  error
}

// New returns a Hub with no clients.
func New(o Options) *Hub {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.LinkTimeout <= 0 {
		o.LinkTimeout = 10 * time.Second
	}
	return &Hub{o: o, clients: map[string]*Client{}, eng: o.Engine}
}

// SetEngine says where to ask why a console ended.
func (h *Hub) SetEngine(e engine.MachineReader) {
	h.mu.Lock()
	h.eng = e
	h.mu.Unlock()
}

func (h *Hub) engine() engine.MachineReader {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.eng
}

func (h *Hub) logf(format string, args ...any) { h.o.Log.Debug(fmt.Sprintf(format, args...)) }

// serverKey is the key of the virtual main channels' links. The daemon does not check what a viewer sends as its ticket: the viewer
// got into the session with its own, and the console has no password to check.
func (h *Hub) serverKey() (*spice.ServerKey, error) {
	h.keyOnce.Do(func() { h.key, h.keyErr = spice.NewServerKey() })
	return h.key, h.keyErr
}

func (h *Hub) forget(c *Client) {
	h.mu.Lock()
	if h.clients[c.key] == c {
		delete(h.clients, c.key)
	}
	h.mu.Unlock()
}

// Close closes every client (the daemon is leaving); the holders end.
func (h *Hub) Close() {
	h.mu.Lock()
	var all []*Client
	for _, c := range h.clients {
		all = append(all, c)
	}
	h.mu.Unlock()
	for _, c := range all {
		c.endAll("the daemon is shutting down")
	}
}

// Has says whether the daemon has a client of the machine's console (a viewer or a redirection holds it).
func (h *Hub) Has(env, machine string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := h.clients[env+"/"+machine]
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.dead
}

// client returns the machine's client, linked and not dead, making it with open when the machine has none. Callers that find it dead
// between this call and joining it call again.
func (h *Hub) client(ctx context.Context, env, machine string, open OpenFunc) (*Client, error) {
	key := env + "/" + machine
	for attempt := 0; ; attempt++ {
		h.mu.Lock()
		c := h.clients[key]
		creator := false
		if c == nil {
			c = &Client{h: h, key: key, env: env, mc: machine, up: make(chan struct{}), gone: make(chan struct{}), ready: make(chan struct{}),
				txWake: make(chan struct{}, 1), endedc: make(chan struct{}), usb: map[int]*USBHold{}}
			h.clients[key] = c
			creator = true
		}
		h.mu.Unlock()
		if creator {
			// Not under the caller's cancellation: the client is every holder's, and the ones that wait for it must not fail because
			// the first caller's request ended. Every wait in it has a timeout of its own.
			c.err = c.start(context.WithoutCancel(ctx), open)
			if c.err != nil {
				h.forget(c)
			}
			close(c.ready)
		} else {
			select {
			case <-c.ready:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if c.err != nil {
			if creator || attempt >= 3 {
				return nil, c.err
			}
			continue // the one that was making it failed with its own request's reasons: try with ours
		}
		return c, nil
	}
}

// Viewer returns the machine's console for a screen viewer: a Screen that carries the viewer's SPICE channels on the daemon's client.
// open is called when the machine has no client yet (and takes the console from whoever has it when takeOver). There is one viewer at a
// time: another is refused with screen_in_use, or, with takeOver, ended with ReasonViewerTookOver. Redirections are not in its way, and it
// is not in theirs.
func (h *Hub) Viewer(ctx context.Context, env, machine string, takeOver bool, open OpenFunc) (engine.Screen, error) {
	for attempt := 0; ; attempt++ {
		c, err := h.client(ctx, env, machine, open)
		if err != nil {
			return nil, err
		}
		v, displaced, err := c.addViewer(takeOver)
		if errors.Is(err, errClientDead) && attempt < 3 {
			continue
		}
		if err != nil {
			c.shutdownIfEmpty()
			return nil, err
		}
		if displaced != nil {
			displaced.end(ReasonViewerTookOver)
		}
		return v, nil
	}
}

// USB returns a hold of one of the console's usbredir channels, for a redirection. The channel id comes from the console's own list.
func (h *Hub) USB(ctx context.Context, env, machine string, open OpenFunc) (*USBHold, error) {
	for attempt := 0; ; attempt++ {
		c, err := h.client(ctx, env, machine, open)
		if err != nil {
			return nil, err
		}
		u := &USBHold{c: c, done: make(chan struct{})}
		slot, err := c.reserve(u)
		if errors.Is(err, errClientDead) && attempt < 3 {
			continue
		}
		if err != nil {
			c.mu.Lock()
			n := len(c.slots)
			c.mu.Unlock()
			c.shutdownIfEmpty()
			if errors.Is(err, ErrNoSlot) {
				return nil, &NoSlotError{Channels: n}
			}
			return nil, err
		}
		u.slot = slot
		return u, nil
	}
}

// NoSlotError says that the console has no free usbredir channel; Channels is how many it lists.
type NoSlotError struct{ Channels int }

func (e *NoSlotError) Error() string { return ErrNoSlot.Error() }
func (e *NoSlotError) Unwrap() error { return ErrNoSlot }

// endAll ends every holder with the reason and closes the client.
func (c *Client) endAll(why string) {
	c.mu.Lock()
	c.why = why
	var usb []*USBHold
	for _, u := range c.usb {
		usb = append(usb, u)
	}
	v := c.viewer
	c.mu.Unlock()
	for _, u := range usb {
		u.end(why)
	}
	if v != nil {
		v.end(why)
	}
	c.shutdown()
}

// USBHold is a redirection's hold of one usbredir channel of the console's client.
type USBHold struct {
	c    *Client
	slot int
	done chan struct{}

	mu   sync.Mutex
	why  string
	over bool
	conn *Conn
}

// Slot is the console's usbredir channel id the hold has.
func (u *USBHold) Slot() int { return u.slot }

// Done is closed when the hold ended by itself: the machine's console ended (Reason says why).
func (u *USBHold) Done() <-chan struct{} { return u.done }

// Reason says why the hold ended ("" while it lives, or after Release without a cause).
func (u *USBHold) Reason() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.why
}

// Slots is how many usbredir channels the console lists.
func (u *USBHold) Slots() int {
	u.c.mu.Lock()
	defer u.c.mu.Unlock()
	return len(u.c.slots)
}

// WhyGone is what to say when the machine's usbredir channel ended and nobody said why.
func (u *USBHold) WhyGone(ctx context.Context) string { return u.c.WhyGone(ctx) }

// Dial links the hold's usbredir channel on the client's connection id, and returns it.
func (u *USBHold) Dial(ctx context.Context, timeout time.Duration) (*Conn, error) {
	u.c.mu.Lock()
	sid, dead := u.c.sid, u.c.dead
	u.c.mu.Unlock()
	if dead {
		return nil, errClientDead
	}
	conn, err := dial(ctx, u.c.scr, spice.ChannelUSBRedir, uint8(u.slot), sid, spice.CapWords(), timeout, u.c.logf)
	if err != nil {
		return nil, err
	}
	u.mu.Lock()
	if u.over {
		u.mu.Unlock()
		conn.Close()
		return nil, errClientDead
	}
	u.conn = conn
	u.mu.Unlock()
	return conn, nil
}

// end: the console ended, so the hold did, with the machine's reason.
func (u *USBHold) end(why string) {
	u.mu.Lock()
	if u.over {
		u.mu.Unlock()
		return
	}
	u.over = true
	u.why = why
	conn := u.conn
	u.mu.Unlock()
	close(u.done)
	if conn != nil {
		conn.Close()
	}
}

// Release lets go of the channel and gives its slot back; the last holder of the client to let go closes it and the console.
func (u *USBHold) Release() {
	u.mu.Lock()
	first := !u.over
	u.over = true
	conn := u.conn
	u.mu.Unlock()
	if first {
		close(u.done)
	}
	if conn != nil {
		conn.Close()
	}
	c := u.c
	c.mu.Lock()
	if c.usb[u.slot] == u {
		delete(c.usb, u.slot)
	}
	empty := len(c.usb) == 0 && c.viewer == nil
	c.mu.Unlock()
	if empty {
		c.shutdown()
	}
}

// WrapEngine returns the engine with its console screens (OpenScreen of kind console) made through the hub: an AI client's screen is a
// viewer of the same client as a person's, so it does not end the machine's USB redirections and they do not end it.
func (h *Hub) WrapEngine(e engine.Engine) engine.Engine { return hubEngine{Engine: e, h: h} }

type hubEngine struct {
	engine.Engine
	h *Hub
}

func (e hubEngine) OpenScreen(ctx context.Context, env, machine string, req api.ScreenRequest) (engine.Screen, error) {
	if req.Kind != api.ScreenConsole {
		return e.Engine.OpenScreen(ctx, env, machine, req)
	}
	return e.h.Viewer(ctx, env, machine, req.TakeOver, func(ctx context.Context) (engine.Screen, error) {
		return e.Engine.OpenScreen(ctx, env, machine, req)
	})
}
