package sharedconsole

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

// viewerHold is a viewer's use of the machine's console: a Screen for the screen relay (internal/screensession) and for an AI client's
// screen (internal/mcpscreen). Each channel of the viewer is one Channel call. The display, inputs, cursor and playback channels are
// the viewer's own SPICE, carried to the machine on the daemon's connection id (the link message is rewritten, nothing else is);
// the main channel is answered by the daemon (viewerMain) and nothing of it reaches the machine except what the daemon passes on.
// Channel type 9 (usbredir) and the rest are never carried: a viewer has no way to a device.
type viewerHold struct {
	c    *Client
	done chan struct{}

	mu     sync.Mutex
	why    string
	over   bool
	ctx    context.Context
	cancel context.CancelFunc
}

func newViewerHold(c *Client) *viewerHold {
	ctx, cancel := context.WithCancel(context.Background())
	return &viewerHold{c: c, done: make(chan struct{}), ctx: ctx, cancel: cancel}
}

// Kind implements engine.Screen.
func (v *viewerHold) Kind() api.ScreenKind { return api.ScreenConsole }

// HasWindows implements engine.Screen: what the console itself says.
func (v *viewerHold) HasWindows() bool { return v.c.scr.HasWindows() }

// Password implements engine.Screen: the viewer's channels other than the main one are linked to the machine as they are, so what the
// console wants is what the viewer sends.
func (v *viewerHold) Password() string { return v.c.scr.Password() }

// Done implements engine.Screen: it is closed when the machine's console ended, when another viewer took the screen over, and after Close.
func (v *viewerHold) Done() <-chan struct{} { return v.done }

// Reason implements engine.Screen.
func (v *viewerHold) Reason() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.why
}

// end ends the viewer's use with a reason, and lets go of the client (the last one to let go closes it).
func (v *viewerHold) end(why string) {
	v.mu.Lock()
	if v.over {
		v.mu.Unlock()
		return
	}
	v.over = true
	v.why = why
	v.mu.Unlock()
	close(v.done)
	v.cancel()
	c := v.c
	c.mu.Lock()
	vm := c.vm
	if vm != nil && vm.v == v {
		c.vm = nil
	} else {
		vm = nil
	}
	if c.viewer == v {
		c.viewer = nil
	}
	empty := len(c.usb) == 0 && c.viewer == nil
	c.mu.Unlock()
	if vm != nil {
		vm.leave()
	}
	if empty {
		c.shutdown()
	}
}

// Close implements engine.Screen.
func (v *viewerHold) Close() { v.end("") }

var (
	errChannelNotAllowed = errors.New("a viewer may not have that channel")
	errViewerEnded       = errors.New("the viewer's use of the console ended")
)

// Channel implements engine.Screen: one channel of the viewer.
func (v *viewerHold) Channel(ctx context.Context, rw io.ReadWriteCloser) error {
	defer rw.Close()
	select {
	case <-v.done:
		return errViewerEnded
	default:
	}
	// The channel ends with the viewer's use of the console, however the caller's context goes.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(v.ctx, cancel)
	defer stop()
	go func() { // a read of rw that nothing wakes
		<-ctx.Done()
		_ = rw.Close()
	}()

	lm, raw, err := spice.ReadLinkMess(rw)
	if err != nil {
		return err
	}
	switch lm.ChannelType {
	case spice.ChannelMain:
		return v.serveMain(ctx, rw, lm)
	case spice.ChannelDisplay, spice.ChannelInputs, spice.ChannelCursor, spice.ChannelPlayback:
	default:
		return errChannelNotAllowed
	}
	if len(raw) < spice.LinkHeaderLen+4 {
		return spice.ErrShort
	}
	v.c.mu.Lock()
	sid := v.c.sid
	v.c.mu.Unlock()
	binary.LittleEndian.PutUint32(raw[spice.LinkHeaderLen:], sid) // the connection id: the daemon's client's, whatever the viewer wrote
	return v.c.scr.Channel(ctx, &headRW{ReadWriteCloser: rw, head: raw})
}

// headRW reads head first, then what the connection says.
type headRW struct {
	io.ReadWriteCloser
	head []byte
}

func (h *headRW) Read(p []byte) (int, error) {
	if len(h.head) > 0 {
		n := copy(p, h.head)
		h.head = h.head[n:]
		return n, nil
	}
	return h.ReadWriteCloser.Read(p)
}

// viewerMain is the virtual main channel of a viewer. It is the daemon's answer to everything a viewer's main channel asks, from what
// the real one has told the daemon, and it carries the guest agent and the mouse mode between the viewer and the machine.
type viewerMain struct {
	c    *Client
	v    *viewerHold
	rw   io.Writer
	mini bool
	// tokensCap: the viewer understands AGENT_CONNECTED_TOKENS.
	tokensCap bool

	// Guarded by Client.mu: the viewer's agent.
	started bool // the viewer has sent AGENT_START
	synced  bool // the stream to the viewer is at the start of a message
	asm     agentAssembler

	mu     sync.Mutex
	q      []outMsg
	qBytes int
	tokens uint32 // what the viewer lets the daemon send of agent data
	closed bool
	wake   chan struct{}
	serial uint64
}

type outMsg struct {
	typ   uint16
	body  []byte
	agent bool // AGENT_DATA: waits for the viewer's tokens
}

// serveMain links the viewer's main channel, answers it, and lives until it ends.
func (v *viewerHold) serveMain(ctx context.Context, rw io.ReadWriteCloser, lm spice.LinkMess) error {
	c := v.c
	key, err := c.h.serverKey()
	if err != nil {
		return err
	}
	mini := spice.HasCap(lm.CommonCaps, spice.CommonCapMiniHeader)
	auth := spice.HasCap(lm.CommonCaps, spice.CommonCapProtocolAuthSelection)
	var common []int
	if auth {
		common = append(common, spice.CommonCapProtocolAuthSelection)
	}
	if mini {
		common = append(common, spice.CommonCapMiniHeader)
	}
	rep := spice.LinkReply{PubKey: key.DER, CommonCaps: spice.CapWords(common...)}
	tokensCap := spice.HasCap(lm.ChannelCaps, spice.MainCapAgentConnectedTokens)
	if tokensCap {
		rep.ChannelCaps = spice.CapWords(spice.MainCapAgentConnectedTokens)
	}
	if _, err := rw.Write(rep.Encode()); err != nil {
		return err
	}
	if auth {
		var sel [4]byte
		if _, err := io.ReadFull(rw, sel[:]); err != nil {
			return err
		}
	}
	ticket := make([]byte, spice.TicketBytes)
	if _, err := io.ReadFull(rw, ticket); err != nil {
		return err
	}
	if _, err := rw.Write(spice.EncodeU32(spice.LinkOK)); err != nil {
		return err
	}

	vm := &viewerMain{c: c, v: v, rw: rw, mini: mini, tokensCap: tokensCap, wake: make(chan struct{}, 1)}
	if err := c.attachMain(v, vm); err != nil {
		return err
	}
	defer vm.leave()
	werr := make(chan error, 1)
	go func() { werr <- vm.writeLoop(ctx) }()

	rd := bufio.NewReaderSize(rw, 16<<10)
	rerr := make(chan error, 1)
	go func() { rerr <- vm.readLoop(rd) }()
	select {
	case err := <-rerr:
		return err
	case err := <-werr:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// attachMain makes vm the viewer's main channel and gives it what a fresh client is given first, the init message.
func (c *Client) attachMain(v *viewerHold, vm *viewerMain) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dead {
		return errClientDead
	}
	if c.viewer != v {
		return errViewerEnded
	}
	if c.vm != nil {
		return errors.New("the viewer already has a main channel")
	}
	mi := c.init
	mi.SessionID = c.sid
	mi.SupportedMouseModes = uint32(c.mouse.Supported)
	mi.CurrentMouseMode = uint32(c.mouse.Current)
	mi.MultiMediaTime = c.mmTime
	mi.AgentConnected, mi.AgentTokens = 0, 0
	if c.agentUp {
		mi.AgentConnected, mi.AgentTokens = 1, agentWindow
	}
	vm.push(spice.MsgMainInit, mi.Encode(), false)
	c.vm = vm
	return nil
}

// leave detaches the main channel: the machine's agent is told that its client went, when the viewer had started it.
func (vm *viewerMain) leave() {
	vm.mu.Lock()
	if vm.closed {
		vm.mu.Unlock()
		return
	}
	vm.closed = true
	vm.mu.Unlock()
	select {
	case vm.wake <- struct{}{}:
	default:
	}
	c := vm.c
	c.mu.Lock()
	if c.vm == vm {
		c.vm = nil
	}
	told := vm.started && c.agentUp
	c.mu.Unlock()
	if told {
		_ = c.agentToGuest(spice.AgentMessage(agentMsgClientDisconnected, nil))
	}
}

// push queues a message for the viewer. It reports false when the viewer has too much waiting (it does not read).
func (vm *viewerMain) push(typ uint16, body []byte, agent bool) bool {
	vm.mu.Lock()
	defer vm.mu.Unlock()
	if vm.closed {
		return true
	}
	if vm.qBytes+len(body) > maxViewerQueue || len(vm.q) >= maxViewerMessages {
		return false
	}
	vm.q = append(vm.q, outMsg{typ: typ, body: append([]byte(nil), body...), agent: agent})
	vm.qBytes += len(body)
	select {
	case vm.wake <- struct{}{}:
	default:
	}
	return true
}

// agentReset: the machine's agent went or came back: what was waiting for the viewer is no longer the agent's, and the viewer starts
// the agent again (it does when it is told that the agent is connected).
func (vm *viewerMain) agentReset() {
	vm.mu.Lock()
	kept := vm.q[:0]
	for _, m := range vm.q {
		if m.agent {
			vm.qBytes -= len(m.body)
			continue
		}
		kept = append(kept, m)
	}
	vm.q = kept
	vm.tokens = 0
	vm.mu.Unlock()
	vm.started, vm.synced = false, false
	vm.asm = agentAssembler{}
}

// agentIsUp tells the viewer that the agent connected or went (Client.mu held).
func (vm *viewerMain) agentIsUp(up bool) {
	switch {
	case !up:
		vm.push(spice.MsgMainAgentDisconnected, nil, false)
	case vm.tokensCap:
		vm.push(spice.MsgMainAgentConnectedTokens, spice.EncodeU32(agentWindow), false)
	default:
		vm.push(spice.MsgMainAgentConnected, nil, false)
	}
}

// writeLoop sends the queued messages in order; agent data waits for the viewer's tokens.
func (vm *viewerMain) writeLoop(ctx context.Context) error {
	for {
		vm.mu.Lock()
		var m outMsg
		have := false
		if len(vm.q) > 0 && (!vm.q[0].agent || vm.tokens > 0) {
			m = vm.q[0]
			vm.q[0] = outMsg{}
			vm.q = vm.q[1:]
			vm.qBytes -= len(m.body)
			if m.agent {
				vm.tokens--
			}
			have = true
		}
		closed := vm.closed
		vm.mu.Unlock()
		if !have {
			if closed {
				return nil
			}
			select {
			case <-vm.wake:
			case <-ctx.Done():
				return ctx.Err()
			}
			continue
		}
		vm.serial++
		if _, err := vm.rw.Write(spice.Marshal(m.typ, m.body, vm.serial, vm.mini)); err != nil {
			return err
		}
	}
}

// readLoop reads what the viewer's main channel says and deals with it.
func (vm *viewerMain) readLoop(rd *bufio.Reader) error {
	c := vm.c
	for {
		hdr, body, err := spice.ReadMessage(rd, vm.mini)
		if err != nil {
			return err
		}
		switch hdr.Type {
		case spice.MsgcAckSync, spice.MsgcAck, spice.MsgcPong, spice.MsgcMigrateFlushMark, spice.MsgcMigrateData,
			spice.MsgcMainClientInfo, spice.MsgcMainMigrateConnected, spice.MsgcMainMigrateConnectError:
			// Nothing the machine needs: the viewer's connection is the daemon's to keep, not the machine's.
		case spice.MsgcDisconnecting:
			return nil
		case spice.MsgcMainAttachChannels:
			c.mu.Lock()
			var l spice.ChannelsList
			for _, ch := range c.chans {
				switch ch.Type {
				case spice.ChannelDisplay, spice.ChannelInputs, spice.ChannelCursor, spice.ChannelPlayback:
					l.Channels = append(l.Channels, ch)
				}
			}
			ok := vm.push(spice.MsgMainChannelsList, l.Encode(), false)
			c.mu.Unlock()
			if !ok {
				return errors.New(ReasonViewerSlow)
			}
		case spice.MsgcMainMouseModeRequest:
			mode, err := spice.DecodeMouseModeRequest(body)
			if err != nil {
				return err
			}
			c.mu.Lock()
			supported := c.mouse.Supported
			c.mu.Unlock()
			if (mode != spice.MouseModeServer && mode != spice.MouseModeClient) || supported&mode == 0 {
				continue // the machine would not do it, and the viewer is told the mode as it is when the machine says
			}
			if err := c.main.Send(spice.MsgcMainMouseModeRequest, body); err != nil {
				return err
			}
		case spice.MsgcMainAgentStart:
			n, err := spice.DecodeU32(body)
			if err != nil {
				return err
			}
			c.mu.Lock()
			up := c.agentUp
			if up {
				vm.started = true
				vm.synced = c.aparse.idle() // else the stream joins at the next message
				vm.asm = agentAssembler{}
			}
			c.mu.Unlock()
			vm.mu.Lock()
			vm.tokens = n
			vm.mu.Unlock()
			vm.kick()
		case spice.MsgcMainAgentToken:
			n, err := spice.DecodeU32(body)
			if err != nil {
				return err
			}
			vm.mu.Lock()
			vm.tokens += n
			vm.mu.Unlock()
			vm.kick()
		case spice.MsgcMainAgentData:
			if len(body) > spice.AgentMaxData {
				return fmt.Errorf("an agent message of %d bytes (at most %d)", len(body), spice.AgentMaxData)
			}
			c.mu.Lock()
			started := vm.started
			c.mu.Unlock()
			if !started {
				continue // the viewer has not started the agent (it was gone): nothing is waiting for this
			}
			msgs, err := vm.assemble(body)
			if err != nil {
				return err
			}
			for _, m := range msgs {
				if err := c.agentToGuest(m); err != nil {
					return err
				}
			}
			c.mu.Lock()
			ok := vm.push(spice.MsgMainAgentToken, spice.EncodeU32(1), false)
			c.mu.Unlock()
			if !ok {
				return errors.New(ReasonViewerSlow)
			}
		default:
			return fmt.Errorf("message %d is not one that a viewer's main channel sends", hdr.Type)
		}
	}
}

func (vm *viewerMain) assemble(chunk []byte) ([][]byte, error) {
	vm.c.mu.Lock()
	defer vm.c.mu.Unlock()
	return vm.asm.add(chunk)
}

func (vm *viewerMain) kick() {
	select {
	case vm.wake <- struct{}{}:
	default:
	}
}
