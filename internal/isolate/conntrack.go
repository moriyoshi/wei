package isolate

import (
	"context"
	"net/netip"
)

// What a change of rules does to the connections that are open (.agents/docs/design/peer-rules.md, "The nft shape"). A rule judges a connection
// when it is made: the packets that come after it are accepted as "established", so a rule that is removed, or a deny rule that is added,
// leaves a connection that was let through untouched. After a table is replaced, the program deletes the tracked connections between the
// bridge's machines that the new rules would not have let through (their first packet, as the machine that made the connection sent it).
//
// It deletes those and not every connection of the bridge (measured, S-P3): a connection that is deleted and is still allowed is picked up again
// by the kernel from its next packet, and when that packet is the answer of the other end (a server that pushes data and a client that only
// acknowledges it) the new rules judge it as a new connection from the server, drop it, and the connection stalls for good.

// Conntrack is the kernel's table of tracked connections as the program cuts them. The real one talks netlink (ctnetlink); tests give a fake.
type Conntrack interface {
	// Cut deletes the tracked IPv4 connections whose first packet was sent from an address of prefix to another address of prefix and for which
	// keep says false, and returns how many it deleted. A connection that is not between two addresses of prefix is never looked at by keep.
	Cut(ctx context.Context, prefix netip.Prefix, keep func(Flow) bool) (int, error)
	// Available says whether the kernel offers the table over netlink (nf_conntrack_netlink), and why not.
	Available() error
}
