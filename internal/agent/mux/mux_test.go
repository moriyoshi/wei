package mux

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func pair(t testing.TB, cc, sc Config) (*Session, *Session) {
	t.Helper()
	a, b := net.Pipe()
	var srv *Session
	var serr error
	done := make(chan struct{})
	go func() { srv, serr = Server(b, b, b, sc); close(done) }()
	cli, err := Client(a, a, a, cc)
	if err != nil {
		t.Fatal(err)
	}
	<-done
	if serr != nil {
		t.Fatal(serr)
	}
	t.Cleanup(func() { cli.Close(); srv.Close() })
	return cli, srv
}

func ctx5(t testing.TB) context.Context {
	c, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	return c
}

// serveEcho echoes every stream.
func serveEcho(srv *Session) {
	go func() {
		for {
			st, _, err := srv.Accept(context.Background())
			if err != nil {
				return
			}
			go func() { io.Copy(st, st); st.CloseWrite(); st.Close() }()
		}
	}()
}

func TestHelloCarriesIdentity(t *testing.T) {
	cli, srv := pair(t, Config{Agent: "host"}, Config{Agent: "guest-1.2", Guest: "machine-x", Boot: "boot-7", Features: []string{"a"}})
	if cli.Peer.Agent != "guest-1.2" || cli.Peer.Guest != "machine-x" || cli.Peer.Boot != "boot-7" || len(cli.Peer.Features) != 1 {
		t.Fatalf("%+v", cli.Peer)
	}
	if srv.Peer.Agent != "host" || len(srv.Peer.Nonce) != 32 || srv.Peer.Nonce != cli.Peer.Nonce {
		t.Fatalf("%+v / %+v", srv.Peer, cli.Peer)
	}
}

func TestEchoManyStreams(t *testing.T) {
	cli, srv := pair(t, Config{}, Config{})
	serveEcho(srv)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, err := cli.Open(ctx5(t), "api")
			if err != nil {
				t.Error(err)
				return
			}
			msg := bytes.Repeat([]byte{byte('a' + i%26)}, 300<<10+i)
			go func() { st.Write(msg); st.CloseWrite() }()
			got, err := io.ReadAll(st)
			if err != nil || !bytes.Equal(got, msg) {
				t.Errorf("stream %d: %v, %d bytes of %d", i, err, len(got), len(msg))
			}
			st.Close()
		}()
	}
	wg.Wait()
	waitFor(t, func() bool { return cli.NumStreams() == 0 && srv.NumStreams() == 0 }, "streams to be forgotten")
}

func waitFor(t testing.TB, f func() bool, what string) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestTargetReachesServer(t *testing.T) {
	cli, srv := pair(t, Config{}, Config{})
	go func() { cli.Open(ctx5(t), "desktop") }()
	_, target, err := srv.Accept(ctx5(t))
	if err != nil || target != "desktop" {
		t.Fatal(target, err)
	}
}

func TestHalfClose(t *testing.T) {
	cli, srv := pair(t, Config{}, Config{})
	go func() {
		st, _, _ := srv.Accept(context.Background())
		b, _ := io.ReadAll(st) // until the client's fin
		st.Write(append([]byte("got:"), b...))
		st.CloseWrite()
	}()
	st, _ := cli.Open(ctx5(t), "x")
	st.Write([]byte("hello"))
	st.CloseWrite()
	got, err := io.ReadAll(st)
	if err != nil || string(got) != "got:hello" {
		t.Fatalf("%q %v", got, err)
	}
}

func TestResetByClose(t *testing.T) {
	cli, srv := pair(t, Config{}, Config{})
	st, _ := cli.Open(ctx5(t), "x")
	sst, _, _ := srv.Accept(ctx5(t))
	st.Close()
	_, err := io.ReadAll(sst)
	if err == nil || errors.Is(err, io.EOF) {
		t.Fatalf("the peer should see a reset, got %v", err)
	}
	if _, err := st.Write([]byte("x")); err == nil {
		t.Fatal("write after close")
	}
}

func TestOpenWaitsForASlot(t *testing.T) {
	cli, srv := pair(t, Config{}, Config{MaxStreams: 2})
	var sts []*Stream
	for i := 0; i < 2; i++ {
		st, err := cli.Open(ctx5(t), "x")
		if err != nil {
			t.Fatal(err)
		}
		sts = append(sts, st)
	}
	got := make(chan error, 1)
	go func() { _, err := cli.Open(ctx5(t), "x"); got <- err }()
	select {
	case err := <-got:
		t.Fatalf("third open did not wait: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	_ = srv
	sts[0].Close()
	select {
	case err := <-got:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("third open never went through")
	}
	// a cancelled wait returns
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := cli.Open(ctx, "x"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("%v", err)
	}
}

func TestGoodbyeSaysWhy(t *testing.T) {
	cli, srv := pair(t, Config{}, Config{})
	cli.Goodbye(ByeHalting, "machine going down")
	select {
	case <-srv.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("server did not end")
	}
	b := srv.Bye()
	if b == nil || b.Reason != ByeHalting || b.Text != "machine going down" {
		t.Fatalf("%+v", b)
	}
	if srv.Err() != nil {
		t.Fatalf("a goodbye is not an error: %v", srv.Err())
	}
}

func TestLostPipeIsAnErrorWithoutGoodbye(t *testing.T) {
	cli, srv := pair(t, Config{}, Config{})
	cli.Close()
	<-srv.Done()
	if srv.Bye() != nil {
		t.Fatal("no goodbye was sent")
	}
}

func TestDeadlines(t *testing.T) {
	cli, srv := pair(t, Config{}, Config{})
	go srv.Accept(context.Background())
	st, _ := cli.Open(ctx5(t), "x")
	st.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	start := time.Now()
	_, err := st.Read(make([]byte, 10))
	if !errors.Is(err, os.ErrDeadlineExceeded) || time.Since(start) > 2*time.Second {
		t.Fatalf("%v after %s", err, time.Since(start))
	}
	st.SetReadDeadline(time.Time{})
	st.SetWriteDeadline(time.Now().Add(50 * time.Millisecond))
	// fill the peer's window: the reader never reads
	big := make([]byte, 4<<20)
	_, err = st.Write(big)
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("write: %v", err)
	}
}

// One stuck reader holds up only its own stream; a huge copy goes on, and a
// typing terminal keeps a bounded delay. This is the head-of-line test.
func TestStuckReaderBulkAndTyping(t *testing.T) {
	cli, srv := pair(t, Config{}, Config{})
	bulk := int64(1 << 30)
	if testing.Short() {
		bulk = 128 << 20
	}
	var stuckAccepted = make(chan struct{})
	go func() {
		for {
			st, target, err := srv.Accept(context.Background())
			if err != nil {
				return
			}
			switch target {
			case "stuck": // never reads
				close(stuckAccepted)
				_ = st
			case "bulk": // a sink that counts
				go func() {
					h := sha256.New()
					n, _ := io.Copy(h, st)
					st.Write([]byte{byte(n >> 20)}) // proof it arrived: size in MiB (low byte)
					st.CloseWrite()
				}()
			case "term": // echo
				go func() { io.Copy(st, st); st.Close() }()
			}
		}
	}()
	stuck, _ := cli.Open(ctx5(t), "stuck")
	<-stuckAccepted
	stuckDone := make(chan error, 1)
	go func() { _, err := stuck.Write(make([]byte, 8<<20)); stuckDone <- err }()

	bs, _ := cli.Open(ctx5(t), "bulk")
	bulkDone := make(chan error, 1)
	go func() {
		chunk := make([]byte, 256<<10)
		for n := int64(0); n < bulk; n += int64(len(chunk)) {
			if _, err := bs.Write(chunk); err != nil {
				bulkDone <- err
				return
			}
		}
		bs.CloseWrite()
		b := make([]byte, 1)
		_, err := io.ReadFull(bs, b)
		if err == nil && int64(b[0]) != (bulk>>20)&0xff {
			err = errors.New("the sink saw another size")
		}
		bulkDone <- err
	}()

	term, _ := cli.Open(ctx5(t), "term")
	var worst time.Duration
	buf := make([]byte, 1)
	for i := 0; i < 100; i++ {
		start := time.Now()
		term.Write([]byte{byte(i)})
		if _, err := io.ReadFull(term, buf); err != nil || buf[0] != byte(i) {
			t.Fatalf("typing %d: %v", i, err)
		}
		worst = max(worst, time.Since(start))
		time.Sleep(5 * time.Millisecond)
		select {
		case err := <-bulkDone:
			if err != nil {
				t.Fatal(err)
			}
			bulkDone <- nil
		default:
		}
	}
	t.Logf("worst typing round trip while a bulk copy ran: %s", worst)
	if worst > 500*time.Millisecond {
		t.Fatalf("typing waited %s", worst)
	}
	select {
	case err := <-bulkDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(120 * time.Second):
		t.Fatal("the bulk copy did not finish while another stream was stuck")
	}
	select {
	case err := <-stuckDone:
		t.Fatalf("the stuck stream's write ended: %v", err)
	default: // still blocked on its own credit, as it must be
	}
	if cli.NumStreams() < 1 {
		t.Fatal("session lost its streams")
	}
}

// raw helpers: a hand-made peer.
type raw struct {
	t testing.TB
	c net.Conn
}

func (r *raw) write(typ byte, stream uint32, payload []byte) {
	var h [headerLen]byte
	h[0] = typ
	binary.LittleEndian.PutUint32(h[1:], stream)
	binary.LittleEndian.PutUint32(h[5:], uint32(len(payload)))
	r.c.Write(append(h[:], payload...))
}

func (r *raw) read() (frame, error) {
	var h [headerLen]byte
	return readFrame(r.c, &h, 1<<20)
}

// rawServer makes a client session talk to a hand-made server.
func rawServer(t testing.TB, cc Config, hello func(Hello) Hello) (*Session, *raw) {
	t.Helper()
	a, b := net.Pipe()
	r := &raw{t, b}
	t.Cleanup(func() { a.Close(); b.Close() })
	res := make(chan *Session, 1)
	errc := make(chan error, 1)
	go func() {
		s, err := Client(a, a, a, cc)
		res <- s
		errc <- err
	}()
	f, err := r.read()
	if err != nil || f.typ != tHello {
		t.Fatal(err, f.typ)
	}
	var h Hello
	json.Unmarshal(f.payload, &h)
	h = hello(h)
	pl, _ := json.Marshal(h)
	r.write(byte(tHello), 0, pl)
	s := <-res
	if err := <-errc; err != nil {
		return nil, r
	}
	t.Cleanup(func() { s.Close() })
	return s, r
}

func okHello(h Hello) Hello {
	return Hello{Proto: 1, Nonce: h.Nonce, MaxFrame: 1000, Window: 4000, MaxStreams: 4}
}

func expectEnd(t *testing.T, s *Session, substr string) {
	t.Helper()
	select {
	case <-s.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the session did not end")
	}
	if substr != "" && (s.Err() == nil || !bytes.Contains([]byte(s.Err().Error()), []byte(substr))) {
		t.Fatalf("error %v, want %q", s.Err(), substr)
	}
}

func TestHelloOfAnotherSessionIsRefused(t *testing.T) {
	s, _ := rawServer(t, Config{}, func(h Hello) Hello { h = okHello(h); h.Nonce = "0123456789abcdef"; return h })
	if s != nil {
		t.Fatal("accepted")
	}
}

func TestHelloLimitsOutOfRange(t *testing.T) {
	s, _ := rawServer(t, Config{}, func(h Hello) Hello { h = okHello(h); h.Window = 1 << 40; return h })
	if s != nil {
		t.Fatal("accepted")
	}
}

func TestUnknownFramesAreSkippedOrFatal(t *testing.T) {
	s, r := rawServer(t, Config{}, okHello)
	r.write(0x55, 0, []byte("future")) // unknown, not critical: skipped
	r.write(0x55, 7, []byte{1, 2, 3})  // also with a stream id nobody has
	r.write(byte(tPing), 0, make([]byte, 8))
	f, err := r.read()
	if err != nil || f.typ != tPong {
		t.Fatalf("the session should still answer: %v %v", f.typ, err)
	}
	select {
	case <-s.Done():
		t.Fatal("ended on an unknown non-critical frame")
	default:
	}
	r.write(0x55|criticalBit, 0, nil)
	expectEnd(t, s, "critical")
}

func TestPeerViolations(t *testing.T) {
	cases := map[string]func(r *raw){
		"data beyond credit": func(r *raw) {
			r.write(byte(tData), 1, make([]byte, 900))
			r.write(byte(tData), 1, make([]byte, 900))
			r.write(byte(tData), 1, make([]byte, 900))
			r.write(byte(tData), 1, make([]byte, 900))
			r.write(byte(tData), 1, make([]byte, 900))
		},
		"frame too big":    func(r *raw) { r.write(byte(tData), 1, make([]byte, 70000)) },
		"unknown stream":   func(r *raw) { r.write(byte(tData), 99, []byte("x")) },
		"stream zero data": func(r *raw) { r.write(byte(tData), 0, []byte("x")) },
		"second hello":     func(r *raw) { r.write(byte(tHello), 0, []byte("{}")) },
		"credit too much": func(r *raw) {
			var p [4]byte
			binary.LittleEndian.PutUint32(p[:], 5000)
			r.write(byte(tCredit), 1, p[:])
		},
		"bad ping":     func(r *raw) { r.write(byte(tPing), 0, []byte{1}) },
		"server opens": func(r *raw) { r.write(byte(tOpen), 2, []byte("x")) },
		"bad goodbye":  func(r *raw) { r.write(byte(tGoodbye), 0, []byte{1}) },
	}
	for name, f := range cases {
		t.Run(name, func(t *testing.T) {
			s, r := rawServer(t, Config{MaxFrame: 1000, Window: 3000}, okHello)
			if _, err := s.Open(ctx5(t), "x"); err != nil {
				t.Fatal(err)
			}
			if fr, err := r.read(); err != nil || fr.typ != tOpen {
				t.Fatal(fr.typ, err)
			}
			go f(r)
			expectEnd(t, s, "")
			if !errors.Is(s.Err(), ErrProtocol) {
				t.Fatalf("%v", s.Err())
			}
		})
	}
}

func TestSilentPeerTimesOut(t *testing.T) {
	s, _ := rawServer(t, Config{PingEvery: 20 * time.Millisecond, PingTimeout: 150 * time.Millisecond}, okHello)
	// the raw peer never reads or answers
	start := time.Now()
	expectEnd(t, s, "silent")
	if time.Since(start) > 3*time.Second {
		t.Fatal("too slow")
	}
}

func TestIdleSessionStaysAlive(t *testing.T) {
	cfg := Config{PingEvery: 20 * time.Millisecond, PingTimeout: 200 * time.Millisecond}
	cli, srv := pair(t, cfg, cfg)
	time.Sleep(700 * time.Millisecond)
	select {
	case <-cli.Done():
		t.Fatal(cli.Err())
	case <-srv.Done():
		t.Fatal(srv.Err())
	default:
	}
}

func TestHelloTimeout(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	_, err := Client(a, a, a, Config{HelloTimeout: 100 * time.Millisecond})
	if err == nil {
		t.Fatal("no error")
	}
	go io.Copy(io.Discard, b)
}

func TestServerRefusesStreamsBeyondItsLimit(t *testing.T) {
	// A client that ignores the limit gets a reset for the extra stream, not a dead session.
	a, b := net.Pipe()
	var srv *Session
	done := make(chan struct{})
	go func() { srv, _ = Server(b, b, b, Config{MaxStreams: 1}); close(done) }()
	r := &raw{t, a}
	pl, _ := json.Marshal(Hello{Proto: 1, Nonce: "0123456789abcdef", MaxFrame: 1000, Window: 4000, MaxStreams: 4})
	r.write(byte(tHello), 0, pl)
	r.read()
	<-done
	defer srv.Close()
	r.write(byte(tOpen), 1, []byte("a"))
	r.write(byte(tOpen), 3, []byte("b"))
	f, err := r.read()
	if err != nil || f.typ != tReset || f.stream != 3 {
		t.Fatalf("%+v %v", f, err)
	}
	if srv.NumStreams() != 1 {
		t.Fatal(srv.NumStreams())
	}
}

func TestCountersStayBounded(t *testing.T) {
	// The receiver never holds more than window bytes per stream.
	cli, srv := pair(t, Config{Window: 64 << 10}, Config{Window: 64 << 10})
	var maxBuf atomic.Int64
	go func() {
		st, _, _ := srv.Accept(context.Background())
		time.Sleep(300 * time.Millisecond)
		srv.mu.Lock()
		maxBuf.Store(int64(len(st.rbuf)))
		srv.mu.Unlock()
		io.Copy(io.Discard, st)
	}()
	st, _ := cli.Open(ctx5(t), "x")
	go func() { st.Write(make([]byte, 5<<20)); st.CloseWrite() }()
	time.Sleep(600 * time.Millisecond)
	if v := maxBuf.Load(); v > 64<<10 || v == 0 {
		t.Fatalf("buffered %d", v)
	}
}

// Done tells code that is not reading (it is blocked writing somewhere else)
// that the peer closed the stream, and does not fire on a Close of this side.
func TestStreamDoneFiresWhenThePeerResets(t *testing.T) {
	cli, srv := pair(t, Config{}, Config{})
	c, s := ctx5(t), (*Stream)(nil)
	st, err := cli.Open(c, "x")
	if err != nil {
		t.Fatal(err)
	}
	if s, _, err = srv.Accept(c); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.Done():
		t.Fatal("Done before anything happened")
	case <-time.After(50 * time.Millisecond):
	}
	st.Close() // a reset: nothing was finished
	select {
	case <-s.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("Done did not fire after the peer closed")
	}
}

// Two ends that ask after the same silence ask together, and each answers the other's question: with 20 idle machines that doubled the frames
// that Incus carried for nothing. With another value at each end the one with the shorter value asks and the other only answers; the
// liveness of both is the same (each hears the other's frames within the shorter time).
func TestOnlyTheEndWithTheShorterPingValueAsks(t *testing.T) {
	cli, srv := pair(t, Config{PingEvery: 100 * time.Millisecond, PingTimeout: 3 * time.Second}, Config{PingEvery: 700 * time.Millisecond, PingTimeout: 3 * time.Second})
	time.Sleep(1800 * time.Millisecond)
	if cli.PingsSent() < 4 {
		t.Errorf("the host end asked %d times", cli.PingsSent())
	}
	if srv.PingsSent() != 0 {
		t.Errorf("the guest end asked %d times while it was asked", srv.PingsSent())
	}
	select {
	case <-cli.Done():
		t.Fatal(cli.Err())
	case <-srv.Done():
		t.Fatal(srv.Err())
	default:
	}
	if cli.PingEvery() != 100*time.Millisecond || srv.PingEvery() != 700*time.Millisecond {
		t.Errorf("%v %v", cli.PingEvery(), srv.PingEvery())
	}

	// The same value at both ends: both ask.
	cli2, srv2 := pair(t, Config{PingEvery: 100 * time.Millisecond, PingTimeout: 3 * time.Second}, Config{PingEvery: 100 * time.Millisecond, PingTimeout: 3 * time.Second})
	time.Sleep(900 * time.Millisecond)
	if cli2.PingsSent() == 0 || srv2.PingsSent() == 0 {
		t.Errorf("with one value the ends asked %d and %d times", cli2.PingsSent(), srv2.PingsSent())
	}
}

// The values of a Linux machine, and the guest's side of them: the host asks first and the guest does not ask while it is asked; a
// Windows machine keeps the 5 s of both ends.
func TestPingValuesLeaveTheGuestToAnswer(t *testing.T) {
	if PingHost >= PingGuest {
		t.Fatalf("the guest (%v) would ask before the host (%v)", PingGuest, PingHost)
	}
	c := Config{}
	c.defaults()
	if PingHost >= c.PingTimeout || PingGuest >= c.PingTimeout {
		t.Fatalf("a ping every %v and %v is too slow for a session lost after %v", PingHost, PingGuest, c.PingTimeout)
	}
	// What the host asks every PingHost, the guest has heard well before its own PingGuest, with room for the tick (1 s) and a slow answer.
	if PingGuest-PingHost < 2*time.Second {
		t.Errorf("%v and %v leave no room: the guest would ask when the host's question is late", PingHost, PingGuest)
	}
}
