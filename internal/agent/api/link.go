package api

// The machine's network link to another network (a tailnet): an interface the
// agent makes in the machine, whose packets the host carries in frames over a
// stream of the host's session (package netframe). Nothing else is installed in
// the machine: no program, no key.
//
//	PUT    PathLink          make (or change) the interface: LinkConfig, answer LinkStatus
//	GET    PathLink          LinkStatus
//	DELETE PathLink          remove the interface and forget the configuration
//	GET    PathLinkStream    Upgrade: netframe; the host's end of the packets (one at a time)
//
// The agent keeps the interface, its addresses and its routes as long as the
// configuration is there, also while the host is away (then it answers what is
// sent to it with "host unreachable" at once), and makes it again after a reboot
// or an upgrade of the agent. Only addresses and routes of the tailnet's ranges
// are accepted; everything else is refused, naming the field.

const (
	PathLink       = "/v1/link"
	PathLinkStream = "/v1/link/stream"
	// LinkUpgrade is the value of the Upgrade header of the stream request.
	LinkUpgrade = "wei-link/1"
	// LinkInterface is the interface's name. It is fixed: the agent never
	// touches an interface of another name, and refuses to start when one of
	// this name exists that it did not make.
	LinkInterface = "wei0"
)

// CapLink: the agent takes PathLink.
const CapLink = "link/1"

// LinkConfig is what the host asks for.
type LinkConfig struct {
	// Addrs are the node's own addresses on the network: at most one IPv4 in
	// 100.64.0.0/10 and one IPv6 in fd7a:115c:a1e0::/48, as bare addresses.
	Addrs []string `json:"addrs"`
	// MTU of the interface (default and largest 1280, smallest 1000).
	MTU int `json:"mtu,omitempty"`
	// DNS says where the machine asks for names of the network. Empty: no
	// change to the machine's name resolution.
	DNS *LinkDNS `json:"dns,omitempty"`
}

// LinkDNS configures names.
type LinkDNS struct {
	// Server is the resolver of the network (the address that MagicDNS answers on).
	Server string `json:"server"`
	// Domains are the names the resolver is asked for: "ts.net" and the like.
	// Names under any other domain are never sent to it.
	Domains []string `json:"domains"`
}

// LinkStatus is what the agent reports.
type LinkStatus struct {
	Enabled bool     `json:"enabled"`
	Name    string   `json:"name,omitempty"`
	Addrs   []string `json:"addrs,omitempty"`
	MTU     int      `json:"mtu,omitempty"`
	// Attached: the host's end is connected, so packets are carried.
	Attached bool `json:"attached"`
	// Routes are the ones the agent made.
	Routes []string `json:"routes,omitempty"`
	// DNS says how names are set up: "none", "systemd-resolved", ... or why not.
	DNS      string   `json:"dns,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	// Packets and bytes the agent moved, and what it refused or could not carry.
	ToHostPackets   uint64 `json:"to_host_packets"`
	ToHostBytes     uint64 `json:"to_host_bytes"`
	FromHostPackets uint64 `json:"from_host_packets"`
	FromHostBytes   uint64 `json:"from_host_bytes"`
	Unreachable     uint64 `json:"unreachable_answers"` // answered "host unreachable" because the host was away
	Dropped         uint64 `json:"dropped"`             // from the host, and invalid
}
