package sharedconsole

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

// Client is the daemon's one SPICE client of a machine's console. QEMU's SPICE server serves one client at a time: a new main channel
// (a new connection id) ends every channel of the old client. So everything that uses the console of a machine at the same time (the
// screen viewer, an AI client's screen, every USB redirection) is one client, the daemon's: it links the main channel once and the
// others' channels on its connection id.
//
// The daemon owns the main channel: it answers what the server asks of a client, follows the mouse mode and the guest agent, and keeps
// the list of channels. A viewer speaks SPICE for its display, inputs, cursor and playback channels (they are carried to the machine
// with the daemon's connection id), and for its main channel it talks to a virtual one (viewer.go), which is answered from what the
// daemon knows and carries the agent and the mouse mode through. A USB redirection's channel is linked by the daemon itself, one of
// the machine's three.
//
// It is made by the first holder and closed, with the console, by the last. Its main channel is the machine's console: when it ends
// (the machine stopped, or the console was taken from the daemon by somebody else) every holder ends with the machine's reason.
type Client struct {
	h   *Hub
	key string
	env string
	mc  string
	scr engine.Screen

	up     chan struct{} // closed when the client is linked and has the channel list
	gone   chan struct{} // closed when the main channel has ended, whatever the reason
	err    error         // why it could not be made, set before ready is closed
	ready  chan struct{} // closed when start has finished, with err set or not
	main   *Conn
	txWake chan struct{}

	mu       sync.Mutex
	sid      uint32
	slots    []uint8 // the usbredir channel ids of the console
	chans    []spice.ChannelID
	init     spice.MainInit
	mouse    spice.MouseMode
	mmTime   uint32
	usb      map[int]*USBHold // by channel id
	viewer   *viewerHold
	vm       *viewerMain // the viewer's main channel, while it has one
	dead     bool        // no new holder may join
	closing  bool        // the main channel was closed on purpose
	why      string      // why the client ended, once it has
	endedc   chan struct{}
	endOnce  sync.Once
	agentUp  bool
	srvTok   uint32 // the tokens the machine has given the daemon to send agent data
	aparse   agentParser
	tx       [][]byte // agent data waiting for srvTok, chunks of at most AgentMaxData
	txBytes  int
	agentGen uint64 // changes at every connect and disconnect of the machine's agent
}

// ConsoleError: the machine's console could not be opened (an Incus error, which the caller returns as it is).
type ConsoleError struct{ Err error }

func (e *ConsoleError) Error() string { return e.Err.Error() }
func (e *ConsoleError) Unwrap() error { return e.Err }

var (
	// errClientDead: the client ended between finding it and joining it; the caller makes another.
	errClientDead = errors.New("the console client ended")
	// ErrNoSlot: all of the console's usbredir channels are in use.
	ErrNoSlot = errors.New("the machine has no free USB channel")
)

func (c *Client) logf(format string, args ...any) { c.h.logf(format, args...) }

// start opens the console (with open), links the main channel, starts reading it, and waits for the connection id and the channel list.
func (c *Client) start(ctx context.Context, open OpenFunc) error {
	h := c.h
	scr, err := open(ctx)
	if err != nil {
		return &ConsoleError{err}
	}
	c.scr = scr
	main, err := dial(ctx, scr, spice.ChannelMain, 0, 0, spice.CapWords(spice.MainCapAgentConnectedTokens), h.o.LinkTimeout, c.logf)
	if err != nil {
		scr.Close()
		return err
	}
	c.main = main
	go c.readMain()
	go c.agentTx()
	t := time.NewTimer(h.o.LinkTimeout)
	defer t.Stop()
	var werr error
	select {
	case <-c.up:
		return nil
	case <-c.gone:
		werr = errors.New("the console's main channel ended while it was being linked")
	case <-t.C:
		werr = errors.New("the console did not list its channels in time")
	}
	c.shutdown()
	return werr
}

// readMain reads the main channel for as long as it lives.
func (c *Client) readMain() {
	var gotInit, gotList bool
	signal := func() {
		if gotInit && gotList {
			select {
			case <-c.up:
			default:
				close(c.up)
			}
		}
	}
	for {
		hdr, body, err := c.main.Next(c.logf)
		if err != nil {
			close(c.gone)
			// The main channel is the machine's console: its end is the machine's (stopped, or the console was taken over).
			c.mainEnded()
			return
		}
		switch hdr.Type {
		case spice.MsgMainInit:
			mi, err := spice.DecodeMainInit(body)
			if err != nil {
				close(c.gone)
				c.shutdown()
				return
			}
			c.mu.Lock()
			c.sid, c.init = mi.SessionID, mi
			c.mouse = spice.MouseMode{Supported: uint16(mi.SupportedMouseModes), Current: uint16(mi.CurrentMouseMode)}
			c.mmTime = mi.MultiMediaTime
			c.mu.Unlock()
			if err := c.main.Send(spice.MsgcMainAttachChannels, nil); err != nil {
				continue
			}
			if mi.AgentConnected != 0 {
				c.agentConnected(mi.AgentTokens)
			}
			gotInit = true
			signal()
		case spice.MsgMainChannelsList:
			cl, err := spice.DecodeChannelsList(body)
			if err != nil {
				close(c.gone)
				c.shutdown()
				return
			}
			var ids []uint8
			for _, ch := range cl.Channels {
				if ch.Type == spice.ChannelUSBRedir {
					ids = append(ids, ch.ID)
				}
			}
			c.mu.Lock()
			c.slots, c.chans = ids, cl.Channels
			c.mu.Unlock()
			gotList = true
			signal()
		case spice.MsgMainMouseMode:
			if m, err := spice.DecodeMouseMode(body); err == nil {
				c.mu.Lock()
				c.mouse = m
				c.toViewerLocked(hdr.Type, body, false)
				c.mu.Unlock()
			}
		case spice.MsgMainMultiMediaTime:
			if t, err := spice.DecodeU32(body); err == nil {
				c.mu.Lock()
				c.mmTime = t
				c.toViewerLocked(hdr.Type, body, false)
				c.mu.Unlock()
			}
		case spice.MsgMainAgentConnected:
			c.agentConnected(0)
		case spice.MsgMainAgentConnectedTokens:
			if n, err := spice.DecodeU32(body); err == nil {
				c.agentConnected(n)
			}
		case spice.MsgMainAgentDisconnected:
			c.agentDisconnected()
		case spice.MsgMainAgentToken:
			if n, err := spice.DecodeU32(body); err == nil {
				c.mu.Lock()
				c.srvTok += n
				c.mu.Unlock()
				c.kickTx()
			}
		case spice.MsgMainAgentData:
			c.agentFromGuest(body)
		}
	}
}

// toViewerLocked queues a message to the viewer's main channel, if it has one. A viewer that does not keep up is ended (c.mu held).
func (c *Client) toViewerLocked(typ uint16, body []byte, agent bool) {
	if c.vm == nil {
		return
	}
	if !c.vm.push(typ, body, agent) {
		v := c.vm
		go v.v.end(ReasonViewerSlow)
	}
}

// agentConnected: the machine's agent is there (at the link, or later), with this many tokens for the daemon to send with. The daemon
// starts it, once, whether a viewer is there or not, and gives each message back its token as soon as it has dealt with it.
func (c *Client) agentConnected(tokens uint32) {
	c.mu.Lock()
	c.agentUp, c.srvTok = true, tokens
	c.agentGen++
	c.tx, c.txBytes = nil, 0
	c.aparse.reset()
	if c.vm != nil {
		c.vm.agentReset()
		c.vm.agentIsUp(true)
	}
	c.mu.Unlock()
	_ = c.main.Send(spice.MsgcMainAgentStart, spice.EncodeU32(agentWindow))
	c.kickTx()
}

func (c *Client) agentDisconnected() {
	c.mu.Lock()
	c.agentUp, c.srvTok = false, 0
	c.agentGen++
	c.tx, c.txBytes = nil, 0
	c.aparse.reset()
	if c.vm != nil {
		c.vm.agentReset()
		c.vm.agentIsUp(false)
	}
	c.mu.Unlock()
}

// agentFromGuest takes a chunk of the guest agent's stream: to the viewer if there is one that started the agent (from the first
// whole message on), and the token back to the machine either way.
func (c *Client) agentFromGuest(chunk []byte) {
	c.mu.Lock()
	first, err := c.aparse.feed(chunk)
	if err != nil {
		// A message the daemon will not carry: the machine's agent is out of step. The stream is dropped until it starts a message again.
		c.aparse.reset()
		first = -1
	}
	if vm := c.vm; vm != nil && vm.started {
		if !vm.synced {
			if first >= 0 {
				vm.synced = true
				c.toViewerLocked(spice.MsgMainAgentData, chunk[first:], true)
			}
		} else {
			c.toViewerLocked(spice.MsgMainAgentData, chunk, true)
		}
	}
	c.mu.Unlock()
	_ = c.main.Send(spice.MsgcMainAgentToken, spice.EncodeU32(1))
}

// agentToGuest queues one whole agent message of a viewer for the machine.
func (c *Client) agentToGuest(msg []byte) error {
	c.mu.Lock()
	if !c.agentUp {
		c.mu.Unlock()
		return nil // the agent is gone: what a viewer says to it goes nowhere, as in a direct connection
	}
	if c.txBytes+len(msg) > maxAgentQueue {
		c.mu.Unlock()
		return errors.New("the guest agent is not keeping up")
	}
	c.txBytes += len(msg)
	for len(msg) > 0 {
		n := min(len(msg), spice.AgentMaxData)
		c.tx = append(c.tx, msg[:n:n])
		msg = msg[n:]
	}
	c.mu.Unlock()
	c.kickTx()
	return nil
}

func (c *Client) kickTx() {
	select {
	case c.txWake <- struct{}{}:
	default:
	}
}

// agentTx sends the queued agent data to the machine as its tokens allow. It is the only writer of agent data, so the order holds.
func (c *Client) agentTx() {
	for {
		select {
		case <-c.txWake:
		case <-c.gone:
			return
		case <-c.endedc:
			return
		}
		for {
			c.mu.Lock()
			if len(c.tx) == 0 || c.srvTok == 0 || !c.agentUp {
				c.mu.Unlock()
				break
			}
			chunk := c.tx[0]
			c.tx[0] = nil
			c.tx = c.tx[1:]
			c.txBytes = max(0, c.txBytes-len(chunk))
			c.srvTok--
			c.mu.Unlock()
			if err := c.main.Send(spice.MsgcMainAgentData, chunk); err != nil {
				return
			}
		}
	}
}

// reserve gives the hold the lowest free usbredir channel of the console.
func (c *Client) reserve(u *USBHold) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dead {
		return 0, errClientDead
	}
	for _, id := range c.slots {
		if c.usb[int(id)] == nil {
			c.usb[int(id)] = u
			return int(id), nil
		}
	}
	return 0, ErrNoSlot
}

// addViewer makes the viewer the client's viewer; one at a time: another viewer is in the way unless takeOver, and is then ended.
func (c *Client) addViewer(takeOver bool) (v *viewerHold, displaced *viewerHold, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dead {
		return nil, nil, errClientDead
	}
	if c.viewer != nil && !takeOver {
		return nil, nil, engine.ConflictCode(codeScreenInUse, "The console of %q is open in another viewer here (or an AI client's). Take it over to use it here.", c.mc)
	}
	displaced = c.viewer
	v = newViewerHold(c)
	c.viewer = v
	return v, displaced, nil
}

// shutdownIfEmpty closes a client that nobody holds (the first holder could not have what it came for).
func (c *Client) shutdownIfEmpty() {
	c.mu.Lock()
	empty := len(c.usb) == 0 && c.viewer == nil
	c.mu.Unlock()
	if empty {
		c.shutdown()
	}
}

// shutdown closes the client: the main channel (which ends the client in the machine) and the console. Once.
func (c *Client) shutdown() {
	c.mu.Lock()
	if c.dead && c.closing {
		c.mu.Unlock()
		return
	}
	c.dead, c.closing = true, true
	c.mu.Unlock()
	c.h.forget(c)
	if c.main != nil {
		c.main.Close()
	}
	if c.scr != nil {
		c.scr.Close()
	}
	c.endOnce.Do(func() { close(c.endedc) })
}

// mainEnded: the main channel of the console ended, which is the machine's end (it stopped, or the console was taken over): every
// holder ends with the machine's reason.
func (c *Client) mainEnded() {
	c.mu.Lock()
	if c.closing {
		c.mu.Unlock()
		return
	}
	c.dead = true
	var usb []*USBHold
	for _, u := range c.usb {
		usb = append(usb, u)
	}
	v := c.viewer
	c.mu.Unlock()
	c.h.forget(c) // a holder that comes now makes a client of its own
	if len(usb) == 0 && v == nil {
		c.shutdown() // nobody had joined yet: nobody will, and the console is let go
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	why := c.WhyGone(ctx)
	cancel()
	c.mu.Lock()
	c.why = why
	c.mu.Unlock()
	for _, u := range usb {
		u.end(why)
	}
	if v != nil {
		v.end(why)
	}
	c.shutdown()
}

// WhyGone is what to say when the machine's console ended and nobody said why: the console's own word, or the machine's state.
func (c *Client) WhyGone(ctx context.Context) string {
	c.mu.Lock()
	if c.why != "" {
		w := c.why
		c.mu.Unlock()
		return w
	}
	c.mu.Unlock()
	if c.scr != nil {
		select {
		case <-c.scr.Done():
			if r := c.scr.Reason(); r != "" {
				return r
			}
		default:
		}
	}
	if eng := c.h.engine(); eng != nil {
		if why := engine.WaitGone(ctx, eng, c.env, c.mc, time.Second, 50*time.Millisecond); why != "" {
			return why
		}
	}
	return "the machine's console closed"
}
