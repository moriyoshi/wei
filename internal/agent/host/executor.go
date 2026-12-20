// Package host is the supervisor's side of the guest agent protocol: it
// installs the agent through Incus exec, speaks HTTP to it over an exec
// session, and treats everything it hears back as untrusted.
package host

import (
	"context"
	"errors"
	"io"
	"io/fs"
)

// Command describes a process to run inside an instance.
type Command struct {
	Argv []string
	Env  map[string]string
	Dir  string
}

// IO carries a command's standard streams. Any field may be nil.
type IO struct {
	// Stdin is copied to the process. When it returns EOF the process's
	// stdin must be closed (half-closed: output keeps flowing).
	Stdin io.Reader
	// Stdout and Stderr receive output. Writes may block to apply back
	// pressure and may fail once the consumer is gone; a failed write should
	// end the session.
	Stdout, Stderr io.Writer
}

// FileMeta is the ownership and mode a written file must get.
type FileMeta struct {
	Mode     fs.FileMode // permission bits only
	UID, GID int
}

// Executor is what the host side needs from Incus. The real implementation
// wraps the Incus client (instance exec and the instance file API); tests use
// podman. Implementations must be safe for concurrent use: the transport runs
// several exec sessions against one instance at once.
type Executor interface {
	// Exec runs cmd in the instance as root and returns its exit status after
	// the process ended and all its output was delivered to io. A non-zero
	// exit status is not an error; err is for failures to run the command at
	// all (instance missing or stopped, transport lost). Cancelling ctx must
	// abort the session and the process. Exec must return once the process
	// has exited even if io.Stdin is blocked in a read that never completes.
	Exec(ctx context.Context, instance string, cmd Command, io IO) (exitCode int, err error)

	// WriteFile creates or replaces the file at path with the content of r and
	// applies meta. It creates missing parent directories (mode 0755, root).
	WriteFile(ctx context.Context, instance, path string, r io.Reader, meta FileMeta) error

	// ReadFile returns at most max bytes of the file at path. A missing file
	// must be reported with an error matching fs.ErrNotExist.
	ReadFile(ctx context.Context, instance, path string, max int64) ([]byte, error)
}

// ErrNotExist is what Executor.ReadFile wraps for a missing file.
var ErrNotExist = fs.ErrNotExist

// Errors returned by the client.
var (
	// ErrInvalidReply means the guest sent something outside the protocol or
	// beyond its limits. The guest is untrusted, so this is never retried.
	ErrInvalidReply = errors.New("invalid reply from guest agent")
	// ErrUnreachable means the agent could not be reached after retrying.
	ErrUnreachable = errors.New("guest agent unreachable")
	// ErrRolledBack means a new guest agent was installed, did not answer in time, and the guest put the previous one back.
	ErrRolledBack = errors.New("the new guest agent did not start; the previous one was put back")
	// ErrCannotRun means the agent's file is there but the guest can't run it
	// (not executable, or a wrong architecture or missing loader): waiting
	// won't change that.
	ErrCannotRun = errors.New("the guest can't run the agent")
	// ErrNoDesktop means the machine has no running desktop.
	ErrNoDesktop = errors.New("no desktop is running")
	// ErrNoSession means a desktop runs but nobody is signed in to it.
	ErrNoSession = errors.New("nobody is signed in to the desktop")
	// ErrSecureDesktop means the desktop shows a screen that windows cannot be
	// listed on or driven through (a consent or lock screen).
	ErrSecureDesktop = errors.New("the desktop is showing a secure screen")
	// ErrNoGraphicalSession means the session on a console's screen is not a
	// graphical one (a text console, or one that is still starting).
	ErrNoGraphicalSession = errors.New("the session on the screen is not a graphical one")
	// ErrOtherUser means the session on a console's screen is a user this
	// request may not start programs for (root, or for a command anybody but
	// the machine's own user).
	ErrOtherUser = errors.New("the session on the screen is another user's")
	// ErrWindowFixed means the window's application allows no other size.
	ErrWindowFixed = errors.New("the window has a fixed size")
	// ErrWindowBusy means a person is moving or resizing the window.
	ErrWindowBusy = errors.New("a person is moving or resizing the window")
	// ErrWindowElevated means the window belongs to a program that runs with
	// more rights than the agent's user, which the system does not let us move.
	ErrWindowElevated = errors.New("the window belongs to a program with more rights")
	// ErrLinkUnsupported means the machine can't have the network link: no
	// /dev/net/tun, a Tailscale of its own, an overlapping route, a system that is
	// not Linux. The error text says which.
	ErrLinkUnsupported = errors.New("the machine can't have the network link")
	// ErrJobNotFound is returned for a job the agent does not know.
	ErrJobNotFound = errors.New("job not found")
)

// RemoteError is an error the agent reported with an HTTP status.
type RemoteError struct {
	Status  int
	Code    string
	Message string // sanitised and truncated
}

func (e *RemoteError) Error() string {
	return "guest agent: " + e.Message + " (" + e.Code + ")"
}
