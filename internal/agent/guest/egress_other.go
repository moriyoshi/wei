//go:build !linux && !windows

package guest

import (
	"net"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// peerProgram: the Linux agent (egress_peer_linux.go) and the Windows agent (egress_peer_windows.go) say which program asked; the other
// systems say nothing.
func peerProgram(net.Conn) *api.EgressProgram { return nil }
