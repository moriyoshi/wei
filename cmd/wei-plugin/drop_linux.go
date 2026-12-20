//go:build linux

package main

import (
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin/gossip"
	"github.com/moriyoshi/wei/internal/plugin/imagecheck"
)

// dropPrivileges is what a plugin from a box image does before anything of the plugin runs: the agent starts the job as root (it has to, to reach the
// volume), the volume arrives owned by root, and the plugin is to serve guests' bytes to Git as `wei-plugin` (uid 10001) and nothing else. So: when this
// is root and the image has the account, give the data folder to it, and become it (groups, gid, then uid), and check that it can't come back.
// An image without the account (the daemon's own, whose plugins are written by us and do not run Git) keeps running as it is.
func dropPrivileges(dataDir string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	u, err := user.Lookup(imagecheck.Account)
	if err != nil {
		return nil
	}
	uid, err1 := strconv.Atoi(u.Uid)
	gid, err2 := strconv.Atoi(u.Gid)
	if err1 != nil || err2 != nil || uid == 0 || gid == 0 {
		return fmt.Errorf("the account %s has the ids %s:%s", imagecheck.Account, u.Uid, u.Gid)
	}
	if dataDir != "" {
		if err := os.MkdirAll(dataDir, 0o700); err != nil {
			return err
		}
		if err := chownTree(dataDir, uid, gid); err != nil {
			return fmt.Errorf("giving the data folder to %s: %w", imagecheck.Account, err)
		}
	}
	// A volume of a template that was attached before the start (Gossip's export) is given to the account too: it is the plugin's to write. One that is
	// attached later has the mode its template asked for, which lets the account write there.
	for _, d := range []string{api.GossipPluginExportPath} {
		if st, err := os.Stat(d); err == nil && st.IsDir() && gossip.IsMount(d) {
			if err := os.Chown(d, uid, gid); err != nil {
				return fmt.Errorf("giving %s to %s: %w", d, imagecheck.Account, err)
			}
			_ = os.Chmod(d, 0o755)
		}
	}
	syscall.Umask(0o022)
	if err := syscall.Setgroups(nil); err != nil {
		return err
	}
	if err := syscall.Setgid(gid); err != nil {
		return err
	}
	if err := syscall.Setuid(uid); err != nil {
		return err
	}
	if syscall.Getuid() != uid || syscall.Geteuid() != uid || syscall.Getgid() != gid || syscall.Getegid() != gid {
		return fmt.Errorf("could not become %s", imagecheck.Account)
	}
	if err := syscall.Setuid(0); err == nil {
		return fmt.Errorf("%s can become root again", imagecheck.Account)
	}
	_ = os.Setenv("HOME", imagecheck.AccountHome)
	return nil
}

// chownTree gives dir to the account, and what is in it too when dir was not the account's already (a volume that a first start has just made, or
// that an earlier run of another account wrote). A tree that is the account's is not walked at every start: a volume can be large.
func chownTree(dir string, uid, gid int) error {
	var st syscall.Stat_t
	if err := syscall.Stat(dir, &st); err != nil {
		return err
	}
	if err := os.Chown(dir, uid, gid); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	if int(st.Uid) == uid && int(st.Gid) == gid {
		return nil
	}
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		return os.Lchown(p, uid, gid)
	})
}
