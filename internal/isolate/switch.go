package isolate

import (
	"context"
	"errors"
)

// The static switch (.agents/docs/design/peers-isolation.md, option C). The filter of ports (ports.go) keeps a machine from sending as another,
// so that the bridge can only learn a machine's own MAC from its own port. What it does not keep is the bridge's habit of sending a frame
// for a MAC it has no entry for (a peer that has been silent, or is stopped) out of every port: unknown-unicast flooding, which a machine
// that listens promiscuously reads. This is the other half: the host's end of each card is made known to the bridge by hand, and the port
// is told not to take what the bridge does not know.
//
// For each port, once its interface is a port of its bridge:
//   - a static FDB entry for the card's MAC on that port, with the sticky flag (a static entry alone is moved by a frame that arrives from
//     another port with that source: measured, P2), so that the entry neither ages nor moves;
//   - the port's unicast flooding off: a frame for a MAC the bridge has no entry for, a stopped peer's for example, is not sent to it;
//   - and on the bridge, a long ageing time, the longest the kernel has always taken, so that what the bridge learns before its entries are
//     made does not leave. (Not 0: ageing_time 0 means entries age at once, and the bridge floods everything; measured, P2.)
//
// Broadcast and multicast still reach every port: that is what a shared segment is.

// StaticAgeing is the bridge's ageing time in hundredths of a second: 1,000,000 seconds, the upper limit of every kernel that has the
// setting (a longer one is taken by the kernel this was measured on, not by all). PROPOSED.
const StaticAgeing = 100_000_000

// ErrNotOnBridge: the interface is not (yet) a port of the bridge. The port of a machine that is starting appears a moment before Incus
// puts it on its bridge; the caller tries again.
var ErrNotOnBridge = errors.New("the interface is not a port of the bridge")

// Switch is the host's bridge as the program makes it a static switch. The real one talks netlink; tests give a fake that remembers what it
// was told (isolatetest). Every method takes the bridge's and the port's names, which the caller has checked (ValidBridge, ValidPort),
// and touches nothing else: not the bridge's other ports, not the other entries.
type Switch interface {
	// Pin makes the port a port of the static switch of its bridge: the entry, the flag and the bridge's ageing time. It is idempotent, and
	// ErrNotOnBridge when the interface is not a port of the bridge (or does not exist).
	Pin(ctx context.Context, bridge, port, mac string) error
	// Unpin makes the entry an ordinary learned one (it ages, it moves) and gives the port its flooding back. An interface that is gone has nothing left to undo and is not an error.
	Unpin(ctx context.Context, bridge, port, mac string) error
	// Pinned says whether what Pin makes is in force, and what is not, for a port.
	Pinned(ctx context.Context, bridge, port, mac string) error
	// Isolated says whether the port is isolated from the bridge's other isolated ports (the kernel's per-port flag, which Incus sets for a
	// card with security.port_isolation). The program only reads it. ErrNotOnBridge when the interface is not a port of the bridge.
	Isolated(ctx context.Context, bridge, port string) (bool, error)
}
