package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/moriyoshi/wei/packaging/wsl/msix/launcher/internal/check"
)

func TestDesktopActionOnlyForSibling(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "launcher.exe")
	desktop := filepath.Join(dir, "wei-desktop.exe")
	if desktopAction(exe) != nil {
		t.Fatal("base package offered Desktop")
	}
	if err := os.WriteFile(desktop, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if desktopAction(exe) != nil {
		t.Fatal("empty Desktop executable accepted")
	}
	if err := os.WriteFile(desktop, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if desktopAction(exe) == nil {
		t.Fatal("missing Desktop action")
	}
}

// Run only on an interactive Windows desktop. No WSL APIs are called.
func TestSetupWindow(t *testing.T) {
	mode := os.Getenv("WEI_TEST_SETUP")
	if mode == "" {
		t.Skip("requires interactive Windows desktop")
	}
	called := make(chan struct{}, 1)
	ok, err := setupWindow(func(ctx context.Context, user string, hash []byte) error {
		if user != "alice" || bcrypt.CompareHashAndPassword(hash, []byte("test-only-123")) != nil {
			return errors.New("Unexpected simulated account")
		}
		called <- struct{}{}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(1500 * time.Millisecond):
			if mode == "error" {
				return errors.New("Simulated installation failure")
			}
			return nil
		}
	})
	if err != nil || ok != (mode == "success") || (len(called) > 0) != (mode != "close") {
		t.Fatalf("installed %t called %d error %v", ok, len(called), err)
	}
}

func TestValidateAccount(t *testing.T) {
	for _, tc := range []struct {
		name, pass, confirm string
		ok                  bool
	}{
		{"alice", " secret ", " secret ", true}, {"_a-b1", "a", "a", true},
		{"root", "a", "a", false}, {"A", "a", "a", false}, {"a;id", "a", "a", false},
		{"a", "", "", false}, {"a", "a", "b", false}, {"a", "a\x00", "a\x00", false},
		{"a", strings.Repeat("猫", 25), strings.Repeat("猫", 25), false},
	} {
		if (validateAccount(tc.name, []byte(tc.pass), []byte(tc.confirm)) == nil) != tc.ok {
			t.Errorf("validation for %s", tc.name)
		}
	}
}

func TestStartup(t *testing.T) {
	for _, mode := range []string{"existing", "decline", "race", "wrong path", "cancel", "success", "retry", "import error", "missing image"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			folder := filepath.Join(dir, "disk")
			image := filepath.Join(dir, check.ImageName)
			if mode != "missing image" {
				if err := os.WriteFile(image, []byte("fixture"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			base := ""
			if mode == "existing" {
				base = folder
			}
			imports, configs, runs := 0, 0, 0
			start := func() error {
				return startup(filepath.Join(dir, "launcher.exe"), folder, func(string) (string, error) { return base, nil },
					func(install installer) (bool, error) {
						if mode == "decline" {
							return false, nil
						}
						if mode == "race" {
							base = "other"
						}
						ctx, cancel := context.WithCancel(t.Context())
						defer cancel()
						if mode == "cancel" {
							cancel()
						}
						return true, install(ctx, "alice", []byte("test hash"))
					}, func(dest, path string) error {
						imports++
						if path != image || dest != folder {
							t.Fatal("unexpected import")
						}
						if mode == "import error" {
							return errors.New("import")
						}
						base = folder
						if mode == "wrong path" {
							base = "different"
						}
						return nil
					}, func(name, user string, hash []byte) error {
						configs++
						if name != distro || user != "alice" || string(hash) != "test hash" {
							t.Fatal("account")
						}
						if mode == "retry" && configs == 1 {
							return errors.New("failed setup")
						}
						return nil
					}, func() error { runs++; return nil })
			}
			err := start()
			if mode == "retry" {
				if err == nil {
					t.Fatal("expected failure")
				}
				err = start()
			}
			success := mode == "success" || mode == "retry"
			if (err == nil) != (success || mode == "existing" || mode == "decline") || (configs > 0) != success || (runs == 1) != (success || mode == "existing") || imports > 1 {
				t.Fatalf("imports=%d configs=%d runs=%d err=%v", imports, configs, runs, err)
			}
			if success {
				if _, err := os.Stat(folder + ".setup-pending"); !os.IsNotExist(err) {
					t.Fatal("marker remains")
				}
			}
		})
	}
}
