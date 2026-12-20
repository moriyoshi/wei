package isolatetest

import (
	"errors"
	"fmt"
	"sort"
	"sync"

	"github.com/moriyoshi/wei/internal/isolate"
)

// Forwarding is isolate.Forwarding kept in memory: the forwarding switch of each bridge's interface, which exists only when the test says so
// (as the interface of a network does not exist before Incus makes it), with the means to switch it off as Incus does when it sets a network up.
// Like the real one it takes only what isolate.ValidBridge accepts, and it never has a switch for any other interface.
type Forwarding struct {
	mu       sync.Mutex
	ifs      map[string]bool // the bridges that have an interface, and their switches
	readonly error           // Writable says this
	sets     []string
}

// NewForwarding returns a fake with no interfaces.
func NewForwarding() *Forwarding { return &Forwarding{ifs: map[string]bool{}} }

var _ isolate.Forwarding = (*Forwarding)(nil)

// AddInterface makes the bridge's interface exist, with its switch at the kernel's default for a new interface (off).
func (f *Forwarding) AddInterface(bridge string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.ifs[bridge]; !ok {
		f.ifs[bridge] = false
	}
}

// RemoveInterface deletes the interface, and its switch with it.
func (f *Forwarding) RemoveInterface(bridge string) {
	f.mu.Lock()
	delete(f.ifs, bridge)
	f.mu.Unlock()
}

// Reset switches it off, as Incus does when it sets the network up again.
func (f *Forwarding) Reset(bridge string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.ifs[bridge]; ok {
		f.ifs[bridge] = false
	}
}

// On says whether the bridge's switch is on (false for an interface that does not exist).
func (f *Forwarding) On(bridge string) bool { f.mu.Lock(); defer f.mu.Unlock(); return f.ifs[bridge] }

// SetReadOnly makes Writable fail with err (nil: it works), as with a unit that has /proc/sys read-only.
func (f *Forwarding) SetReadOnly(err error) { f.mu.Lock(); f.readonly = err; f.mu.Unlock() }

// Sets lists "BRIDGE on" and "BRIDGE off" for every write, in order.
func (f *Forwarding) Sets() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.sets...)
}

// Interfaces lists the bridges that have an interface.
func (f *Forwarding) Interfaces() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for b := range f.ifs {
		out = append(out, b)
	}
	sort.Strings(out)
	return out
}

// Get implements isolate.Forwarding.
func (f *Forwarding) Get(bridge string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !isolate.ValidBridge(bridge) {
		return false, fmt.Errorf("%q is not the name of an isolated network", bridge)
	}
	on, ok := f.ifs[bridge]
	if !ok {
		return false, isolate.ErrNoInterface
	}
	return on, nil
}

// Set implements isolate.Forwarding.
func (f *Forwarding) Set(bridge string, on bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !isolate.ValidBridge(bridge) {
		return fmt.Errorf("%q is not the name of an isolated network", bridge)
	}
	if f.readonly != nil {
		return f.readonly
	}
	if _, ok := f.ifs[bridge]; !ok {
		return isolate.ErrNoInterface
	}
	f.ifs[bridge] = on
	v := "off"
	if on {
		v = "on"
	}
	f.sets = append(f.sets, bridge+" "+v)
	return nil
}

// Writable implements isolate.Forwarding.
func (f *Forwarding) Writable() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.readonly != nil {
		return errors.New(f.readonly.Error())
	}
	return nil
}
