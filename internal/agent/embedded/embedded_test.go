package embedded

import (
	"bytes"
	"errors"
	"runtime"
	"testing"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// Without a built agent the package must say so instead of handing out an
// empty binary. (When the Makefile has populated bin/, Binary succeeds and
// the test just checks the hash is well formed.)
func TestBinaryOrClearError(t *testing.T) {
	for _, c := range []struct {
		os      api.GuestOS
		missing error
	}{{api.OSLinux, ErrMissing}, {api.OSWindows, ErrMissingWindows}} {
		b, err := BinaryFor(c.os)
		if err != nil {
			if !errors.Is(err, c.missing) {
				t.Fatalf("%s: unexpected error: %v", c.os, err)
			}
			if _, err := SHA256For(c.os); !errors.Is(err, c.missing) {
				t.Fatalf("%s: SHA256: %v", c.os, err)
			}
			continue
		}
		if len(b) == 0 {
			t.Fatalf("%s: empty binary returned", c.os)
		}
		if h, err := SHA256For(c.os); err != nil || len(h) != 64 {
			t.Fatalf("%s: %q %v", c.os, h, err)
		}
	}
}

// The agents are told apart by system: a Windows guest must never be handed
// the Linux file or the other way round, and the error of a missing one says
// which it is.
func TestFilesAreDistinct(t *testing.T) {
	if FileFor(api.OSLinux) == FileFor(api.OSWindows) {
		t.Fatal("both systems use one file")
	}
	if FileFor(api.OSWindows) != "wei-agent.exe" {
		t.Errorf("windows file: %s", FileFor(api.OSWindows))
	}
	if errors.Is(ErrMissing, ErrMissingWindows) || bytes.Equal([]byte(ErrMissing.Error()), []byte(ErrMissingWindows.Error())) {
		t.Error("the two errors must differ")
	}
	l, lerr := BinaryFor(api.OSLinux)
	w, werr := BinaryFor(api.OSWindows)
	if lerr == nil && werr == nil {
		if bytes.Equal(l, w) {
			t.Error("the embedded Linux and Windows agents are the same bytes")
		}
		if !bytes.HasPrefix(w, []byte("MZ")) {
			t.Error("the embedded Windows agent is not a PE file")
		}
		if !bytes.HasPrefix(l, []byte("\x7fELF")) {
			t.Error("the embedded Linux agent is not an ELF file")
		}
	}
}

// The daemon asks for the hash for every machine every time it builds the
// machine's view, so asking must not read and hash the file again: it did, and
// with 20 idle machines that used 17% of a processor. The test fails without the
// cache (each call then copies the whole binary).
func TestSHA256IsMadeOnce(t *testing.T) {
	first, err := SHA256For(api.OSLinux)
	if err != nil {
		t.Skip("no agent is embedded in this build")
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range 50 {
		if got, err := SHA256For(api.OSLinux); err != nil || got != first {
			t.Fatalf("%q %v", got, err)
		}
	}
	runtime.ReadMemStats(&after)
	if used := after.TotalAlloc - before.TotalAlloc; used > 1<<20 {
		t.Errorf("50 calls allocated %d bytes: the file was read again", used)
	}
}
