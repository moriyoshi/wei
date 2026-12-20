package usbsession

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/screen/spice"
	"github.com/moriyoshi/wei/internal/screensession"
	"github.com/moriyoshi/wei/internal/usbredir"
)

// maxSpiceMessage bounds what the machine's channel may send in one message: a usbredir packet's most and its header.
const maxSpiceMessage = usbredir.MaxData + 4096

// Run carries the redirection until it ends, and closes conn. The browser's bytes go through the Guard before they reach the machine,
// and the machine's through it before they reach the browser; the first packet the browser may send comes after the machine's hello
// (QEMU speaks first). It ends, with a close frame that says why, when
//
//   - the browser's side ends: the page was closed or reloaded, or the browser gave the device back (device_disconnect, acknowledged);
//   - the Guard refuses a packet (1008 and a reason of the contract);
//   - the machine's channel ends (EOF of the usbredir or the main channel: not the console's Done(), which stays open for seconds after a
//     stop), with the machine's reason;
//   - the redirection is ended (Delete, the login, the machine, the daemon).
func (l *Link) Run(ctx context.Context, conn Conn) {
	s := l.s
	m := s.m
	s.mu.Lock()
	over := s.ended
	s.running = true
	s.mu.Unlock()
	if over {
		conn.Close(CloseGoingAway, s.Reason())
		l.abort()
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var disconnecting atomicBool // the machine was told the device left (by the browser, or by the end of the redirection)
	var browserGave atomicBool   // the browser gave the device back itself: only then is the acknowledgement the end
	acked := make(chan struct{})
	var ackOnce sync.Once
	var fin sync.Once
	finish := func(code int, reason string) {
		fin.Do(func() {
			conn.Close(code, reason)
			cancel()
			s.end(reason)
			l.abort()
		})
	}
	go func() {
		select {
		case <-s.done:
			// The machine is told that the device left (as a browser would), and why the channel closes is said to the browser, before
			// anything is cancelled: cancelling a WebSocket read drops the connection without a close frame.
			l.giveBack(s.m.o.AckWait, &disconnecting, acked)
			finish(CloseGoingAway, s.Reason())
		case <-ctx.Done():
		}
	}()

	helloSeen := make(chan struct{})
	var helloOnce sync.Once

	// throttle holds a direction back until its budget is back: the reader stops reading (the browser's WebSocket, or the machine's
	// channel) and the other side's buffers do the rest, so nothing is dropped or reordered. It returns false when the redirection ended
	// meanwhile.
	throttle := func(d usbredir.Dir) bool {
		w := l.guard.Delay(d)
		if w <= 0 {
			return true
		}
		l.guard.AddThrottled(d, w)
		t := time.NewTimer(w)
		defer t.Stop()
		select {
		case <-t.C:
			return true
		case <-ctx.Done():
			return false
		}
	}

	// The machine to the browser.
	go func() {
		for {
			hdr, body, err := l.usb.Next(m.logf)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				why := l.hold.WhyGone(c)
				cancel()
				finish(CloseGoingAway, why)
				return
			}
			if hdr.Type != spice.MsgSpiceVMCData || len(body) > maxSpiceMessage {
				// The compressed variant is never announced; anything else is not a usbredir channel's.
				m.o.Log.Warn("usb: unexpected message from the machine's channel", "session", s.id, "message", hdr.Type)
				finish(CloseInternal, ReasonMachineBad)
				return
			}
			pks, err := l.guard.FromGuest(body)
			given := false
			for _, p := range pks {
				if p.Type == usbredir.TypeHello {
					helloOnce.Do(func() { close(helloSeen) })
				}
				if p.Type == usbredir.TypeDeviceDisconnectAck {
					ackOnce.Do(func() { close(acked) })
					// The device was given back and the machine said so: a new device needs a new grant, so this is the end.
					given = given || browserGave.get()
				}
				if werr := conn.Write(ctx, p.Raw); werr != nil {
					finish(CloseGoingAway, "the browser's channel ended")
					return
				}
			}
			if err != nil {
				l.refuse(err, finish)
				return
			}
			if given {
				finish(CloseNormal, ReasonDeviceGivenB)
				return
			}
			if !throttle(usbredir.ToHost) {
				return
			}
		}
	}()

	// The browser to the machine.
	go func() {
		t := time.NewTimer(m.o.HelloTimeout)
		select {
		case <-helloSeen:
			t.Stop()
		case <-t.C:
			finish(CloseInternal, ReasonNoHello)
			return
		case <-ctx.Done():
			return
		}
		for {
			b, err := conn.Read(ctx)
			if err != nil {
				switch {
				case errors.Is(err, screensession.ErrText):
					finish(CloseUnsupported, ReasonTextMessage)
				case ctx.Err() != nil:
				default:
					l.browserGone(ctx, finish, &disconnecting, acked)
				}
				return
			}
			pks, gerr := l.guard.FromHost(b)
			for _, p := range pks {
				if p.Type == usbredir.TypeDeviceConnect {
					l.attached()
				}
				if p.Type == usbredir.TypeDeviceDisconnect {
					disconnecting.set()
					browserGave.set()
					time.AfterFunc(5*time.Second, func() { finish(CloseNormal, ReasonDeviceGivenB) }) // the machine's acknowledgement did not come
				}
				if err := l.usb.Send(spice.MsgcSpiceVMCData, p.Raw); err != nil {
					finish(CloseGoingAway, "the machine's USB channel ended")
					return
				}
			}
			if gerr != nil {
				l.refuse(gerr, finish)
				return
			}
			if !throttle(usbredir.ToGuest) {
				return
			}
		}
	}()
	<-ctx.Done()
	finish(CloseGoingAway, "the connection ended") // a no-op when something has finished it already
	<-s.done
}

// attached records that the machine has the device now.
func (l *Link) attached() {
	s := l.s
	s.mu.Lock()
	first := !s.attached && !s.ended
	if first {
		s.attached = true
		s.state = api.USBRedirectAttached
	}
	s.mu.Unlock()
	if first {
		s.m.change(api.ChangeEntry{Environment: s.env, Kind: api.ChangeUSB, Action: api.ChangeUSBRedirect, Subject: s.req.Subject(), Machines: []string{s.machine},
			By: s.by, Outcome: api.OutcomeOK, Detail: "redirected from the browser" + nameDetail(s.req.Name)})
	}
}

func nameDetail(name string) string {
	if name == "" {
		return ""
	}
	return ": " + name
}

// refuse closes the redirection for a packet the Guard refused. The reason is the Guard's, which holds no bytes of the packet.
func (l *Link) refuse(err error, finish func(int, string)) {
	s := l.s
	var pe *usbredir.ProtocolError
	reason := "usb protocol error"
	code := ClosePolicy
	if errors.As(err, &pe) {
		reason = pe.Reason
		if errors.Is(pe, usbredir.ErrMachine) {
			code, reason = CloseInternal, ReasonMachineBad
		}
	}
	s.m.o.Log.Warn("usb redirection refused a packet", "session", s.id, "environment", s.env, "machine", s.machine, "reason", reason)
	s.m.refused(s.by, s.env, s.machine, s.req, reason)
	finish(code, reason)
}

// browserGone: the browser's channel ended without a goodbye (the page was closed). A device that is connected is given back to the machine
// the way a browser would have, and the machine gets a moment to say so.
func (l *Link) browserGone(ctx context.Context, finish func(int, string), disconnecting *atomicBool, acked chan struct{}) {
	l.giveBack(l.s.m.o.AckWait, disconnecting, acked)
	finish(CloseGoingAway, "the browser's channel ended")
}

// giveBack tells the machine that the device left, if it has one, and waits a moment for it to say so.
func (l *Link) giveBack(wait time.Duration, disconnecting *atomicBool, acked chan struct{}) {
	if !l.guard.Connected() || disconnecting.get() {
		return
	}
	disconnecting.set()
	_ = l.usb.Send(spice.MsgcSpiceVMCData, usbredir.AppendPacket(nil, usbredir.TypeDeviceDisconnect, 0, nil, nil))
	select {
	case <-acked:
	case <-time.After(wait):
	}
}

// atomicBool is a flag set from one goroutine and read from another.
type atomicBool struct {
	mu sync.Mutex
	v  bool
}

func (b *atomicBool) set() { b.mu.Lock(); b.v = true; b.mu.Unlock() }
func (b *atomicBool) get() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.v
}
