package engine

import (
	"context"

	"github.com/moriyoshi/wei/api"
)

// AgentUpdater is what an engine does about replacing the guest agents of its machines ("Update now"). The state itself
// is `agent.update` of a machine. The REST layer answers 501 for an engine without it.
type AgentUpdater interface {
	// UpdateAgent ends the daemon's hold-off for the machine and starts replacing its guest agent at once, whatever the
	// automatic-update settings say. NotFound for an unknown machine; Conflict when it is not running; ConflictCode
	// api.CodeTerminalOpen for a Windows machine with a terminal open unless force. The answer is the state when the call
	// returns.
	UpdateAgent(ctx context.Context, env, machine string, force bool) (api.AgentUpdate, error)
}
