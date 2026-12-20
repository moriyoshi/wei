package bootstrap

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// PathInfo describes a filesystem path for pool-source validation.
type PathInfo struct {
	Exists    bool
	IsDir     bool
	Btrfs     bool
	Subvolume bool // the root of a btrfs subvolume
}

// FS inspects paths. The real one uses statfs.
type FS interface {
	Inspect(path string) (PathInfo, error)
}

type osFS struct{}

// btrfsSuperMagic is BTRFS_SUPER_MAGIC from linux/magic.h.
const btrfsSuperMagic = 0x9123683E

// btrfsFirstInode is the inode number of every subvolume's root directory.
const btrfsFirstInode = 256

func (osFS) Inspect(p string) (PathInfo, error) {
	st, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return PathInfo{}, nil
	}
	if err != nil {
		return PathInfo{}, err
	}
	info := PathInfo{Exists: true, IsDir: st.IsDir()}
	var sfs unix.Statfs_t
	if err := unix.Statfs(p, &sfs); err != nil {
		return info, err
	}
	info.Btrfs = int64(sfs.Type) == btrfsSuperMagic
	if sys, ok := st.Sys().(*syscall.Stat_t); ok && info.Btrfs && info.IsDir {
		info.Subvolume = sys.Ino == btrfsFirstInode
	}
	return info, nil
}

// incusDir is where incusd keeps its own data; Incus refuses pool sources in
// it, other than the pool's own mount point, and we never want one there.
const incusDir = "/var/lib/incus"

// validatePoolPath checks that Incus's btrfs driver can use path as a source:
// it creates a subvolume there, so the path must not exist (and its parent must
// be a directory on btrfs), or be an existing subvolume root.
func validatePoolPath(f FS, path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return fmt.Errorf("pool path %q must be an absolute, clean path", path)
	}
	if path == incusDir || strings.HasPrefix(path, incusDir+"/") {
		return fmt.Errorf("pool path %q is inside %s, which Incus doesn't allow for a path source", path, incusDir)
	}
	info, err := f.Inspect(path)
	if err != nil {
		return fmt.Errorf("pool path %q: %w", path, err)
	}
	if info.Exists {
		if !info.Btrfs || !info.Subvolume {
			return fmt.Errorf("pool path %q exists but isn't the root of a btrfs subvolume; give a path that doesn't exist yet, "+
				"on a btrfs filesystem, and Incus will create the subvolume", path)
		}
		return nil
	}
	parent, err := f.Inspect(filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("pool path %q: %w", path, err)
	}
	switch {
	case !parent.Exists || !parent.IsDir:
		return fmt.Errorf("pool path %q: its parent directory %q doesn't exist (is the btrfs volume mounted?)", path, filepath.Dir(path))
	case !parent.Btrfs:
		return fmt.Errorf("pool path %q: %q isn't on a btrfs filesystem", path, filepath.Dir(path))
	}
	return nil
}
