package usbredir

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// connectedGuard returns a Guard that has seen both hellos, the tables and the device_connect of the vendor device.
func connectedGuard(t *testing.T, l Limits) *Guard {
	t.Helper()
	g := NewGuard(vendorGrant(), l)
	if _, err := g.FromGuest(AppendHello(nil, "qemu", 0xff)); err != nil {
		t.Fatal(err)
	}
	for _, b := range [][]byte{AppendHello(nil, "wei", OurCaps), goodIfaceInfo(), goodEpInfo(), goodConnect()} {
		if _, err := g.FromHost(b); err != nil {
			t.Fatal(err)
		}
	}
	return g
}

func goodIfaceInfo() []byte {
	th := make([]byte, lenInterfaceInfo)
	th[0], th[4], th[36] = 1, 0, 0xff
	return AppendPacket(nil, TypeInterfaceInfo, 0, th, nil)
}

func goodEpInfo() []byte {
	th := make([]byte, lenEpInfo)
	for i := range th[:32] {
		th[i] = EpInvalid
	}
	th[0], th[16] = EpControl, EpControl
	for _, e := range []struct{ addr, typ uint8 }{{0x01, EpBulk}, {0x81, EpBulk}, {0x82, EpInterrupt}} {
		th[epIndex(e.addr)] = e.typ
	}
	return AppendPacket(nil, TypeEpInfo, 0, th, nil)
}

func goodConnect() []byte {
	return AppendPacket(nil, TypeDeviceConnect, 0, []byte{SpeedHigh, 0xff, 0, 0, 0x09, 0x12, 0x10, 0x7e, 0, 1}, nil)
}

func ctlReq(ep, req, rt uint8, value, index, length uint16) []byte {
	th := make([]byte, 10)
	th[0], th[1], th[2] = ep, req, rt
	binary.LittleEndian.PutUint16(th[4:], value)
	binary.LittleEndian.PutUint16(th[6:], index)
	binary.LittleEndian.PutUint16(th[8:], length)
	return th
}

func isViolation(err error, kind error) bool {
	var pe *ProtocolError
	return errors.As(err, &pe) && errors.Is(pe, kind)
}

func TestGuardRefusesWhatQEMUWouldAbortOn(t *testing.T) {
	// The ep_info that stopped a real machine: all 288 bytes, with max_streams that the shape does not have.
	bad := AppendPacket(nil, TypeEpInfo, 0, make([]byte, 288), nil)
	g := NewGuard(vendorGrant(), Limits{})
	if _, err := g.FromGuest(AppendHello(nil, "qemu", 0xff)); err != nil {
		t.Fatal(err)
	}
	if _, err := g.FromHost(AppendHello(nil, "wei", OurCaps)); err != nil {
		t.Fatal(err)
	}
	pks, err := g.FromHost(bad)
	if !isViolation(err, ErrProtocol) || len(pks) != 0 {
		t.Fatalf("the long ep_info was passed on: %v %d", err, len(pks))
	}
	// And without the guard, the fake machine does what the real one did.
	var a, b = net.Pipe()
	fg := NewFakeGuest(b, nil)
	done := make(chan struct{})
	go func() { _ = fg.Serve(b); close(done) }()
	go func() { _, _ = io.Copy(io.Discard, a) }() // the machine's own hello
	_, _ = a.Write(AppendHello(nil, "wei", OurCaps))
	_, _ = a.Write(bad)
	select {
	case <-fg.Aborted():
	case <-time.After(3 * time.Second):
		t.Fatal("the fake QEMU did not abort on a wrong length")
	}
	if fg.AbortReason() != "error invalid packet type 5 length: 288" {
		t.Fatalf("abort: %q", fg.AbortReason())
	}
	_ = a.Close()
	_ = b.Close()
	<-done
}

// Everything the usb host may not do, one at a time, each refused with its kind and never reaching the machine.
func TestGuardRefusesTheHost(t *testing.T) {
	tooLong := func(typ uint32, n int) []byte { return AppendPacket(nil, typ, 1, make([]byte, n), nil) }
	tables := func(g *Guard) {
		for _, b := range [][]byte{goodIfaceInfo(), goodEpInfo()} {
			if _, err := g.FromHost(b); err != nil {
				t.Fatal(err)
			}
		}
	}
	cases := []struct {
		name string
		prep func(g *Guard)
		send []byte
		kind error
	}{
		{"hello with other caps", nil, AppendHello(nil, "x", 0xff), ErrCaps},
		{"hello without 64-bit ids", nil, AppendHello(nil, "x", OurCaps&^(1<<Cap64BitsIDs)), ErrCaps},
		{"device_connect before the tables", nil, goodConnect(), ErrProtocol},
		{"another vendor", tables, AppendPacket(nil, TypeDeviceConnect, 0, []byte{2, 0xff, 0, 0, 0x34, 0x12, 0x10, 0x7e, 0, 1}, nil), ErrGrant},
		{"another class", tables, AppendPacket(nil, TypeDeviceConnect, 0, []byte{2, 0x03, 0, 0, 0x09, 0x12, 0x10, 0x7e, 0, 1}, nil), ErrGrant},
		{"a speed that does not exist", nil, AppendPacket(nil, TypeDeviceConnect, 0, []byte{9, 0xff, 0, 0, 0x09, 0x12, 0x10, 0x7e, 0, 1}, nil), ErrProtocol},
		{"a short device_connect", nil, tooLong(TypeDeviceConnect, 8), ErrProtocol},
		{"a long interface_info", nil, tooLong(TypeInterfaceInfo, 133), ErrProtocol},
		{"a short ep_info", nil, tooLong(TypeEpInfo, 96), ErrProtocol},
		{"a packet type that goes the other way", nil, AppendPacket(nil, TypeReset, 0, nil, nil), ErrProtocol},
		{"bulk streams status, not offered", nil, tooLong(TypeBulkStreamsStatus, 9), ErrProtocol},
		{"a buffered bulk packet, not offered", nil, tooLong(TypeBufferedBulkPacket, 10), ErrProtocol},
		{"a second hello", nil, AppendHello(nil, "wei", OurCaps), ErrProtocol},
		{"an unknown type", nil, tooLong(500, 0), ErrProtocol},
		{"an enormous length", nil, []byte{0x65, 0, 0, 0, 0xff, 0xff, 0xff, 0x7f, 0, 0, 0, 0, 0, 0, 0, 0}, ErrProtocol},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := NewGuard(vendorGrant(), Limits{})
			if _, err := g.FromGuest(AppendHello(nil, "qemu", 0xff)); err != nil {
				t.Fatal(err)
			}
			if c.name != "hello with other caps" && c.name != "hello without 64-bit ids" {
				if _, err := g.FromHost(AppendHello(nil, "wei", OurCaps)); err != nil {
					t.Fatal(err)
				}
			}
			if c.prep != nil {
				c.prep(g)
			}
			pks, err := g.FromHost(c.send)
			if !isViolation(err, c.kind) || len(pks) != 0 {
				t.Fatalf("got %d packets and %v, want a refusal of kind %v", len(pks), err, c.kind)
			}
		})
	}
}

func TestGuardChecksTheTablesAgainstTheGrant(t *testing.T) {
	g := NewGuard(vendorGrant(), Limits{})
	_, _ = g.FromGuest(AppendHello(nil, "qemu", 0xff))
	_, _ = g.FromHost(AppendHello(nil, "wei", OurCaps))
	// An interface that was not granted, and the right one with another class.
	th := make([]byte, lenInterfaceInfo)
	th[0], th[4], th[36] = 1, 1, 0xff
	if _, err := g.FromHost(AppendPacket(nil, TypeInterfaceInfo, 0, th, nil)); !isViolation(err, ErrGrant) {
		t.Fatalf("interface 1: %v", err)
	}
	g = NewGuard(vendorGrant(), Limits{})
	_, _ = g.FromGuest(AppendHello(nil, "qemu", 0xff))
	_, _ = g.FromHost(AppendHello(nil, "wei", OurCaps))
	th[4], th[36] = 0, 3 // a hid class for interface 0, which was granted as vendor class
	if _, err := g.FromHost(AppendPacket(nil, TypeInterfaceInfo, 0, th, nil)); !isViolation(err, ErrGrant) {
		t.Fatalf("class 3: %v", err)
	}
	// An endpoint of an interface that was not granted.
	ep := make([]byte, lenEpInfo)
	for i := range ep[:32] {
		ep[i] = EpInvalid
	}
	ep[0], ep[16] = EpControl, EpControl
	ep[epIndex(0x83)], ep[64+epIndex(0x83)] = EpInterrupt, 2
	if _, err := g.FromHost(AppendPacket(nil, TypeEpInfo, 0, ep, nil)); !isViolation(err, ErrGrant) {
		t.Fatalf("ep_info of interface 2: %v", err)
	}
	// A control endpoint that is not endpoint 0, an endpoint type that does not exist.
	ep[epIndex(0x83)] = EpControl
	if _, err := g.FromHost(AppendPacket(nil, TypeEpInfo, 0, ep, nil)); !isViolation(err, ErrProtocol) {
		t.Fatalf("a second control endpoint: %v", err)
	}
	ep[epIndex(0x83)] = 7
	if _, err := g.FromHost(AppendPacket(nil, TypeEpInfo, 0, ep, nil)); !isViolation(err, ErrProtocol) {
		t.Fatalf("endpoint type 7: %v", err)
	}
}

func TestGuardOneDeviceOnePlug(t *testing.T) {
	g := connectedGuard(t, Limits{})
	if !g.Connected() {
		t.Fatal("not connected")
	}
	if _, err := g.FromHost(goodConnect()); !isViolation(err, ErrProtocol) {
		t.Fatalf("a second device_connect: %v", err)
	}
	if _, err := g.FromHost(AppendPacket(nil, TypeDeviceDisconnect, 0, nil, nil)); err != nil {
		t.Fatal(err)
	}
	if g.Connected() {
		t.Fatal("still connected")
	}
	// A re-plug needs a new grant: the same link refuses another device_connect.
	if _, err := g.FromHost(goodConnect()); !isViolation(err, ErrProtocol) {
		t.Fatalf("a device_connect after the disconnect: %v", err)
	}
	if _, err := g.FromHost(AppendPacket(nil, TypeDeviceDisconnect, 0, nil, nil)); !isViolation(err, ErrProtocol) {
		t.Fatalf("a second disconnect: %v", err)
	}
}

func TestGuardMatchesAnswersToRequests(t *testing.T) {
	g := connectedGuard(t, Limits{})
	ask := func(typ uint32, id uint64, th, data []byte) {
		t.Helper()
		if _, err := g.FromGuest(AppendPacket(nil, typ, id, th, data)); err != nil {
			t.Fatal(err)
		}
	}
	bulkTH := func(ep uint8, status uint8, n int) []byte {
		th := make([]byte, 10)
		th[0], th[1] = ep, status
		binary.LittleEndian.PutUint16(th[2:], uint16(n))
		return th
	}
	// An answer to a request that was never made.
	if _, err := g.FromHost(AppendPacket(nil, TypeBulkPacket, 99, bulkTH(0x01, 0, 3), nil)); !isViolation(err, ErrProtocol) {
		t.Fatalf("an answer to nothing: %v", err)
	}
	g = connectedGuard(t, Limits{})
	ask(TypeBulkPacket, 10, bulkTH(0x01, 0, 3), []byte{1, 2, 3})
	// The right id, the wrong endpoint.
	if _, err := g.FromHost(AppendPacket(nil, TypeBulkPacket, 10, bulkTH(0x02, 0, 3), nil)); !isViolation(err, ErrProtocol) {
		t.Fatalf("an answer for another endpoint: %v", err)
	}
	g = connectedGuard(t, Limits{})
	ask(TypeBulkPacket, 10, bulkTH(0x01, 0, 3), []byte{1, 2, 3})
	if _, err := g.FromHost(AppendPacket(nil, TypeBulkPacket, 10, bulkTH(0x01, 0, 3), nil)); err != nil {
		t.Fatalf("the right answer: %v", err)
	}
	// Once only.
	if _, err := g.FromHost(AppendPacket(nil, TypeBulkPacket, 10, bulkTH(0x01, 0, 3), nil)); !isViolation(err, ErrProtocol) {
		t.Fatalf("an answer twice: %v", err)
	}
	// An answer of the wrong kind.
	ask(TypeGetConfiguration, 11, nil, nil)
	if _, err := g.FromHost(AppendPacket(nil, TypeAltSettingStatus, 11, []byte{0, 0, 0}, nil)); !isViolation(err, ErrProtocol) {
		t.Fatalf("an answer of the wrong kind: %v", err)
	}
	// A configuration status that says another configuration than the grant's.
	ask(TypeSetConfiguration, 12, []byte{2}, nil)
	if _, err := g.FromHost(AppendPacket(nil, TypeConfigurationStatus, 12, []byte{0, 2}, nil)); !isViolation(err, ErrGrant) {
		t.Fatalf("configuration 2: %v", err)
	}
	// A bulk answer on an endpoint that ep_info made interrupt, and interrupt data on an endpoint nobody asked to receive from.
	g = connectedGuard(t, Limits{})
	ask(TypeBulkPacket, 13, bulkTH(0x82, 0, 3), nil)
	if _, err := g.FromHost(AppendPacket(nil, TypeBulkPacket, 13, bulkTH(0x82, 0, 3), []byte{1, 2, 3})); !isViolation(err, ErrProtocol) {
		t.Fatalf("a bulk answer on an interrupt endpoint: %v", err)
	}
	if _, err := g.FromHost(AppendPacket(nil, TypeInterruptPacket, 0, []byte{0x82, 0, 1, 0}, []byte{7})); !isViolation(err, ErrProtocol) {
		t.Fatalf("interrupt data nobody asked for: %v", err)
	}
	ask(TypeStartInterruptReceiving, 14, []byte{0x82}, nil)
	if _, err := g.FromHost(AppendPacket(nil, TypeInterruptPacket, 0, []byte{0x82, 0, 1, 0}, []byte{7})); err != nil {
		t.Fatalf("interrupt data that was asked for: %v", err)
	}
	// Isochronous packets are not carried.
	if _, err := g.FromHost(AppendPacket(nil, TypeIsoPacket, 0, []byte{0x81, 0, 0, 0}, nil)); !isViolation(err, ErrProtocol) {
		t.Fatalf("iso: %v", err)
	}
}

func TestGuardLooksAtTheDescriptorsTheGuestReads(t *testing.T) {
	dd, cd := CompositeDescriptors()
	grant := Grant{VendorID: 0x1209, ProductID: 0x7e11, Class: 0, Configuration: 1, Interfaces: []GrantInterface{{Number: 1, Class: 0xff}}, Hidden: []uint8{0, 2}}
	setup := func() *Guard {
		g := NewGuard(grant, Limits{})
		_, _ = g.FromGuest(AppendHello(nil, "qemu", 0xff))
		th := make([]byte, lenInterfaceInfo)
		th[0], th[4], th[36] = 1, 1, 0xff
		ep := make([]byte, lenEpInfo)
		for i := range ep[:32] {
			ep[i] = EpInvalid
		}
		ep[0], ep[16] = EpControl, EpControl
		ep[epIndex(0x01)], ep[64+epIndex(0x01)] = EpBulk, 1
		con := []byte{SpeedHigh, 0, 0, 0, 0x09, 0x12, 0x11, 0x7e, 0, 2}
		for _, b := range [][]byte{AppendHello(nil, "wei", OurCaps), AppendPacket(nil, TypeInterfaceInfo, 0, th, nil), AppendPacket(nil, TypeEpInfo, 0, ep, nil), AppendPacket(nil, TypeDeviceConnect, 0, con, nil)} {
			if _, err := g.FromHost(b); err != nil {
				t.Fatal(err)
			}
		}
		return g
	}
	answer := func(g *Guard, id uint64, value uint16, data []byte) error {
		th := ctlReq(0x80, reqGetDesc, 0x80, value, 0, uint16(len(data)))
		if _, err := g.FromGuest(AppendPacket(nil, TypeControlPacket, id, ctlReq(0x80, reqGetDesc, 0x80, value, 0, 512), nil)); err != nil {
			t.Fatal(err)
		}
		_, err := g.FromHost(AppendPacket(nil, TypeControlPacket, id, th, data))
		return err
	}
	// The device's own descriptor, and one of another device.
	if err := answer(setup(), 1, 0x0100, dd); err != nil {
		t.Fatal(err)
	}
	other := append([]byte(nil), dd...)
	other[10] ^= 1
	if err := answer(setup(), 1, 0x0100, other); !isViolation(err, ErrGrant) {
		t.Fatalf("another product's descriptor: %v", err)
	}
	// The configuration as the browser should have rewritten it, and as the device gave it.
	re, err := RewriteConfig(cd, grant.Allows)
	if err != nil {
		t.Fatal(err)
	}
	if err := answer(setup(), 2, 0x0200, re); err != nil {
		t.Fatal(err)
	}
	if err := answer(setup(), 2, 0x0200, re[:9]); err != nil {
		t.Fatalf("the first nine bytes: %v", err)
	}
	if err := answer(setup(), 2, 0x0200, cd); !isViolation(err, ErrGrant) {
		t.Fatalf("a configuration that shows the hid and storage interfaces: %v", err)
	}
	if err := answer(setup(), 2, 0x0200, cd[:40]); !isViolation(err, ErrGrant) {
		t.Fatalf("a part of a configuration that shows the hid interface: %v", err)
	}
}

func TestGuardThrottlesInsteadOfClosing(t *testing.T) {
	now := time.Unix(1000, 0)
	clock := func() time.Time { return now }
	iso := AppendPacket(nil, TypeIsoStreamStatus, 0, []byte{0, 0x81}, nil)

	// A direction over its packet budget is not refused: Delay says how long to wait, and the packets all get through, in order.
	g := connectedGuard(t, Limits{PacketsPerSec: 10, Now: clock})
	// connectedGuard spent 4 of the usb host's 10 packets of the second.
	if w := g.Delay(ToGuest); w != 0 {
		t.Fatalf("delay with budget left: %v", w)
	}
	for i := 0; i < 12; i++ { // 4 + 12 = 16 packets: 6 over
		pks, err := g.FromHost(iso)
		if err != nil || len(pks) != 1 {
			t.Fatalf("packet %d over the budget was refused: %v", i, err)
		}
	}
	w := g.Delay(ToGuest)
	if w < 590*time.Millisecond || w > 610*time.Millisecond {
		t.Fatalf("delay = %v, want 600ms (6 packets over at 10/s)", w)
	}
	// The other direction has its own budget.
	if w := g.Delay(ToHost); w != 0 {
		t.Fatalf("the other direction is held back: %v", w)
	}
	now = now.Add(w)
	if w := g.Delay(ToGuest); w != 0 {
		t.Fatalf("delay after waiting: %v", w)
	}
	g.AddThrottled(ToGuest, w)
	if c := g.Counters(); c.PacketsToGuest != 16 {
		t.Fatalf("counters %+v", c)
	}

	// The byte budget slows the same way: the tables and hello took 430 bytes; each small packet is 18.
	g = connectedGuard(t, Limits{BytesPerSec: 450, Now: clock})
	for i := 0; i < 4; i++ { // 430 + 72 = 502: 52 bytes over
		if _, err := g.FromHost(iso); err != nil {
			t.Fatalf("over the byte budget was refused: %v", err)
		}
	}
	if w := g.Delay(ToGuest); w < 100*time.Millisecond || w > 130*time.Millisecond {
		t.Fatalf("byte delay = %v, want about 116ms (52 bytes at 450/s)", w)
	}

	// A second's worth is the most a quiet link saves up.
	now = now.Add(time.Hour)
	if w := g.Delay(ToGuest); w != 0 {
		t.Fatal(w)
	}
	g.mu.Lock()
	if b := g.buckets[ToGuest]; b.bytes != 450 {
		t.Fatalf("an hour of quiet saved %v bytes", b.bytes)
	}
	g.mu.Unlock()
}

// What is closed is a side that does not wait when it is told to, far over its budget; the reason names the limit and its value.
func TestGuardClosesFarOverTheBudget(t *testing.T) {
	now := time.Unix(1000, 0)
	clock := func() time.Time { return now }
	iso := AppendPacket(nil, TypeIsoStreamStatus, 0, []byte{0, 0x81}, nil)
	g := connectedGuard(t, Limits{PacketsPerSec: 5, AbuseSeconds: 2, Now: clock})
	var err error
	n := 0
	for ; err == nil && n < 100; n++ {
		_, err = g.FromHost(iso)
	}
	if !isViolation(err, ErrLimit) || !strings.Contains(err.Error(), "usb far over its packet rate (5/s)") {
		t.Fatalf("after %d packets: %v", n, err)
	}
	// 4 spent, 5 in the budget, 10 more below it: closed on the 15th packet of the second; the 11th beyond the budget.
	if n < 10 || n > 16 {
		t.Fatalf("closed after %d packets", n)
	}
	g = connectedGuard(t, Limits{BytesPerSec: 450, AbuseSeconds: 1, Now: clock})
	for i := 0; i < 100; i++ {
		if _, err = g.FromHost(iso); err != nil {
			break
		}
	}
	if !isViolation(err, ErrLimit) || !strings.Contains(err.Error(), "usb far over its byte rate (450 bytes/s)") {
		t.Fatalf("bytes: %v", err)
	}
	// A direction that is held back as told is never there.
	g = connectedGuard(t, Limits{PacketsPerSec: 5, AbuseSeconds: 2, Now: clock})
	for i := 0; i < 200; i++ {
		if _, err := g.FromHost(iso); err != nil {
			t.Fatalf("packet %d: %v", i, err)
		}
		now = now.Add(g.Delay(ToGuest))
	}
}

func TestGuardInFlight(t *testing.T) {
	now := time.Unix(1000, 0)
	clock := func() time.Time { return now }
	g := connectedGuard(t, Limits{InFlight: 3, Now: clock})
	for i := uint64(1); i <= 3; i++ {
		if _, err := g.FromGuest(AppendPacket(nil, TypeGetConfiguration, i, nil, nil)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.FromGuest(AppendPacket(nil, TypeGetConfiguration, 4, nil, nil)); !isViolation(err, ErrLimit) || !strings.Contains(err.Error(), "(more than 3)") {
		t.Fatalf("a fourth request in flight: %v", err)
	}
	c := g.Counters()
	if c.PacketsToGuest != 4 || c.PacketsToHost < 4 {
		t.Fatalf("counters %+v", c)
	}
}

func TestGuardRefusesABadMachine(t *testing.T) {
	g := NewGuard(vendorGrant(), Limits{})
	if _, err := g.FromGuest(AppendHello(nil, "qemu", 0x7e)); !isViolation(err, ErrMachine) { // lacks bulk_streams... and connect version? 0x7e has the four: valid
		// 0x7e has every needed capability: accepted.
		if err != nil {
			t.Fatal(err)
		}
	}
	g = NewGuard(vendorGrant(), Limits{})
	if _, err := g.FromGuest(AppendHello(nil, "qemu", 0x0f)); !isViolation(err, ErrMachine) {
		t.Fatalf("a machine without 64-bit ids: %v", err)
	}
	g = NewGuard(vendorGrant(), Limits{})
	_, _ = g.FromGuest(AppendHello(nil, "qemu", 0xff))
	if _, err := g.FromGuest(AppendPacket(nil, TypeBulkPacket, 1, make([]byte, 7), nil)); !isViolation(err, ErrMachine) {
		t.Fatalf("a short bulk header: %v", err)
	}
	if _, err := g.FromGuest(AppendPacket(nil, TypeDeviceConnect, 1, make([]byte, 10), nil)); !isViolation(err, ErrMachine) {
		t.Fatalf("a device_connect from the machine: %v", err)
	}
}

func TestGuardWaitsForTheMachinesHello(t *testing.T) {
	g := NewGuard(vendorGrant(), Limits{})
	if g.GuestHello() {
		t.Fatal("hello before it came")
	}
	if _, err := g.FromHost(AppendHello(nil, "wei", OurCaps)); err == nil {
		t.Fatal("the host's bytes were read before the machine's hello")
	}
}

// What the daemon does with a Guard, in a small pump: the usb host's bytes go through FromHost and the machine's through FromGuest,
// and each whole packet goes on as it is. With it a real Host and a fake QEMU talk through the guard.
func guardedLink(t *testing.T, dev *FakeDevice, grant Grant, l Limits) (*FakeGuest, *Host, chan error, chan error) {
	t.Helper()
	hostEnd, hostPeer := net.Pipe()   // the Host's connection and the guard's end of it
	guestEnd, guestPeer := net.Pipe() // the fake machine's and the guard's
	g := NewGuard(grant, l)
	guest := NewFakeGuest(guestEnd, t.Logf)
	guardErr := make(chan error, 2)
	var once sync.Once
	stop := func(err error) {
		once.Do(func() {
			guardErr <- err
			_ = hostPeer.Close()
			_ = guestPeer.Close()
		})
	}
	pump := func(src io.Reader, dst io.Writer, f func([]byte) ([]Packet, error)) {
		buf := make([]byte, 32<<10)
		for {
			n, err := src.Read(buf)
			if n > 0 {
				pks, ferr := f(buf[:n])
				for _, p := range pks {
					if _, werr := dst.Write(p.Raw); werr != nil {
						stop(nil)
						return
					}
				}
				if ferr != nil {
					stop(ferr)
					return
				}
			}
			if err != nil {
				stop(nil)
				return
			}
		}
	}
	go pump(guestPeer, hostPeer, g.FromGuest)
	// The machine speaks first; the usb host's side is read once the machine's hello is in (as the daemon does).
	go func() {
		for !g.GuestHello() {
			time.Sleep(time.Millisecond)
		}
		pump(hostPeer, guestPeer, g.FromHost)
	}()
	host := NewHost(dev, grant, HostOptions{Logf: t.Logf})
	runErr := make(chan error, 1)
	serveErr := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = hostEnd.Close()
		_ = guestEnd.Close()
		_ = hostPeer.Close()
		_ = guestPeer.Close()
	})
	go func() { runErr <- host.Run(ctx, hostEnd) }()
	go func() { serveErr <- guest.Serve(guestEnd) }()
	return guest, host, runErr, guardErr
}

func TestHostThroughGuardWorks(t *testing.T) {
	dd, cd := CompositeDescriptors()
	dev, _ := NewFakeDevice(dd, cd)
	grant := Grant{VendorID: 0x1209, ProductID: 0x7e11, Class: 0, Configuration: 1, Interfaces: []GrantInterface{{Number: 1, Class: 0xff}}, Hidden: []uint8{0, 2}}
	guest, host, _, guardErr := guardedLink(t, dev, grant, Limits{})
	if _, ok := guest.WaitConnected(5 * time.Second); !ok {
		t.Fatal("not connected through the guard")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if st, _, err := guest.Control(ctx, Setup{RequestType: 0x80, Request: reqGetDesc, Value: 0x0100, Length: 18}, nil); err != nil || st != StatusSuccess {
		t.Fatal(err, st)
	}
	if st, cfg, err := guest.Control(ctx, Setup{RequestType: 0x80, Request: reqGetDesc, Value: 0x0200, Length: 9}, nil); err != nil || st != StatusSuccess || len(cfg) != 9 {
		t.Fatal(err, st)
	}
	if st, cfg, err := guest.Control(ctx, Setup{RequestType: 0x80, Request: reqGetDesc, Value: 0x0200, Length: 400}, nil); err != nil || st != StatusSuccess || cfg[4] != 1 {
		t.Fatal(err, st)
	}
	if st, err := guest.BulkOut(ctx, 0x01, []byte("through the guard")); err != nil || st != StatusSuccess {
		t.Fatal(err, st)
	}
	if st, in, err := guest.BulkIn(ctx, 0x81, 64); err != nil || st != StatusSuccess || string(in) != "through the guard" {
		t.Fatal(err, st, string(in))
	}
	host.Disconnect()
	if !guest.WaitDisconnected(3 * time.Second) {
		t.Fatal("no disconnect")
	}
	select {
	case err := <-guardErr:
		if err != nil {
			t.Fatalf("the guard refused something a Host does: %v", err)
		}
	case <-time.After(3 * time.Second):
	}
}
