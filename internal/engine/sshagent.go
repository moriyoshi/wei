package engine

import (
	"context"

	"github.com/moriyoshi/wei/internal/agent/mux"
)

// SSHAgenter is what the ssh-agent service (internal/sshagent) needs of an engine: the agent of a running machine, to make the
// sockets of sessions and to open the control stream through which the machine's programs reach the daemon.
type SSHAgenter interface {
	// SSHAgentAttach opens the control session of the machine's agent (the host's end). host.ErrAgentTooOld and
	// host.ErrSSHAgentUnsupported are the errors of a machine that can't have an agent socket.
	SSHAgentAttach(ctx context.Context, env, machine string) (*mux.Session, error)
	// SSHAgentOpenSession has the agent make the session's socket for user and returns where it is (the same session and user again
	// returns the same).
	SSHAgentOpenSession(ctx context.Context, env, machine, id, user string) (string, error)
	// SSHAgentCloseSession has the agent remove it; a machine that is gone or stopped is not an error.
	SSHAgentCloseSession(ctx context.Context, env, machine, id string) error
}

// SSHAgentSession is an agent socket that the engine got for something it starts in a machine.
type SSHAgentSession struct {
	// Env is what to add to the environment of what runs there (SSH_AUTH_SOCK).
	Env map[string]string
	// Close ends the session.
	Close func()
}

// SSHAgentHook asks the daemon for an agent socket for something the engine starts in a machine as user. It returns nil (and no error)
// when the machine has no agent forwarding. idHint names the session when the caller wants the same one again (a job that a resumed
// run starts again). The context may carry the lease of a command line (internal/sshagent.WithLease). An error means forwarding was on
// and could not be had: what runs starts without a socket.
type SSHAgentHook func(ctx context.Context, env, machine, user, idHint string) (*SSHAgentSession, error)
