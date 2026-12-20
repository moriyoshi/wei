package compositor

import (
	"encoding/binary"
	"os"
	"testing"
	"time"
)

// ddClient is a test client with a mapped window, a seat and a data device.
type ddClient struct {
	tc             *testClient
	c              *Compositor
	surf, dev, src uint32
	mem            *os.File
}

const (
	idSeat   = 30
	idDdm    = 31
	idDev    = 32
	idSrc    = 33
	actCopy  = 1
	actMove  = 2
	evEnter  = 1
	evLeave  = 2
	evMotion = 3
	evDrop   = 4
)

func newDDClient(t *testing.T, c *Compositor, path string, base uint32, w, h int) *ddClient {
	tc := dialClient(t, path)
	var m wire
	c.setupWire(&m)
	m.msg(idReg, 0, c.globalName("wl_seat"), "wl_seat", uint32(7), uint32(idSeat))
	m.msg(idReg, 0, c.globalName("wl_data_device_manager"), "wl_data_device_manager", uint32(3), uint32(idDdm))
	m.msg(idDdm, 1, uint32(idDev), uint32(idSeat)) // get_data_device
	tc.write(m.b)
	d := &ddClient{tc: tc, c: c, surf: base, dev: idDev, src: idSrc}
	d.mem = openMapped(t, tc, c, base, w, h)
	return d
}

// openMapped opens a window and acknowledges the configure so that it maps.
func openMapped(t *testing.T, tc *testClient, c *Compositor, base uint32, w, h int) *os.File {
	f := openWindow(t, c, tc, base, w, h)
	tc.roundtrip()
	var ack wire
	ack.msg(base+1, 4, uint32(1))
	ack.msg(base, 1, uint32(base+4), 0, 0)
	ack.msg(base, 2, 0, 0, w, h)
	ack.msg(base, 6)
	tc.write(ack.b)
	tc.roundtrip()
	return f
}

func (d *ddClient) events(obj uint32, op uint32) (n int) {
	for _, e := range d.tc.evs {
		if e.obj == obj && e.op == op {
			n++
		}
	}
	return
}

func (d *ddClient) last(obj uint32, op uint32) []byte {
	for i := len(d.tc.evs) - 1; i >= 0; i-- {
		if d.tc.evs[i].obj == obj && d.tc.evs[i].op == op {
			return d.tc.evs[i].body
		}
	}
	return nil
}

// ddSetup returns a compositor with a source window at the top left and a
// target window to its right, and the points inside each.
func ddSetup(t *testing.T) (c *Compositor, a, b *ddClient, ptA, ptB [2]int, stop func()) {
	c, path, stop := startCompositor(t)
	a = newDDClient(t, c, path, idFirst, 120, 80)
	b = newDDClient(t, c, path, idFirst+10, 120, 80)
	var wa, wb Rect
	var n int
	c.Do(func() {
		if n = len(c.windows); n != 2 {
			return
		}
		wa, wb = c.windows[0].contentRect(), c.windows[1].contentRect()
		if wa.X0 > wb.X0 { // the first window opened is the one further left
			wa, wb = wb, wa
		}
	})
	if n != 2 {
		t.Fatalf("%d windows", n)
	}
	// the second window is placed one cascade step further; find points that
	// belong to one window only
	ptA = [2]int{wa.X0 + 5, wa.Y0 + 5}
	ptB = [2]int{wb.X1 - 5, wb.Y1 - 5}
	return
}

func TestDragAndDropBetweenClients(t *testing.T) {
	c, a, b, ptA, ptB, stop := ddSetup(t)
	defer stop()
	defer a.tc.close()
	defer b.tc.close()

	press := func() uint32 {
		c.PointerMotion(ptA[0], ptA[1])
		c.PointerButton(BtnLeft, true)
		var serial uint32
		c.Do(func() { serial = c.seat.btnSerial })
		return serial
	}
	startDrag := func(serial uint32, mimes ...string) {
		var m wire
		m.msg(idDdm, 0, uint32(idSrc)) // create_data_source
		for _, mt := range mimes {
			m.msg(idSrc, 0, mt)
		}
		m.msg(idSrc, 2, uint32(actCopy|actMove)) // set_actions
		m.msg(idDev, 0, uint32(idSrc), a.surf, uint32(0), serial)
		a.tc.write(m.b)
		a.tc.roundtrip()
		b.tc.roundtrip()
	}

	// A drags text over B; B accepts and chooses copy; the drop and the finish arrive
	serial := press()
	startDrag(serial, "text/plain")
	if len(a.tc.errs)+len(b.tc.errs) > 0 {
		t.Fatalf("protocol errors %v %v", a.tc.errs, b.tc.errs)
	}
	if n := a.events(idSrc, 2); n != 0 {
		t.Fatalf("the drag was cancelled at once")
	}
	c.PointerMotion(ptB[0], ptB[1])
	b.tc.roundtrip()
	if b.events(idDev, evEnter) != 1 {
		t.Fatalf("target got %d enter events", b.events(idDev, evEnter))
	}
	enter := b.last(idDev, evEnter)
	offer := binary.LittleEndian.Uint32(enter[16:])
	if offer < 0xff000000 {
		t.Fatalf("offer id %x", offer)
	}
	var m wire
	m.msg(offer, 0, binary.LittleEndian.Uint32(enter), "text/plain") // accept
	m.msg(offer, 4, uint32(actCopy|actMove), uint32(actCopy))        // set_actions
	b.tc.write(m.b)
	b.tc.roundtrip()
	a.tc.roundtrip()
	if a.events(idSrc, 0) == 0 {
		t.Error("source got no target event")
	}
	if got := a.last(idSrc, 5); got == nil || binary.LittleEndian.Uint32(got) != actCopy {
		t.Errorf("source action %v", got)
	}
	c.PointerMotion(ptB[0]-3, ptB[1]-3)
	b.tc.roundtrip()
	if b.events(idDev, evMotion) == 0 {
		t.Error("no motion in the target")
	}
	c.PointerButton(BtnLeft, false)
	b.tc.roundtrip()
	a.tc.roundtrip()
	if b.events(idDev, evDrop) != 1 || a.events(idSrc, 3) != 1 {
		t.Fatalf("drop events: target %d, source %d", b.events(idDev, evDrop), a.events(idSrc, 3))
	}
	// the receiver asks for the data and finishes
	r, w, _ := os.Pipe()
	var rq wire
	rq.msg(offer, 1, "text/plain")
	b.tc.write(rq.b, int(w.Fd()))
	var fin wire
	fin.msg(offer, 3)
	b.tc.write(fin.b)
	b.tc.roundtrip()
	a.tc.roundtrip()
	w.Close()
	r.Close()
	if a.events(idSrc, 1) != 1 {
		t.Error("the source was not asked to send")
	}
	if a.events(idSrc, 4) != 1 || a.events(idSrc, 2) != 0 {
		t.Errorf("finished %d, cancelled %d", a.events(idSrc, 4), a.events(idSrc, 2))
	}
	if len(a.tc.errs)+len(b.tc.errs) > 0 {
		t.Fatalf("protocol errors %v %v", a.tc.errs, b.tc.errs)
	}
	c.Do(func() {
		if c.seat.drag != nil {
			t.Error("drag state left")
		}
	})
}

func TestDragWithoutAcceptIsCancelled(t *testing.T) {
	c, a, b, ptA, ptB, stop := ddSetup(t)
	defer stop()
	defer a.tc.close()
	defer b.tc.close()
	c.PointerMotion(ptA[0], ptA[1])
	c.PointerButton(BtnLeft, true)
	var serial uint32
	c.Do(func() { serial = c.seat.btnSerial })
	var m wire
	m.msg(idDdm, 0, uint32(idSrc))
	m.msg(idSrc, 0, "text/plain")
	m.msg(idDev, 0, uint32(idSrc), a.surf, uint32(0), serial)
	a.tc.write(m.b)
	a.tc.roundtrip()
	c.PointerMotion(ptB[0], ptB[1])
	b.tc.roundtrip()
	if b.events(idDev, evEnter) != 1 {
		t.Fatal("no enter")
	}
	c.PointerButton(BtnLeft, false) // nobody accepted
	a.tc.roundtrip()
	b.tc.roundtrip()
	if a.events(idSrc, 2) != 1 {
		t.Errorf("cancelled %d times", a.events(idSrc, 2))
	}
	if b.events(idDev, evDrop) != 0 || b.events(idDev, evLeave) == 0 {
		t.Errorf("target: %d drops, %d leaves", b.events(idDev, evDrop), b.events(idDev, evLeave))
	}
}

func TestDragNeedsTheButtonSerial(t *testing.T) {
	c, a, b, ptA, _, stop := ddSetup(t)
	defer stop()
	defer a.tc.close()
	defer b.tc.close()
	c.PointerMotion(ptA[0], ptA[1])
	// no button is down: a drag cannot start
	var m wire
	m.msg(idDdm, 0, uint32(idSrc))
	m.msg(idSrc, 0, "text/plain")
	m.msg(idDev, 0, uint32(idSrc), a.surf, uint32(0), uint32(1))
	a.tc.write(m.b)
	a.tc.roundtrip()
	if a.events(idSrc, 2) != 1 {
		t.Fatalf("a drag without a pressed button was not refused (cancelled %d)", a.events(idSrc, 2))
	}
	// button down but the serial is wrong (a client cannot start a drag out of the blue)
	c.PointerButton(BtnLeft, true)
	var m2 wire
	m2.msg(idDdm, 0, uint32(idSrc+1))
	m2.msg(idSrc+1, 0, "text/plain")
	m2.msg(idDev, 0, uint32(idSrc+1), a.surf, uint32(0), uint32(4242))
	a.tc.write(m2.b)
	a.tc.roundtrip()
	if a.events(idSrc+1, 2) != 1 {
		t.Fatalf("a drag with a wrong serial was not refused")
	}
	c.Do(func() {
		if c.seat.drag != nil {
			t.Error("drag state left")
		}
	})
	if len(a.tc.errs)+len(b.tc.errs) > 0 {
		t.Fatalf("protocol errors %v %v", a.tc.errs, b.tc.errs)
	}
}

func TestDragEndsWhenTheSourceClientGoes(t *testing.T) {
	c, a, b, ptA, ptB, stop := ddSetup(t)
	defer stop()
	defer b.tc.close()
	c.PointerMotion(ptA[0], ptA[1])
	c.PointerButton(BtnLeft, true)
	var serial uint32
	c.Do(func() { serial = c.seat.btnSerial })
	var m wire
	m.msg(idDdm, 0, uint32(idSrc))
	m.msg(idSrc, 0, "text/plain")
	m.msg(idDev, 0, uint32(idSrc), a.surf, uint32(0), serial)
	a.tc.write(m.b)
	a.tc.roundtrip()
	c.PointerMotion(ptB[0], ptB[1])
	b.tc.roundtrip()
	a.tc.close()
	settleClients(c, 1)
	c.Do(func() {
		if c.seat.drag != nil {
			t.Error("the drag outlived its source client")
		}
	})
	// the pointer works again
	c.PointerButton(BtnLeft, false)
	c.PointerMotion(ptB[0]-2, ptB[1]-2)
	b.tc.roundtrip()
}

// settleClients waits until at most want clients are left. The compositor
// learns that a client went when it reads the closed socket, which under load
// can be later than any number of round trips of its loop: wait by the clock.
func settleClients(c *Compositor, want int) {
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if cl, _, _, _ := c.Counts(); cl <= want {
			c.Do(func() {})
			return
		}
	}
}
