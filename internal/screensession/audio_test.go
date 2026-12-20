package screensession

import (
	"testing"
)

func TestPlaybackIsRelayedCountedAndOnePerSession(t *testing.T) {
	goroutines(t)
	m := New(fast())
	s, _, _ := open(t, m, "")
	c, wait := serve(t, s)
	c.send(t, link(5))
	if got := <-c.out; string(got) != "LINKOK" {
		t.Fatalf("playback refused: %q", got)
	}
	c.send(t, []byte("0123456789")) // the fake screen echoes it
	if got := <-c.out; string(got) != "0123456789" {
		t.Fatalf("not relayed: %q", got)
	}
	eventually(t, "counted", func() bool { return s.RelayStats(false).AudioBytes == 6+10 }) // the link reply and the ten bytes

	c2, wait2 := serve(t, s)
	c2.send(t, link(5))
	code, reason := c2.waitClosed(t)
	wait2()
	if code != ClosePolicy || reason != ReasonSoundTwice {
		t.Fatalf("a second sound channel: %d %q", code, reason)
	}
	s.end("")
	c.waitClosed(t)
	wait()
}

func TestRecordChannelIsNeverPassed(t *testing.T) {
	goroutines(t)
	m := New(fast())
	s, scr, _ := open(t, m, "")
	c, wait := serve(t, s)
	c.send(t, link(6)) // SPICE_CHANNEL_RECORD: a microphone
	code, reason := c.waitClosed(t)
	wait()
	if code != ClosePolicy || reason != ReasonChannelNotAllowed || scr.channels() != 0 {
		t.Fatalf("record: %d %q, %d channels reached the screen", code, reason, scr.channels())
	}
	s.end("")
}

func TestWatchHasNoSound(t *testing.T) {
	goroutines(t)
	m := New(fast())
	info, err := m.OpenWatch("o", "env", "vm", newScreen())
	if err != nil {
		t.Fatal(err)
	}
	s, _ := m.Get(info.ID, "env", "vm")
	c, wait := serve(t, s)
	c.send(t, link(5))
	code, reason := c.waitClosed(t)
	wait()
	if code != ClosePolicy || reason != ReasonChannelNotAllowed {
		t.Fatalf("%d %q", code, reason)
	}
	s.end("")
}

func TestPlaybackOverItsRateIsClosed(t *testing.T) {
	goroutines(t)
	m := New(fast())
	scr := newScreen()
	scr.flood = 32 // 2 MiB at once, in 64 KiB chunks
	info, err := m.Open("", "env", "vm", scr)
	if err != nil {
		t.Fatal(err)
	}
	s, _ := m.Get(info.ID, "env", "vm")
	c, wait := serve(t, s)
	c.send(t, link(5))
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-c.out:
			case <-done:
				return
			}
		}
	}()
	code, reason := c.waitClosed(t)
	close(done)
	wait()
	if code != ClosePolicy || reason != ReasonSoundRate {
		t.Fatalf("%d %q", code, reason)
	}
	s.end("")
}
