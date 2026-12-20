//go:build !linux

package pulse

import "net"

// PeerIsUser has no peer credentials to look at here; the socket's directory is the access control.
func PeerIsUser(net.Conn) bool { return true }
