package usbredir

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// FakeGuest plays the machine's side of a link, the way QEMU's usb-redir device does, for tests and for the scripted SPICE server: it
// says hello, reads what the usb-host sends with a parser that has its own table of packet lengths (written down apart from the
// Decoder's, from what the real parser does), and asks for what a guest asks for. Like QEMU's parser it gives up on a packet of a length
// it does not expect: Aborted is closed, and the owner stops the machine (found on a real Incus: that is what happens to the VM).
// It is test support, not part of the product.
type FakeGuest struct {
	w    io.Writer
	wmu  sync.Mutex
	logf func(string, ...any)

	mu        sync.Mutex
	next      uint64
	waiters   map[uint64]chan Packet
	connected chan struct{}
	connInfo  [10]byte
	ifaceTH   []byte
	epTH      []byte
	intr      chan []byte
	status    []Packet // statuses that nobody waited for (interrupt receiving errors)
	aborted   chan struct{}
	abortWhy  string
	events    []string
	hostCaps  Caps
	helloSeen chan struct{}
	disc      chan struct{}

	// Caps is what the hello offers (QEMU 11 offers 0xff). It must be set before Start.
	Caps Caps
}

// NewFakeGuest returns a guest that writes to w. Feed it what the host sends with Write (or use Serve).
func NewFakeGuest(w io.Writer, logf func(string, ...any)) *FakeGuest {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &FakeGuest{w: w, logf: logf, next: 968032256, waiters: map[uint64]chan Packet{}, connected: make(chan struct{}), intr: make(chan []byte, 64),
		aborted: make(chan struct{}), helloSeen: make(chan struct{}), disc: make(chan struct{}), Caps: 0xff}
}

func (g *FakeGuest) event(format string, args ...any) {
	g.mu.Lock()
	g.events = append(g.events, fmt.Sprintf(format, args...))
	g.mu.Unlock()
	g.logf(format, args...)
}

// Events returns what the guest saw the host do, one line each.
func (g *FakeGuest) Events() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.events...)
}

// Aborted is closed when the guest's parser gave up on a packet; AbortReason says on what.
func (g *FakeGuest) Aborted() <-chan struct{} { return g.aborted }

// AbortReason is QEMU's message, "" while the guest has not aborted.
func (g *FakeGuest) AbortReason() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.abortWhy
}

func (g *FakeGuest) abort(format string, args ...any) error {
	g.mu.Lock()
	if g.abortWhy == "" {
		g.abortWhy = fmt.Sprintf(format, args...)
		close(g.aborted)
	}
	g.mu.Unlock()
	return errors.New("usbredirparser: " + g.AbortReason())
}

// Hello sends the guest's hello.
func (g *FakeGuest) Hello() error {
	return g.raw(AppendHello(nil, "qemu usb-redir guest 11.1.4", g.Caps))
}

func (g *FakeGuest) raw(b []byte) error {
	g.wmu.Lock()
	defer g.wmu.Unlock()
	_, err := g.w.Write(b)
	return err
}

// Raw sends bytes as they are, for a hostile guest.
func (g *FakeGuest) Raw(b []byte) error { return g.raw(b) }

// expected is the length QEMU's parser expects of a packet the usb-host sends, with the capabilities of the one shape. Written down
// on its own on purpose.
func expectedHostLen(typ uint32, body []byte) (int, bool) {
	switch typ {
	case 1: // device_connect, with connect_device_version
		return 10, true
	case 2:
		return 0, true
	case 4: // interface_info
		return 132, true
	case 5: // ep_info: 96 bytes, plus max_packet_size (64); no max_streams without bulk_streams
		return 160, true
	case 8:
		return 2, true
	case 11:
		return 3, true
	case 14, 17:
		return 2, true
	case 100: // control_packet: 10 bytes and the data of an IN answer
		if len(body) < 10 {
			return 0, false
		}
		if body[0]&0x80 != 0 {
			return 10 + int(binary.LittleEndian.Uint16(body[8:])), true
		}
		return 10, true
	case 101: // bulk_packet: 10 bytes with length_high
		if len(body) < 10 {
			return 0, false
		}
		if body[0]&0x80 != 0 {
			return 10 + int(binary.LittleEndian.Uint16(body[2:])) + int(binary.LittleEndian.Uint16(body[8:]))<<16, true
		}
		return 10, true
	case 103, 102: // interrupt_packet, iso_packet: 4 bytes and the data of an IN packet
		if len(body) < 4 {
			return 0, false
		}
		if body[0]&0x80 != 0 {
			return 4 + int(binary.LittleEndian.Uint16(body[2:])), true
		}
		return 4, true
	}
	return 0, false
}

// Serve reads the link until it ends and handles what the host sends. It sends the hello first. It returns nil when the link ends
// cleanly and an error when the guest's parser gave up.
func (g *FakeGuest) Serve(r io.Reader) error {
	if err := g.Hello(); err != nil {
		return err
	}
	var buf []byte
	tmp := make([]byte, 64<<10)
	hello := false
	for {
		n, err := r.Read(tmp)
		buf = append(buf, tmp[:n]...)
		for {
			hl := HeaderLen
			if !hello {
				hl = HelloHeaderLen
			}
			if len(buf) < hl {
				break
			}
			typ, length := le32(buf), int(le32(buf[4:]))
			if !hello && typ != 0 {
				return g.abort("error invalid packet type %d length: %d", typ, length)
			}
			if hello && length > 1<<24 {
				return g.abort("error invalid packet type %d length: %d", typ, length)
			}
			if len(buf) < hl+length {
				break
			}
			body := buf[hl : hl+length]
			var id uint64
			if hello {
				id = binary.LittleEndian.Uint64(buf[8:])
			} else {
				id = uint64(le32(buf[8:]))
			}
			if typ != 0 {
				if want, ok := expectedHostLen(typ, body); !ok || want != length {
					return g.abort("error invalid packet type %d length: %d", typ, length)
				}
			}
			if err := g.handle(Packet{Type: typ, ID: id, Body: append([]byte(nil), body...)}); err != nil {
				return err
			}
			if typ == 0 {
				hello = true
				g.mu.Lock()
				if len(body) >= 68 {
					g.hostCaps = Caps(le32(body[64:]))
				}
				g.mu.Unlock()
				close(g.helloSeen)
			}
			buf = buf[hl+length:]
		}
		if err != nil {
			if err == io.EOF || errors.Is(err, io.ErrClosedPipe) {
				return nil
			}
			return err
		}
	}
}

func (g *FakeGuest) handle(p Packet) error {
	switch p.Type {
	case TypeHello:
		g.event("host hello")
	case TypeInterfaceInfo:
		g.mu.Lock()
		g.ifaceTH = p.Body
		g.mu.Unlock()
		g.event("interface_info %d", le32(p.Body))
	case TypeEpInfo:
		g.mu.Lock()
		g.epTH = p.Body
		g.mu.Unlock()
		g.event("ep_info")
	case TypeDeviceConnect:
		g.mu.Lock()
		copy(g.connInfo[:], p.Body)
		select {
		case <-g.connected:
		default:
			close(g.connected)
		}
		g.mu.Unlock()
		g.event("device_connect %04x:%04x class %02x speed %d", le16(p.Body[4:]), le16(p.Body[6:]), p.Body[1], p.Body[0])
	case TypeDeviceDisconnect:
		g.event("device_disconnect")
		_ = g.raw(AppendPacket(nil, TypeDeviceDisconnectAck, 0, nil, nil)) // QEMU has the capability
		select {
		case <-g.disc:
		default:
			close(g.disc)
		}
	case TypeInterruptPacket:
		if p.Body[0]&0x80 != 0 && p.ID == 0 {
			select {
			case g.intr <- append([]byte(nil), p.Body[4:]...):
			default:
			}
			return nil
		}
		g.answer(p)
	case TypeInterruptReceivingStatus, TypeIsoStreamStatus:
		g.answer(p)
	default:
		g.answer(p)
	}
	return nil
}

func (g *FakeGuest) answer(p Packet) {
	g.mu.Lock()
	ch := g.waiters[p.ID]
	delete(g.waiters, p.ID)
	if ch == nil {
		g.status = append(g.status, p)
	}
	g.mu.Unlock()
	if ch != nil {
		ch <- p
	}
}

// Hosts's capabilities, once its hello came.
func (g *FakeGuest) HostCaps() Caps {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.hostCaps
}

// WaitHello waits for the host's hello.
func (g *FakeGuest) WaitHello(t time.Duration) bool {
	select {
	case <-g.helloSeen:
		return true
	case <-time.After(t):
		return false
	}
}

// WaitConnected waits for device_connect and returns its header.
func (g *FakeGuest) WaitConnected(t time.Duration) ([10]byte, bool) {
	select {
	case <-g.connected:
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.connInfo, true
	case <-time.After(t):
		return [10]byte{}, false
	}
}

// WaitDisconnected waits for device_disconnect (which it acknowledges).
func (g *FakeGuest) WaitDisconnected(t time.Duration) bool {
	select {
	case <-g.disc:
		return true
	case <-time.After(t):
		return false
	}
}

// Tables returns the last interface_info and ep_info headers the host sent.
func (g *FakeGuest) Tables() (iface, ep []byte) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.ifaceTH, g.epTH
}

// Interrupts delivers the data the host reads from interrupt endpoints it was asked to receive from.
func (g *FakeGuest) Interrupts() <-chan []byte { return g.intr }

// request sends a packet with a new id and waits for the answer.
func (g *FakeGuest) request(ctx context.Context, typ uint32, th, data []byte) (Packet, error) {
	g.mu.Lock()
	g.next++
	id := g.next
	ch := make(chan Packet, 1)
	g.waiters[id] = ch
	g.mu.Unlock()
	if err := g.raw(AppendPacket(nil, typ, id, th, data)); err != nil {
		return Packet{}, err
	}
	select {
	case p := <-ch:
		return p, nil
	case <-ctx.Done():
		return Packet{}, ctx.Err()
	case <-g.aborted:
		return Packet{}, errors.New("the machine stopped: " + g.AbortReason())
	}
}

// Control makes a control transfer of the guest's kind: an OUT request carries data, an IN request gets data back.
func (g *FakeGuest) Control(ctx context.Context, s Setup, data []byte) (Status, []byte, error) {
	th := make([]byte, 10)
	th[0], th[1], th[2] = s.RequestType&0x80, s.Request, s.RequestType
	binary.LittleEndian.PutUint16(th[4:], s.Value)
	binary.LittleEndian.PutUint16(th[6:], s.Index)
	binary.LittleEndian.PutUint16(th[8:], s.Length)
	var out []byte
	if s.RequestType&0x80 == 0 {
		out = data
	}
	p, err := g.request(ctx, TypeControlPacket, th, out)
	if err != nil {
		return 0, nil, err
	}
	return Status(p.Body[3]), p.Body[10:], nil
}

// BulkOut writes to a bulk OUT endpoint.
func (g *FakeGuest) BulkOut(ctx context.Context, ep uint8, data []byte) (Status, error) {
	th := make([]byte, 10)
	th[0] = ep
	binary.LittleEndian.PutUint16(th[2:], uint16(len(data)))
	binary.LittleEndian.PutUint16(th[8:], uint16(len(data)>>16))
	p, err := g.request(ctx, TypeBulkPacket, th, data)
	if err != nil {
		return 0, err
	}
	return Status(p.Body[1]), nil
}

// BulkIn reads from a bulk IN endpoint.
func (g *FakeGuest) BulkIn(ctx context.Context, ep uint8, n int) (Status, []byte, error) {
	th := make([]byte, 10)
	th[0] = ep
	binary.LittleEndian.PutUint16(th[2:], uint16(n))
	binary.LittleEndian.PutUint16(th[8:], uint16(n>>16))
	p, err := g.request(ctx, TypeBulkPacket, th, nil)
	if err != nil {
		return 0, nil, err
	}
	return Status(p.Body[1]), p.Body[10:], nil
}

// Cancel asks the host to cancel the request with that id (the last request's id is LastID).
func (g *FakeGuest) Cancel(id uint64) error {
	return g.raw(AppendPacket(nil, TypeCancelDataPacket, id, nil, nil))
}

// SetConfiguration asks the host to select a configuration and returns its status and the configuration it reports.
func (g *FakeGuest) SetConfiguration(ctx context.Context, v uint8) (Status, uint8, error) {
	p, err := g.request(ctx, TypeSetConfiguration, []byte{v}, nil)
	if err != nil {
		return 0, 0, err
	}
	return Status(p.Body[0]), p.Body[1], nil
}

// SetAlt asks for an alternate setting.
func (g *FakeGuest) SetAlt(ctx context.Context, iface, alt uint8) (Status, uint8, error) {
	p, err := g.request(ctx, TypeSetAltSetting, []byte{iface, alt}, nil)
	if err != nil {
		return 0, 0, err
	}
	return Status(p.Body[0]), p.Body[2], nil
}

// StartInterrupt asks the host to receive from an interrupt IN endpoint.
func (g *FakeGuest) StartInterrupt(ctx context.Context, ep uint8) (Status, error) {
	p, err := g.request(ctx, TypeStartInterruptReceiving, []byte{ep}, nil)
	if err != nil {
		return 0, err
	}
	return Status(p.Body[0]), nil
}

// StartIso asks for an isochronous stream (which the host refuses).
func (g *FakeGuest) StartIso(ctx context.Context, ep uint8) (Status, error) {
	p, err := g.request(ctx, TypeStartIsoStream, []byte{ep, 8, 4}, nil)
	if err != nil {
		return 0, err
	}
	return Status(p.Body[0]), nil
}

// Reset sends a reset, which has no answer.
func (g *FakeGuest) Reset() error { return g.raw(AppendPacket(nil, TypeReset, 0, nil, nil)) }

// lastID is the id of the last request that was sent.
func (g *FakeGuest) lastID() uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.next == 968032256 {
		return 0
	}
	return g.next
}
