package osapi

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// DefaultSocket is where incusd's /os proxy connects.
const DefaultSocket = "/run/incus-os/unix.socket"

var umaskMu sync.Mutex

// Listen creates the socket, owned by the current user with mode 0600. incusd
// runs as root and does the authorisation, so nobody else needs access and
// nobody else gets it. A stale socket from a crashed run is replaced; anything
// else at the path (a live listener, a regular file) is an error.
func Listen(path string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	if st, err := os.Lstat(path); err == nil {
		if st.Mode()&fs.ModeSocket == 0 {
			return nil, fmt.Errorf("%s exists and is not a socket; not removing it", path)
		}
		conn, derr := net.DialTimeout("unix", path, 2*time.Second)
		if derr == nil {
			conn.Close()
			return nil, fmt.Errorf("something is already listening on %s", path)
		}
		if !errors.Is(derr, syscall.ECONNREFUSED) && !errors.Is(derr, syscall.ENOENT) {
			return nil, fmt.Errorf("can't tell whether %s is stale: %w", path, derr)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	// The umask makes the socket private from the instant it exists; chmod
	// alone would leave a window.
	umaskMu.Lock()
	old := syscall.Umask(0o177)
	ln, err := net.Listen("unix", path)
	syscall.Umask(old)
	umaskMu.Unlock()
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// Serve serves on ln until Shutdown. It returns nil after a Shutdown.
func (s *Server) Serve(ln net.Listener) error {
	srv := &http.Server{
		Handler: s,
		// Header timeout only: bodies can be long (uploads through the
		// mounted provisioning API) and responses are open-ended (streams).
		ReadHeaderTimeout: 10 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
	s.mu.Lock()
	select {
	case <-s.closing:
		s.mu.Unlock()
		ln.Close()
		return nil
	default:
	}
	s.srv = srv
	s.mu.Unlock()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
