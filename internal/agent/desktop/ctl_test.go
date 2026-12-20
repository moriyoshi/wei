//go:build !windows

package desktop

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// listener starts a socket that counts what it receives and answers like a desktop.
func listener(t *testing.T, path string) *atomic.Int64 {
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	var got atomic.Int64
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				c.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
				buf := make([]byte, 1024)
				n, _ := c.Read(buf)
				got.Add(int64(n))
				if n > 0 {
					c.Write([]byte(`{"ok":true}`))
				}
			}()
		}
	}()
	return &got
}

func TestCtlDoTalksOnlyToTheDesktop(t *testing.T) {
	dir, err := os.MkdirTemp("", "ctl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "ctl.sock")
	got := listener(t, sock)
	me := Peer{UID: os.Geteuid(), PID: os.Getpid()}
	ctx := context.Background()

	if rep, err := CtlDo(ctx, sock, me, CtlRequest{Op: "status"}, time.Second); err != nil || !rep.OK {
		t.Fatalf("the right peer: %v", err)
	}
	if got.Load() == 0 {
		t.Fatal("the right peer received nothing")
	}
	for name, peer := range map[string]Peer{
		"other process": {UID: me.UID, PID: me.PID + 1},
		"other user":    {UID: me.UID + 1, PID: me.PID},
		"root":          {UID: 0, PID: me.PID},
	} {
		before := got.Load()
		_, err := CtlDo(ctx, sock, peer, CtlRequest{Op: "quit"}, time.Second)
		if !errors.Is(err, ErrWrongPeer) {
			t.Errorf("%s: %v", name, err)
		}
		time.Sleep(100 * time.Millisecond)
		if got.Load() != before {
			t.Errorf("%s: a request was written to a socket that is not the desktop's", name)
		}
	}
	// the user replaces the socket by a link to somebody else's socket
	other := filepath.Join(dir, "other.sock")
	otherGot := listener(t, other)
	link := filepath.Join(dir, "link.sock")
	if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}
	// the foreign listener is this process too, so make the expected pid differ
	_, err = CtlDo(ctx, link, Peer{UID: me.UID, PID: 1}, CtlRequest{Op: "quit"}, time.Second)
	if !errors.Is(err, ErrWrongPeer) {
		t.Fatalf("through a link: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if otherGot.Load() != 0 {
		t.Fatal("a request reached the socket behind the link")
	}
}
