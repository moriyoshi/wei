//go:build !linux

package guest

import (
	"net"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// checkSSHAgentPeer: only Linux says who connected (the other systems rely on the socket's mode).
func checkSSHAgentPeer(net.Conn, string) (*api.EgressProgram, bool) { return nil, true }
