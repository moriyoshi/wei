package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// These tests exercise resolveRemovable, which deletes nothing. Do not write
// a test that calls sandbox.remove with a path outside t.TempDir().

func TestResolveRemovable(t *testing.T) {
	base := t.TempDir()
	sb := &sandbox{}
	root, err := sb.mkdir(base, "t")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(filepath.Base(root), tempDirPrefix) {
		t.Fatalf("root %s lacks the prefix", root)
	}
	outside := t.TempDir()
	// A symlink inside the sandbox that points out of it.
	link := filepath.Join(root, "escape")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	home, _ := os.UserHomeDir()
	roots := sb.list()

	for _, ok := range []string{root, filepath.Join(root, "a", "b"), filepath.Join(root, "missing")} {
		if got, err := resolveRemovable(roots, ok); err != nil {
			t.Errorf("%s should be removable: %v", ok, err)
		} else if !strings.HasPrefix(got, mustEval(t, root)) {
			t.Errorf("%s resolved to %s", ok, got)
		}
	}
	for _, bad := range []string{
		"", "   ", "/", ".", "..", "relative/path", "$HOME", home, "/etc", "/tmp", base, outside,
		root + "/..", root + "/../x", filepath.Join(root, "..", "elsewhere"),
		link, filepath.Join(link, "file"), // through a symlink out of the sandbox
	} {
		if got, err := resolveRemovable(roots, bad); err == nil {
			t.Errorf("%q must be refused, but resolves to %s", bad, got)
		}
	}
	// A root that does not carry the prefix is not a root, whatever claimed it.
	if _, err := resolveRemovable([]string{outside, "/", ""}, outside); err == nil {
		t.Error("a directory without the harness prefix became a deletion root")
	}
	if _, err := resolveRemovable(nil, root); err != errNoRoots {
		t.Errorf("no roots: %v", err)
	}
}

func TestSandboxRemove(t *testing.T) {
	base := t.TempDir()
	sb := &sandbox{}
	root, _ := sb.mkdir(base, "t")
	if err := os.WriteFile(filepath.Join(root, "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(base, "keep")
	os.WriteFile(keep, []byte("x"), 0o644)
	if err := sb.remove(keep); err == nil {
		t.Error("removed a file outside the sandbox")
	}
	if err := sb.removeAll(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); err == nil {
		t.Error("the sandbox directory survived removeAll")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Error("a neighbour of the sandbox was removed")
	}
}

func mustEval(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
