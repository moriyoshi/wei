package api

import (
	"fmt"
	"io"
)

// The machine's own ssh-agent socket (docs/ssh-agent.md, .agents/docs/design/ssh-agent.md): for each session that the host starts in
// the machine, the agent makes a Unix socket owned by the session's user and carries every connection to it over the host's session
// to the daemon, which speaks the agent protocol to the program and decides what is passed on.
//
//	PUT    PathSSHAgentSession(id)  SSHAgentSessionRequest -> SSHAgentSession   make the socket (again, for the same user: the same)
//	DELETE PathSSHAgentSession(id)                                              remove it and end its connections
//	GET    PathSSHAgentControl      Upgrade: wei-ssh-agent/1                    the host's end of the control stream
//
// The control stream carries a second session of package mux with the roles reversed: the agent is the client and opens one stream
// (target SSHAgentTarget) for each connection a program makes to a socket; the host is the server. A stream starts with one JSON line
// from the agent (SSHAgentOpen) and one from the host (SSHAgentOpened); after an answer that says OK, the bytes are the agent protocol
// both ways. What the agent says is the machine's word: the host decides on its own state.

const (
	// PathSSHAgentControl is the control stream's route.
	PathSSHAgentControl = "/v1/ssh-agent/control"
	// SSHAgentUpgrade is the value of the Upgrade header of the control request.
	SSHAgentUpgrade = "wei-ssh-agent/1"
	// SSHAgentTarget is the name of the streams the agent opens in the control session.
	SSHAgentTarget = "ssh-agent"
	// MaxSSHAgentLine bounds the JSON lines of a stream's opening.
	MaxSSHAgentLine = 1024
	// MaxSSHAgentSessions and MaxSSHAgentConns bound what one agent carries: sessions, and connections at once in one session.
	MaxSSHAgentSessions = 64
	MaxSSHAgentConns    = 16
)

// CapSSHAgent: the agent serves per-session agent sockets.
const CapSSHAgent = "ssh-agent/1"

// PathSSHAgentSession is the route of one session's socket.
func PathSSHAgentSession(id string) string { return "/v1/ssh-agent/sessions/" + id }

// ValidSSHAgentSessionID reports whether id is acceptable as a session's name (it becomes part of a path in the machine): 1 to 32
// characters of a-z and 0-9.
func ValidSSHAgentSessionID(id string) bool {
	if id == "" || len(id) > 32 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// SSHAgentSessionRequest is the host's PUT: the user the socket is for. The agent resolves the name in the machine; an unknown
// user is refused.
type SSHAgentSessionRequest struct {
	User string `json:"user"`
}

// SSHAgentSession is the agent's answer: where the socket is (the value of SSH_AUTH_SOCK of the session's programs on Linux, the
// pipe's name on Windows).
type SSHAgentSession struct {
	ID   string `json:"id"`
	Path string `json:"path"`
}

// SSHAgentOpen is the first line of a stream: which session's socket the connection came to, and what the machine says of the program
// that made it.
type SSHAgentOpen struct {
	Session string         `json:"session"`
	Program *EgressProgram `json:"program,omitempty"`
}

// SSHAgentOpened is the host's answer.
type SSHAgentOpened struct {
	OK     bool   `json:"ok"`
	Reason string `json:"reason,omitempty"`
}

// ReadSSHAgentLine reads one line (one byte at a time, so that nothing after the newline is consumed).
func ReadSSHAgentLine(r io.Reader) ([]byte, error) {
	var line []byte
	var b [1]byte
	for {
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return nil, err
		}
		if b[0] == '\n' {
			return line, nil
		}
		if len(line) >= MaxSSHAgentLine {
			return nil, fmt.Errorf("the line is longer than %d bytes", MaxSSHAgentLine)
		}
		line = append(line, b[0])
	}
}
