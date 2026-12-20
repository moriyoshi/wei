package vtun

import "sync/atomic"

// Why a packet was not carried. Each reason has a counter.
type Reason int

const (
	DropMalformed   Reason = iota // not a valid IPv4 or IPv6 packet, bad checksum, no time to live
	DropOversize                  // a frame longer than the limit
	DropSpoofed                   // source is not an address of this node
	DropDestination               // destination is not a tailnet address
	DropSelf                      // destination is this node's own address
	DropFragment                  // a fragment (not carried)
	DropProtocol                  // not TCP, UDP or ICMP
	DropService                   // to the node's own DNS service, but not DNS
	DropDirection                 // a new connection from the guest, on a node that only takes incoming ones
	DropNotReady                  // the node has no address yet
	DropQueueFull                 // the queue to the engine or to the guest is full (a link that is full)
	DropNoGuest                   // nobody is connected on the guest's side
	DropToGuest                   // from the tailnet, but not for this node's addresses
	numReasons
)

var reasonNames = [numReasons]string{
	"malformed", "oversize", "spoofed", "destination", "self", "fragment", "protocol", "service",
	"direction", "not-ready", "queue-full", "no-guest", "to-guest",
}

func (r Reason) String() string { return reasonNames[r] }

// Stats counts what a Device carried and dropped. All fields are safe for
// concurrent use.
type Stats struct {
	FromGuestPackets, FromGuestBytes atomic.Uint64
	ToGuestPackets, ToGuestBytes     atomic.Uint64
	Unreachable                      atomic.Uint64 // ICMP unreachable answers sent to the guest
	Attaches                         atomic.Uint64
	dropped                          [numReasons]atomic.Uint64
}

// Dropped returns how many packets were dropped for r.
func (s *Stats) Dropped(r Reason) uint64 { return s.dropped[r].Load() }

// DroppedAll returns the drop counters by name (only those that are not 0).
func (s *Stats) DroppedAll() map[string]uint64 {
	m := map[string]uint64{}
	for r := Reason(0); r < numReasons; r++ {
		if v := s.dropped[r].Load(); v > 0 {
			m[r.String()] = v
		}
	}
	return m
}
