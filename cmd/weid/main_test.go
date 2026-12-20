package main

import (
	"bytes"
	"context"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func runCmd(ctx context.Context, args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := run(ctx, args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestVersionAndUsage(t *testing.T) {
	if code, out, _ := runCmd(context.Background(), "version"); code != 0 || !strings.Contains(out, "weid") {
		t.Fatalf("%d %q", code, out)
	}
	if code, _, errs := runCmd(context.Background()); code != 2 || !strings.Contains(errs, "Usage") {
		t.Fatalf("%d %q", code, errs)
	}
	if code, _, errs := runCmd(context.Background(), "bogus"); code != 2 || !strings.Contains(errs, `unknown command "bogus"`) {
		t.Fatalf("%d %q", code, errs)
	}
}

// Without --fake-engine the daemon uses Incus. A missing Incus is not fatal:
// the daemon runs and says so through the API.
func TestServeStartsWithoutIncus(t *testing.T) {
	dir := t.TempDir()
	socket := filepath.Join(dir, "api.socket")
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	var code int
	var errs bytes.Buffer
	wg.Add(1)
	go func() {
		defer wg.Done()
		code = run(ctx, []string{"serve", "--socket", socket, "--state-dir", filepath.Join(dir, "state"), "--config", "",
			"--ui-listen", "127.0.0.1:0", "--socket-group", "", "--incus-socket", filepath.Join(dir, "no-incus.socket"),
			"--marker-root", dir}, &bytes.Buffer{}, &syncBuf{b: &errs})
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if c, err := net.Dial("unix", socket); err == nil {
			c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the daemon didn't start without Incus")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	wg.Wait()
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs.String())
	}
}

func TestServeFlagErrors(t *testing.T) {
	dir := t.TempDir()
	base := []string{"serve", "--fake-engine", "--socket", filepath.Join(dir, "s"), "--state-dir", dir}
	for name, extra := range map[string][]string{
		"missing explicit config": {"--config", filepath.Join(dir, "none.yaml")},
		"non-loopback ui":         {"--config", "", "--ui-listen", "0.0.0.0:8460"},
		"bad mode":                {"--config", "", "--socket-mode", "rw"},
	} {
		code, _, errs := runCmd(context.Background(), append(append([]string{}, base...), extra...)...)
		if code == 0 || errs == "" {
			t.Errorf("%s: %d %q", name, code, errs)
		}
	}
	if code, _, _ := runCmd(context.Background(), "serve", "--nope"); code != 2 {
		t.Fatalf("unknown flag: %d", code)
	}
	bad := filepath.Join(dir, "bad.yaml")
	os.WriteFile(bad, []byte("ui:\n  listen: 0.0.0.0:1\nunknown_key: 1\n"), 0o600)
	if code, _, errs := runCmd(context.Background(), append(base, "--config", bad)...); code == 0 || !strings.Contains(errs, "unknown_key") {
		t.Fatalf("%d %q", code, errs)
	}
}

func TestServeAndUI(t *testing.T) {
	dir := t.TempDir()
	socket := filepath.Join(dir, "api.socket")
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	var code int
	var errs bytes.Buffer
	wg.Add(1)
	go func() {
		defer wg.Done()
		code = run(ctx, []string{"serve", "--fake-engine", "--socket", socket, "--state-dir", filepath.Join(dir, "state"),
			"--config", "", "--ui-listen", "127.0.0.1:0", "--socket-group", ""}, &bytes.Buffer{}, &syncBuf{b: &errs})
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if c, err := net.Dial("unix", socket); err == nil {
			c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("daemon didn't come up")
		}
		time.Sleep(10 * time.Millisecond)
	}

	c, out, ui := runCmd(context.Background(), "ui", "--socket", socket)
	if c != 0 {
		t.Fatalf("ui: %d %q", c, ui)
	}
	u, err := url.Parse(strings.TrimSpace(out))
	if err != nil || u.Scheme != "http" || !strings.HasPrefix(u.Fragment, "login=") {
		t.Fatalf("%q %v", out, err)
	}
	if !strings.Contains(ui, "once") {
		t.Fatalf("no one-time notice: %q", ui)
	}

	cancel() // as SIGTERM would
	wg.Wait()
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs.String())
	}
	if _, err := os.Lstat(socket); err == nil {
		t.Fatal("socket remains")
	}
	// With the daemon gone, ui explains.
	if c, _, ui := runCmd(context.Background(), "ui", "--socket", socket); c == 0 || !strings.Contains(ui, "not running") {
		t.Fatalf("%d %q", c, ui)
	}
}

type syncBuf struct {
	mu sync.Mutex
	b  *bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
