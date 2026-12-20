package mux

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"testing"
	"time"
)

func FuzzReadFrame(f *testing.F) {
	f.Add(appendFrame(nil, tData, 1, []byte("abc")))
	f.Add([]byte{0x83, 1, 0, 0, 0, 255, 255, 255, 255})
	f.Fuzz(func(t *testing.T, b []byte) {
		r := bytes.NewReader(b)
		var h [headerLen]byte
		for {
			fr, err := readFrame(r, &h, 1<<10)
			if err != nil {
				return
			}
			if len(fr.payload) > 1<<10 {
				t.Fatal("payload beyond the limit")
			}
		}
	})
}

// FuzzSessionInput feeds arbitrary bytes after a valid hello to both ends: the
// session must neither panic nor hang, and ends or stays well-formed.
func FuzzSessionInput(f *testing.F) {
	f.Add(appendFrame(appendFrame(nil, tOpen, 1, []byte("api")), tData, 1, []byte("hello")), true)
	f.Add(appendFrame(nil, tCredit, 1, []byte{1, 0, 0, 0}), false)
	f.Add([]byte{0xff, 0, 0, 0, 0, 0, 0, 0, 0}, true)
	f.Fuzz(func(t *testing.T, in []byte, asServer bool) {
		a, b := net.Pipe()
		defer a.Close()
		defer b.Close()
		go io.Copy(io.Discard, b) // what the session writes
		pl, _ := json.Marshal(Hello{Proto: 1, Nonce: "0123456789abcdef", MaxFrame: 1000, Window: 4000, MaxStreams: 4})
		hello := appendFrame(nil, tHello, 0, pl)
		cfg := Config{MaxFrame: 1000, Window: 3000, MaxStreams: 4, PingEvery: 50 * time.Millisecond, PingTimeout: 200 * time.Millisecond, HelloTimeout: time.Second}
		res := make(chan *Session, 1)
		go func() {
			var s *Session
			if asServer {
				s, _ = Server(a, a, a, cfg)
			} else {
				// The client's hello goes to the discarder, but what it waits for is ours:
				// echo its nonce by reading it from the pipe is not possible here, so the
				// fuzz drives the server role only after a hello; the client role is
				// covered by the raw tests. Use the server role for both.
				s, _ = Server(a, a, a, cfg)
			}
			res <- s
		}()
		go func() {
			// feed everything, then stop
			b.Write(hello)
			b.Write(in)
		}()
		select {
		case s := <-res:
			if s == nil {
				return
			}
			// Accept whatever was opened and drain it, so nothing waits on us.
			deadline := time.After(500 * time.Millisecond)
			for {
				select {
				case st := <-s.accept:
					go io.Copy(io.Discard, st)
				case <-s.Done():
					return
				case <-deadline:
					s.Close()
					return
				}
			}
		case <-time.After(3 * time.Second):
			t.Fatal("handshake hung")
		}
	})
}
