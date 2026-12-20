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

	"github.com/moriyoshi/wei/internal/plugin/imagecheck"
)

// dropPrivileges is what the program does before it opens a database or reads a request: the agent starts it as root (it has to, to reach the volume), the
// volume arrives owned by root, and what comes after is parsing what guests sent, as `wei-plugin` (uid 10001) and nothing else. When this is root and the
// image has the account, the data folder is given to it and the process becomes it (groups, gid, then uid), and it is checked that it can't come back. A
// program that is not root (a test, a person) keeps running as it is.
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
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	if err := chownTree(dataDir, uid, gid); err != nil {
		return fmt.Errorf("giving the data folder to %s: %w", imagecheck.Account, err)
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

// chownTree gives dir to the account, and what is in it too when dir was not the account's already. A tree that is the account's is not walked at every
// start: a volume can be large.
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
