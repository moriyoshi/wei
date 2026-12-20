package check

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// Only target an explicitly supplied disposable distribution. Never import,
// terminate or unregister a distribution from a test binary.
func TestIdleHold(t *testing.T) {
	name := os.Getenv("WEI_TEST_DISTRO")
	if name == "" {
		t.Skip("set WEI_TEST_DISTRO to an isolated test distribution")
	}
	if !strings.HasPrefix(name, "wei-test-") {
		t.Fatal("expected wei-test- prefix")
	}
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatal(err)
	}
	running := func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		b, err := exec.CommandContext(ctx, filepath.Join(dir, "wsl.exe"), "--list", "--running", "--quiet").Output()
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(strings.ReplaceAll(string(b), "\x00", ""), "\n") {
			if strings.TrimSpace(line) == name {
				return true
			}
		}
		return false
	}
	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() { defer close(done); done <- Hold(ctx, name, ready) }()
	defer func() { cancel(); <-done }()
	select {
	case <-ready:
	case err := <-done:
		t.Fatal(err)
	}
	select {
	case <-time.After(120 * time.Second):
	case err := <-done:
		t.Fatal(err)
	}
	if !running() {
		t.Fatal("distribution stopped while held")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for range 12 {
		time.Sleep(5 * time.Second)
		if !running() {
			return
		}
	}
	t.Fatal("distribution still active after release; check other clients and instanceIdleTimeout")
}
