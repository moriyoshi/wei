package engine

import (
	"context"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// Relayer is what a feature needs of an engine to use the generic relay (internal/agent/api/relay.go, internal/relay): the agent of a
// running machine makes a socket in the machine, and the daemon takes the connections made to it over a control session.
type Relayer interface {
	// RelayAttach opens the control session of the named relay (the host's end) and has the machine's agent make the relay's socket as cfg
	// says. The session comes first: the agent removes the socket when the session ends, so a socket never outlives what carries its
	// connections. host.ErrAgentTooOld and host.ErrRelayUnsupported are the errors of a machine that can't have a relay; a machine that
	// is not running is an engine Conflict.
	RelayAttach(ctx context.Context, env, machine, name string, cfg agentapi.RelayConfig) (*mux.Session, error)
	// RelayDetach has the agent remove the socket; a machine that is gone or stopped is not an error.
	RelayDetach(ctx context.Context, env, machine, name string) error
}
