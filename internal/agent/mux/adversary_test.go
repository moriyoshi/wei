package mux

import (
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"
)

// A guest that stops reading the session's pipe (so the writer is stuck in
// Write) and keeps sending pings must not make the host queue a pong for
// each of them without bound.
func TestPingFloodWithAStuckWriterStaysBounded(t *testing.T) {
	s, r := rawServer(t, Config{PingEvery: time.Hour, PingTimeout: time.Hour}, okHello)
	ping := make([]byte, 8)
	for i := 0; i < 20000; i++ {
		r.write(byte(tPing), 0, ping)
	}
	s.mu.Lock()
	n := len(s.ctrl)
	s.mu.Unlock()
	if n > 16 {
		t.Fatalf("%d pongs queued for a peer that reads nothing", n)
	}
}

// A guest that never reads but keeps the session "alive" with pings must not
// hold a stream's Close, or the session, forever: a write that makes no
// progress for PingTimeout ends the session.
func TestStuckWriterWithAChattyPeerEndsTheSession(t *testing.T) {
	s, r := rawServer(t, Config{PingEvery: 20 * time.Millisecond, PingTimeout: 200 * time.Millisecond}, okHello)
	st, err := s.Open(ctx5(t), "x")
	if err != nil {
		t.Fatal(err)
	}
	if f, err := r.read(); err != nil || f.typ != tOpen {
		t.Fatal(f.typ, err)
	}
	go func() { // from here on the peer reads nothing, and pings now and then
		for {
			select {
			case <-s.Done():
				return
			default:
			}
			r.write(byte(tPing), 0, make([]byte, 8))
			time.Sleep(10 * time.Millisecond)
		}
	}()
	st.Write([]byte("hello")) // queued; the writer will block in the pipe
	closed := make(chan struct{})
	go func() { st.Close(); close(closed) }()
	select {
	case <-s.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("the session survived a peer that reads nothing")
	}
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("Close of a stream is stuck")
	}
}

// A guest that reads slowly but steadily is not a stuck guest: the session
// lives, and the data arrives.
func TestSlowButMovingReaderSurvives(t *testing.T) {
	s, r := rawServer(t, Config{PingEvery: 50 * time.Millisecond, PingTimeout: 400 * time.Millisecond, MaxFrame: 1000}, func(h Hello) Hello {
		return Hello{Proto: 1, Nonce: h.Nonce, MaxFrame: 1000, Window: 1 << 20, MaxStreams: 4}
	})
	st, err := s.Open(ctx5(t), "x")
	if err != nil {
		t.Fatal(err)
	}
	total := 60 << 10
	go func() { st.Write(make([]byte, total)) }()
	got := 0
	deadline := time.Now().Add(20 * time.Second)
	for got < total && time.Now().Before(deadline) {
		f, err := r.read()
		if err != nil {
			t.Fatalf("after %d bytes: %v", got, err)
		}
		switch f.typ {
		case tData:
			got += len(f.payload)
			time.Sleep(10 * time.Millisecond) // 100 KB/s: slow, and a frame is far below the limit
		case tPing:
			r.write(byte(tPong), 0, f.payload)
		}
		select {
		case <-s.Done():
			t.Fatalf("the session ended after %d bytes: %v", got, s.Err())
		default:
		}
	}
	if got < total {
		t.Fatalf("only %d of %d bytes", got, total)
	}
}

// Refusals provoked by a flood of opens are bounded too.
func TestOpenFloodToAPeerThatDoesNotReadEndsTheSession(t *testing.T) {
	a, b := net.Pipe()
	srvc := make(chan *Session, 1)
	go func() {
		s, _ := Server(a, a, a, Config{MaxStreams: 1, PingEvery: time.Hour, PingTimeout: time.Hour})
		srvc <- s
	}()
	r := &raw{t, b}
	t.Cleanup(func() { a.Close(); b.Close() })
	pl, _ := json.Marshal(Hello{Proto: 1, Nonce: "0123456789abcdef", MaxFrame: 1000, Window: 4000, MaxStreams: 4})
	r.write(byte(tHello), 0, pl)
	if f, err := r.read(); err != nil || f.typ != tHello {
		t.Fatal(f.typ, err)
	}
	s := <-srvc
	if s == nil {
		t.Fatal("no session")
	}
	go func() { // never reads again
		for id := uint32(1); ; id += 2 {
			select {
			case <-s.Done():
				return
			default:
			}
			r.c.SetWriteDeadline(time.Now().Add(2 * time.Second))
			if _, err := r.c.Write(appendFrame(nil, tOpen, id, []byte("x"))); err != nil {
				return
			}
		}
	}()
	select {
	case <-s.Done():
		if err := s.Err(); err == nil || !strings.Contains(err.Error(), "control frames") {
			t.Fatalf("ended for another reason: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the session survived an open flood to a peer that reads nothing")
	}
}

func TestHelloWithATinyFrameSizeIsRefused(t *testing.T) {
	s, _ := rawServer(t, Config{HelloTimeout: time.Second}, func(h Hello) Hello {
		return Hello{Proto: 1, Nonce: h.Nonce, MaxFrame: 100, Window: 4000, MaxStreams: 4}
	})
	if s != nil {
		t.Fatal("a hello asking for 100-byte frames was accepted")
	}
}

func TestStreamIdsAreNotAllowedToWrap(t *testing.T) {
	cli, srv := pair(t, Config{}, Config{})
	_ = srv
	cli.mu.Lock()
	cli.nextID = maxClientStreamID + 1
	cli.mu.Unlock()
	if _, err := cli.Open(ctx5(t), "x"); err == nil {
		t.Fatal("an Open went through at the end of the id space")
	}
	select {
	case <-cli.Done():
	case <-time.After(time.Second):
		t.Fatal("the session did not end before the ids wrapped")
	}
}
