package engine

import (
	"context"
	"io"
	"net"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
)

// ExecRequest is a command to run in a machine without a terminal: standard
// input, output and error are separate, and the exit status is the command's.
type ExecRequest struct {
	// Command is a shell command line, run by the machine user's login shell
	// (shell -l -c Command), as that user.
	Command string
	// Signals delivers signal numbers to send to the command.
	Signals <-chan int
}

// ExecStreams are the command's standard streams; any may be nil. The end of
// Stdin is passed on to the command.
type ExecStreams struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
}

// Narrow is what the narrow socket (a program that offers machines to another
// network) needs of an engine beyond Terminal: commands without a terminal and
// connections to a machine's own loopback. The machine must be running; the
// errors are those of Terminal, and a port nobody listens on is ErrPortRefused.
type Narrow interface {
	// GuestUser is the machine's normal user, the one its terminal runs as.
	GuestUser(ctx context.Context, env, machine string) (string, error)
	Exec(ctx context.Context, env, machine string, req ExecRequest, s ExecStreams) (exitCode int, err error)
	// DialPort connects to a TCP port on the machine's loopback. The conn's
	// CloseWrite half-closes, and Close ends it.
	DialPort(ctx context.Context, env, machine string, port int) (net.Conn, error)
}

// LinkReporter is what an engine may also do: say what the agent reported about the link it made.
type LinkReporter interface {
	LinkStatus(ctx context.Context, env, machine string) (agentapi.LinkStatus, error)
}

// ErrPortRefused is DialPort's answer when nothing listens on the port.
var ErrPortRefused = errorString("nothing listens on that port in the machine")

type errorString string

func (e errorString) Error() string { return string(e) }

// Linker is what the narrow socket needs to give a machine a network link: an
// interface in the machine, made by its guest agent, whose packets the caller
// carries (package netframe). Errors are those of Terminal; a machine that
// can't have the link is a Conflict that says why.
type Linker interface {
	// OpenLink makes the link as cfg says (or changes it) and opens the stream
	// of its packets. A newer stream replaces an older one.
	OpenLink(ctx context.Context, env, machine string, cfg agentapi.LinkConfig) (net.Conn, error)
	// RemoveLink takes the link away. It is not an error if there was none, or
	// if the machine can't be reached (the guest then keeps its configuration
	// and removes it when it is next told).
	RemoveLink(ctx context.Context, env, machine string) error
}
