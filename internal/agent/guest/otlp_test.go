package guest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

func otlpSession(t *testing.T, addr string) *mux.Session {
	t.Helper()
	guestIn, hostIn := io.Pipe()
	guestOut, hostOut := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		RunMux(ctx, guestIn, nopWriteCloser{hostOut}, MuxOptions{Version: "t", OTLPAddr: addr,
			Dial: func() (net.Conn, error) { return nil, errors.New("no agent in this test") }})
		hostOut.Close()
		close(done)
	}()
	sess, err := mux.Client(guestOut, hostIn, closerOf(hostIn), mux.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if !api.HasCapability(sess.Peer.Features, api.CapOTLP) {
		t.Fatalf("the program does not offer OTLP: %v", sess.Peer.Features)
	}
	t.Cleanup(func() { sess.Close(); cancel(); <-done })
	return sess
}

func openOTLP(t *testing.T, sess *mux.Session, open api.OTLPOpen) net.Conn {
	t.Helper()
	st, err := sess.Open(context.Background(), api.MuxTargetOTLP)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(open)
	if _, err := st.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
	return st
}

func frame(t *testing.T, c net.Conn) (byte, byte, []byte) {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	typ, fl, p, err := api.ReadOTLPFrame(c, 0)
	if err != nil {
		t.Fatalf("reading a frame: %v", err)
	}
	return typ, fl, p
}

func TestOTLPReceivesOnlyWhileTheHostHoldsTheStream(t *testing.T) {
	// find a free port
	l, _ := net.Listen("tcp4", "127.0.0.1:0")
	addr := l.Addr().String()
	l.Close()
	sess := otlpSession(t, addr)

	// off: nothing listens
	if c, err := net.DialTimeout("tcp", addr, 300*time.Millisecond); err == nil {
		c.Close()
		t.Fatal("something listens before the host asked")
	}
	st := openOTLP(t, sess, api.OTLPOpen{V: api.OTLPProto})
	typ, fl, p := frame(t, st)
	_ = fl
	var hello api.OTLPHello
	if typ != api.OTLPFrameHello || json.Unmarshal(p, &hello) != nil || len(hello.Listen) == 0 {
		t.Fatalf("%c %s", typ, p)
	}
	resp, err := http.Post("http://"+addr+"/v1/traces", "application/x-protobuf", bytes.NewReader([]byte("span-bytes")))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatal(resp.Status)
	}
	resp, err = http.Post("http://"+addr+"/v1/logs", "application/json", bytes.NewReader([]byte(`{"resourceLogs":[]}`)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	typ, fl, p = frame(t, st)
	if typ != api.OTLPFrameTraces || fl != 0 || string(p) != "span-bytes" {
		t.Fatalf("%c %d %q", typ, fl, p)
	}
	typ, fl, p = frame(t, st)
	if typ != api.OTLPFrameLogs || fl != api.OTLPFlagJSON || string(p) != `{"resourceLogs":[]}` {
		t.Fatalf("%c %d %q", typ, fl, p)
	}
	// a refusal is counted and sent
	resp, _ = http.Post("http://"+addr+"/v1/logs", "text/plain", bytes.NewReader([]byte("x")))
	resp.Body.Close()
	for {
		typ, _, p = frame(t, st)
		if typ == api.OTLPFrameDrops {
			var d api.OTLPDrops
			json.Unmarshal(p, &d)
			if d.Format == 1 {
				break
			}
		}
	}
	// the host closing the stream closes the port
	st.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err != nil {
			break
		}
		c.Close()
		if time.Now().After(deadline) {
			t.Fatal("the port is still open after the host closed the stream")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestOTLPSaysWhyItCannotListen(t *testing.T) {
	l, _ := net.Listen("tcp4", "127.0.0.1:0")
	defer l.Close() // taken
	sess := otlpSession(t, l.Addr().String())
	st := openOTLP(t, sess, api.OTLPOpen{V: api.OTLPProto})
	typ, _, p := frame(t, st)
	var s api.OTLPState
	if typ != api.OTLPFrameState || json.Unmarshal(p, &s) != nil || s.State != "failing" || s.Reason == "" {
		t.Fatalf("%c %s", typ, p)
	}
}

func TestOTLPRefusesAnotherVersion(t *testing.T) {
	l, _ := net.Listen("tcp4", "127.0.0.1:0")
	addr := l.Addr().String()
	l.Close()
	sess := otlpSession(t, addr)
	st := openOTLP(t, sess, api.OTLPOpen{V: 99})
	typ, _, _ := frame(t, st)
	if typ != api.OTLPFrameState {
		t.Fatalf("%c", typ)
	}
}
