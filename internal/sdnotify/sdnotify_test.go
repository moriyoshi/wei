package sdnotify

import (
	"net"
	"path/filepath"
	"testing"
	"time"
)

func TestNotify(t *testing.T) {
	t.Run("unset is a no-op", func(t *testing.T) {
		t.Setenv("NOTIFY_SOCKET", "")
		if err := Notify(Ready); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("unsupported address kinds are ignored", func(t *testing.T) {
		t.Setenv("NOTIFY_SOCKET", "vsock:1:2")
		if err := Notify(Ready); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("path socket", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "notify")
		c, err := net.ListenPacket("unixgram", p)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		t.Setenv("NOTIFY_SOCKET", p)
		if err := Notify(Ready); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 64)
		c.SetReadDeadline(time.Now().Add(5 * time.Second))
		n, _, err := c.ReadFrom(buf)
		if err != nil || string(buf[:n]) != "READY=1" {
			t.Fatalf("%q %v", buf[:n], err)
		}
	})
	t.Run("abstract socket", func(t *testing.T) {
		name := "@wei-test-" + filepath.Base(t.TempDir())
		c, err := net.ListenPacket("unixgram", "\x00"+name[1:])
		if err != nil {
			t.Skipf("abstract sockets unavailable: %v", err)
		}
		defer c.Close()
		t.Setenv("NOTIFY_SOCKET", name)
		if err := Notify(Stopping); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 64)
		c.SetReadDeadline(time.Now().Add(5 * time.Second))
		n, _, err := c.ReadFrom(buf)
		if err != nil || string(buf[:n]) != "STOPPING=1" {
			t.Fatalf("%q %v", buf[:n], err)
		}
	})
	t.Run("nobody listening", func(t *testing.T) {
		t.Setenv("NOTIFY_SOCKET", filepath.Join(t.TempDir(), "gone"))
		if err := Notify(Ready); err == nil {
			t.Fatal("expected an error")
		}
	})
}
