//go:build !windows

package guest

import (
	"fmt"
	"github.com/moriyoshi/wei/internal/agent/api"
	"os"
	"os/user"
	"strconv"
	"syscall"
)

// tmpfsMagic is the file system type of a tmpfs in statfs's answer.
const tmpfsMagic = 0x01021994

func platformProjectorOps() projectorOps {
	return projectorOps{
		mountTmpfs: func(path string, size int) error {
			return syscall.Mount("tmpfs", path, "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, fmt.Sprintf("size=%d,mode=0755", size))
		},
		isTmpfs: func(path string) bool {
			var st syscall.Statfs_t
			return syscall.Statfs(path, &st) == nil && int64(st.Type) == tmpfsMagic && isMountPoint(path)
		},
		unmount: func(path string) error {
			if err := syscall.Unmount(path, 0); err != nil {
				// Something still has a file open: detach it from the tree; the memory goes when the last holder lets go.
				return syscall.Unmount(path, syscall.MNT_DETACH)
			}
			return nil
		},
		lookup: lookupOwner,
		chown:  os.Lchown,
		tmpfs:  true,
	}
}

// isMountPoint says whether path is on another device than its parent.
func isMountPoint(path string) bool {
	var a, b syscall.Stat_t
	if syscall.Stat(path, &a) != nil || syscall.Stat(path+"/..", &b) != nil {
		return false
	}
	return a.Dev != b.Dev
}

// lookupOwner resolves a user name or a number in this machine.
func lookupOwner(owner string) (int, int, error) {
	if n, err := strconv.Atoi(owner); err == nil {
		if n < 0 {
			return 0, 0, fmt.Errorf("%q is not a user id", owner)
		}
		if u, err := user.LookupId(owner); err == nil {
			if g, err := strconv.Atoi(u.Gid); err == nil {
				return n, g, nil
			}
		}
		return n, n, nil
	}
	u, err := user.Lookup(owner)
	if err != nil {
		return 0, 0, fmt.Errorf("no user %q in this machine", owner)
	}
	uid, err1 := strconv.Atoi(u.Uid)
	gid, err2 := strconv.Atoi(u.Gid)
	if err1 != nil || err2 != nil {
		return 0, 0, fmt.Errorf("user %q has no numeric id", owner)
	}
	return uid, gid, nil
}

const defaultVolumesDir = api.DefaultVolumesDir

// volumesSupported: this system projects volumes (every one does; Windows without a tmpfs).
const volumesSupported = true
