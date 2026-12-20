//go:build !linux

package guest

import (
	"net"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func unixPeerProgram(net.Conn) *api.EgressProgram { return nil }
