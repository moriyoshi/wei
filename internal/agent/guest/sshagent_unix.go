//go:build !windows

package guest

import (
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
)

const sshAgentSupported = true

// defaultSSHAgentDir is where the sockets are: a folder per session under it, so that a socket is never reachable before it has its
// owner and mode.
const defaultSSHAgentDir = "/run/wei-agent-ssh"

func platformSSHAgentListen(dir, id, name string) (net.Listener, string, func(), error) {
	u, err := user.Lookup(name)
	if err != nil {
		return nil, "", nil, badf("user %q: %v", name, err)
	}
	uid, err1 := strconv.Atoi(u.Uid)
	gid, err2 := strconv.Atoi(u.Gid)
	if err1 != nil || err2 != nil {
		return nil, "", nil, badf("user %q has no numeric id", name)
	}
	if uid != os.Geteuid() && os.Geteuid() != 0 {
		return nil, "", nil, badf("the agent does not run as root, so it can't make a socket for %q", name)
	}
	if err := os.MkdirAll(dir, 0o711); err != nil {
		return nil, "", nil, err
	}
	if err := os.Chmod(dir, 0o711); err != nil {
		return nil, "", nil, err
	}
	sdir := filepath.Join(dir, id)
	_ = os.RemoveAll(sdir)
	if err := os.Mkdir(sdir, 0o700); err != nil {
		return nil, "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(sdir) }
	path := filepath.Join(sdir, "agent.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		cleanup()
		return nil, "", nil, err
	}
	// The folder is still ours alone; the socket gets its mode and owner, and then the folder is handed over.
	fail := func(err error) (net.Listener, string, func(), error) {
		_ = ln.Close()
		cleanup()
		return nil, "", nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return fail(err)
	}
	if os.Geteuid() == 0 {
		if err := os.Chown(path, uid, gid); err != nil {
			return fail(err)
		}
		if err := os.Chown(sdir, uid, gid); err != nil {
			return fail(err)
		}
	}
	return ln, path, cleanup, nil
}
