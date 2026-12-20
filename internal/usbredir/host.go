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

// Host is the usb-host side of a link: it presents a Device to a machine's usb-redir (the usb-guest) as the grant allows. It sends the
// hello, the interface and endpoint tables and device_connect, answers the guest's requests by calling the Device, and gives the
// device back with device_disconnect.
//
// Everything the guest asks for is untrusted (it chooses every request, length and endpoint) and goes to a physical device, so the
// Host looks at each request before it reaches the Device: an endpoint must belong to an interface of the grant in its active
// alternate setting, a control request's recipient must be the device or an interface or endpoint of the grant, configurations and
// alternate settings are changed only through their own packets, and a configuration descriptor is read whole and rewritten so that
// the interfaces left out of the grant are not in it (RewriteConfig). What it refuses it answers with inval or stall; it does not
// pass it on.
type Host struct {
	dev     Device
	grant   Grant
	version string
	logf    func(format string, args ...any)

	wmu sync.Mutex
	w   io.Writer

	mu      sync.Mutex
	pending map[uint64]context.CancelFunc
	queues  map[uint8]chan func()
	recv    map[uint8]context.CancelFunc // interrupt endpoints being received from
	info    DeviceInfo
	infoTH  [2][]byte // the last interface_info and ep_info that were sent

	disc     sync.Once
	discReq  chan struct{}
	runCtx   context.Context
	wg       sync.WaitGroup
	ackTimer time.Duration
}

// HostOptions tune a Host; the zero value is fine.
type HostOptions struct {
	// Version is the text of the hello (at most 63 bytes).
	Version string
	// Logf receives short notes; they never hold transfer data.
	Logf func(format string, args ...any)
	// AckWait is how long Disconnect waits for the machine's device_disconnect_ack (default 2 s).
	AckWait time.Duration
}

// ErrFilterRejected is what Run returns when the machine's USB filter turned the device down.
var ErrFilterRejected = errors.New("usbredir: the machine's USB filter rejected the device")

// NewHost returns a Host for dev, which the grant describes.
func NewHost(dev Device, g Grant, o HostOptions) *Host {
	if o.Version == "" {
		o.Version = "wei usb-host 1"
	}
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	if o.AckWait <= 0 {
		o.AckWait = 2 * time.Second
	}
	return &Host{dev: dev, grant: g, version: o.Version, logf: o.Logf, pending: map[uint64]context.CancelFunc{}, queues: map[uint8]chan func(){},
		recv: map[uint8]context.CancelFunc{}, discReq: make(chan struct{}), ackTimer: o.AckWait}
}

// Disconnect asks Run to give the device back: device_disconnect, the machine's acknowledgement, and Run returns. Safe from any
// goroutine, and more than once.
func (h *Host) Disconnect() { h.disc.Do(func() { close(h.discReq) }) }

func (h *Host) send(typ uint32, id uint64, th, data []byte) error {
	b := AppendPacket(make([]byte, 0, HeaderLen+len(th)+len(data)), typ, id, th, data)
	h.wmu.Lock()
	defer h.wmu.Unlock()
	_, err := h.w.Write(b)
	return err
}

// Run speaks to the machine over rw until the link ends, Disconnect is called, the device goes away, or ctx ends. It closes rw. A
// disconnect that the machine acknowledged returns nil.
func (h *Host) Run(ctx context.Context, rw io.ReadWriteCloser) (err error) {
	ctx, cancel := context.WithCancel(ctx)
	h.runCtx = ctx
	h.w = rw
	defer func() {
		cancel()
		_ = rw.Close()
		h.mu.Lock()
		for _, q := range h.queues {
			close(q)
		}
		h.queues = map[uint8]chan func(){}
		h.mu.Unlock()
		h.wg.Wait()
	}()
	// The reader: bytes to packets. It ends with an error (io.EOF at the end of the link).
	pkts := make(chan Packet, 64)
	rerr := make(chan error, 1)
	go func() {
		dec := NewDecoder(ToHost)
		buf := make([]byte, 64<<10)
		for {
			n, err := rw.Read(buf)
			if n > 0 {
				ps, derr := dec.Write(buf[:n])
				for _, p := range ps {
					select {
					case pkts <- p:
					case <-ctx.Done():
						return
					}
				}
				if derr != nil {
					rerr <- derr
					return
				}
			}
			if err != nil {
				rerr <- err
				return
			}
		}
	}()

	if _, err := rw.Write(AppendHello(nil, h.version, OurCaps)); err != nil {
		return err
	}
	// The machine's hello comes first, whatever the order on the wire.
	var hello Packet
	select {
	case hello = <-pkts:
	case err := <-rerr:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
	caps, _ := helloCaps(hello.Body)
	if err := CheckPeerHello(ToHost, caps); err != nil {
		return err
	}
	if err := h.connect(); err != nil {
		return err
	}

	var ackDeadline <-chan time.Time
	disconnecting := false
	startDisconnect := func() {
		if disconnecting {
			return
		}
		disconnecting = true
		h.cancelAll()
		_ = h.send(TypeDeviceDisconnect, 0, nil, nil)
		ackDeadline = time.After(h.ackTimer)
	}
	gone := h.dev.Gone()
	discReq := h.discReq
	for {
		select {
		case p := <-pkts:
			if p.Type == TypeDeviceDisconnectAck {
				if disconnecting {
					return nil
				}
				continue
			}
			if disconnecting {
				continue // nothing is asked of a device that is on its way out
			}
			if err := h.dispatch(p); err != nil {
				return err
			}
		case err := <-rerr:
			if disconnecting {
				return nil
			}
			return err
		case <-discReq:
			discReq = nil
			startDisconnect()
		case <-gone:
			gone = nil
			startDisconnect()
		case <-ackDeadline:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// connect sends the tables and device_connect.
func (h *Host) connect() error {
	info := h.dev.Info()
	h.mu.Lock()
	h.info = info
	h.mu.Unlock()
	if err := h.sendTables(info, true); err != nil {
		return err
	}
	th := make([]byte, lenDeviceConnect)
	th[0], th[1], th[2], th[3] = info.Speed, info.Class, info.SubClass, info.Protocol
	binary.LittleEndian.PutUint16(th[4:], info.VendorID)
	binary.LittleEndian.PutUint16(th[6:], info.ProductID)
	binary.LittleEndian.PutUint16(th[8:], info.BCD)
	return h.send(TypeDeviceConnect, 0, th, nil)
}

// tables builds interface_info and ep_info from the device's active configuration: only the interfaces of the grant.
func (h *Host) tables(info DeviceInfo) (ifTH, epTH []byte) {
	ifTH = make([]byte, lenInterfaceInfo)
	epTH = make([]byte, lenEpInfo)
	for i := 0; i < MaxEndpoints; i++ {
		epTH[i] = EpInvalid
	}
	mp0 := info.MaxPacket0
	if mp0 == 0 {
		mp0 = 64
	}
	for _, i := range []int{0, 16} {
		epTH[i] = EpControl
		binary.LittleEndian.PutUint16(epTH[96+2*i:], mp0)
	}
	n := 0
	for k := range info.Interfaces {
		ifc := &info.Interfaces[k]
		if !h.grant.Allows(ifc.Number) || n >= MaxEndpoints {
			continue
		}
		alt := ifc.active()
		if alt == nil {
			continue
		}
		ifTH[4+n], ifTH[36+n], ifTH[68+n], ifTH[100+n] = ifc.Number, alt.Class, alt.SubClass, alt.Protocol
		n++
		for _, e := range alt.Endpoints {
			if !epOK(e.Address) || e.Address&0x0f == 0 || e.Type > EpInterrupt {
				continue
			}
			x := epIndex(e.Address)
			epTH[x], epTH[32+x], epTH[64+x] = e.Type, e.Interval, ifc.Number
			binary.LittleEndian.PutUint16(epTH[96+2*x:], e.MaxPacket)
		}
	}
	binary.LittleEndian.PutUint32(ifTH, uint32(n))
	return ifTH, epTH
}

// sendTables sends interface_info and ep_info when they differ from what the machine was told last (or always, for the first time).
func (h *Host) sendTables(info DeviceInfo, force bool) error {
	ifTH, epTH := h.tables(info)
	h.mu.Lock()
	same := string(h.infoTH[0]) == string(ifTH) && string(h.infoTH[1]) == string(epTH)
	h.infoTH = [2][]byte{ifTH, epTH}
	h.mu.Unlock()
	if same && !force {
		return nil
	}
	if err := h.send(TypeInterfaceInfo, 0, ifTH, nil); err != nil {
		return err
	}
	return h.send(TypeEpInfo, 0, epTH, nil)
}

func (h *Host) cancelAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, c := range h.pending {
		c()
	}
	for _, c := range h.recv {
		c()
	}
}

// enqueue runs fn after the earlier ones of the same endpoint: transfers of an endpoint keep their order. Control requests, and what
// changes the configuration, share the queue of endpoint 0.
func (h *Host) enqueue(key uint8, fn func()) {
	h.mu.Lock()
	q := h.queues[key]
	if q == nil {
		q = make(chan func(), 1024)
		h.queues[key] = q
		h.wg.Add(1)
		go func() {
			defer h.wg.Done()
			for f := range q {
				f()
			}
		}()
	}
	h.mu.Unlock()
	select {
	case q <- fn:
	case <-h.runCtx.Done():
	}
}

// begin registers a request that can be cancelled and returns its context.
func (h *Host) begin(id uint64) (context.Context, func()) {
	ctx, cancel := context.WithCancel(h.runCtx)
	h.mu.Lock()
	h.pending[id] = cancel
	h.mu.Unlock()
	return ctx, func() {
		h.mu.Lock()
		delete(h.pending, id)
		h.mu.Unlock()
		cancel()
	}
}

func (h *Host) dispatch(p Packet) error {
	b := p.Body
	switch p.Type {
	case TypeHello:
		return protoErr("a second hello")
	case TypeFilterReject:
		return ErrFilterRejected
	case TypeFilterFilter:
		// The machine's own filter: it is the machine's side of the policy and needs nothing here.
	case TypeCancelDataPacket:
		h.mu.Lock()
		c := h.pending[p.ID]
		h.mu.Unlock()
		if c != nil {
			c()
		}
	case TypeReset:
		h.enqueue(0, func() { h.reset() })
	case TypeSetConfiguration:
		h.enqueue(0, func() { h.setConfiguration(p.ID, b[0]) })
	case TypeGetConfiguration:
		h.enqueue(0, func() { h.configurationStatus(p.ID, StatusSuccess) })
	case TypeSetAltSetting:
		h.enqueue(0, func() { h.setAlt(p.ID, b[0], b[1]) })
	case TypeGetAltSetting:
		h.enqueue(0, func() { h.altStatus(p.ID, b[0]) })
	case TypeStartIsoStream, TypeStopIsoStream:
		_ = h.send(TypeIsoStreamStatus, p.ID, []byte{byte(StatusInval), b[0]}, nil) // never offered: WebUSB can't stream
	case TypeStartInterruptReceiving:
		h.startReceiving(p.ID, b[0])
	case TypeStopInterruptReceiving:
		h.stopReceiving(p.ID, b[0])
	case TypeControlPacket:
		h.enqueue(0, func() { h.control(p) })
	case TypeBulkPacket, TypeInterruptPacket:
		ep := b[0]
		h.enqueue(ep, func() { h.transfer(p) })
	case TypeIsoPacket:
		// Data for an isochronous stream that was never started.
	default:
		return protoErr("packet type %d", p.Type)
	}
	return nil
}

func (h *Host) snapshot() DeviceInfo {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.info
}

func (h *Host) refresh() DeviceInfo {
	info := h.dev.Info()
	h.mu.Lock()
	h.info = info
	h.mu.Unlock()
	return info
}

// endpoint finds an endpoint of the active alternate setting of an interface of the grant.
func (h *Host) endpoint(ep uint8) (Endpoint, bool) {
	info := h.snapshot()
	for k := range info.Interfaces {
		ifc := &info.Interfaces[k]
		if !h.grant.Allows(ifc.Number) {
			continue
		}
		if alt := ifc.active(); alt != nil {
			for _, e := range alt.Endpoints {
				if e.Address == ep {
					return e, true
				}
			}
		}
	}
	return Endpoint{}, false
}

func (h *Host) endpointOK(index uint16) (Endpoint, bool) {
	if index > 0xff {
		return Endpoint{}, false
	}
	return h.endpoint(uint8(index))
}

func (h *Host) active(iface uint8) (uint8, bool) {
	info := h.snapshot()
	for k := range info.Interfaces {
		if info.Interfaces[k].Number == iface {
			return info.Interfaces[k].Active, true
		}
	}
	return 0, false
}

func (h *Host) reset() {
	st := h.dev.Reset(h.runCtx)
	h.logf("reset: %s", st)
	if st == StatusSuccess {
		_ = h.sendTables(h.refresh(), false)
	}
}

func (h *Host) configurationStatus(id uint64, st Status) {
	_ = h.send(TypeConfigurationStatus, id, []byte{byte(st), h.snapshot().Configuration}, nil)
}

func (h *Host) setConfiguration(id uint64, value uint8) {
	ctx, done := h.begin(id)
	defer done()
	// Only the configuration the person was shown; another one has interfaces the grant knows nothing about.
	if value != h.grant.Configuration && h.grant.Configuration != 0 {
		h.configurationStatus(id, StatusInval)
		return
	}
	st := h.dev.SetConfiguration(ctx, value)
	if st == StatusSuccess {
		_ = h.sendTables(h.refresh(), true)
	}
	h.configurationStatus(id, st)
}

func (h *Host) altStatus(id uint64, iface uint8) {
	alt, ok := h.active(iface)
	if !ok || !h.grant.Allows(iface) {
		_ = h.send(TypeAltSettingStatus, id, []byte{byte(StatusInval), iface, 0}, nil)
		return
	}
	_ = h.send(TypeAltSettingStatus, id, []byte{byte(StatusSuccess), iface, alt}, nil)
}

func (h *Host) setAlt(id uint64, iface, alt uint8) {
	ctx, done := h.begin(id)
	defer done()
	if !h.grant.Allows(iface) {
		_ = h.send(TypeAltSettingStatus, id, []byte{byte(StatusInval), iface, alt}, nil)
		return
	}
	st := h.dev.SetAlt(ctx, iface, alt)
	if st == StatusSuccess {
		_ = h.sendTables(h.refresh(), true)
	}
	cur, _ := h.active(iface)
	_ = h.send(TypeAltSettingStatus, id, []byte{byte(st), iface, cur}, nil)
}

// ctlResponse is the type-specific header of the answer to a control request: the request's own, with the status and the length that
// was transferred.
func ctlResponse(th []byte, st Status, n int) []byte {
	out := make([]byte, lenControlPacket)
	copy(out, th[:lenControlPacket])
	out[3] = byte(st)
	binary.LittleEndian.PutUint16(out[8:], uint16(n))
	return out
}

// control answers a control request of the machine.
func (h *Host) control(p Packet) {
	ctx, done := h.begin(p.ID)
	defer done()
	th, data := p.Body[:lenControlPacket], p.Body[lenControlPacket:]
	reply := func(st Status, in []byte) {
		if st != StatusSuccess {
			in = nil
		}
		if err := ctx.Err(); err != nil && st != StatusSuccess {
			st = StatusCancelled
		}
		n := len(in)
		if th[0]&0x80 == 0 && st == StatusSuccess {
			n = int(le16(th[8:])) // an OUT transfer says how much it wrote
		}
		_ = h.send(TypeControlPacket, p.ID, ctlResponse(th, st, n), in)
	}
	s := Setup{RequestType: th[2], Request: th[1], Value: le16(th[4:]), Index: le16(th[6:]), Length: le16(th[8:])}
	in := s.RequestType&0x80 != 0
	if (th[0]&0x80 != 0) != in {
		reply(StatusInval, nil)
		return
	}
	if st := h.allowControl(s); st != StatusSuccess {
		reply(st, nil)
		return
	}
	// What the host knows without asking, and what it must do itself.
	typ, rec := (s.RequestType>>5)&3, s.RequestType&0x1f
	if typ == 0 && in {
		switch s.Request {
		case reqGetConfig:
			reply(StatusSuccess, []byte{h.snapshot().Configuration}[:min(1, int(s.Length))])
			return
		case reqGetInterface:
			a, _ := h.active(uint8(s.Index))
			reply(StatusSuccess, []byte{a}[:min(1, int(s.Length))])
			return
		case reqGetDesc:
			if t := uint8(s.Value >> 8); t == descConfig || t == descOtherSpeed {
				cfg, st := h.configDescriptor(ctx, s)
				reply(st, cfg)
				return
			}
		}
	}
	if typ == 0 && rec == 2 && !in && s.Request == reqClearFeature && s.Value == featureHalt {
		reply(h.dev.ClearHalt(ctx, uint8(s.Index)), nil)
		return
	}
	out, st := h.dev.Control(ctx, s, data)
	if len(out) > int(s.Length) {
		out, st = nil, StatusBabble
	}
	reply(st, out)
}

// allowControl is what the machine may ask of the device over endpoint 0.
func (h *Host) allowControl(s Setup) Status {
	typ, rec := (s.RequestType>>5)&3, s.RequestType&0x1f
	if typ == 3 {
		return StatusInval
	}
	if typ == 0 {
		switch s.Request {
		case reqSetAddress, reqSetConfig, reqSetInterface, reqSetDesc, reqSynchFrame:
			// Each has its own packet or is the host controller's; none goes to the device from here.
			return StatusInval
		}
	}
	switch rec {
	case 0: // the device
	case 1: // an interface
		if s.Index > 0xff || !h.grant.Allows(uint8(s.Index)) {
			return StatusStall
		}
	case 2: // an endpoint
		if _, ok := h.endpointOK(s.Index); !ok {
			return StatusStall
		}
	default:
		return StatusInval
	}
	return StatusSuccess
}

// configDescriptor reads a configuration descriptor whole, hides what the grant leaves out, and cuts it to the length that was
// asked for.
func (h *Host) configDescriptor(ctx context.Context, s Setup) ([]byte, Status) {
	hd := Setup{RequestType: 0x80, Request: reqGetDesc, Value: s.Value, Index: s.Index, Length: 9}
	first, st := h.dev.Control(ctx, hd, nil)
	if st != StatusSuccess {
		return nil, st
	}
	if len(first) < 9 {
		return nil, StatusIOError
	}
	total := binary.LittleEndian.Uint16(first[2:])
	if total < 9 {
		return nil, StatusIOError
	}
	hd.Length = total
	full, st := h.dev.Control(ctx, hd, nil)
	if st != StatusSuccess {
		return nil, st
	}
	if len(full) > int(total) {
		full = full[:total]
	}
	out, err := RewriteConfig(full, h.grant.Allows)
	if err != nil {
		h.logf("configuration descriptor: %v", err)
		return nil, StatusIOError
	}
	if len(out) > int(s.Length) {
		out = out[:s.Length]
	}
	return out, StatusSuccess
}

// transfer answers a bulk or interrupt packet of the machine.
func (h *Host) transfer(p Packet) {
	ctx, done := h.begin(p.ID)
	defer done()
	th, data := p.Body[:h.thLen(p.Type)], p.Body[h.thLen(p.Type):]
	ep := th[0]
	var length int
	if p.Type == TypeBulkPacket {
		length = int(le16(th[2:])) | int(le16(th[8:]))<<16
	} else {
		length = int(le16(th[2:]))
	}
	reply := func(st Status, in []byte) {
		if st != StatusSuccess {
			in = nil
		}
		if err := ctx.Err(); err != nil && st != StatusSuccess {
			st = StatusCancelled
		}
		n := len(in)
		if ep&0x80 == 0 && st == StatusSuccess {
			n = length // an OUT transfer says how much it wrote
		}
		out := append([]byte(nil), th...)
		out[1] = byte(st)
		binary.LittleEndian.PutUint16(out[2:], uint16(n))
		if p.Type == TypeBulkPacket {
			binary.LittleEndian.PutUint16(out[8:], uint16(n>>16))
		}
		_ = h.send(p.Type, p.ID, out, in)
	}
	e, ok := h.endpoint(ep)
	want := EpBulk
	if p.Type == TypeInterruptPacket {
		want = EpInterrupt
	}
	if !ok || e.Type != want || (p.Type == TypeInterruptPacket && ep&0x80 != 0) {
		reply(StatusInval, nil)
		return
	}
	if ep&0x80 != 0 {
		in, st := h.dev.Transfer(ctx, ep, nil, length)
		if len(in) > length {
			in, st = nil, StatusBabble
		}
		reply(st, in)
		return
	}
	reply(h.transferOut(ctx, ep, data), nil)
}

func (h *Host) transferOut(ctx context.Context, ep uint8, data []byte) Status {
	_, st := h.dev.Transfer(ctx, ep, data, 0)
	return st
}

func (h *Host) thLen(typ uint32) int {
	if typ == TypeBulkPacket {
		return lenBulkPacket
	}
	return lenSmallPacket
}

// startReceiving begins to read an interrupt IN endpoint for the machine: every packet the device sends goes to it, until it stops.
func (h *Host) startReceiving(id uint64, ep uint8) {
	status := func(st Status, id uint64) {
		_ = h.send(TypeInterruptReceivingStatus, id, []byte{byte(st), ep}, nil)
	}
	e, ok := h.endpoint(ep)
	if !ok || e.Type != EpInterrupt || ep&0x80 == 0 {
		status(StatusInval, id)
		return
	}
	h.mu.Lock()
	if _, on := h.recv[ep]; on {
		h.mu.Unlock()
		status(StatusSuccess, id)
		return
	}
	ctx, cancel := context.WithCancel(h.runCtx)
	h.recv[ep] = cancel
	h.mu.Unlock()
	status(StatusSuccess, id)
	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		for ctx.Err() == nil {
			in, st := h.dev.Transfer(ctx, ep, nil, int(max(e.MaxPacket, 1)))
			if ctx.Err() != nil {
				return
			}
			if st != StatusSuccess {
				status(st, 0)
				return
			}
			th := []byte{ep, byte(StatusSuccess), 0, 0}
			binary.LittleEndian.PutUint16(th[2:], uint16(len(in)))
			if h.send(TypeInterruptPacket, 0, th, in) != nil {
				return
			}
		}
	}()
}

func (h *Host) stopReceiving(id uint64, ep uint8) {
	h.mu.Lock()
	c := h.recv[ep]
	delete(h.recv, ep)
	h.mu.Unlock()
	if c != nil {
		c()
	}
	_ = h.send(TypeInterruptReceivingStatus, id, []byte{byte(StatusSuccess), ep}, nil)
}

// String says what the host is for in a log line (the ids only).
func (h *Host) String() string {
	return fmt.Sprintf("usb host %04x:%04x", h.grant.VendorID, h.grant.ProductID)
}
