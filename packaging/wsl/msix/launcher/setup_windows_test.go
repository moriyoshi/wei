package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/moriyoshi/wei/packaging/wsl/msix/launcher/internal/check"
)

// Never open a real image or show a prompt from the test suite.
func TestStartup(t *testing.T) {
	failure := errors.New("native API failed")
	for _, tc := range []struct {
		name                   string
		image, registered, yes bool
		failAt                 string
		calls                  string
		wantErr                bool
	}{
		{"existing", false, true, false, "", "check run", false},
		{"missing payload", false, false, false, "", "check", true},
		{"decline", true, false, false, "", "check ask", false},
		{"accept", true, false, true, "", "check ask check open", false},
		{"registration unavailable", true, false, true, "check", "check", true},
		{"prompt failed", true, false, true, "ask", "check ask", true},
		{"registration raced", true, false, true, "race", "check ask check", true},
		{"shell failed", true, false, true, "open", "check ask check open", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "wei")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, check.ImageName)
			if tc.image {
				if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			calls := ""
			record := func(step string) error {
				if calls != "" {
					calls += " "
				}
				calls += step
				if tc.failAt == step {
					return failure
				}
				return nil
			}
			err := startup(filepath.Join(dir, "launcher.exe"), func(name string) (bool, error) {
				if name != "wei" {
					t.Fatal(name)
				}
				return tc.registered || (tc.failAt == "race" && calls != ""), record("check")
			}, func() (bool, error) { return tc.yes, record("ask") }, func(image string) error {
				if image != path {
					t.Fatal(image)
				}
				return record("open")
			}, func() error { return record("run") })
			if calls != tc.calls || (err != nil) != tc.wantErr {
				t.Fatalf("calls %q, error %v", calls, err)
			}
		})
	}
}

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
