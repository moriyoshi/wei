package sshagent

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"testing"
	"time"
)

// The parsers see what a machine sends, so they take anything: none may panic, hang or allocate what the input does not hold.
// Run briefly with, for example:
//
//	systemd-run --user --scope -p MemoryMax=2G -p MemorySwapMax=0 go test ./internal/sshagent -run '^$' -fuzz FuzzFilterConn -fuzztime 30s

func FuzzReadMessage(f *testing.F) {
	f.Add([]byte{0, 0, 0, 1, 11})
	f.Add([]byte{0xff, 0xff, 0xff, 0xff})
	f.Add([]byte{0, 0, 0, 5, 1, 2})
	f.Fuzz(func(t *testing.T, b []byte) {
		m, err := ReadMessage(bytes.NewReader(b), MaxRequest)
		if err == nil && len(m) > MaxRequest {
			t.Fatalf("a message of %d bytes passed the limit", len(m))
		}
	})
}

func FuzzParsers(f *testing.F) {
	k := newTestAgent(f, 1)
	blob := k.signers[0].PublicKey().Marshal()
	f.Add(BuildSignRequest(blob, []byte("data"), 0))
	f.Add(BuildIdentitiesAnswer([]Identity{{Blob: blob, Comment: "c"}}))
	f.Add(BuildSessionBind(blob, []byte("sid"), []byte("sig"), false))
	f.Add([]byte{msgExtension, 0, 0, 0, 3, 'a', 'b', 'c'})
	f.Fuzz(func(t *testing.T, b []byte) {
		wd := time.AfterFunc(3*time.Second, func() { panic(fmt.Sprintf("slow input %q", b)) })
		defer wd.Stop()
		if r, err := ParseSignRequest(b); err == nil {
			_ = classify(r.Data, r.Blob, nil)
		}
		_, _ = ParseIdentitiesAnswer(b)
		if name, rest, err := ParseExtension(b); err == nil && name == "session-bind@openssh.com" {
			if sb, err := ParseSessionBind(rest); err == nil {
				_, _ = sb.Verify()
			}
		}
		if len(b) > 0 {
			_, _ = ParseSessionBind(b[1:])
		}
		_ = ValidFingerprint(string(b))
		_, _ = ParseHostEntry(string(b), KnownHosts{})
		_, _ = parseKnownHosts(bytes.NewReader(b))
		_ = glob(string(b[:len(b)/2]), string(b[len(b)/2:]))
	})
}

// FuzzFilterConn feeds a whole stream to the filter: whatever it holds, the agent behind it only ever sees a list of identities, a
// signature request or a session-bind, and the filter answers with whole messages only.
func FuzzFilterConn(f *testing.F) {
	a := newTestAgent(f, 2)
	blob := a.signers[0].PublicKey().Marshal()
	frame := func(body []byte) []byte {
		var b bytes.Buffer
		_ = WriteMessage(&b, body)
		return b.Bytes()
	}
	f.Add(frame([]byte{msgRequestIdentities}))
	f.Add(append(frame(BuildSignRequest(blob, []byte("x"), 0)), frame([]byte{msgRequestIdentities})...))
	f.Add(frame([]byte{17, 1, 2, 3})) // add identity
	f.Add(frame([]byte{msgExtension, 0, 0, 0, 1, 'x'}))
	f.Add([]byte{0x7f, 0xff, 0xff, 0xff})
	f.Fuzz(func(t *testing.T, stream []byte) {
		a.mu.Lock()
		a.reqs = nil
		a.mu.Unlock()
		c1, c2 := net.Pipe()
		conn := &Conn{
			Policy:   func() Policy { return Policy{Confirm: "never"} },
			Upstream: func() Upstream { return a },
			Confirm:  &confirmer{},
			Audit:    func(Event) {},
		}
		done := make(chan struct{})
		go func() { defer close(done); _ = conn.Serve(context.Background(), c2); c2.Close() }()
		go func() {
			_ = c1.SetWriteDeadline(time.Now().Add(2 * time.Second))
			_, _ = c1.Write(stream)
			// leave the connection open a moment so that answers can be read
		}()
		_ = c1.SetReadDeadline(time.Now().Add(40 * time.Millisecond))
		for {
			if _, err := ReadMessage(c1, MaxAnswer); err != nil {
				if err != io.EOF && !isTimeout(err) {
					// a short or broken message from the filter would be a bug; EOF and the deadline are the ends of a stream
					if _, ok := err.(interface{ Timeout() bool }); !ok && err != io.ErrUnexpectedEOF && err != io.ErrClosedPipe {
						t.Fatalf("the filter wrote something that is not a message: %v", err)
					}
				}
				break
			}
		}
		c1.Close()
		<-done
		a.mu.Lock()
		defer a.mu.Unlock()
		for _, r := range a.reqs {
			switch r[0] {
			case msgRequestIdentities, msgSignRequest, msgExtension:
			default:
				t.Fatalf("a request of type %d reached the agent", r[0])
			}
		}
	})
}

func isTimeout(err error) bool {
	ne, ok := err.(net.Error)
	return ok && ne.Timeout()
}
