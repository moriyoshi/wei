package api

import (
	"bufio"
	"errors"
	"io"
)

// The machine's MCP endpoint (docs/introspection.md, .agents/docs/design/introspection.md): an AI agent in the machine reaches the host's MCP
// tools that the machine's grants name. `wei-agent mcp` speaks MCP on its standard streams (or serves it over HTTP on a Unix socket of
// its own); it connects to the relay named MCPRelay (relay.go), whose socket the agent makes and whose connections it carries to the
// daemon. The agent forwards bytes and never reads the protocol: the daemon parses, decides and answers, and it knows the machine from
// the session, never from what the machine says. After the relay's opening lines the bytes are the messages of MCP's stdio transport both
// ways: one JSON-RPC message per line, no newline inside.

const (
	// MCPRelay is the name of the endpoint's relay; MCPRelayProtocol the label its streams carry.
	MCPRelay         = "mcp"
	MCPRelayProtocol = "stdio"
	// MaxMCPRequest bounds one message from the machine. It is checked by `wei-agent mcp`, and again by the daemon, which trusts nothing the
	// machine sends.
	MaxMCPRequest = 1 << 20
	// MaxMCPReply bounds one message from the daemon (a screenshot comes as base64 in one).
	MaxMCPReply = 32 << 20
	// MaxMCPConns bounds the connections to the socket at once.
	MaxMCPConns = 16
	// MCPSocketName is the socket's file name; DefaultMCPDir the folder it is in unless the agent was started with another.
	MCPSocketName = MCPRelay + ".sock"
	DefaultMCPDir = "/run/wei-agent-" + MCPRelay
	// MCPSocketEnv names the socket when `wei-agent mcp` is not to look in the default place.
	MCPSocketEnv = "WEI_MCP_SOCKET"
)

// ErrMCPTooLarge is the answer of ReadMCPMessage to a message that is longer than the limit. The message has been read to its end and
// thrown away, so the next read starts at the next one.
var ErrMCPTooLarge = errors.New("the message is too large")

// ReadMCPMessage reads one message of the stdio transport: a line, without its newline (and without a carriage return before it). Empty
// lines are skipped. A line longer than max is read to its end without being kept, and the answer is ErrMCPTooLarge with the number of bytes
// that it had. The end of input in the middle of a line is io.ErrUnexpectedEOF; at a line's start, io.EOF. Whatever is returned is not valid
// JSON until somebody parses it: the reader only frames.
func ReadMCPMessage(r *bufio.Reader, max int) ([]byte, int, error) {
	var msg []byte
	total := 0
	over := false
	for {
		chunk, err := r.ReadSlice('\n')
		total += len(chunk)
		if !over {
			if total > max+2 { // the line and its "\r\n" would not fit: keep counting, keep nothing
				over, msg = true, nil
			} else {
				msg = append(msg, chunk...)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				if total == 0 {
					return nil, 0, io.EOF
				}
				return nil, total, io.ErrUnexpectedEOF
			}
			return nil, total, err
		}
		if over {
			return nil, total - 1, ErrMCPTooLarge
		}
		line := msg[:len(msg)-1]
		if k := len(line); k > 0 && line[k-1] == '\r' {
			line = line[:k-1]
		}
		switch {
		case len(line) > max:
			return nil, len(line), ErrMCPTooLarge
		case len(line) == 0:
			total, msg = 0, nil
			continue
		}
		return line, len(line), nil
	}
}
