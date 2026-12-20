package vdagent

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"
)

// The assembler takes whatever the port gives: it must never panic, and never hold more than MaxMessage.
func FuzzAssembler(f *testing.F) {
	f.Add([]byte{1, 0, 0, 0, 6, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 4, 0, 0, 0, 1, 0, 0, 0}, uint8(3))
	f.Add(u32s(1, 2, 0, 0, 0xffffffff), uint8(7))
	f.Fuzz(func(t *testing.T, b []byte, step uint8) {
		var a assembler
		n := int(step%32) + 1
		for i := 0; i < len(b); i += n {
			ms, err := a.feed(b[i:min(i+n, len(b))])
			for _, m := range ms {
				if len(m.body) > MaxMessage {
					t.Fatalf("a message of %d bytes was kept", len(m.body))
				}
			}
			if len(a.buf) > MaxMessage {
				t.Fatalf("held %d bytes", len(a.buf))
			}
			if err != nil {
				return
			}
		}
	})
}

type nullWriter struct{ io.Reader }

func (nullWriter) Write(p []byte) (int, error) { return len(p), nil }
func (nullWriter) Close() error                { return nil }

// The whole agent on a stream: whatever the host says, it ends cleanly.
func FuzzServe(f *testing.F) {
	f.Add(append(u32s(1, 8), append(u32s(1, 6, 0, 0, 12), u32s(1, 0, 0)...)...))
	f.Add(append(u32s(1, 28), append(u32s(1, 2, 0, 0, 8+20), u32s(1, 0, 600, 800, 32, 0, 0)...)...))
	f.Fuzz(func(t *testing.T, b []byte) {
		ag := New(Options{Backend: &fakeBackend{}, Clipboard: true, PollEvery: time.Millisecond})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = ag.Serve(ctx, nullWriter{bytes.NewReader(b)})
	})
}
