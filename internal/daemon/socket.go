package daemon

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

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
// never reachable beyond its owner until ownership and mode are final, and
// the group is applied before the mode opens the socket to it.
//
// The socket is bound inside a private (0700) folder next to its final place,
// given its group and mode there, and linked into place. That keeps it closed
// to others without the process-wide umask, which changes the mode of every
// file and folder any other goroutine creates while it is tightened (a daemon
// with 0700 state folders made 0600 is one that can't open them).
//
// The private route needs a longer path than the final one (the folder and the
// name inside it), and the path of a Unix socket is limited (108 bytes on
// Linux). When the temporary path would be longer than the final one, which
// is the only one known to fit, the socket is bound at its final place
// instead, which is safe only if the umask already keeps group and others
// from writing to it: connecting to a socket needs write permission. If the
// umask doesn't, the call is refused.
func listenUnix(path, group string, groupRequired bool, mode os.FileMode, log *slog.Logger) (net.Listener, error) {
	if len(path) > maxSocketPath {
		// It could be linked into place but nothing could connect to it.
		return nil, fmt.Errorf("the socket path %s is %d bytes, more than the %d a Unix socket can have; use a shorter one", path, len(path), maxSocketPath)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	if err := removeStaleSocket(path); err != nil {
		return nil, err
	}

	bindPath := path // where the socket is bound and prepared
	linkIn := false  // whether it is linked to path afterwards
	// The private folder whenever its path fits; only a deep folder with a short name falls to the bind in place.
	if len(filepath.Join(dir, privateFolderLen, "s")) <= maxSocketPath {
		priv, err := privateFolder(dir)
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(priv)
		bindPath = filepath.Join(priv, "s")
		linkIn = true
	} else if err := checkUmaskKeepsOthersOut(path); err != nil {
		return nil, err
	}

	ln, err := net.Listen("unix", bindPath)
	if err != nil {
		return nil, err
	}
	if linkIn {
		ln.(*net.UnixListener).SetUnlinkOnClose(false) // the name changes below
	}
	fail := func(err error) (net.Listener, error) {
		ln.Close() // removes the socket at path when it was bound there
		return nil, err
	}

	if group != "" {
		if err := chgrp(bindPath, group); err != nil {
			if groupRequired {
				return fail(err)
			}
			// The default group (incus-admin) doesn't exist on every host,
			// and an unprivileged developer can't chown. The socket then
			// keeps the daemon's own group, which is safe, just narrower.
			log.Warn("leaving the socket's group unchanged", "group", group, "error", err)
		}
	}
	if err := os.Chmod(bindPath, mode); err != nil {
		return fail(err)
	}
	if linkIn {
		// A link, not a rename: it never replaces a socket that a daemon which
		// started at the same moment has made (the bind itself refused that).
		if err := os.Link(bindPath, path); err != nil {
			return fail(err)
		}
	}
	return &socketListener{Listener: ln, path: path}, nil
}

// maxSocketPath is the longest path a Unix socket can have on Linux (the 108
// bytes of sun_path include the end of string). Other systems allow less, and
// refuse a longer one themselves.
const maxSocketPath = 107

// privateFolderLen is a name as long as the folders privateFolder makes.
const privateFolderLen = ".xxx"

// privateFolder makes a folder only the daemon's user can enter, in dir. Its
// name is as short as it can be kept unique (a dot and three hex digits, tried
// again when taken), since the path of a Unix socket is limited, and the
// socket is bound in it under the name s.
func privateFolder(dir string) (string, error) {
	var lastErr error
	for range 100 {
		var b [2]byte
		if _, err := rand.Read(b[:]); err != nil {
			return "", err
		}
		p := filepath.Join(dir, "."+hex.EncodeToString(b[:])[:3])
		err := os.Mkdir(p, 0o700)
		if err == nil {
			return p, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
		lastErr = err
	}
	return "", lastErr
}

// readUmask tells the process's umask without changing it (a variable for
// tests).
var readUmask = procUmask

func procUmask() (int, error) {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[0] == "Umask:" {
			m, err := strconv.ParseUint(f[1], 8, 32)
			return int(m), err
		}
	}
	return 0, errors.New("no Umask line in /proc/self/status")
}

// checkUmaskKeepsOthersOut says whether a socket bound at path starts out
// closed to everyone but its owner: the kernel makes it with the mode 0777
// less the umask, and nobody can connect to it without write permission.
func checkUmaskKeepsOthersOut(path string) error {
	const want = 0o022
	m, err := readUmask()
	if err != nil {
		return fmt.Errorf("can't make the socket %s: its path is too long to prepare it in a private folder next to it, and the umask can't be read to bind it in place safely: %w", path, err)
	}
	if m&want != want {
		return fmt.Errorf("can't make the socket %s: its path is too long to prepare it in a private folder next to it, and the umask %#04o would leave it open to the group or others until its mode is set; use a shorter socket path or a umask of 022", path, m)
	}
	return nil
}

// socketListener removes the socket's file when it is closed, as a listener
// does that bound the name itself.
type socketListener struct {
	net.Listener
	path string
}

func (l *socketListener) Close() error {
	err := l.Listener.Close()
	if st, serr := os.Lstat(l.path); serr == nil && st.Mode()&fs.ModeSocket != 0 {
		_ = os.Remove(l.path)
	}
	return err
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
