package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/narrow"
)

// A machine that is gone (destroyed) while its rule stays in the policy gets no
// device, and a device it had is removed: found on a real Incus, where the
// daemon lists such a machine with the state "missing".
func TestReconcileDropsMissingMachines(t *testing.T) {
	s := newSupervisor(supervisorOptions{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), StateDir: t.TempDir()})
	for _, st := range []string{"missing", "not_created", "replaced", "unbound", "unidentified"} {
		gone := narrow.MachineInfo{Env: "e", Machine: "web", Node: "web-e", State: st}
		s.reconcile(context.Background(), []narrow.MachineInfo{gone})
		if s.Count() != 0 {
			t.Fatalf("a machine in the state %q got a device: %d", st, s.Count())
		}
	}
	gone := narrow.MachineInfo{Env: "e", Machine: "web", Node: "web-e", State: "not_created"}
	// A device that exists is removed when the machine turns out to be gone.
	n := newNode(s, narrow.MachineInfo{Env: "e", Machine: "web", Node: "web-e", State: "running"}, t.TempDir())
	s.nodes["web-e"] = n
	s.reconcile(context.Background(), []narrow.MachineInfo{gone})
	if s.Count() != 0 {
		t.Fatalf("the device of a missing machine stayed: %d", s.Count())
	}
}

// Keys that no machine uses (the machine was destroyed while the program was
// off) are marked for a logout, but only once the list of machines has been
// read; and they are kept, not deleted, while the logout can't be done.
func TestLeftoverKeysAreMarkedForALogout(t *testing.T) {
	dir := t.TempDir()
	left := filepath.Join(dir, "web-shop.0123456789ab")
	if err := os.MkdirAll(left, 0o700); err != nil {
		t.Fatal(err)
	}
	// A control server that is not there: nothing is contacted but this machine's loopback.
	s := newSupervisor(supervisorOptions{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), StateDir: dir,
		ControlURL: "http://127.0.0.1:1", LogoutTimeout: time.Second})
	s.retryLogouts(context.Background())
	if _, err := os.Stat(filepath.Join(left, pendingMarker)); err == nil {
		t.Fatal("keys were marked before the list of machines was read")
	}
	s.reconcile(context.Background(), nil)
	s.retryLogouts(context.Background())
	if _, err := os.Stat(filepath.Join(left, pendingMarker)); err != nil {
		t.Fatalf("leftover keys were not marked: %v", err)
	}
	if _, err := os.Stat(left); err != nil {
		t.Fatal("the keys were deleted although the logout could not be done")
	}
}

// A daemon that can't tell yet (it refuses the list with 503: it has just started, Incus is away) is not a daemon
// that says "no machines": the devices stay, nothing is logged out, and no leftover keys are marked.
func TestARefusedListKeepsTheDevices(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "n.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, `{"error":"the machines can't be told yet"}`)
	})}
	go srv.Serve(ln)
	defer srv.Close()
	dir := t.TempDir()
	left := filepath.Join(dir, "web-shop.0123456789ab")
	if err := os.MkdirAll(left, 0o700); err != nil {
		t.Fatal(err)
	}
	s := newSupervisor(supervisorOptions{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Socket: sock, StateDir: dir,
		Poll: 10 * time.Millisecond, LogoutRetry: 10 * time.Millisecond, ControlURL: "http://127.0.0.1:1", LogoutTimeout: time.Second})
	s.nodes["web-e"] = newNode(s, narrow.MachineInfo{Env: "e", Machine: "web", Node: "web-e", State: "running"}, filepath.Join(dir, "web-e.aa"))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); s.run(ctx) }()
	time.Sleep(300 * time.Millisecond) // many polls and several logout retries
	if s.Count() != 1 {
		t.Errorf("a refused list took the device away: %d devices", s.Count())
	}
	s.mu.Lock()
	reconciled := s.reconciled
	s.mu.Unlock()
	if reconciled {
		t.Error("the supervisor took a refused list for an answer")
	}
	if _, err := os.Stat(filepath.Join(left, pendingMarker)); err == nil {
		t.Error("leftover keys were marked for a logout while the list was refused")
	}
	cancel()
	<-done
}
