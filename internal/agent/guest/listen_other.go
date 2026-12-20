//go:build !linux && !windows

package guest

import "errors"

// Other Unix systems have no /proc/net/tcp that the agent can read the same way; the callers look with a connection, and rarely.
func listeningOn(port int) (bool, error) {
	return false, errors.New("no table of listening sockets on this system")
}
