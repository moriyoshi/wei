package usbredir

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"unicode/utf16"
)

// FakeDevice is a Device made of descriptor tables, for tests and for the harness: a vendor-class device whose bulk OUT endpoint is
// echoed on its bulk IN endpoint, an interrupt IN endpoint that a test feeds, a vendor request that stalls, and the standard requests
// of enumeration. It is test support, not part of the product.
type FakeDevice struct {
	mu      sync.Mutex
	info    DeviceInfo
	devDesc []byte
	cfgDesc []byte
	strs    map[uint8][]byte
	alts    map[uint8]uint8
	echo    chan []byte
	intr    chan []byte
	halted  map[uint8]bool
	gone    chan struct{}
	closed  bool
	goneOne sync.Once
	calls   []string

	// StallBulkIn makes bulk IN transfers stall until the host clears the halt; BabbleIn makes them return more than was asked.
	StallBulkIn, BabbleIn bool
}

// DeviceDescriptor builds an 18-byte device descriptor.
func DeviceDescriptor(class, sub, proto uint8, vendor, product, bcd uint16, manufacturer, productStr, serial uint8, numConfigs uint8) []byte {
	d := []byte{18, descDevice, 0x00, 0x02, class, sub, proto, 64, 0, 0, 0, 0, 0, 0, manufacturer, productStr, serial, numConfigs}
	binary.LittleEndian.PutUint16(d[8:], vendor)
	binary.LittleEndian.PutUint16(d[10:], product)
	binary.LittleEndian.PutUint16(d[12:], bcd)
	return d
}

// ConfigDescriptor builds a configuration descriptor from its parts (interface blocks and the like), computing the length and the
// number of interfaces.
func ConfigDescriptor(value uint8, parts ...[]byte) []byte {
	cfg := []byte{9, descConfig, 0, 0, 0, value, 0, 0x80, 50}
	n := map[uint8]bool{}
	for _, p := range parts {
		cfg = append(cfg, p...)
		for rest := p; len(rest) >= 2 && int(rest[0]) <= len(rest) && rest[0] >= 2; rest = rest[rest[0]:] {
			if rest[1] == descInterface && len(rest) >= 9 {
				n[rest[2]] = true
			}
		}
	}
	cfg[4] = uint8(len(n))
	binary.LittleEndian.PutUint16(cfg[2:], uint16(len(cfg)))
	return cfg
}

// InterfaceDescriptor builds an interface descriptor with its endpoint descriptors (each given as address, attributes, max packet
// size and interval) and, after the interface descriptor, any class-specific bytes in extra.
func InterfaceDescriptor(num, alt, class, sub, proto uint8, extra []byte, eps ...[4]uint16) []byte {
	d := []byte{9, descInterface, num, alt, uint8(len(eps)), class, sub, proto, 0}
	d = append(d, extra...)
	for _, e := range eps {
		ep := []byte{7, descEndpoint, uint8(e[0]), uint8(e[1]), 0, 0, uint8(e[3])}
		binary.LittleEndian.PutUint16(ep[4:], e[2])
		d = append(d, ep...)
	}
	return d
}

// InterfaceAssociation builds an interface association descriptor.
func InterfaceAssociation(first, count, class, sub, proto uint8) []byte {
	return []byte{8, descIAD, first, count, class, sub, proto, 0}
}

// VendorEchoDescriptors is the descriptors of a vendor-class device (class 0xff, ids 1209:7e10) with one interface: bulk OUT 0x01 and
// bulk IN 0x81 (512 bytes, high speed) and an interrupt IN 0x82.
func VendorEchoDescriptors() (dev, cfg []byte) {
	dev = DeviceDescriptor(0xff, 0, 0, 0x1209, 0x7e10, 0x0100, 1, 2, 3, 1)
	cfg = ConfigDescriptor(1, InterfaceDescriptor(0, 0, 0xff, 0, 0, nil, [4]uint16{0x01, 2, 512, 0}, [4]uint16{0x81, 2, 512, 0}, [4]uint16{0x82, 3, 8, 4}))
	return dev, cfg
}

// CompositeDescriptors is a device of class 0 with a hid interface (0, interrupt IN 0x83), a vendor interface (1: the one of
// VendorEchoDescriptors, with an interface association with interface 2 left out), and a mass-storage interface (2, bulk 0x02 and
// 0x82... on other numbers: 0x04 and 0x84), as a probe with a virtual disk would be. A grant for it hides 0 and 2.
func CompositeDescriptors() (dev, cfg []byte) {
	dev = DeviceDescriptor(0, 0, 0, 0x1209, 0x7e11, 0x0200, 1, 2, 3, 1)
	cfg = ConfigDescriptor(1,
		InterfaceDescriptor(0, 0, 3, 1, 1, []byte{9, 0x21, 0x11, 0x01, 0, 1, 0x22, 52, 0}, [4]uint16{0x83, 3, 8, 10}),
		InterfaceDescriptor(1, 0, 0xff, 0, 0, nil, [4]uint16{0x01, 2, 512, 0}, [4]uint16{0x81, 2, 512, 0}, [4]uint16{0x82, 3, 8, 4}),
		InterfaceAssociation(2, 1, 8, 6, 80),
		InterfaceDescriptor(2, 0, 8, 6, 80, nil, [4]uint16{0x04, 2, 512, 0}, [4]uint16{0x84, 2, 512, 0}))
	return dev, cfg
}

// NewFakeDevice returns a device with these descriptors, at high speed, configured with its first configuration.
func NewFakeDevice(devDesc, cfgDesc []byte) (*FakeDevice, error) {
	value, ifs, err := ParseConfig(cfgDesc)
	if err != nil {
		return nil, err
	}
	d := &FakeDevice{devDesc: devDesc, cfgDesc: cfgDesc, alts: map[uint8]uint8{}, echo: make(chan []byte, 64), intr: make(chan []byte, 64),
		halted: map[uint8]bool{}, gone: make(chan struct{}), strs: map[uint8][]byte{}}
	d.info = DeviceInfo{Speed: SpeedHigh, Class: devDesc[4], SubClass: devDesc[5], Protocol: devDesc[6], VendorID: binary.LittleEndian.Uint16(devDesc[8:]),
		ProductID: binary.LittleEndian.Uint16(devDesc[10:]), BCD: binary.LittleEndian.Uint16(devDesc[12:]), MaxPacket0: 64, Configuration: value,
		Interfaces: ifs, ConfigurationValues: []uint8{value}}
	for k, s := range map[uint8]string{1: "wei fake", 2: "WebUSB Echo", 3: "WUSB0000"} {
		u := utf16.Encode([]rune(s))
		b := []byte{uint8(2 + 2*len(u)), descString}
		for _, c := range u {
			b = binary.LittleEndian.AppendUint16(b, c)
		}
		d.strs[k] = b
	}
	d.strs[0] = []byte{4, descString, 0x09, 0x04}
	return d, nil
}

func (d *FakeDevice) note(format string, args ...any) {
	d.calls = append(d.calls, fmt.Sprintf(format, args...))
}

// Calls returns what was asked of the device, one line each, in order.
func (d *FakeDevice) Calls() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.calls...)
}

// PushInterrupt makes data available on the interrupt IN endpoint 0x82.
func (d *FakeDevice) PushInterrupt(b []byte) { d.intr <- append([]byte(nil), b...) }

// Unplug makes the device go away.
func (d *FakeDevice) Unplug() { d.goneOne.Do(func() { close(d.gone) }) }

// Closed says whether the host gave the device back.
func (d *FakeDevice) Closed() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.closed
}

// Info implements Device.
func (d *FakeDevice) Info() DeviceInfo {
	d.mu.Lock()
	defer d.mu.Unlock()
	info := d.info
	info.Interfaces = append([]Interface(nil), d.info.Interfaces...)
	for i := range info.Interfaces {
		if a, ok := d.alts[info.Interfaces[i].Number]; ok {
			info.Interfaces[i].Active = a
		}
	}
	return info
}

// Control implements Device.
func (d *FakeDevice) Control(ctx context.Context, s Setup, out []byte) ([]byte, Status) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.note("control %02x %02x %04x %04x %d", s.RequestType, s.Request, s.Value, s.Index, s.Length)
	cut := func(b []byte) ([]byte, Status) { return b[:min(len(b), int(s.Length))], StatusSuccess }
	switch {
	case s.RequestType == 0x80 && s.Request == reqGetDesc:
		switch s.Value >> 8 {
		case descDevice:
			return cut(d.devDesc)
		case descConfig:
			return cut(d.cfgDesc)
		case descString:
			if b, ok := d.strs[uint8(s.Value)]; ok {
				return cut(b)
			}
		}
		return nil, StatusStall
	case s.RequestType == 0x80 && s.Request == reqGetStatus:
		return cut([]byte{0, 0})
	case s.RequestType == 0x40 && s.Request == 0x01: // a vendor request that takes data
		return nil, StatusSuccess
	case s.RequestType == 0xc0 && s.Request == 0x02: // a vendor request that gives four bytes
		return cut([]byte{1, 2, 3, 4})
	}
	return nil, StatusStall // everything else, as a device that doesn't know the request
}

// Transfer implements Device.
func (d *FakeDevice) Transfer(ctx context.Context, ep uint8, out []byte, inLen int) ([]byte, Status) {
	d.mu.Lock()
	d.note("transfer %02x out=%d in=%d", ep, len(out), inLen)
	halted, stall, babble := d.halted[ep], d.StallBulkIn && ep == 0x81, d.BabbleIn
	d.mu.Unlock()
	if halted || stall {
		return nil, StatusStall
	}
	switch ep {
	case 0x01:
		select {
		case d.echo <- append([]byte(nil), out...):
			return nil, StatusSuccess
		case <-ctx.Done():
			return nil, StatusCancelled
		}
	case 0x81, 0x82:
		q := d.echo
		if ep == 0x82 {
			q = d.intr
		}
		select {
		case b := <-q:
			if babble {
				b = append(b, make([]byte, inLen+1)...) // a device that sends more than it was asked for
			}
			return b, StatusSuccess
		case <-ctx.Done():
			return nil, StatusCancelled
		case <-d.gone:
			return nil, StatusIOError
		}
	}
	return nil, StatusStall
}

// SetConfiguration implements Device.
func (d *FakeDevice) SetConfiguration(ctx context.Context, value uint8) Status {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.note("set_configuration %d", value)
	if value != d.info.Configuration {
		return StatusStall
	}
	return StatusSuccess
}

// SetAlt implements Device.
func (d *FakeDevice) SetAlt(ctx context.Context, iface, alt uint8) Status {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.note("set_alt %d %d", iface, alt)
	for _, i := range d.info.Interfaces {
		if i.Number == iface {
			for _, a := range i.Alts {
				if a.Setting == alt {
					d.alts[iface] = alt
					return StatusSuccess
				}
			}
		}
	}
	return StatusStall
}

// ClearHalt implements Device.
func (d *FakeDevice) ClearHalt(ctx context.Context, ep uint8) Status {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.note("clear_halt %02x", ep)
	delete(d.halted, ep)
	if ep == 0x81 {
		d.StallBulkIn = false
	}
	return StatusSuccess
}

// Reset implements Device.
func (d *FakeDevice) Reset(ctx context.Context) Status {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.note("reset")
	return StatusSuccess
}

// Gone implements Device.
func (d *FakeDevice) Gone() <-chan struct{} { return d.gone }

// Close implements Device.
func (d *FakeDevice) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.note("close")
	d.closed = true
	d.Unplug()
	return nil
}

// ctxEcho puts data in the echo queue as if the host had written it.
func (d *FakeDevice) ctxEcho(b []byte) error {
	select {
	case d.echo <- append([]byte(nil), b...):
		return nil
	default:
		return errors.New("echo queue full")
	}
}

// sawCall says whether the device was asked for that.
func (d *FakeDevice) sawCall(c string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, x := range d.calls {
		if x == c {
			return true
		}
	}
	return false
}
