//go:build !windows

package guest

import (
	"errors"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"syscall"
)

// ownerOf says which user and group own a path.
func ownerOf(path string) (uid, gid uint32, ok bool) {
	st, err := os.Stat(path)
	if err != nil {
		return 0, 0, false
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return sys.Uid, sys.Gid, true
}

// asOwner makes the command run as the user that owns the folder when this process is root and that is someone else: Git's reading of a repository
// runs what the repository's configuration says (a filter, a program), and that is the owner's to run, not root's. The groups are the owner's own
// primary group only. The returned environment variables are HOME and the name for the owner.
func asOwner(cmd *exec.Cmd, folder string) {
	if os.Geteuid() != 0 {
		return
	}
	uid, gid, ok := ownerOf(folder)
	if !ok || uid == 0 {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uid, Gid: gid, Groups: []uint32{}}}
	home := "/nonexistent"
	if u, err := user.LookupId(strconv.FormatUint(uint64(uid), 10)); err == nil && u.HomeDir != "" {
		home = u.HomeDir
	}
	cmd.Env = append(cmd.Env, "HOME="+home, "XDG_CONFIG_HOME="+home+"/.config")
}

// gatherLock takes the lock that one gather at a time holds (the interval's and a hook's would use the same snapshots): it returns a function that
// gives it back, or an error that says another is running.
func gatherLock(dir string) (func(), error) {
	f, err := os.OpenFile(dir+"/gather.lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errGatherBusy
		}
		return nil, err
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}
