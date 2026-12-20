package screensession

import (
	"context"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

// slowConn is a WebSocket whose writes take their time: a browser's connection that does not keep up.
type slowConn struct {
	*fakeConn
	delay time.Duration
}

func (c slowConn) Write(ctx context.Context, b []byte) error {
	time.Sleep(c.delay)
	return c.fakeConn.Write(ctx, b)
}

// serveWith is serve for a connection of the test's own.
func serveWith(t *testing.T, s *Session, c Conn) func() {
	t.Helper()
	ch, err := s.Reserve()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { ch.Serve(context.Background(), c); close(done) }()
	return func() {
		t.Helper()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("Serve did not return")
		}
	}
}

// echo sends a message and waits for the screen's echo of it.
func echo(t *testing.T, c *fakeConn, msg string) {
	t.Helper()
	c.send(t, []byte(msg))
	select {
	case <-c.out:
	case <-time.After(5 * time.Second):
		t.Fatal("no echo")
	}
}

// statsOf waits until the relay has recorded n chunks (a chunk is noted just after it is written) and returns the numbers.
func statsOf(t *testing.T, s *Session, n int64) (st api.ScreenRelayStats) {
	t.Helper()
	eventually(t, "the chunks to be recorded", func() bool { st = s.RelayStats(false); return st.Chunks >= n })
	return st
}

// ask starts the recording. A read that was already waiting was begun when it was off, so the chunk it
// gets is not recorded: one is sent to be that chunk.
func ask(t *testing.T, s *Session, c *fakeConn) {
	t.Helper()
	s.RelayStats(false)
	echo(t, c, "warm-up")
}

func displayChannel(t *testing.T) (*Session, *fakeConn, func()) {
	t.Helper()
	m := New(fast())
	s, _, _ := open(t, m, "")
	c, wait := serve(t, s)
	c.send(t, link(spice.ChannelDisplay))
	<-c.out // the link reply
	return s, c, wait
}

func TestNothingIsRecordedUntilSomebodyAsks(t *testing.T) {
	goroutines(t)
	s, c, wait := displayChannel(t)
	for i := 0; i < 5; i++ {
		echo(t, c, "before")
	}
	if s.relay.on.Load() {
		t.Fatal("recording was on without a request")
	}
	st := s.RelayStats(false) // the first request starts it
	if !st.Collecting || st.Chunks != 0 {
		t.Fatalf("the first answer should be empty and collecting: %+v", st)
	}
	echo(t, c, "warm-up")
	for i := 0; i < 5; i++ {
		echo(t, c, "after")
	}
	if st := statsOf(t, s, 5); st.Chunks != 5 || st.BytesIn != 5*5 || st.BytesOut != 5*5 {
		t.Fatalf("%+v", st)
	}
	if st := s.RelayStats(true); st.Chunks != 0 {
		t.Fatalf("a reset should start over: %+v", st)
	}
	s.end("done")
	c.waitClosed(t)
	wait()
}

func TestRecordingStopsWhenTheAskingStops(t *testing.T) {
	goroutines(t)
	s, c, wait := displayChannel(t)
	s.relay.hold = 40 * time.Millisecond
	s.RelayStats(false)
	eventually(t, "recording to stop", func() bool { return !s.relay.on.Load() })
	echo(t, c, "the read that was waiting when it went off may be recorded")
	chunks := func() int64 { s.relay.mu.Lock(); defer s.relay.mu.Unlock(); return s.relay.chunks }
	time.Sleep(30 * time.Millisecond) // for it to be noted, if it is
	before := chunks()
	echo(t, c, "unseen")
	echo(t, c, "unseen")
	if n := chunks(); n != before {
		t.Fatalf("%d chunks were recorded while off", n-before)
	}
	// Asking again starts it again, from nothing.
	if st := s.RelayStats(false); !st.Collecting || st.Chunks != 0 {
		t.Fatalf("%+v", st)
	}
	s.end("done")
	c.waitClosed(t)
	wait()
}

// A gap at the source (the machine says nothing for a while) is a wait at the daemon's input, and the relay is quick.
func TestAGapAtTheMachineShowsAsWaits(t *testing.T) {
	goroutines(t)
	s, c, wait := displayChannel(t)
	ask(t, s, c)
	for i := 0; i < 4; i++ {
		time.Sleep(70 * time.Millisecond)
		echo(t, c, "b")
	}
	st := statsOf(t, s, 4)
	if st.WaitOver50 != 4 || st.WaitP95 < 60 || st.WaitMax < 60 {
		t.Fatalf("the machine's gaps are not in the waits: %+v", st)
	}
	if st.RelayP95 > 20 || st.SlowWrites != 0 {
		t.Fatalf("the relay should have been quick: %+v", st)
	}
	s.end("done")
	c.waitClosed(t)
	wait()
}

// A slow write to the browser is relay delay, and the waits for the machine stay short.
func TestASlowWriteShowsAsRelayDelay(t *testing.T) {
	goroutines(t)
	m := New(fast())
	s2, _, _ := open(t, m, "")
	fc2 := newConn()
	wait2 := serveWith(t, s2, slowConn{fc2, 40 * time.Millisecond})
	fc2.send(t, link(spice.ChannelDisplay))
	<-fc2.out
	ask(t, s2, fc2)
	for i := 0; i < 6; i++ {
		echo(t, fc2, "x")
	}
	st := statsOf(t, s2, 6)
	if st.RelayP95 < 35 || st.SlowWrites != 6 {
		t.Fatalf("a slow write is not in the relay delay: %+v", st)
	}
	if st.WaitOver50 != 0 {
		t.Fatalf("the daemon's own writing was counted as the machine's gap: %+v", st)
	}
	s2.end("done")
	fc2.waitClosed(t)
	wait2()
}

func TestOnlyTheDisplayChannelIsTimed(t *testing.T) {
	goroutines(t)
	m := New(fast())
	s, _, _ := open(t, m, "")
	c, wait := serve(t, s)
	c.send(t, link(spice.ChannelMain))
	<-c.out
	ask(t, s, c)
	echo(t, c, "main")
	if st := s.RelayStats(false); st.Chunks != 0 {
		t.Fatalf("the main channel was timed: %+v", st)
	}
	s.end("done")
	c.waitClosed(t)
	wait()
}

func TestRelayStatsPercentilesAndPauses(t *testing.T) {
	var r relayStats
	r.ask(false)
	r.chunk(0, time.Millisecond, 10, true, true)
	for i := 1; i <= 100; i++ {
		r.chunk(time.Duration(i)*time.Millisecond, time.Millisecond, 10, true, false)
	}
	r.chunk(3*time.Second, time.Millisecond, 10, true, false) // a still screen is not a gap
	st := r.ask(false)
	if st.WaitP50 != 50 || st.WaitP95 != 95 || st.WaitMax != 100 {
		t.Fatalf("%+v", st)
	}
	if st.WaitOver33 != 67 || st.WaitOver50 != 50 || st.WaitOver100 != 0 || st.Idle != 1 {
		t.Fatalf("%+v", st)
	}
	if st.Chunks != 102 || st.BytesIn != 1020 {
		t.Fatalf("%+v", st)
	}
}
