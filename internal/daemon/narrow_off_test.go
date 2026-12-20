package daemon

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/narrow"
)

// Without the narrow socket (the program that offers machines to another
// network is not installed, or is off) the daemon has no extra socket, no
// listener, no goroutine of it and says nothing about it.
func TestFeatureOffCostsNothing(t *testing.T) {
	var logs bytes.Buffer
	o := opts(t)
	o.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	d := start(t, o)
	time.Sleep(300 * time.Millisecond)
	if d.feature.ln != nil || d.feature.srv != nil {
		t.Fatal("a narrow listener exists although none was asked for")
	}
	ents, _ := os.ReadDir(filepath.Dir(o.SocketPath))
	if len(ents) != 1 || ents[0].Name() != "api.socket" {
		t.Fatalf("the daemon made more than its own socket: %v", ents)
	}
	if _, err := os.Stat(filepath.Join(o.StateDir, "tailnet.json")); err == nil {
		t.Fatal("the feature is off but its file exists")
	}
	if d.tailnet != nil {
		t.Fatal("the feature is off but its service exists")
	}
	for _, w := range []string{"narrow", "tailnet", "tailscale", "link"} {
		if strings.Contains(strings.ToLower(logs.String()), w) {
			t.Fatalf("the log mentions %q although the feature is off:\n%s", w, logs.String())
		}
	}
}

// With the socket on but nobody connected (the program is off) the daemon
// says one line at the start and nothing after it; the engine is never asked.
func TestSocketOnWithoutAProgramIsQuiet(t *testing.T) {
	var logs bytes.Buffer
	o := opts(t)
	o.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	o.Config.Tailscale.Enabled = ptrTo(true)
	o.NarrowSocket = filepath.Join(filepath.Dir(o.SocketPath), "narrow.sock")
	o.NarrowEngine = untouchable{}
	start(t, o)
	before := strings.Count(logs.String(), "\n")
	time.Sleep(700 * time.Millisecond)
	if after := strings.Count(logs.String(), "\n"); after != before {
		t.Fatalf("the daemon says things while nobody is connected:\n%s", logs.String())
	}
	n := 0
	for _, l := range strings.Split(logs.String(), "\n") {
		if strings.Contains(l, `msg="narrow socket"`) {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d lines about the narrow socket, want 1:\n%s", n, logs.String())
	}
}

// untouchable is an engine that fails the test if anything uses it.
type untouchable struct{ narrow.Engine }

func ptrTo[T any](v T) *T { return &v }
