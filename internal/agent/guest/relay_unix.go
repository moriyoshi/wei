//go:build !windows

package guest

import (
	"net"
	"os"
	"os/user"
	"strconv"

	"github.com/moriyoshi/wei/internal/agent/api"
)

const relaySupported = true

// platformRelayListen makes a relay's socket for the named user. The socket is made inside a folder that only this process can enter,
// gets its mode and owner there, and only then is the folder opened to be traversed: it is never reachable before it has its owner.
func platformRelayListen(dir, name, who string) (net.Listener, string, func(), error) {
	u, err := user.Lookup(who)
	if err != nil {
		return nil, "", nil, badf("user %q: %v", who, err)
	}
	uid, err1 := strconv.Atoi(u.Uid)
	gid, err2 := strconv.Atoi(u.Gid)
	if err1 != nil || err2 != nil {
		return nil, "", nil, badf("user %q has no numeric id", who)
	}
	if uid != os.Geteuid() && os.Geteuid() != 0 {
		return nil, "", nil, badf("the agent does not run as root, so it can't make a socket for %q", who)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, "", nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, "", nil, err
	}
	path := api.RelaySocket(dir, name)
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, "", nil, err
	}
	cleanup := func() { _ = os.Remove(path) }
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
	}
	// The folder may be traversed by anybody; the socket's own mode (0600, its owner) says who may connect.
	if err := os.Chmod(dir, 0o711); err != nil {
		return fail(err)
	}
	return ln, path, cleanup, nil
}
