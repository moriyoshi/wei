package usbredir

import (
	"encoding/binary"
	"errors"
	"sync"
	"time"
)

// Why a Guard refused. Each is a *ProtocolError whose Kind is one of these.
var (
	// ErrGrant: what the usb-host says about the device is not what the person granted.
	ErrGrant = errors.New("usbredir: differs from the grant")
	// ErrLimit: a rate or a count over its limit.
	ErrLimit = errors.New("usbredir: over a limit")
	// ErrMachine: the machine's side (QEMU) sent something that is not allowed. The usb-host is not at fault.
	ErrMachine = errors.New("usbredir: the machine's usb-redir sent a bad packet")
)

// Limits of one link; the zero value is the defaults.
type Limits struct {
	// PacketsPerSec and BytesPerSec are the budget of each direction, a token bucket that holds a second's worth. A link that spends
	// more than it is slowed down (Guard.Delay: the caller stops reading until the budget is back, so nothing is dropped or reordered)
	// and is not closed for it. QEMU's xHCI does about a thousand round trips a second (measured on a real Incus), which is two
	// thousand packets, so the packet budget has room (8000); the byte budget is above what that carried (14 MB/s; 34 MB/s with four
	// threads, which is why the cap throttles).
	PacketsPerSec, BytesPerSec int
	// AbuseSeconds is how far over its budget a link may be pushed by what it has already sent, in seconds of the budget (4): a peer that
	// ignores the slowing down (Delay) and sends that much more than the budget is closed, naming the limit. A peer that is read only as
	// fast as Delay says never gets there.
	AbuseSeconds int
	// InFlight is how many requests of the machine may wait for an answer.
	InFlight int
	// Now is the clock, for tests.
	Now func() time.Time
}

// Default limits.
const (
	DefaultPacketsPerSec = 8000
	DefaultBytesPerSec   = 32 << 20
	DefaultInFlight      = 256
	DefaultAbuseSeconds  = 4
)

func (l *Limits) defaults() {
	if l.PacketsPerSec <= 0 {
		l.PacketsPerSec = DefaultPacketsPerSec
	}
	if l.BytesPerSec <= 0 {
		l.BytesPerSec = DefaultBytesPerSec
	}
	if l.InFlight <= 0 {
		l.InFlight = DefaultInFlight
	}
	if l.AbuseSeconds <= 0 {
		l.AbuseSeconds = DefaultAbuseSeconds
	}
	if l.Now == nil {
		l.Now = time.Now
	}
}

// Counters are what a Guard saw go by. They hold no content.
type Counters struct {
	PacketsToGuest, PacketsToHost uint64
	BytesToGuest, BytesToHost     uint64
	// ThrottledToGuest and ThrottledToHost are how long each direction was held back for its budget (AddThrottled).
	ThrottledToGuest, ThrottledToHost time.Duration
}

type inflight struct {
	typ       uint32 // the request's type
	ep        uint8
	getDesc   uint8 // for a control request that reads a descriptor: its type, else 0
	cancelled bool
}

// bucket is the budget of one direction: tokens left, which are negative while the direction has spent more than it had.
type bucket struct {
	last           time.Time
	packets, bytes float64
}

// Guard is the daemon's look at a usbredir link between a person's browser (the usb-host) and a machine's QEMU (the usb-guest). It
// reads both directions with the Decoder, returns only whole packets that are allowed, and refuses everything else with a
// *ProtocolError, so that QEMU never sees a packet it would abort on (a wrong length stops the machine) and the machine never gets a
// device the person did not grant. It does not look at transfers' data except where the data says what the device is: the device
// descriptor and the configuration descriptor that the guest reads.
//
// Not safe for use from two goroutines at once on the same direction; the two directions may run in separate goroutines.
type Guard struct {
	grant Grant
	lim   Limits

	mu        sync.Mutex
	fromHost  *Decoder
	fromGuest *Decoder
	haveIf    bool
	haveEp    bool
	connected bool
	connects  int
	eps       [MaxEndpoints]uint8
	receiving [MaxEndpoints]bool
	pending   map[uint64]*inflight
	buckets   [3]bucket // indexed by Dir
	n         Counters
}

// NewGuard returns a Guard for one link, for the device the grant names.
func NewGuard(g Grant, l Limits) *Guard {
	l.defaults()
	gd := &Guard{grant: g, lim: l, fromHost: NewDecoder(ToGuest), fromGuest: NewDecoder(ToHost), pending: map[uint64]*inflight{}}
	for i := range gd.eps {
		gd.eps[i] = EpInvalid
	}
	return gd
}

// GuestHello says whether the machine's hello has been read. The usb-host's bytes are not read before it (the shape depends on it).
func (g *Guard) GuestHello() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	_, ok := g.fromGuest.HelloCaps()
	return ok
}

// Connected says whether a device_connect went through and no device_disconnect since.
func (g *Guard) Connected() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.connected
}

// Counters returns what went by.
func (g *Guard) Counters() Counters {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.n
}

func limitErr(format string, args ...any) *ProtocolError {
	e := protoErr(format, args...)
	e.Kind = ErrLimit
	return e
}

func grantErr(format string, args ...any) *ProtocolError {
	e := protoErr(format, args...)
	e.Kind = ErrGrant
	return e
}

func machineErr(e error) error {
	var pe *ProtocolError
	if errors.As(e, &pe) {
		return &ProtocolError{Reason: pe.Reason, Kind: ErrMachine}
	}
	return &ProtocolError{Reason: e.Error(), Kind: ErrMachine}
}

// refill brings the direction's budget up to now (never above a second's worth).
func (g *Guard) refill(d Dir) *bucket {
	b := &g.buckets[d]
	now := g.lim.Now()
	pk, by := float64(g.lim.PacketsPerSec), float64(g.lim.BytesPerSec)
	if b.last.IsZero() {
		b.packets, b.bytes = pk, by
	} else if dt := now.Sub(b.last).Seconds(); dt > 0 {
		b.packets = min(pk, b.packets+dt*pk)
		b.bytes = min(by, b.bytes+dt*by)
	}
	b.last = now
	return b
}

// count adds a packet to the direction's counters and spends its budget. A direction over its budget is not refused: Delay says how
// long to wait. Only one that is pushed more than AbuseSeconds of the budget below zero (it was not held back, or sends one
// message of that much) is, with the limit named.
func (g *Guard) count(d Dir, size int) error {
	b := g.refill(d)
	b.packets--
	b.bytes -= float64(size)
	if d == ToGuest {
		g.n.PacketsToGuest++
		g.n.BytesToGuest += uint64(size)
	} else {
		g.n.PacketsToHost++
		g.n.BytesToHost += uint64(size)
	}
	abuse := float64(g.lim.AbuseSeconds)
	if b.packets < -abuse*float64(g.lim.PacketsPerSec) {
		return limitErr("usb far over its packet rate (%d/s)", g.lim.PacketsPerSec)
	}
	if b.bytes < -abuse*float64(g.lim.BytesPerSec) {
		return limitErr("usb far over its byte rate (%d bytes/s)", g.lim.BytesPerSec)
	}
	return nil
}

// Delay is how long the caller should wait before it reads more of the direction, so that the direction stays within its budget: zero
// while there is budget left. The caller stops reading for that long (TCP's backpressure does the rest); nothing is dropped or
// reordered.
func (g *Guard) Delay(d Dir) time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	b := g.refill(d)
	var wait float64
	if b.packets < 0 {
		wait = -b.packets / float64(g.lim.PacketsPerSec)
	}
	if b.bytes < 0 {
		wait = max(wait, -b.bytes/float64(g.lim.BytesPerSec))
	}
	return time.Duration(wait * float64(time.Second))
}

// AddThrottled records that a direction was held back for t.
func (g *Guard) AddThrottled(d Dir, t time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if d == ToGuest {
		g.n.ThrottledToGuest += t
	} else {
		g.n.ThrottledToHost += t
	}
}

// FromGuest takes bytes that the machine's usb-redir sent and returns the packets that are whole and allowed.
func (g *Guard) FromGuest(b []byte) ([]Packet, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	pks, err := g.fromGuest.Write(b)
	if err != nil {
		return nil, machineErr(err)
	}
	for i, p := range pks {
		if err := g.count(ToHost, len(p.Raw)); err != nil {
			return pks[:i], err
		}
		if err := g.guestPacket(p); err != nil {
			return pks[:i], err
		}
	}
	return pks, nil
}

func (g *Guard) guestPacket(p Packet) error {
	switch p.Type {
	case TypeHello:
		caps, _ := g.fromGuest.HelloCaps()
		if err := CheckPeerHello(ToHost, caps); err != nil {
			return machineErr(err)
		}
		return nil
	case TypeControlPacket, TypeBulkPacket, TypeInterruptPacket:
		ep := p.Body[0]
		if p.Type == TypeInterruptPacket && ep&0x80 != 0 {
			return nil // an IN request is answered with inval by the host; nothing to wait for
		}
		return g.addPending(p)
	case TypeSetConfiguration, TypeGetConfiguration, TypeSetAltSetting, TypeGetAltSetting:
		return g.addPending(p)
	case TypeStartInterruptReceiving, TypeStopInterruptReceiving:
		ep := p.Body[0]
		if !epOK(ep) || ep&0x80 == 0 || ep&0x0f == 0 {
			return nil // the host answers inval
		}
		g.receiving[epIndex(ep)] = p.Type == TypeStartInterruptReceiving
	case TypeCancelDataPacket:
		if f, ok := g.pending[p.ID]; ok {
			f.cancelled = true
		}
	}
	return nil
}

func (g *Guard) addPending(p Packet) error {
	if len(g.pending) >= g.lim.InFlight {
		return limitErr("usb has too many requests waiting (more than %d)", g.lim.InFlight)
	}
	f := &inflight{typ: p.Type}
	switch p.Type {
	case TypeControlPacket:
		f.ep = p.Body[0]
		// GET_DESCRIPTOR of the device or a configuration: the answer is looked at.
		if p.Body[2] == 0x80 && p.Body[1] == reqGetDesc {
			f.getDesc = uint8(binary.LittleEndian.Uint16(p.Body[4:]) >> 8)
		}
	case TypeBulkPacket, TypeInterruptPacket:
		f.ep = p.Body[0]
	}
	g.pending[p.ID] = f
	return nil
}

// FromHost takes bytes that the usb-host sent and returns the packets that are whole and allowed to reach the machine.
func (g *Guard) FromHost(b []byte) ([]Packet, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, ok := g.fromGuest.HelloCaps(); !ok {
		return nil, protoErr("the usb host spoke before the machine's usb-redir did")
	}
	pks, err := g.fromHost.Write(b)
	if err != nil {
		return nil, err
	}
	for i, p := range pks {
		if err := g.count(ToGuest, len(p.Raw)); err != nil {
			return pks[:i], err
		}
		if err := g.hostPacket(p); err != nil {
			return pks[:i], err
		}
	}
	return pks, nil
}

func (g *Guard) hostPacket(p Packet) error {
	switch p.Type {
	case TypeHello:
		caps, _ := g.fromHost.HelloCaps()
		if err := CheckPeerHello(ToGuest, caps); err != nil {
			return err
		}
	case TypeInterfaceInfo:
		if err := g.checkInterfaceInfo(p.Body); err != nil {
			return err
		}
		g.haveIf = true
	case TypeEpInfo:
		if err := g.checkEpInfo(p.Body); err != nil {
			return err
		}
		g.haveEp = true
	case TypeDeviceConnect:
		if g.connects > 0 {
			return protoErr("a second device_connect: a device that was plugged in again needs a new grant")
		}
		if !g.haveIf || !g.haveEp {
			return protoErr("device_connect before interface_info and ep_info")
		}
		if err := g.checkConnect(p.Body); err != nil {
			return err
		}
		g.connects++
		g.connected = true
	case TypeDeviceDisconnect:
		if !g.connected {
			return protoErr("device_disconnect of a device that is not connected")
		}
		g.connected = false
	case TypeConfigurationStatus:
		if _, err := g.take(p.ID, TypeSetConfiguration, TypeGetConfiguration); err != nil {
			return err
		}
		if p.Body[0] == byte(StatusSuccess) && g.grant.Configuration != 0 && p.Body[1] != g.grant.Configuration {
			return grantErr("usb configuration differs from its grant")
		}
	case TypeAltSettingStatus:
		if _, err := g.take(p.ID, TypeSetAltSetting, TypeGetAltSetting); err != nil {
			return err
		}
		if p.Body[0] == byte(StatusSuccess) && !g.grant.Allows(p.Body[1]) {
			return grantErr("usb interface differs from its grant")
		}
	case TypeIsoStreamStatus:
		if !epOK(p.Body[1]) {
			return protoErr("usb endpoint %#x", p.Body[1])
		}
	case TypeInterruptReceivingStatus:
		if !epOK(p.Body[1]) {
			return protoErr("usb endpoint %#x", p.Body[1])
		}
	case TypeIsoPacket:
		return protoErr("usb isochronous transfers are not supported")
	case TypeControlPacket, TypeBulkPacket, TypeInterruptPacket:
		if g.connects == 0 {
			return protoErr("usb data before the device was connected")
		}
		return g.hostData(p)
	}
	return nil
}

// take finds the pending request an answer is for, and forgets it. It must be one of the given types.
func (g *Guard) take(id uint64, types ...uint32) (*inflight, error) {
	f, ok := g.pending[id]
	if !ok {
		return nil, protoErr("an answer to a request that was not made")
	}
	for _, t := range types {
		if f.typ == t {
			delete(g.pending, id)
			return f, nil
		}
	}
	return nil, protoErr("an answer of the wrong kind")
}

func (g *Guard) hostData(p Packet) error {
	switch p.Type {
	case TypeInterruptPacket:
		ep := p.Body[0]
		if ep&0x80 != 0 { // data of an interrupt endpoint the machine asked to receive from
			if !g.receiving[epIndex(ep)] || g.eps[epIndex(ep)] != EpInterrupt {
				return protoErr("usb interrupt data on an endpoint that is not being received")
			}
			return nil
		}
		f, err := g.take(p.ID, TypeInterruptPacket)
		if err != nil {
			return err
		}
		if f.ep != ep || g.eps[epIndex(ep)] != EpInterrupt {
			return protoErr("an answer for another endpoint")
		}
	case TypeBulkPacket:
		f, err := g.take(p.ID, TypeBulkPacket)
		if err != nil {
			return err
		}
		if f.ep != p.Body[0] || g.eps[epIndex(f.ep)] != EpBulk {
			return protoErr("an answer for another endpoint")
		}
	case TypeControlPacket:
		f, err := g.take(p.ID, TypeControlPacket)
		if err != nil {
			return err
		}
		if p.Body[3] == byte(StatusSuccess) && f.getDesc != 0 {
			return g.checkDescriptor(f.getDesc, p.Body[lenControlPacket:])
		}
	}
	return nil
}

// checkDescriptor looks at a descriptor that a device gave, which is where the grant can be seen to hold: the device's ids and class,
// and which interfaces its configuration shows.
func (g *Guard) checkDescriptor(kind uint8, data []byte) error {
	switch kind {
	case descDevice:
		if len(data) >= 5 && g.grant.Class != data[4] {
			return grantErr("usb device differs from its grant")
		}
		if len(data) >= 12 && (binary.LittleEndian.Uint16(data[8:]) != g.grant.VendorID || binary.LittleEndian.Uint16(data[10:]) != g.grant.ProductID) {
			return grantErr("usb device differs from its grant")
		}
	case descConfig, descOtherSpeed:
		if err := CheckConfig(data, g.grant.Allows); err != nil {
			return grantErr("usb configuration shows an interface that was not granted")
		}
	}
	return nil
}

func (g *Guard) checkConnect(th []byte) error {
	speed := th[0]
	if speed > SpeedSuper && speed != SpeedUnknown {
		return protoErr("usb speed %d", speed)
	}
	if th[1] != g.grant.Class || le16(th[4:]) != g.grant.VendorID || le16(th[6:]) != g.grant.ProductID {
		return grantErr("usb device differs from its grant")
	}
	return nil
}

func (g *Guard) checkInterfaceInfo(th []byte) error {
	n := le32(th)
	if n > MaxEndpoints {
		return protoErr("usb interface_info for %d interfaces", n)
	}
	for i := 0; i < int(n); i++ {
		gi, ok := g.grant.Interface(th[4+i])
		if !ok || th[36+i] != gi.Class || th[68+i] != gi.SubClass || th[100+i] != gi.Protocol {
			return grantErr("usb interface differs from its grant")
		}
	}
	return nil
}

func (g *Guard) checkEpInfo(th []byte) error {
	var eps [MaxEndpoints]uint8
	for i := range eps {
		t := th[i]
		eps[i] = EpInvalid
		if t == EpInvalid {
			continue
		}
		if t > EpInterrupt {
			return protoErr("usb endpoint type %d", t)
		}
		if i&0x0f == 0 { // the control endpoint
			if t != EpControl {
				return protoErr("usb endpoint 0 is not a control endpoint")
			}
		} else if t == EpControl {
			return protoErr("usb control endpoint %#x", epAddr(i))
		} else if !g.grant.Allows(th[64+i]) {
			return grantErr("usb endpoint of an interface that was not granted")
		}
		eps[i] = t
	}
	g.eps = eps
	return nil
}
