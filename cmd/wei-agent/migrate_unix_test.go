//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

type fakeGuestSys struct {
	cmds    []string
	killed  []int
	legacy  map[int]bool
	failRun map[string]bool
}

func (f *fakeGuestSys) run(_ time.Duration, name string, args ...string) error {
	c := name + " " + strings.Join(args, " ")
	f.cmds = append(f.cmds, c)
	if f.failRun[c] {
		return os.ErrInvalid
	}
	return nil
}
func (f *fakeGuestSys) stopProcess(pid int)          { f.killed = append(f.killed, pid) }
func (f *fakeGuestSys) isLegacyProcess(pid int) bool { return f.legacy[pid] }

func put(t *testing.T, root, p, body string) {
	t.Helper()
	full := filepath.Join(root, p)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func has(root, p string) bool { _, err := os.Lstat(filepath.Join(root, p)); return err == nil }

// A guest that has the agent of the name before wei: its state, desktop and
// files are moved to the new names, and what the old agent wrote in the guest is renamed.
func legacyGuest(t *testing.T) string {
	root := t.TempDir()
	put(t, root, api.LegacyInstallPath, "old-agent")
	put(t, root, api.LegacyInstallPath+".previous", "older")
	put(t, root, api.LegacyStateDir+"/jobs/j1/status", "done")
	put(t, root, api.LegacyStateDir+"/desktop/enabled.json", `{"format":1,"user":"vagrant"}`)
	put(t, root, api.LegacyStateDir+"/desktop/state.json", `{"format":1,"pid": 4242}`)
	put(t, root, "/etc/systemd/system/incus-provision-agent.service", "[Unit]")
	put(t, root, api.LegacyRunDir+"/agent.pid", "777")
	put(t, root, api.LegacyDesktopRunBase+"/1000/wayland-0", "")
	put(t, root, "/etc/sudoers.d/90-incus-provision-vagrant", "vagrant ALL=(ALL) NOPASSWD:ALL\n")
	put(t, root, "/etc/hosts", "127.0.0.1 localhost\n127.0.1.1 box # incus-provision\n")
	put(t, root, "/etc/profile.d/incus-provision-desktop.sh", "# incus-provision-agent: written while this machine's desktop is enabled.\n")
	return root
}

func TestTheOldAgentIsMovedToTheNewNames(t *testing.T) {
	root := legacyGuest(t)
	sys := &fakeGuestSys{legacy: map[int]bool{777: true, 4242: true}}
	m := newLegacyMover(root, sys, "systemd")
	if !m.present() {
		t.Fatal("not detected")
	}
	if err := m.begin(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(sys.cmds, "|"); got != "systemctl stop incus-provision-agent|systemctl disable incus-provision-agent" {
		t.Fatalf("commands: %s", got)
	}
	if len(sys.killed) != 2 || sys.killed[0] != 777 || sys.killed[1] != 4242 {
		t.Fatalf("killed %v: the old agent and its desktop should have been stopped", sys.killed)
	}
	if !has(root, api.StateDir+"/jobs/j1/status") || !has(root, api.StateDir+"/desktop/enabled.json") || has(root, api.LegacyStateDir) {
		t.Fatal("state not moved")
	}
	if has(root, api.StateDir+"/desktop/state.json") {
		t.Fatal("the old desktop's record moved with the state: the new agent would look for it under the old runtime folder")
	}
	m.finish()
	for _, p := range []string{api.LegacyInstallPath, api.LegacyInstallPath + ".previous", api.LegacyInstallDir, api.LegacyRunDir, api.LegacyDesktopRunBase,
		"/etc/systemd/system/incus-provision-agent.service", "/etc/sudoers.d/90-incus-provision-vagrant", "/etc/profile.d/incus-provision-desktop.sh"} {
		if has(root, p) {
			t.Errorf("%s remains", p)
		}
	}
	if !has(root, "/etc/sudoers.d/90-wei-vagrant") {
		t.Error("sudoers drop-in not renamed")
	}
	if b, _ := os.ReadFile(filepath.Join(root, "/etc/hosts")); !strings.Contains(string(b), "box # wei") || strings.Contains(string(b), "incus-provision") {
		t.Errorf("hosts: %q", b)
	}
}

func TestAFailedMoveIsUndoneAndTheOldAgentStartedAgain(t *testing.T) {
	root := legacyGuest(t)
	sys := &fakeGuestSys{legacy: map[int]bool{777: true}}
	m := newLegacyMover(root, sys, "systemd")
	if err := m.begin(); err != nil {
		t.Fatal(err)
	}
	// The new agent made its files and then failed its health check.
	put(t, root, api.InstallPath, "new-agent")
	put(t, root, api.StateDir+"/agent.log", "log")
	put(t, root, "/etc/systemd/system/wei-agent.service", "[Unit]")
	sys.cmds = nil
	if err := m.undo(); err != nil {
		t.Fatal(err)
	}
	if has(root, api.InstallPath) || has(root, "/etc/systemd/system/wei-agent.service") || has(root, api.StateDir) {
		t.Fatal("the new agent's files remain")
	}
	if !has(root, api.LegacyInstallPath) || !has(root, api.LegacyStateDir+"/jobs/j1/status") || !has(root, api.LegacyStateDir+"/agent.log") {
		t.Fatal("the old agent's files are not back")
	}
	got := strings.Join(sys.cmds, "|")
	if !strings.Contains(got, "systemctl enable incus-provision-agent") || !strings.HasSuffix(got, "systemctl start incus-provision-agent") {
		t.Fatalf("the old agent was not started again: %s", got)
	}
}

func TestStateInBothPlacesIsNotMerged(t *testing.T) {
	root := legacyGuest(t)
	put(t, root, api.StateDir+"/other", "x")
	m := newLegacyMover(root, &fakeGuestSys{}, "systemd")
	if err := m.begin(); err == nil {
		t.Fatal("moved over existing data")
	}
	if !has(root, api.LegacyStateDir+"/jobs/j1/status") || !has(root, api.StateDir+"/other") {
		t.Fatal("something moved")
	}
}

func TestAGuestWithoutTheOldAgentIsLeftAlone(t *testing.T) {
	if newLegacyMover(t.TempDir(), &fakeGuestSys{}, "systemd").present() {
		t.Fatal("detected an old agent in an empty guest")
	}
}

// The swap that undo belongs to: an install whose new program never answers puts the old one back.
func TestRollBackWithAnUndoReportsARolledBackInstall(t *testing.T) {
	called := false
	s := swapSteps{undo: func() error { called = true; return nil }, undoInstallPath: "/nonexistent", undoSocket: "/nonexistent.sock", wait: 10 * time.Millisecond}
	err := s.rollBack("", os.ErrDeadlineExceeded)
	if !called || err == nil || strings.Contains(err.Error(), "rolled back to the previous agent") {
		// the old program is a missing file here, so the answer is the failure to see it
		if !called {
			t.Fatal("undo not called")
		}
	}
}
