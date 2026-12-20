package box

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// FreeSpace returns the bytes an unprivileged writer can still use in dir's
// file system. Tests replace it where a box operation takes one.
type FreeSpace func(dir string) (uint64, error)

// DiskFree is the FreeSpace of the real file system.
func DiskFree(dir string) (uint64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil
}

// CheckSpace fails with a plain message when dir has less than need bytes
// free. A nil free uses the real file system.
func CheckSpace(free FreeSpace, dir string, need int64, what string) error {
	if free == nil {
		free = DiskFree
	}
	have, err := free(dir)
	if err != nil {
		return fmt.Errorf("check the free disk space in %s: %w", dir, err)
	}
	if need > 0 && have < uint64(need) {
		return fmt.Errorf("not enough free disk space in %s for %s: about %s needed, %s free", dir, what, human(need), human(int64(have)))
	}
	return nil
}

func human(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// SpaceFor estimates the scratch space converting a box of the given size
// needs: the box itself is already on disk, and the converted root file system
// and the image are written beside it, with room to spare.
func SpaceFor(boxSize int64) int64 { return 3*boxSize + 256<<20 }
