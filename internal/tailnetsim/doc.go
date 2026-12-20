// Package tailnetsim is a simulated tailnet for the end-to-end tests: Tailscale's
// own test control server with DERP and STUN on loopback, tsnet peers that the
// scenarios steer, and a meter on the only way out of the namespace it runs in.
// It is linked into the test runner (wei-e2e) and nowhere else:
// scripts/check-release.sh refuses any shipped program that links it.
//
// The runner starts it as `wei-e2e tailnet-sim DIR` inside a network
// namespace that has no way out (a dummy interface is the default route, and the
// meter counts what tries to use it), together with the host program
// (wei-tailscale), given the control server's address on its command
// line. Scenarios talk to it over DIR/sim.sock: one JSON request, one JSON
// answer (type Request and Response).
package tailnetsim

// Request is one command to the simulation.
type Request struct {
	Op string `json:"op"`
	// Peer names the peer (the one that acts, or the one that is acted on).
	Peer string `json:"peer,omitempty"`
	// Target is an address, a name or "name:port".
	Target string `json:"target,omitempty"`
	Port   int    `json:"port,omitempty"`
	Proto  string `json:"proto,omitempty"` // tcp (default) or udp
	Data   string `json:"data,omitempty"`
	Bytes  int64  `json:"bytes,omitempty"`
	Dir    string `json:"dir,omitempty"` // up or down
	Count  int    `json:"count,omitempty"`
	// Down: for control, the server is away.
	Down bool `json:"down,omitempty"`
	// A, B: the two nodes of a rule.
	A string `json:"a,omitempty"`
	B string `json:"b,omitempty"`
	// Timeout in seconds (default 20).
	Timeout float64 `json:"timeout,omitempty"`
}

// Response is the answer. Error is set when the command failed.
type Response struct {
	Error string `json:"error,omitempty"`
	// Text is a one-line result; Lines a longer one.
	Text  string   `json:"text,omitempty"`
	Lines []string `json:"lines,omitempty"`
	IP4   string   `json:"ip4,omitempty"`
	IP6   string   `json:"ip6,omitempty"`
	// Number: a latency in milliseconds, a rate in MB/s or a count.
	Number float64 `json:"number,omitempty"`
	// Names: node names (nodes), or addresses (seen).
	Names []string `json:"names,omitempty"`
}
