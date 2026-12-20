package machine

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/moriyoshi/wei/api"
)

// mkdirAllOwned creates p and any missing parents, giving the owner every
// directory it created and no others.
//
// The daemon runs as root, and anything below p's existing part can be
// changed by the owner while it works, so nothing is followed by name. The
// existing part is resolved once (symlinks there, such as ~/src pointing to
// another disk, are legitimate and are followed), and is then walked
// component by component with O_NOFOLLOW from the root. The missing part is
// made with mkdirat and fchown on directory descriptors, so a symlink put in
// its place can't redirect either. The owner must be able to create the
// directory themselves where it goes: root doesn't make folders anywhere the
// owner couldn't.
func mkdirAllOwned(p string, owner api.Owner) error {
	p = filepath.Clean(p)
	if !filepath.IsAbs(p) {
		return fmt.Errorf("%s is not an absolute path", p)
	}
	base, missing := p, []string(nil)
	for {
		_, err := os.Stat(base)
		if err == nil {
			break
		}
		if !os.IsNotExist(err) {
			return err
		}
		missing = append([]string{filepath.Base(base)}, missing...)
		if parent := filepath.Dir(base); parent != base {
			base = parent
			continue
		}
		return fmt.Errorf("%s doesn't exist", base)
	}
	if len(missing) == 0 {
		return nil
	}
	resolved, err := filepath.EvalSymlinks(base)
	if err != nil {
		return err
	}

	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	step := func(name string, create bool) error {
		var st unix.Stat_t
		if create {
			if err := unix.Mkdirat(fd, name, 0o755); err != nil {
				return err
			}
		}
		next, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
				return fmt.Errorf("%s is a symbolic link or not a directory; refusing to follow it", name)
			}
			return err
		}
		_ = unix.Close(fd)
		fd = next
		if create {
			if err := unix.Fchown(fd, owner.UID, owner.GID); err != nil && os.Geteuid() == 0 {
				return err
			}
			return nil
		}
		if err := unix.Fstat(fd, &st); err != nil {
			return err
		}
		if !mayAccess(&st, owner, 0o1) {
			return fmt.Errorf("the owner (uid %d) can't enter %s", owner.UID, name)
		}
		return nil
	}
	for _, name := range strings.Split(strings.TrimPrefix(resolved, "/"), "/") {
		if name == "" {
			continue
		}
		if err := step(name, false); err != nil {
			return err
		}
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if !mayAccess(&st, owner, 0o3) {
		return fmt.Errorf("the owner (uid %d) isn't allowed to create folders in %s", owner.UID, resolved)
	}
	for _, name := range missing {
		// An entry that appeared since the check, even a symlink, makes
		// Mkdirat fail with EEXIST rather than being used.
		if err := step(name, true); err != nil {
			return err
		}
	}
	return nil
}

// mayAccess reports whether the owner has all of the given permission bits
// (4 read, 2 write, 1 search) on a directory, by the mode alone: ACLs aren't
// consulted, so a directory open to the owner only through an ACL is refused.
func mayAccess(st *unix.Stat_t, owner api.Owner, want uint32) bool {
	if owner.UID == 0 {
		return true
	}
	mode := st.Mode
	var bits uint32
	switch {
	case int(st.Uid) == owner.UID:
		bits = (mode >> 6) & 7
	case int(st.Gid) == owner.GID || inGroup(owner.UID, int(st.Gid)):
		bits = (mode >> 3) & 7
	default:
		bits = mode & 7
	}
	return bits&want == want
}

// inGroup reports whether the user belongs to a group beyond their primary
// one.
func inGroup(uid, gid int) bool {
	u, err := user.LookupId(strconv.Itoa(uid))
	if err != nil {
		return false
	}
	groups, err := u.GroupIds()
	return err == nil && slices.Contains(groups, strconv.Itoa(gid))
}
