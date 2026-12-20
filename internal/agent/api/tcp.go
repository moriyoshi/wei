package api

// A TCP connection to a port on the machine's own loopback, over the host's
// session (the target "tcp", capability CapTCP).
//
// The host sends one JSON line, TCPOpen, and reads one back, TCPOpened. When
// that says OK the stream carries the connection's bytes both ways, and each
// side's end of its direction (a half-close) is the stream's. The agent dials
// 127.0.0.1 (then ::1) itself: the host sends a port number and nothing else,
// so there is no address to be wrong about and nothing a guest could make the
// host connect to.

// MuxTargetTCP is the session target of a connection to a loopback port.
const MuxTargetTCP = "tcp"

// MaxTCPConns is how many such connections one session carries at once. The
// session's streams (32 by default) are shared with the API calls and the
// terminals, which these must not crowd out.
const MaxTCPConns = 16

// TCPOpen is what the host sends to open a connection.
type TCPOpen struct {
	Port int `json:"port"`
}

// TCPOpened is the agent's answer.
type TCPOpened struct {
	OK bool `json:"ok"`
	// Refused: nothing listens on the port (or it reset at once), as opposed
	// to an agent that could not try.
	Refused bool   `json:"refused,omitempty"`
	Error   string `json:"error,omitempty"`
}
