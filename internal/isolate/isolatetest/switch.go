package isolatetest

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"

	"github.com/moriyoshi/wei/internal/isolate"
)

// Switch is isolate.Switch kept in memory: what the bridges' static switches hold, with the means to take it away as the kernel or another
// tool would. Like the real one it takes only what isolate.ValidBridge and isolate.ValidPort accept, and a port only once it is on its bridge.
type Switch struct {
	mu      sync.Mutex
	pins    map[string]pin // by port
	ageing  map[string]bool
	notOn   map[string]bool
	fail    error
	calls   []string
	flooded map[string]bool // ports whose unicast flooding is on (the kernel's default); a pinned port is not in it
	// isolated is the ports that the kernel's isolated flag is on for (Incus sets it for a card with security.port_isolation; nothing here does).
	isolated map[string]bool
}

type pin struct{ bridge, mac string }

// NewSwitch returns a fake with no entries.
func NewSwitch() *Switch {
	return &Switch{pins: map[string]pin{}, ageing: map[string]bool{}, notOn: map[string]bool{}, flooded: map[string]bool{}, isolated: map[string]bool{}}
}

var _ isolate.Switch = (*Switch)(nil)

func (f *Switch) check(op, bridge, port string) error {
	f.calls = append(f.calls, op+" "+bridge+" "+port)
	if f.fail != nil {
		return f.fail
	}
	if !isolate.ValidBridge(bridge) || !isolate.ValidPort(port) {
		return fmt.Errorf("%q on %q is not a port of an isolated network", port, bridge)
	}
	return nil
}

// Pin implements isolate.Switch.
func (f *Switch) Pin(ctx context.Context, bridge, port, mac string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.check("pin", bridge, port); err != nil {
		return err
	}
	if f.notOn[port] {
		return fmt.Errorf("%w: %s is not on %s", isolate.ErrNotOnBridge, port, bridge)
	}
	f.ageing[bridge] = true
	f.pins[port] = pin{bridge, mac}
	delete(f.flooded, port)
	return nil
}

// Unpin implements isolate.Switch.
func (f *Switch) Unpin(ctx context.Context, bridge, port, mac string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.check("unpin", bridge, port); err != nil {
		return err
	}
	delete(f.pins, port)
	f.flooded[port] = true
	return nil
}

// Pinned implements isolate.Switch.
func (f *Switch) Pinned(ctx context.Context, bridge, port, mac string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.check("pinned", bridge, port); err != nil {
		return err
	}
	if f.notOn[port] {
		return fmt.Errorf("%w: %s is not on %s", isolate.ErrNotOnBridge, port, bridge)
	}
	if p, ok := f.pins[port]; !ok || p.bridge != bridge || p.mac != mac {
		return errors.New("the port has no static entry for " + mac)
	}
	return nil
}

// Isolated implements isolate.Switch.
func (f *Switch) Isolated(ctx context.Context, bridge, port string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.check("isolated", bridge, port); err != nil {
		return false, err
	}
	if f.notOn[port] {
		return false, fmt.Errorf("%w: %s is not on %s", isolate.ErrNotOnBridge, port, bridge)
	}
	return f.isolated[port], nil
}

// SetIsolated says whether the kernel's isolated flag is on for a port, as Incus makes it for a card with security.port_isolation.
func (f *Switch) SetIsolated(port string, v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if v {
		f.isolated[port] = true
	} else {
		delete(f.isolated, port)
	}
}

// SetNotOnBridge says whether a port's interface is not yet (true) on its bridge, so that Pin and Pinned answer isolate.ErrNotOnBridge.
func (f *Switch) SetNotOnBridge(port string, v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if v {
		f.notOn[port] = true
	} else {
		delete(f.notOn, port)
	}
}

// SetFail makes every call fail with err (nil: they work again).
func (f *Switch) SetFail(err error) { f.mu.Lock(); f.fail = err; f.mu.Unlock() }

// Lose forgets the entry of a port, as the kernel does when the interface is deleted, or as a person's `bridge fdb del` does.
func (f *Switch) Lose(port string) { f.mu.Lock(); delete(f.pins, port); f.mu.Unlock() }

// Pins lists the ports that hold an entry, with the MAC, as "port mac".
func (f *Switch) Pins() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for port, p := range f.pins {
		out = append(out, port+" "+p.mac)
	}
	sort.Strings(out)
	return out
}

// Ageing says whether the bridge has been given the long ageing time.
func (f *Switch) Ageing(bridge string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ageing[bridge]
}

// Flooded says whether a port was given its unicast flooding back (Unpin).
func (f *Switch) Flooded(port string) bool { f.mu.Lock(); defer f.mu.Unlock(); return f.flooded[port] }

// Calls lists "pin BRIDGE PORT", "unpin ..." and "pinned ..." in the order they came.
func (f *Switch) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}
