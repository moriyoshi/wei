package usbredir

import (
	"bytes"
	"context"
	"errors"
	"net"
	"testing"
	"time"
)

// link joins a Host (with a device) to a FakeGuest over a pipe, as QEMU and a browser are joined, and returns what a test needs.
type link struct {
	t      *testing.T
	dev    *FakeDevice
	host   *Host
	guest  *FakeGuest
	hostC  net.Conn
	guestC net.Conn
	runErr chan error
	srvErr chan error
	cancel context.CancelFunc
}

func vendorGrant() Grant {
	return Grant{VendorID: 0x1209, ProductID: 0x7e10, Class: 0xff, Configuration: 1,
		Interfaces: []GrantInterface{{Number: 0, Class: 0xff}}}
}

func newLink(t *testing.T, dev *FakeDevice, g Grant) *link {
	t.Helper()
	hc, gc := net.Pipe()
	l := &link{t: t, dev: dev, hostC: hc, guestC: gc, runErr: make(chan error, 1), srvErr: make(chan error, 1)}
	l.guest = NewFakeGuest(gc, t.Logf)
	l.host = NewHost(dev, g, HostOptions{Logf: t.Logf})
	ctx, cancel := context.WithCancel(context.Background())
	l.cancel = cancel
	go func() { l.runErr <- l.host.Run(ctx, hc) }()
	go func() { l.srvErr <- l.guest.Serve(gc) }()
	t.Cleanup(func() { cancel(); _ = hc.Close(); _ = gc.Close() })
	return l
}

func (l *link) ctx() context.Context {
	c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	l.t.Cleanup(cancel)
	return c
}

func vendorLink(t *testing.T) *link {
	t.Helper()
	dd, cd := VendorEchoDescriptors()
	dev, err := NewFakeDevice(dd, cd)
	if err != nil {
		t.Fatal(err)
	}
	l := newLink(t, dev, vendorGrant())
	if _, ok := l.guest.WaitConnected(5 * time.Second); !ok {
		t.Fatal("the device was not connected")
	}
	return l
}

func TestHostEnumeratesAndEchoes(t *testing.T) {
	l := vendorLink(t)
	if c := l.guest.HostCaps(); c != OurCaps {
		t.Fatalf("host caps %#x", uint32(c))
	}
	ctx := l.ctx()
	// What QEMU asks for when a guest enumerates (found on a real Incus): the device descriptor, the configuration, strings, then the
	// configuration is set.
	st, dev, err := l.guest.Control(ctx, Setup{RequestType: 0x80, Request: reqGetDesc, Value: 0x0100, Length: 64}, nil)
	if err != nil || st != StatusSuccess || len(dev) != 18 || dev[8] != 0x09 || dev[9] != 0x12 {
		t.Fatalf("device descriptor: %v %v % x", err, st, dev)
	}
	st, cfg, err := l.guest.Control(ctx, Setup{RequestType: 0x80, Request: reqGetDesc, Value: 0x0200, Length: 9}, nil)
	if err != nil || st != StatusSuccess || len(cfg) != 9 || cfg[4] != 1 {
		t.Fatalf("configuration header: %v %v % x", err, st, cfg)
	}
	st, cfg, err = l.guest.Control(ctx, Setup{RequestType: 0x80, Request: reqGetDesc, Value: 0x0200, Length: 255}, nil)
	if err != nil || st != StatusSuccess || len(cfg) != int(cfg[2])|int(cfg[3])<<8 {
		t.Fatalf("configuration: %v %v % x", err, st, cfg)
	}
	if st, s, err := l.guest.SetConfiguration(ctx, 1); err != nil || st != StatusSuccess || s != 1 {
		t.Fatalf("set_configuration: %v %v %d", err, st, s)
	}
	if st, err := l.guest.BulkOut(ctx, 0x01, []byte("hello via usbredir")); err != nil || st != StatusSuccess {
		t.Fatalf("bulk out: %v %v", err, st)
	}
	st, in, err := l.guest.BulkIn(ctx, 0x81, 512)
	if err != nil || st != StatusSuccess || string(in) != "hello via usbredir" {
		t.Fatalf("bulk in: %v %v %q", err, st, in)
	}
	// A vendor request the device does not know is answered with a stall, as in the spike.
	if st, _, err := l.guest.Control(ctx, Setup{RequestType: 0xc0, Request: 0x99, Length: 4}, nil); err != nil || st != StatusStall {
		t.Fatalf("vendor request: %v %v", err, st)
	}
	if st, d, err := l.guest.Control(ctx, Setup{RequestType: 0xc0, Request: 0x02, Length: 8}, nil); err != nil || st != StatusSuccess || !bytes.Equal(d, []byte{1, 2, 3, 4}) {
		t.Fatalf("vendor request that answers: %v %v %v", err, st, d)
	}
	if st, _, err := l.guest.Control(ctx, Setup{RequestType: 0x40, Request: 0x01, Length: 3}, []byte{1, 2, 3}); err != nil || st != StatusSuccess {
		t.Fatalf("vendor request with data: %v %v", err, st)
	}
}

func TestHostTablesCarryOnlyTheGrantedInterfaces(t *testing.T) {
	dd, cd := CompositeDescriptors()
	dev, _ := NewFakeDevice(dd, cd)
	g := Grant{VendorID: 0x1209, ProductID: 0x7e11, Class: 0, Configuration: 1, Interfaces: []GrantInterface{{Number: 1, Class: 0xff}}, Hidden: []uint8{0, 2}}
	l := newLink(t, dev, g)
	if _, ok := l.guest.WaitConnected(5 * time.Second); !ok {
		t.Fatal("not connected")
	}
	ifTH, epTH := l.guest.Tables()
	if le32(ifTH) != 1 || ifTH[4] != 1 || ifTH[36] != 0xff {
		t.Fatalf("interface_info % x", ifTH[:8])
	}
	var eps []uint8
	for i := 0; i < MaxEndpoints; i++ {
		if epTH[i] != EpInvalid && i&0x0f != 0 {
			eps = append(eps, epAddr(i))
			if epTH[64+i] != 1 {
				t.Errorf("endpoint %#x is said to belong to interface %d", epAddr(i), epTH[64+i])
			}
		}
	}
	if len(eps) != 3 { // 0x01, 0x81 and 0x82 of interface 1; the hid and storage endpoints are not there
		t.Fatalf("endpoints %x", eps)
	}
	ctx := l.ctx()
	// The configuration the guest reads has interface 1 only: nothing for it to bind a hid or storage driver to.
	_, cfg, err := l.guest.Control(ctx, Setup{RequestType: 0x80, Request: reqGetDesc, Value: 0x0200, Length: 255}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckConfig(cfg, func(i uint8) bool { return i == 1 }); err != nil || cfg[4] != 1 {
		t.Fatalf("configuration %v bNumInterfaces %d", err, cfg[4])
	}
	_, ifs, err := ParseConfig(cfg)
	if err != nil || len(ifs) != 1 || ifs[0].Number != 1 {
		t.Fatalf("interfaces of the configuration the guest got: %+v %v", ifs, err)
	}
	// Endpoints of a hidden interface can't be used, and a request addressed to it is stalled before it reaches the device.
	if st, err := l.guest.BulkOut(ctx, 0x04, []byte("x")); err != nil || st != StatusInval {
		t.Fatalf("bulk out to a hidden interface's endpoint: %v %v", err, st)
	}
	if st, _, err := l.guest.Control(ctx, Setup{RequestType: 0xa1, Request: 0xfe, Index: 2, Length: 1}, nil); err != nil || st != StatusStall {
		t.Fatalf("class request to a hidden interface: %v %v", err, st)
	}
	if st, _, err := l.guest.Control(ctx, Setup{RequestType: 0xa1, Request: 0xfe, Index: 0, Length: 1}, nil); err != nil || st != StatusStall {
		t.Fatalf("class request to the hid interface: %v %v", err, st)
	}
	for _, c := range dev.Calls() {
		if c == "control a1 fe 0000 0002 1" || c == "control a1 fe 0000 0000 1" {
			t.Fatalf("the device saw %q", c)
		}
	}
	if st, _, err := l.guest.SetAlt(ctx, 2, 0); err != nil || st != StatusInval {
		t.Fatalf("set_alt on a hidden interface: %v %v", err, st)
	}
}

func TestHostRefusesWhatItDoesNotPassOn(t *testing.T) {
	l := vendorLink(t)
	ctx := l.ctx()
	for name, s := range map[string]Setup{
		"SET_ADDRESS":       {RequestType: 0x00, Request: reqSetAddress, Value: 5},
		"SET_CONFIGURATION": {RequestType: 0x00, Request: reqSetConfig, Value: 2},
		"SET_INTERFACE":     {RequestType: 0x01, Request: reqSetInterface, Value: 1, Index: 0},
		"recipient other":   {RequestType: 0xc3, Request: 1, Length: 4},
		"reserved type":     {RequestType: 0xe0, Request: 1, Length: 4},
	} {
		if st, _, err := l.guest.Control(ctx, s, nil); err != nil || st != StatusInval {
			t.Errorf("%s: %v %v", name, err, st)
		}
	}
	// A configuration other than the one granted.
	if st, _, err := l.guest.SetConfiguration(ctx, 2); err != nil || st != StatusInval {
		t.Errorf("set_configuration 2: %v %v", err, st)
	}
	// An endpoint the device does not have, a bulk request on an interrupt endpoint, an interrupt IN request.
	if st, err := l.guest.BulkOut(ctx, 0x03, []byte("x")); err != nil || st != StatusInval {
		t.Errorf("bulk out to endpoint 3: %v %v", err, st)
	}
	if st, _, err := l.guest.BulkIn(ctx, 0x82, 8); err != nil || st != StatusInval {
		t.Errorf("bulk in on the interrupt endpoint: %v %v", err, st)
	}
	// Isochronous streams are not offered.
	if st, err := l.guest.StartIso(ctx, 0x81); err != nil || st != StatusInval {
		t.Errorf("start_iso_stream: %v %v", err, st)
	}
	for _, c := range l.dev.Calls() {
		switch c {
		case "control 00 05 0005 0000 0", "control 00 09 0002 0000 0", "control 01 0b 0001 0000 0", "set_configuration 2":
			t.Errorf("the device saw %q", c)
		}
	}
}

func TestHostStatusAndCancel(t *testing.T) {
	l := vendorLink(t)
	ctx := l.ctx()
	l.dev.StallBulkIn = true
	if st, _, err := l.guest.BulkIn(ctx, 0x81, 64); err != nil || st != StatusStall {
		t.Fatalf("stalled bulk in: %v %v", err, st)
	}
	// CLEAR_FEATURE(ENDPOINT_HALT) goes to the device as a clear-halt, and the endpoint works again.
	if st, _, err := l.guest.Control(ctx, Setup{RequestType: 0x02, Request: reqClearFeature, Value: featureHalt, Index: 0x81}, nil); err != nil || st != StatusSuccess {
		t.Fatalf("clear halt: %v %v", err, st)
	}
	if st, err := l.guest.BulkOut(ctx, 0x01, []byte("again")); err != nil || st != StatusSuccess {
		t.Fatal(err, st)
	}
	if st, in, err := l.guest.BulkIn(ctx, 0x81, 64); err != nil || st != StatusSuccess || string(in) != "again" {
		t.Fatalf("%v %v %q", err, st, in)
	}
	// A device that sends more than was asked for is babble, and the data is not passed on.
	l.dev.BabbleIn = true
	if err := l.dev.ctxEcho([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if st, in, err := l.guest.BulkIn(ctx, 0x81, 4); err != nil || st != StatusBabble || len(in) != 0 {
		t.Fatalf("babble: %v %v %d", err, st, len(in))
	}
	l.dev.BabbleIn = false
	// A read that nobody answers is cancelled when the guest cancels it.
	done := make(chan struct{})
	var cst Status
	go func() {
		cst, _, _ = l.guest.BulkIn(ctx, 0x81, 77)
		close(done)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for !l.dev.sawCall("transfer 81 out=0 in=77") {
		if time.Now().After(deadline) {
			t.Fatal("the read did not start")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := l.guest.Cancel(l.guest.lastID()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the cancelled read did not end")
	}
	if cst != StatusCancelled {
		t.Fatalf("cancelled read: %v", cst)
	}
}

func TestHostReceivesInterruptData(t *testing.T) {
	l := vendorLink(t)
	ctx := l.ctx()
	if st, err := l.guest.StartInterrupt(ctx, 0x82); err != nil || st != StatusSuccess {
		t.Fatalf("start: %v %v", err, st)
	}
	l.dev.PushInterrupt([]byte{1, 2, 3})
	select {
	case b := <-l.guest.Interrupts():
		if !bytes.Equal(b, []byte{1, 2, 3}) {
			t.Fatalf("% x", b)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no interrupt data")
	}
	// A bulk endpoint can't be received from.
	if st, err := l.guest.StartInterrupt(ctx, 0x81); err != nil || st != StatusInval {
		t.Fatalf("start on a bulk endpoint: %v %v", err, st)
	}
}

func TestHostGivesTheDeviceBack(t *testing.T) {
	l := vendorLink(t)
	l.host.Disconnect()
	if !l.guest.WaitDisconnected(3 * time.Second) {
		t.Fatal("no device_disconnect")
	}
	select {
	case err := <-l.runErr:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return after the acknowledgement")
	}
	if !l.dev.Closed() {
		// Run does not close the device: whoever made it does.
		_ = l.dev.Close()
	}
}

func TestHostDisconnectsWhenTheDeviceIsUnplugged(t *testing.T) {
	l := vendorLink(t)
	l.dev.Unplug()
	if !l.guest.WaitDisconnected(3 * time.Second) {
		t.Fatal("no device_disconnect for an unplugged device")
	}
	select {
	case err := <-l.runErr:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return")
	}
}

func TestHostEndsWhenTheMachinesFilterRejects(t *testing.T) {
	dd, cd := VendorEchoDescriptors()
	dev, _ := NewFakeDevice(dd, cd)
	l := newLink(t, dev, vendorGrant())
	if _, ok := l.guest.WaitConnected(5 * time.Second); !ok {
		t.Fatal("not connected")
	}
	_ = l.guest.Raw(AppendPacket(nil, TypeFilterReject, 0, nil, nil))
	select {
	case err := <-l.runErr:
		if !errors.Is(err, ErrFilterRejected) {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return")
	}
}

func TestHostRefusesAMachineWithoutTheCapabilities(t *testing.T) {
	for _, caps := range []Caps{0, 0x0e, 0x1e, 0x3e, 0xbf} { // QEMU's with one of the xHCI ones missing, and an old one
		dd, cd := VendorEchoDescriptors()
		dev, _ := NewFakeDevice(dd, cd)
		hc, gc := net.Pipe()
		g := NewFakeGuest(gc, t.Logf)
		g.Caps = caps
		h := NewHost(dev, vendorGrant(), HostOptions{})
		go func() { _ = g.Serve(gc) }()
		err := h.Run(context.Background(), hc)
		if !errors.Is(err, ErrCaps) {
			t.Errorf("caps %#x: %v", uint32(caps), err)
		}
		_ = gc.Close()
	}
}

func TestSetAltSettingSendsNewTables(t *testing.T) {
	dd := DeviceDescriptor(0xff, 0, 0, 0x1209, 0x7e12, 0x0100, 0, 0, 0, 1)
	cd := ConfigDescriptor(1,
		InterfaceDescriptor(0, 0, 0xff, 0, 0, nil),
		InterfaceDescriptor(0, 1, 0xff, 0, 0, nil, [4]uint16{0x01, 2, 512, 0}, [4]uint16{0x81, 2, 512, 0}))
	dev, err := NewFakeDevice(dd, cd)
	if err != nil {
		t.Fatal(err)
	}
	g := Grant{VendorID: 0x1209, ProductID: 0x7e12, Class: 0xff, Configuration: 1, Interfaces: []GrantInterface{{Number: 0, Class: 0xff}}}
	l := newLink(t, dev, g)
	if _, ok := l.guest.WaitConnected(5 * time.Second); !ok {
		t.Fatal("not connected")
	}
	_, ep := l.guest.Tables()
	if ep[epIndex(0x01)] != EpInvalid {
		t.Fatal("alternate 0 has no endpoints")
	}
	ctx := l.ctx()
	if st, a, err := l.guest.SetAlt(ctx, 0, 1); err != nil || st != StatusSuccess || a != 1 {
		t.Fatalf("%v %v %d", err, st, a)
	}
	_, ep = l.guest.Tables()
	if ep[epIndex(0x01)] != EpBulk || ep[epIndex(0x81)] != EpBulk {
		t.Fatalf("ep_info after set_alt: % x", ep[:32])
	}
	if st, _, err := l.guest.SetAlt(ctx, 0, 7); err != nil || st != StatusStall {
		t.Fatalf("an alternate the device does not have: %v %v", err, st)
	}
}
