package e2e

// Safe deletion.
//
// A scenario may delete only inside directories this harness made for it with
// temp_dir(), and a directory is recognised as one of ours by its name
// (tempDirPrefix), not by what a scenario says. The design follows the
// lesson in cornus's pkg/e2e/removeall.go (Apache-2.0, see NOTICE): guarding
// against bad arguments is the wrong model, since one defect in the guard then
// puts the user's files at risk; limiting what CAN be deleted is the right one.
//
// resolveRemovable is pure (it deletes nothing), so its tests may feed it "/",
// "..", "$HOME" and symlinks that point out of the sandbox. Never write a test
// that drives sandbox.remove with a path outside t.TempDir().

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// tempDirPrefix is the name every directory made by temp_dir() starts with.
const tempDirPrefix = "wei-e2e-"

var errNoRoots = errors.New("this scenario has made no temp_dir(), so nothing may be removed")

// sandbox is the set of directories a scenario made.
type sandbox struct {
	mu    sync.Mutex
	roots []string
}

// mkdir makes a new directory under base (os.TempDir() when empty).
func (sb *sandbox) mkdir(base, label string) (string, error) {
	if base == "" {
		base = os.TempDir()
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(base, tempDirPrefix+label+"-")
	if err != nil {
		return "", err
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return "", err
	}
	sb.mu.Lock()
	sb.roots = append(sb.roots, dir)
	sb.mu.Unlock()
	return dir, nil
}

func (sb *sandbox) list() []string {
	sb.mu.Lock()
	defer sb.mu.Unlock()
	return append([]string(nil), sb.roots...)
}

// remove deletes path, which must be inside one of the sandbox's directories.
// It deletes what resolveRemovable returned, never the caller's raw string.
func (sb *sandbox) remove(path string) error {
	target, err := resolveRemovable(sb.list(), path)
	if err != nil {
		return err
	}
	return os.RemoveAll(target)
}

// removeAll deletes every directory the sandbox made.
func (sb *sandbox) removeAll() error {
	var errs []error
	for _, r := range sb.list() {
		if err := sb.remove(r); err != nil {
			errs = append(errs, err)
		}
	}
	sb.mu.Lock()
	sb.roots = nil
	sb.mu.Unlock()
	return errors.Join(errs...)
}

// resolveRemovable returns the absolute path that may be removed, or says why
// not. A path qualifies when, after resolving symlinks in its existing part, it
// is at or under a root whose base name starts with tempDirPrefix.
func resolveRemovable(roots []string, path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("path is empty")
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("path %q is not absolute; build it from a temp_dir()", path)
	}
	clean := filepath.Clean(path)
	var resolved []string
	for _, r := range roots {
		if r == "" || !filepath.IsAbs(r) || !strings.HasPrefix(filepath.Base(filepath.Clean(r)), tempDirPrefix) {
			continue
		}
		if rr, err := filepath.EvalSymlinks(filepath.Clean(r)); err == nil {
			resolved = append(resolved, rr)
		}
	}
	if len(resolved) == 0 {
		return "", errNoRoots
	}
	target := resolveExisting(clean)
	for _, root := range resolved {
		rel, err := filepath.Rel(root, target)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		return target, nil
	}
	return "", fmt.Errorf("path %q resolves to %q, which is outside every temp_dir() of this scenario", path, target)
}

// resolveExisting resolves symlinks as far down as the path exists and appends
// the rest, so removing a path that is already gone is a no-op, not an error.
func resolveExisting(path string) string {
	if r, err := filepath.EvalSymlinks(path); err == nil {
		return r
	}
	dir, base := filepath.Split(path)
	dir = filepath.Clean(dir)
	if dir == path || base == "" {
		return path
	}
	return filepath.Join(resolveExisting(dir), base)
}
