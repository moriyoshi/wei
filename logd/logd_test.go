package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/logstore/remote"
	"github.com/moriyoshi/wei/internal/logstore/storetest"
)

var bin string // the program, built once

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "logd")
	if err != nil {
		panic(err)
	}
	bin = filepath.Join(dir, "logd")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		fmt.Printf("build: %v\n%s", err, out)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// start runs the program on a new directory; it is stopped (SIGTERM) at the end of the test.
func start(t *testing.T, dir string, args ...string) (*exec.Cmd, string) {
	t.Helper()
	sock := filepath.Join(dir, "s")
	if len(sock) >= 104 { // sun_path holds 108 bytes; the names of the suite's tests are long
		t.Skipf("the socket path is too long for a Unix socket (%d bytes): run with a short TMPDIR", len(sock))
	}
	cmd := exec.Command(bin, append([]string{"--socket=" + sock, "--dir=" + filepath.Join(dir, "data"), fmt.Sprintf("--allow-uid=%d", os.Getuid())}, args...)...)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Signal(syscall.SIGTERM); _ = cmd.Wait() })
	for i := 0; i < 200; i++ {
		if _, err := os.Stat(sock); err == nil {
			return cmd, sock
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("the program did not make its socket")
	return nil, ""
}

// The suite of the interface, through the program: Client, socket, Server, IMBH.
func TestSuiteThroughTheProgram(t *testing.T) {
	storetest.Run(t, func(t *testing.T, o logstore.Options) logstore.Store {
		// the options of the store are flags of the program; the suite's clock is a virtual one, so the program is
		// told the retention and size, and its clock is the real one: the suite's retention by age uses a
		// clock the program does not have.
		if o.Retention != 0 || o.MaxBytes != 0 {
			t.Skip("the retention tests move a clock: they run on the store itself (package imbhstore)")
		}
		dir := t.TempDir()
		_, sock := start(t, dir)
		c := remote.NewClient(sock)
		t.Cleanup(func() { c.Close() })
		return c
	})
}

var ctx = context.Background()
var k1 = logstore.Key{Env: "e", Machine: "m1"}

func rec(i int) api.LogRecord {
	now := time.Now().UTC()
	return api.LogRecord{Kind: api.LogKindEntry, Time: now, ReceivedAt: now, Severity: api.LogInfo, Unit: "u", Message: fmt.Sprint("line ", i)}
}

// kill -9 of the program: what was acknowledged is there after a restart, the client says the store is not
// reachable meanwhile and finds it again.
func TestKillAndRestart(t *testing.T) {
	dir := t.TempDir()
	cmd, sock := start(t, dir)
	c := remote.NewClient(sock)
	defer c.Close()
	acked := 0
	for i := 0; i < 20; i++ {
		if _, _, err := c.Append(ctx, k1, []api.LogRecord{rec(i), rec(i)}, &logstore.Checkpoint{Cursor: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
		acked += 2
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	var err error
	for i := 0; i < 3; i++ {
		_, _, err = c.Append(ctx, k1, []api.LogRecord{rec(0)}, nil)
	}
	if !errors.Is(err, remote.ErrUnavailable) || c.Status().Up {
		t.Fatalf("with the program gone: %v %+v", err, c.Status())
	}
	// start it again on the same directory
	_ = os.Remove(sock)
	cmd2 := exec.Command(bin, "--socket="+sock, "--dir="+filepath.Join(dir, "data"), fmt.Sprintf("--allow-uid=%d", os.Getuid()))
	cmd2.Stderr = os.Stderr
	if err := cmd2.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd2.Process.Signal(syscall.SIGTERM); _ = cmd2.Wait() }()
	deadline := time.Now().Add(40 * time.Second) // the client waits up to 30 s between tries
	var p logstore.Page
	for time.Now().Before(deadline) {
		if p, err = c.Query(ctx, k1, logstore.Query{Limit: 1000}); err == nil {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("the client does not come back: %v %+v", err, c.Status())
	}
	if len(p.Records) != acked {
		t.Errorf("after kill -9: %d records, %d were acknowledged", len(p.Records), acked)
	}
	cp, ok, _ := c.Checkpoint(ctx, k1)
	if !ok || cp.Cursor != "19" {
		t.Errorf("checkpoint after kill -9: %+v %v", cp, ok)
	}
	if st := c.Status(); !st.Up || st.Server.Store == "" {
		t.Errorf("%+v", st)
	}
}

// A user that is not allowed does not get in (the test runs as one user, so it checks the other way: the
// socket is made with the mode 0660 and the program checks the credentials).
func TestSocketMode(t *testing.T) {
	_, sock := start(t, t.TempDir())
	fi, err := os.Stat(sock)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o660 {
		t.Errorf("socket mode %v", fi.Mode())
	}
}
