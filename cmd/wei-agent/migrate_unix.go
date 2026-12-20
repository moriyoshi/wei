//go:build !windows

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// Moving a guest from the agent of the name before wei (incus-provision-agent) to this one.
//
// `install` of the new program does it, inside the same swap that already has
// a health check and a rollback: the old service is stopped and disabled, its
// state directory is moved (not copied: jobs and the desktop's records live
// there), the new service is started, and only when it answers with the new
// file's hash for a moment are the old unit, program and runtime folders
// deleted. If it does not, undo puts it all back and starts the old agent
// again; install then ends with exitRolledBack like any other failed swap.
//
// A guest whose agent was never at the old names has none of these files and
// this does nothing.

// guestSys is what the migration asks of the guest's system, so that a test
// can run it with a folder for a root and no service manager.
type guestSys interface {
	run(timeout time.Duration, name string, args ...string) error
	// stopProcess ends the agent (or desktop) with this pid: SIGTERM, then SIGKILL.
	stopProcess(pid int)
	// isLegacy says whether pid is a process of the old agent (its program path or command line).
	isLegacyProcess(pid int) bool
}

type realGuestSys struct{}

func (realGuestSys) run(timeout time.Duration, name string, args ...string) error {
	return run(timeout, name, args...)
}
func (realGuestSys) stopProcess(pid int) { stopAgent(pid) }
func (realGuestSys) isLegacyProcess(pid int) bool {
	exe, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
	if err == nil && strings.TrimSuffix(exe, " (deleted)") == api.LegacyInstallPath {
		return true
	}
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	return err == nil && bytes.Contains(b, []byte(api.LegacyInstallPath))
}

type legacyMover struct {
	root string // "" is the real filesystem
	sys  guestSys
	init string // the guest's init system, as guest.DetectInit says
	// moved is true once the old agent was stopped (so that undo has something to do).
	moved       bool
	movedState  bool
	desktopGone bool
}

func newLegacyMover(root string, sys guestSys, init string) *legacyMover {
	return &legacyMover{root: root, sys: sys, init: init}
}

func (m *legacyMover) p(path string) string { return filepath.Join(m.root, path) }

func (m *legacyMover) exists(path string) bool { _, err := os.Lstat(m.p(path)); return err == nil }

func (m *legacyMover) systemdUnit() string {
	return m.p("/etc/systemd/system/" + api.LegacyServiceName + ".service")
}
func (m *legacyMover) openrcScript() string { return m.p("/etc/init.d/" + api.LegacyServiceName) }

// present says whether an agent of the old name was installed here.
func (m *legacyMover) present() bool {
	return m.exists(api.LegacyInstallPath) || m.exists(api.LegacyStateDir) ||
		m.exists("/etc/systemd/system/"+api.LegacyServiceName+".service") || m.exists("/etc/init.d/"+api.LegacyServiceName)
}

// begin stops the old agent and moves its state. After it, undo restores.
func (m *legacyMover) begin() error {
	m.moved = true
	switch m.init {
	case "systemd":
		_ = m.sys.run(30*time.Second, "systemctl", "stop", api.LegacyServiceName)
		_ = m.sys.run(30*time.Second, "systemctl", "disable", api.LegacyServiceName)
	case "openrc":
		_ = m.sys.run(30*time.Second, "rc-service", api.LegacyServiceName, "stop")
		_ = m.sys.run(30*time.Second, "rc-update", "del", api.LegacyServiceName, "default")
	}
	// An agent that no service manager started (a stray) still holds the old runtime folder.
	if b, err := os.ReadFile(m.p(filepath.Join(api.LegacyRunDir, "agent.pid"))); err == nil {
		if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 1 && m.sys.isLegacyProcess(pid) {
			m.sys.stopProcess(pid)
		}
	}
	m.stopLegacyDesktop()
	return m.moveState()
}

// stopLegacyDesktop ends a desktop the old agent started. Its sockets are under the old runtime
// base, which the new agent does not look at; the desktop that was enabled is started again
// by the new agent from the enabled record that moves with the state.
func (m *legacyMover) stopLegacyDesktop() {
	b, err := os.ReadFile(m.p(filepath.Join(api.LegacyStateDir, "desktop", "state.json")))
	if err != nil || jsonInt(b, "pid") <= 1 {
		return
	}
	if pid := jsonInt(b, "pid"); m.sys.isLegacyProcess(pid) {
		m.sys.stopProcess(pid)
		m.desktopGone = true
	}
	_ = os.Remove(m.p(filepath.Join(api.LegacyStateDir, "desktop", "state.json")))
}

func jsonInt(b []byte, key string) int {
	i := bytes.Index(b, []byte(`"`+key+`"`))
	if i < 0 {
		return 0
	}
	rest := bytes.TrimLeft(b[i+len(key)+2:], " \t\r\n:")
	n := 0
	for _, c := range rest {
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// moveState renames the old state directory to the new name. An empty new directory (a first
// start made it) is replaced; one with content is a conflict, and nothing moves.
func (m *legacyMover) moveState() error {
	from, to := m.p(api.LegacyStateDir), m.p(api.StateDir)
	if !m.exists(api.LegacyStateDir) {
		return nil
	}
	if ents, err := os.ReadDir(to); err == nil {
		if len(ents) > 0 {
			return fmt.Errorf("both %s and %s hold data; not moving one over the other", api.LegacyStateDir, api.StateDir)
		}
		if err := os.Remove(to); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	if err := os.Rename(from, to); err != nil {
		return fmt.Errorf("move the state of the old agent: %w", err)
	}
	m.movedState = true
	return nil
}

// undo puts the old agent back as it was: the new service is stopped and gone, the state is
// moved back and the old service is enabled and started.
func (m *legacyMover) undo() error {
	if !m.moved {
		return nil
	}
	switch m.init {
	case "systemd":
		_ = m.sys.run(30*time.Second, "systemctl", "stop", api.ServiceName)
		_ = m.sys.run(30*time.Second, "systemctl", "disable", api.ServiceName)
	case "openrc":
		_ = m.sys.run(30*time.Second, "rc-service", api.ServiceName, "stop")
		_ = m.sys.run(30*time.Second, "rc-update", "del", api.ServiceName, "default")
	}
	if b, err := os.ReadFile(m.p(filepath.Join(api.RunDir, "agent.pid"))); err == nil {
		if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 1 {
			m.sys.stopProcess(pid)
		}
	}
	if m.movedState {
		// The new agent may have made files in the moved state; they come back with it.
		if err := os.Rename(m.p(api.StateDir), m.p(api.LegacyStateDir)); err != nil {
			return fmt.Errorf("move the state back: %w", err)
		}
		m.movedState = false
	}
	_ = os.Remove(m.p(api.InstallPath))
	_ = os.Remove(m.p(api.InstallPath + previousSuffix))
	_ = os.Remove(m.p(api.InstallDir)) // only when empty
	switch m.init {
	case "systemd":
		_ = os.Remove(m.p("/etc/systemd/system/" + api.ServiceName + ".service"))
		_ = m.sys.run(30*time.Second, "systemctl", "daemon-reload")
		if err := m.sys.run(30*time.Second, "systemctl", "enable", api.LegacyServiceName); err != nil {
			return err
		}
		_ = m.sys.run(30*time.Second, "systemctl", "reset-failed", api.LegacyServiceName)
		return m.sys.run(60*time.Second, "systemctl", "start", api.LegacyServiceName)
	case "openrc":
		_ = os.Remove(m.p("/etc/init.d/" + api.ServiceName))
		if err := m.sys.run(30*time.Second, "rc-update", "add", api.LegacyServiceName, "default"); err != nil {
			return err
		}
		return m.sys.run(60*time.Second, "rc-service", api.LegacyServiceName, "start")
	}
	return nil
}

// finish deletes what is left of the old agent, after the new one was seen to answer, and moves
// the files it made in the guest to the new names.
func (m *legacyMover) finish() {
	switch m.init {
	case "systemd":
		_ = os.Remove(m.systemdUnit())
		_ = m.sys.run(30*time.Second, "systemctl", "daemon-reload")
		_ = m.sys.run(30*time.Second, "systemctl", "reset-failed", api.LegacyServiceName)
	case "openrc":
		_ = os.Remove(m.openrcScript())
	}
	_ = os.Remove(m.p(api.LegacyInstallPath))
	_ = os.Remove(m.p(api.LegacyInstallPath + previousSuffix))
	removeMatching(m.p(api.LegacyInstallDir), filepath.Base(api.LegacyInstallPath)+".")
	_ = os.Remove(m.p(api.LegacyInstallDir)) // only when empty
	_ = os.RemoveAll(m.p(api.LegacyRunDir))
	_ = os.RemoveAll(m.p(api.LegacyDesktopRunBase))
	_ = os.Remove(m.p("/run/" + api.LegacyServiceName + ".pid"))
	_ = os.Remove(m.p("/var/log/" + api.LegacyServiceName + ".log"))
	m.moveGuestFiles()
}

func removeMatching(dir, prefix string) {
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), prefix) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// moveGuestFiles renames what the old agent wrote in the guest. The agent itself reads the old
// markers too (authorized_keys, /etc/hosts, the desktop's shell files, the sudoers drop-in), and
// rewrites them at its next use; this makes the guest look right at once.
func (m *legacyMover) moveGuestFiles() {
	// sudoers drop-ins: the content has no name in it, so a rename is all it takes.
	dir := m.p("/etc/sudoers.d")
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if n, ok := strings.CutPrefix(e.Name(), "90-incus-provision-"); ok && e.Type().IsRegular() {
			if _, err := os.Lstat(filepath.Join(dir, "90-wei-"+n)); err != nil {
				_ = os.Rename(filepath.Join(dir, e.Name()), filepath.Join(dir, "90-wei-"+n))
			} else {
				_ = os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}
	// The line the agent keeps in /etc/hosts.
	if b, err := os.ReadFile(m.p("/etc/hosts")); err == nil && bytes.Contains(b, []byte("# incus-provision")) {
		lines := strings.Split(string(b), "\n")
		for i, l := range lines {
			if t := strings.TrimSpace(l); strings.HasSuffix(t, "# incus-provision") {
				lines[i] = strings.TrimSuffix(strings.TrimRight(l, " \t"), "# incus-provision") + "# wei"
			}
		}
		_ = os.WriteFile(m.p("/etc/hosts"), []byte(strings.Join(lines, "\n")), 0o644)
	}
	// The desktop's files for login shells; the new agent writes its own when the desktop starts.
	for _, p := range []string{"/etc/profile.d/incus-provision-desktop.sh", "/etc/fish/conf.d/incus-provision-desktop.fish"} {
		if b, err := os.ReadFile(m.p(p)); err == nil && bytes.Contains(b[:min(len(b), 512)], []byte("incus-provision-agent: written while")) {
			_ = os.Remove(m.p(p))
		}
	}
}
