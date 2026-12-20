package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/agent/api"
)

type fakeWin struct {
	services map[string]string // name -> "running" | "stopped"
	paths    map[string]bool   // true: a folder with data
	log      []string
	failStop string
}

func (f *fakeWin) note(s string) { f.log = append(f.log, s) }

func (f *fakeWin) serviceExists(n string) bool { _, ok := f.services[n]; return ok }
func (f *fakeWin) stopService(n string) error {
	f.note("stop " + n)
	if n == f.failStop {
		return errors.New("stuck")
	}
	f.services[n] = "stopped"
	return nil
}
func (f *fakeWin) startService(n string) error {
	f.note("start " + n)
	f.services[n] = "running"
	return nil
}
func (f *fakeWin) deleteService(n string) error {
	f.note("delete " + n)
	delete(f.services, n)
	return nil
}
func (f *fakeWin) pathExists(p string) bool { _, ok := f.paths[p]; return ok }
func (f *fakeWin) isEmptyDir(p string) bool { return !f.paths[p] }
func (f *fakeWin) rename(a, b string) error {
	f.note("rename " + a + " -> " + b)
	f.paths[b] = f.paths[a]
	delete(f.paths, a)
	return nil
}
func (f *fakeWin) remove(p string) error { f.note("remove " + p); delete(f.paths, p); return nil }
func (f *fakeWin) removeTree(p string)   { f.note("tree " + p); delete(f.paths, p) }

func oldWindows() *fakeWin {
	return &fakeWin{
		services: map[string]string{api.LegacyServiceName: "running"},
		paths:    map[string]bool{api.LegacyWindowsInstallPath: false, api.LegacyWindowsInstallDir: true, api.LegacyWindowsStateDir: true},
	}
}

func TestWindowsAgentMovesToTheNewServiceAndFolders(t *testing.T) {
	f := oldWindows()
	m := &winMover{sys: f}
	if !m.present() {
		t.Fatal("not detected")
	}
	if err := m.begin(); err != nil {
		t.Fatal(err)
	}
	if f.services[api.LegacyServiceName] != "stopped" || !f.paths[api.WindowsStateDir] || f.pathExists(api.LegacyWindowsStateDir) {
		t.Fatalf("after begin: %v %v", f.services, f.paths)
	}
	f.services[api.ServiceName] = "running" // what configureService made
	m.finish()
	if f.serviceExists(api.LegacyServiceName) || f.pathExists(api.LegacyWindowsInstallDir) || !f.serviceExists(api.ServiceName) {
		t.Fatalf("after finish: %v %v", f.services, f.paths)
	}
}

func TestWindowsMoveIsUndoneWhenTheNewServiceDoesNotAnswer(t *testing.T) {
	f := oldWindows()
	m := &winMover{sys: f}
	if err := m.begin(); err != nil {
		t.Fatal(err)
	}
	f.services[api.ServiceName] = "running"
	f.paths[api.WindowsInstallDir] = true
	if err := m.undo(); err != nil {
		t.Fatal(err)
	}
	if f.serviceExists(api.ServiceName) || f.pathExists(api.WindowsInstallDir) || !f.paths[api.LegacyWindowsStateDir] || f.services[api.LegacyServiceName] != "running" {
		t.Fatalf("after undo: %v %v\n%s", f.services, f.paths, strings.Join(f.log, "\n"))
	}
}

func TestWindowsStateInBothPlacesIsNotMerged(t *testing.T) {
	f := oldWindows()
	f.paths[api.WindowsStateDir] = true
	if err := (&winMover{sys: f}).begin(); err == nil {
		t.Fatal("moved over data")
	}
}
