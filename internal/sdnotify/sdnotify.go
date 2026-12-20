// Package sdnotify implements the small part of systemd's notification
// protocol the daemon needs for Type=notify units, without cgo or a
// dependency: one datagram to the socket named by NOTIFY_SOCKET.
package sdnotify

import (
	"net"
	"os"
	"strings"
)

// Messages the daemon sends.
const (
	Ready    = "READY=1"
	Stopping = "STOPPING=1"
)

// Notify sends state to systemd. It does nothing, and returns nil, when the
// process wasn't started by systemd with NOTIFY_SOCKET set.
func Notify(state string) error {
	path := os.Getenv("NOTIFY_SOCKET")
	if path == "" {
		return nil
	}
	// Only unix sockets are valid; a leading '@' means the abstract namespace.
	if !strings.HasPrefix(path, "/") && !strings.HasPrefix(path, "@") {
		return nil
	}
	if path[0] == '@' {
		path = "\x00" + path[1:]
	}
	conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	_, err = conn.Write([]byte(state))
	return err
}
