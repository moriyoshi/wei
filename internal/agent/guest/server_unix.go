//go:build !windows

package guest

import (
	"context"
	"errors"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/moriyoshi/wei/internal/agent/api"
)

const (
	defaultStateDir   = api.StateDir
	defaultSocketPath = api.SocketPath
)

// defaultSelfCmd re-executes this program. /proc/self/exe keeps working after
// an upgrade replaced the file on disk, and runs the same code as this server.
func defaultSelfCmd(args ...string) *exec.Cmd { return exec.Command("/proc/self/exe", args...) }

// Serve listens on the Unix socket until ctx ends. Running jobs are separate
// processes and are unaffected by it returning.
func (s *Server) Serve(ctx context.Context) error {
	runDir := filepath.Dir(s.opts.SocketPath)
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(runDir, 0o700); err != nil {
		return err
	}
	// The lock lives as long as the process; it is what makes "start the
	// agent if it isn't running" safe to do from several places at once.
	lock, err := os.OpenFile(filepath.Join(runDir, "agent.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) {
			return ErrAlreadyRunning
		}
		return err
	}
	_ = os.Remove(s.opts.SocketPath)
	old := syscall.Umask(0o077)
	ln, err := net.Listen("unix", s.opts.SocketPath)
	syscall.Umask(old)
	if err != nil {
		return err
	}
	if err := os.Chmod(s.opts.SocketPath, 0o600); err != nil {
		ln.Close()
		return err
	}
	defer os.Remove(s.opts.SocketPath)
	_ = os.WriteFile(filepath.Join(runDir, "agent.pid"), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
	defer os.Remove(filepath.Join(runDir, "agent.pid"))

	return s.serveOn(ctx, &credListener{Listener: ln, log: s.opts.Log})
}

// credListener drops connections from anyone but root or the agent's own
// user. The 0600 socket in a 0700 directory already guarantees that; this
// guards against the permissions being loosened by mistake.
type credListener struct {
	net.Listener
	log *log.Logger
}

func (l *credListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		uc, ok := c.(*net.UnixConn)
		if !ok {
			return c, nil
		}
		if peerOK(uc) {
			return c, nil
		}
		l.log.Printf("rejected connection from another user")
		c.Close()
	}
}

func peerOK(c *net.UnixConn) bool {
	raw, err := c.SyscallConn()
	if err != nil {
		return false
	}
	var cred *unix.Ucred
	var gerr error
	if err := raw.Control(func(fd uintptr) { cred, gerr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED) }); err != nil || gerr != nil {
		return false
	}
	return cred.Uid == 0 || int(cred.Uid) == os.Geteuid()
}
