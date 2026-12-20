//go:build !linux

package mcpauth

import "net"

// PeerUID is only known on Linux.
func PeerUID(net.Conn) (int, bool) { return 0, false }
