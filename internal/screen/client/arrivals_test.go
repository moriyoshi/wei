package client

import (
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

// at is a time for Arrive: ms after the recorder began.
func at(ms float64) int64 { return int64(ms*1e6) + 1 }

func TestArrivalsAreOffUntilTurnedOn(t *testing.T) {
	a := NewArrivals()
	if a.Now() != 0 {
		t.Fatal("a stamp while off")
	}
	a.Arrive(at(1), 100)
	a.Message(spice.MsgDisplayDrawCopy)
	m := map[string]int64{}
	a.Report(m)
	if m["arr:on"] != 0 || len(m) != 1 {
		t.Fatalf("an off recorder reports only that it is off: %v", m)
	}
	a.SetOn(true)
	if a.Now() == 0 {
		t.Fatal("no stamp while on")
	}
	a.Report(m)
	if m["arr:on"] != 1 || m["arr:chunks"] != 0 {
		t.Fatalf("what came before was kept: %v", m)
	}
}

func TestArrivalGapsAreCountedAndStillPausesAreNot(t *testing.T) {
	a := NewArrivals()
	a.SetOn(true)
	// 16 ms apart, then one 60 ms, one 120 ms, and a 3 s pause
	ts := []float64{0, 16, 32, 48, 108, 124, 244, 3244, 3260}
	for _, x := range ts {
		a.Arrive(at(x), 1000)
	}
	m := map[string]int64{}
	a.Report(m)
	if m["arr:chunks"] != 9 || m["arr:bytes"] != 9000 {
		t.Fatalf("%v", m)
	}
	if m["arr:over33"] != 2 || m["arr:over50"] != 2 || m["arr:over100"] != 1 || m["arr:idle"] != 1 {
		t.Fatalf("gap counts: %v", m)
	}
	if m["arr:gapMaxUs"] != 120000 || m["arr:gapP50us"] != 16000 {
		t.Fatalf("gaps: %v", m)
	}
}

func TestBurstsCountDrawMessagesAndNotTheOthers(t *testing.T) {
	a := NewArrivals()
	a.SetOn(true)
	// a burst of three messages 1 ms apart carrying 5 draws and a ping, then another of one with 1 draw
	for i, x := range []float64{0, 1, 2} {
		a.Arrive(at(x), 100)
		_ = i
	}
	for i := 0; i < 5; i++ {
		a.Message(spice.MsgDisplayDrawFill)
	}
	a.Message(spice.MsgPing)
	a.Message(spice.MsgDisplayMark)
	a.Arrive(at(50), 100)
	a.Message(spice.MsgDisplayCopyBits)
	a.Arrive(at(100), 100) // ends the second burst
	m := map[string]int64{}
	a.Report(m)
	if m["arr:draws"] != 6 || m["arr:others"] != 2 {
		t.Fatalf("%v", m)
	}
	if m["arr:burstP50"] != 1 || m["arr:burstP95"] != 5 {
		t.Fatalf("bursts: %v", m)
	}
}

func TestArrivalToPaintIsFromTheBurstThatCarriedTheChange(t *testing.T) {
	a := NewArrivals()
	a.SetOn(true)
	a.Arrive(a.Now(), 10)
	a.Message(spice.MsgDisplayDrawCopy)
	a.Message(spice.MsgDisplayDrawCopy) // the same change, taken once
	time.Sleep(20 * time.Millisecond)
	a.Painted()
	a.Painted() // nothing new: not counted
	m := map[string]int64{}
	a.Report(m)
	if m["arr:toPaintN"] != 1 || m["arr:toPaintP50us"] < 15000 || m["arr:toPaintP50us"] > 500000 {
		t.Fatalf("%v", m)
	}
}

func TestTurningItOnAgainStartsOver(t *testing.T) {
	a := NewArrivals()
	a.SetOn(true)
	a.Arrive(a.Now(), 10)
	a.SetOn(false)
	a.SetOn(true)
	m := map[string]int64{}
	a.Report(m)
	if m["arr:chunks"] != 0 {
		t.Fatalf("%v", m)
	}
	a.Arrive(a.Now(), 10)
	a.Reset()
	a.Report(m)
	if m["arr:chunks"] != 0 {
		t.Fatalf("reset: %v", m)
	}
}

func TestEveryDrawTypeIsADrawAndPingsAreNot(t *testing.T) {
	for _, typ := range []uint16{spice.MsgDisplayDrawFill, spice.MsgDisplayDrawCopy, spice.MsgDisplayCopyBits, spice.MsgDisplayStreamData, spice.MsgDisplayDrawComposite} {
		if !IsDrawMessage(typ) {
			t.Errorf("%d is not a draw", typ)
		}
	}
	for _, typ := range []uint16{spice.MsgPing, spice.MsgSetAck, spice.MsgDisplayMark, spice.MsgDisplayMonitorsConfig, spice.MsgDisplaySurfaceCreate} {
		if IsDrawMessage(typ) {
			t.Errorf("%d is a draw", typ)
		}
	}
}
