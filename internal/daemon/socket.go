package daemon

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"
)

// umaskMu serialises the brief umask change around creating the socket.
var umaskMu sync.Mutex

// removeStaleSocket deletes path if it is a socket nobody listens on. It
// refuses to touch anything else: the path is configurable, and removing "a
// stale socket" must never be a way to delete a regular file or a live daemon's
// socket.
func removeStaleSocket(path string) error {
	st, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if st.Mode()&fs.ModeSocket == 0 {
		return fmt.Errorf("%s exists and is not a socket; not removing it", path)
	}
	conn, err := net.DialTimeout("unix", path, 2*time.Second)
	if err == nil {
		conn.Close()
		return fmt.Errorf("another daemon is already listening on %s", path)
	}
	if !errors.Is(err, syscall.ECONNREFUSED) && !errors.Is(err, syscall.ENOENT) {
		// Timed out or was refused permission: we can't tell that it's stale.
		return fmt.Errorf("can't tell whether %s is stale: %w", path, err)
	}
	return os.Remove(path)
}

// listenUnix creates the API socket: stale ones are replaced, the socket is
// never accessible beyond its owner until ownership and mode are final, and
// the group is applied before the mode opens the socket to it.
func listenUnix(path, group string, groupRequired bool, mode os.FileMode, log *slog.Logger) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	if err := removeStaleSocket(path); err != nil {
		return nil, err
	}

	umaskMu.Lock()
	old := syscall.Umask(0o177)
	ln, err := net.Listen("unix", path)
	syscall.Umask(old)
	umaskMu.Unlock()
	if err != nil {
		return nil, err
	}
	fail := func(err error) (net.Listener, error) {
		ln.Close() // also unlinks the socket
		return nil, err
	}

	if group != "" {
		if err := chgrp(path, group); err != nil {
			if groupRequired {
				return fail(err)
			}
			// The default group (incus-admin) doesn't exist on every host,
			// and an unprivileged developer can't chown. The socket then
			// keeps the daemon's own group, which is safe, just narrower.
			log.Warn("leaving the socket's group unchanged", "group", group, "error", err)
		}
	}
	if err := os.Chmod(path, mode); err != nil {
		return fail(err)
	}
	return ln, nil
}

func chgrp(path, group string) error {
	gid, err := strconv.Atoi(group)
	if err != nil {
		g, lerr := user.LookupGroup(group)
		if lerr != nil {
			return fmt.Errorf("group %q: %w", group, lerr)
		}
		if gid, err = strconv.Atoi(g.Gid); err != nil {
			return err
		}
	}
	if err := os.Chown(path, -1, gid); err != nil {
		return fmt.Errorf("set socket group %q: %w", group, err)
	}
	return nil
}
