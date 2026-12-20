package wltest_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/moriyoshi/wei/internal/screen/compositor"
	"github.com/moriyoshi/wei/internal/screen/compositor/wltest"
)

func TestClientOpensWindowsAndPopups(t *testing.T) {
	dir, err := os.MkdirTemp("", "wlt")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	c := compositor.New(compositor.Config{Width: 640, Height: 480, Fonts: []string{}, Logf: t.Logf}, nil)
	path := filepath.Join(dir, "wayland-test")
	if err := c.Listen(path); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx)

	cl, err := wltest.Dial(path)
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	w, err := cl.OpenWindow("Hello", "test.app", 200, 100, 0xff0000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.OpenPopup(150, 50, 100, 80, 0x00ff00); err != nil {
		t.Fatal(err)
	}
	ws := c.Windows()
	if len(ws) != 1 || ws[0].Title != "Hello" || ws[0].AppID != "test.app" || !ws[0].Mapped || ws[0].ID == 0 {
		t.Fatalf("%+v", ws)
	}
	if e := cl.Err(); len(e) > 0 {
		t.Fatalf("protocol errors: %v", e)
	}
}
