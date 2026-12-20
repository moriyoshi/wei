package main

import (
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(s), 0o755); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// An upload next to the installed file replaces it by a rename: the old file
// is kept aside under its marker, because on Windows a running program's file
// can be moved but not overwritten.
func TestPlaceExeMovesAndKeepsTheOldOneAside(t *testing.T) {
	dir := t.TempDir()
	dst, src := filepath.Join(dir, "agent.exe"), filepath.Join(dir, "agent.new-1.exe")
	write(t, dst, "old")
	write(t, src, "new")
	aside, err := placeExe(src, dst, 7)
	if err != nil {
		t.Fatal(err)
	}
	if read(t, dst) != "new" || aside != dst+".old-7" || read(t, aside) != "old" {
		t.Errorf("dst %q aside %q", read(t, dst), aside)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Error("the upload is still there")
	}
	if n := removeOld(dst); n != 1 {
		t.Errorf("removed %d", n)
	}
	if _, err := os.Stat(aside); !os.IsNotExist(err) {
		t.Error("the old file is still there")
	}
}

// A file from another folder is copied; the original stays.
func TestPlaceExeCopiesFromElsewhere(t *testing.T) {
	dst, src := filepath.Join(t.TempDir(), "sub", "agent.exe"), filepath.Join(t.TempDir(), "me.exe")
	write(t, src, "me")
	aside, err := placeExe(src, dst, 1)
	if err != nil || aside != "" || read(t, dst) != "me" || read(t, src) != "me" {
		t.Fatalf("%q %v", aside, err)
	}
}

// Installing the file that is already in place does nothing.
func TestPlaceExeInPlace(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "agent.exe")
	write(t, dst, "x")
	if aside, err := placeExe(dst, dst, 1); err != nil || aside != "" || read(t, dst) != "x" {
		t.Fatalf("%q %v", aside, err)
	}
}

// When the new file can't be put in place, the old one comes back: no agent at
// all is worse than an old one.
func TestPlaceExePutsTheOldOneBackOnFailure(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "agent.exe")
	write(t, dst, "old")
	if _, err := placeExe(filepath.Join(dir, "missing.exe"), dst, 1); err == nil {
		t.Fatal("no error")
	}
	if read(t, dst) != "old" {
		t.Errorf("%q", read(t, dst))
	}
}

// Only the files this install moved aside are removed.
func TestRemoveOldLeavesOtherFiles(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "agent.exe")
	for _, n := range []string{"agent.exe", "agent.exe.old-1", "agent.exe.old-2", "other.exe.old-1", "agent.exe.log"} {
		write(t, filepath.Join(dir, n), n)
	}
	if n := removeOld(dst); n != 2 {
		t.Errorf("removed %d", n)
	}
	for _, n := range []string{"agent.exe", "other.exe.old-1", "agent.exe.log"} {
		if _, err := os.Stat(filepath.Join(dir, n)); err != nil {
			t.Errorf("%s: %v", n, err)
		}
	}
}
