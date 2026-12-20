package api

import (
	"errors"
	"fmt"
	"io"
	"strings"
)

// The generic relay (.agents/docs/design/plugins.md, "The relay"): a Unix socket in the machine whose connections the agent carries to the
// daemon over a control session, one mux stream for each connection. The agent forwards bytes and never reads the protocol that runs over
// them; what the machine may do with it is the daemon's decision, made on the machine's identity as the daemon knows it from the session,
// never from what the machine says. The machine's MCP endpoint (mcp.go) is the first relay; a plugin's socket in the machine is the next.
//
//	PUT    PathRelays/{name}          RelayConfig -> RelayStatus   make the socket (again, for the same config: the same)
//	GET    PathRelays/{name}                      -> RelayStatus
//	DELETE PathRelays/{name}                                       remove it and end its connections
//	GET    PathRelays/{name}/control  Upgrade: wei-relay/1         the host's end of the control stream
//
// The control stream carries a second session of package mux with the roles reversed: the agent is the client and opens one stream (target:
// the relay's name) for each connection a program makes to the socket; the host is the server. A stream starts with one JSON line from the
// agent (RelayOpen) and one from the host (RelayOpened); after an answer that says OK, the bytes are the relay's protocol both ways, and the
// agent does not look at them. The socket is named from the relay's name alone (RelayDir, RelaySocket), so the daemon can't point it
// anywhere else.

const (
	// PathRelays is the route of the relays; a relay's own routes are under PathRelays + "/" + name.
	PathRelays = "/v1/relays"
	// RelayUpgrade is the value of the Upgrade header of a control request.
	RelayUpgrade = "wei-relay/1"
	// MaxRelayLine bounds the JSON lines of a stream's opening.
	MaxRelayLine = 1024
	// MaxRelayConns is the most connections a relay may carry at once; a config asks for fewer.
	MaxRelayConns = 64
	// DefaultRelayConns is what a config that says nothing gets.
	DefaultRelayConns = 16
	// MaxRelays bounds the relays one machine has.
	MaxRelays = 8
	// MaxRelayNameLen bounds a relay's name.
	MaxRelayNameLen = 31
)

// CapRelay: the agent makes relay sockets and carries their connections to the host.
const CapRelay = "relay/1"

// ReservedRelayNames are what the agent's own features use for their sockets' folders (/run/wei-agent-<name>): a relay can't take them.
var ReservedRelayNames = []string{"ssh", "volumes", "desktop", "egress", "telemetry", "net", "link", "logs", "otlp", "agent", "isolate", "resolver"}

// CheckRelayName says why name can't be a relay's: lower-case letters, digits and hyphens, a letter first, at most 31 characters, and not one
// that the agent's own features use.
func CheckRelayName(name string) error {
	if name == "" || len(name) > MaxRelayNameLen {
		return fmt.Errorf("name: %q is not 1 to %d characters", sanitizeRelay(name), MaxRelayNameLen)
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z':
		case (c >= '0' && c <= '9' || c == '-') && i > 0:
		default:
			return fmt.Errorf("name: %q is not lower-case letters, digits and hyphens, a letter first", sanitizeRelay(name))
		}
	}
	if name[len(name)-1] == '-' || strings.Contains(name, "--") {
		return fmt.Errorf("name: %q has a hyphen at its end or two in a row", name)
	}
	for _, r := range ReservedRelayNames {
		if name == r {
			return fmt.Errorf("name: %q is used by the agent itself", name)
		}
	}
	return nil
}

func sanitizeRelay(s string) string {
	if len(s) > 40 {
		s = s[:40] + "..."
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '?'
		}
		return r
	}, s)
}

// RelayDir is the folder of a relay's socket unless the agent was started with another base (tests): a folder of its own, so that its mode
// and owner never touch anything else.
func RelayDir(name string) string { return "/run/wei-agent-" + name }

// RelaySocket is the socket's path in dir.
func RelaySocket(dir, name string) string { return dir + "/" + name + ".sock" }

// RelayConfig is the host's PUT: who the socket is for, and what the relay carries.
type RelayConfig struct {
	// User owns the socket (mode 0600). The agent resolves the name in the machine; an unknown user is refused.
	User string `json:"user"`
	// Protocol is a label the agent puts in each stream's opening ("stdio" for MCP). The host decides nothing on what the program says
	// it speaks; the label comes from the host's own configuration.
	Protocol string `json:"protocol,omitempty"`
	// MaxConns bounds the connections at once (default DefaultRelayConns, at most MaxRelayConns).
	MaxConns int `json:"max_conns,omitempty"`
	// Port, when set, makes the relay listen on this port of the machine's loopback (127.0.0.1) instead of a Unix socket: any program of
	// the machine can connect, whatever its user (a plugin's "loopback" endpoint, plugins.md). User is still the one the relay is for, and
	// is checked the same way. 0: a socket.
	Port int `json:"port,omitempty"`
	// Host, with Port, is a name that resolves to the machine's loopback while the relay is up: the agent keeps one line for it in a marked block of
	// /etc/hosts (RelayHostsMarker), and writes the name and the port in the file Info (RelayInfo) of the relay's folder, which the programs that
	// use the relay read. Only the agent's own line is ever changed.
	Host string `json:"host,omitempty"`
}

// RelayHostsMarker ends the /etc/hosts line of a relay's name (followed by the relay's name), so that the agent replaces its own lines and nobody's else.
const RelayHostsMarker = "# wei-relay"

// RelayInfoFile is the file of a relay with a host name, in the relay's folder (RelayDir): {"host": ..., "port": ...}, mode 0644.
const RelayInfoFile = "relay.json"

// RelayInfo is what RelayInfoFile says.
type RelayInfo struct {
	Host string `json:"host"`
	Port int    `json:"port"`
}

// MinRelayPort is the lowest port a relay may take on the loopback: below it are the system's.
const MinRelayPort = 1024

// Check validates a configuration for the named relay and says which field is wrong. The agent and the host use the same function; the
// agent never trusts that the host did.
func (c RelayConfig) Check(name string) error {
	if err := CheckRelayName(name); err != nil {
		return err
	}
	if c.User == "" || len(c.User) > 256 || strings.ContainsAny(c.User, "\x00/\n") {
		return fmt.Errorf("user: %q is not a user name", sanitizeRelay(c.User))
	}
	if len(c.Protocol) > 32 || strings.ContainsAny(c.Protocol, " \t\r\n\"\\\x00") {
		return fmt.Errorf("protocol: %q is not a short label", sanitizeRelay(c.Protocol))
	}
	if c.MaxConns < 0 || c.MaxConns > MaxRelayConns {
		return fmt.Errorf("max_conns: %d is not between 0 and %d", c.MaxConns, MaxRelayConns)
	}
	if c.Port != 0 && (c.Port < MinRelayPort || c.Port > 65535) {
		return fmt.Errorf("port: %d is not 0 (a socket) or a port from %d to 65535", c.Port, MinRelayPort)
	}
	if c.Host != "" {
		if c.Port == 0 {
			return fmt.Errorf("host: only a relay on a port has a name")
		}
		if err := checkRelayHost(c.Host); err != nil {
			return fmt.Errorf("host: %v", err)
		}
	}
	return nil
}

// checkRelayHost says why a name can't be a relay's host: dot-separated labels of letters, digits and hyphens, at most 253 characters (a name in an
// environment's zone is longer than a machine's host name can be).
func checkRelayHost(h string) error {
	if h == "" || len(h) > 253 {
		return fmt.Errorf("%q is not 1 to 253 characters", sanitizeRelay(h))
	}
	for _, l := range strings.Split(h, ".") {
		if !labelRe.MatchString(l) {
			return fmt.Errorf("%q has the label %q, which is not a name's", sanitizeRelay(h), sanitizeRelay(l))
		}
	}
	return nil
}

// Conns is MaxConns with the default applied.
func (c RelayConfig) Conns() int {
	if c.MaxConns == 0 {
		return DefaultRelayConns
	}
	return c.MaxConns
}

// RelayStatus is the agent's answer: where the socket is.
type RelayStatus struct {
	Name   string `json:"name"`
	Socket string `json:"socket"`
	// Connected says whether the host's control stream is up.
	Connected bool `json:"connected"`
	// Connections is how many connections the socket carries now.
	Connections int `json:"connections"`
}

// RelayOpen is the first line of a stream. Relay is the relay's name (it must be the stream's target); Protocol is what the host's config
// said, and is shown to people and never decided on.
type RelayOpen struct {
	Relay    string `json:"relay"`
	Protocol string `json:"protocol,omitempty"`
}

// Check validates an opening the way the host does: the name is the relay the stream was opened for, and the label is a short one. It is
// the same function in the agent and in the host; the host never trusts that the agent used it.
func (o RelayOpen) Check(target string) error {
	if err := CheckRelayName(o.Relay); err != nil {
		return fmt.Errorf("relay: %w", err)
	}
	if o.Relay != target {
		return fmt.Errorf("relay: %q is not the stream's target %q", sanitizeRelay(o.Relay), sanitizeRelay(target))
	}
	if len(o.Protocol) > 32 || strings.ContainsAny(o.Protocol, " \t\r\n\"\\\x00") {
		return fmt.Errorf("protocol: %q is not a short label", sanitizeRelay(o.Protocol))
	}
	return nil
}

// RelayOpened is the host's answer.
type RelayOpened struct {
	OK     bool   `json:"ok"`
	Reason string `json:"reason,omitempty"`
}

// ErrRelayLine is the answer of ReadRelayLine to a line that is too long.
var ErrRelayLine = errors.New("the line is too long")

// ReadRelayLine reads one line (one byte at a time, so that nothing after the newline is consumed), at most MaxRelayLine bytes.
func ReadRelayLine(r io.Reader) ([]byte, error) {
	var line []byte
	var b [1]byte
	for {
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return nil, err
		}
		if b[0] == '\n' {
			return line, nil
		}
		if len(line) >= MaxRelayLine {
			return nil, fmt.Errorf("%w: more than %d bytes", ErrRelayLine, MaxRelayLine)
		}
		line = append(line, b[0])
	}
}
