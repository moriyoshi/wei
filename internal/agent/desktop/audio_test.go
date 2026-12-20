//go:build !windows

package desktop

import (
	"context"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSoundServerListensInTheRuntimeDirAndLeavesAnotherServerAlone(t *testing.T) {
	rd := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	a := newSoundServer(rd, "u", t.Logf)
	a.Start(ctx, &wg)
	if !a.Available() || a.Reason() != "" {
		t.Fatalf("not up: %q", a.Reason())
	}
	fi, err := os.Stat(rd + "/pulse/native")
	if err != nil || fi.Mode()&os.ModeSocket == 0 || fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket: %v %v", fi, err)
	}
	if fi, _ := os.Stat(rd + "/pulse"); fi.Mode().Perm() != 0o700 {
		t.Fatalf("directory mode %v", fi.Mode().Perm())
	}
	if c, err := net.Dial("unix", rd+"/pulse/native"); err != nil {
		t.Fatal(err)
	} else {
		c.Close()
	}
	// A second desktop on the same directory (or a real PulseAudio) finds the socket taken and says so.
	b := newSoundServer(rd, "u", t.Logf)
	b.Start(ctx, &wg)
	if b.Available() || !strings.Contains(b.Reason(), "own sound server is in use") {
		t.Fatalf("available=%v reason=%q", b.Available(), b.Reason())
	}
	st, err := a.Open(func([]byte) {})
	if err != nil || st.Rate != 48000 || st.Channels != 2 {
		t.Fatalf("open: %+v %v", st, err)
	}
	st.Close()
	cancel()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the sound server did not stop with its context")
	}
}
