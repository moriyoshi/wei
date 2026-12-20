//go:build !windows

package guest

import (
	"context"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// A desktop that runs the previous program is started again into the new one when nothing uses it, and left alone while
// something does (a program started on it), and when its program is not known.
func TestAStaleDesktopIsRestartedWhenNobodyUsesIt(t *testing.T) {
	name := me(t)
	m, _ := deskManager(t, sleeperEntry)
	ctx := context.Background()
	st, err := m.start(ctx, api.DesktopRequest{User: name, Width: 800, Height: 600, Keymap: "us"})
	if err != nil {
		t.Fatal(err)
	}
	pid := m.current().PID
	setProgram := func(h string) {
		s := m.loadState()
		s.ExeSHA256 = h
		if err := writeJSONFile(m.path("state.json"), s, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Current: nothing to do.
	if done, _ := m.refreshStale(ctx); !done || m.current().PID != pid {
		t.Fatal("a current desktop was touched")
	}
	// Unknown (an old state file): not stale.
	setProgram("")
	if done, _ := m.refreshStale(ctx); !done || m.current().PID != pid {
		t.Fatal("a desktop of unknown program was touched")
	}
	// Stale and in use: left alone, and tried again.
	setProgram("0ldprogram")
	if err := m.launch(ctx, api.DesktopLaunch{App: "sleeper"}); err != nil {
		t.Fatal(err)
	}
	if done, quiet := m.refreshStale(ctx); done || quiet || m.current().PID != pid {
		t.Fatalf("a desktop in use was restarted: done=%v quiet=%v", done, quiet)
	}
	// Stale and quiet: restarted into this program, same user and size.
	if err := m.stop(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := m.start(ctx, api.DesktopRequest{User: name, Width: 800, Height: 600, Keymap: "us"}); err != nil {
		t.Fatal(err)
	}
	pid = m.current().PID
	setProgram("0ldprogram")
	if done, _ := m.refreshStale(ctx); !done {
		t.Fatal("not restarted although nobody uses it")
	}
	now := m.status(ctx)
	if !now.Running || now.ExeSHA256 != selfSHA256() || m.current().PID == pid || now.User != st.User || now.Width != 800 || now.Height != 600 {
		t.Fatalf("%+v", now)
	}
	_ = m.stop(ctx)
}

func TestKeepFreshEndsWhenTheContextDoes(t *testing.T) {
	m, _ := deskManager(t, sleeperEntry)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.keepFreshWith(ctx, time.Hour, time.Hour); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("keepFresh does not end")
	}
}
