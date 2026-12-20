// Package httpx holds small helpers shared by the daemon's two HTTP servers.
package httpx

import (
	"net"
	"net/http"
	"sync"
)

// NewConns tracks connections that have been accepted but have not sent a
// request yet. net/http treats those as idle only after five seconds, and
// Go's HTTP client opens such spare connections routinely, so without this a
// shutdown can stall for five seconds on a connection nobody is using.
type NewConns struct {
	mu    sync.Mutex
	conns map[net.Conn]struct{}
}

// ConnState is for http.Server.ConnState.
func (n *NewConns) ConnState(c net.Conn, s http.ConnState) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if s == http.StateNew {
		if n.conns == nil {
			n.conns = map[net.Conn]struct{}{}
		}
		n.conns[c] = struct{}{}
		return
	}
	delete(n.conns, c)
}

// CloseNew closes every connection that has not yet carried a request.
func (n *NewConns) CloseNew() {
	n.mu.Lock()
	conns := n.conns
	n.conns = nil
	n.mu.Unlock()
	for c := range conns {
		_ = c.Close()
	}
}
