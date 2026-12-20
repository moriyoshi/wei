package egress

import (
	"net/netip"
	"slices"
	"sync"
	"time"
)

// Lookup is one name the host looked up on a machine's behalf, with the answers it kept (never a private one).
type Lookup struct {
	Name    string
	Answers []netip.Addr
	At      time.Time
}

// ringSize is how many lookups are kept per machine: the last few, enough to say what an address was asked for.
const ringSize = 32

// ringLife is how long a lookup stays useful for naming an address.
const ringLife = time.Hour

// Names is the per-machine ring of the last few lookups (decision 9). A prompt for a bare address names what the machine
// looked up for it, and a rule for a name covers the addresses the name has just given this machine.
type Names struct {
	mu   sync.Mutex
	now  func() time.Time
	ring map[string][]Lookup // by "env/machine"
}

// NewNames makes an empty table.
func NewNames(now func() time.Time) *Names {
	if now == nil {
		now = time.Now
	}
	return &Names{now: now, ring: map[string][]Lookup{}}
}

func mkey(env, machine string) string { return env + "/" + machine }

// Record notes a lookup. A newer lookup of the same name replaces the older one.
func (n *Names) Record(env, machine, name string, answers []netip.Addr) {
	n.mu.Lock()
	defer n.mu.Unlock()
	k := mkey(env, machine)
	r := n.ring[k]
	r = slices.DeleteFunc(r, func(l Lookup) bool { return l.Name == name })
	r = append(r, Lookup{Name: name, Answers: slices.Clone(answers), At: n.now()})
	if len(r) > ringSize {
		r = r[len(r)-ringSize:]
	}
	n.ring[k] = r
}

// NamesFor lists the names the machine looked up that answered with addr, the newest first.
func (n *Names) NamesFor(env, machine string, addr netip.Addr) []string {
	addr = addr.Unmap()
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []string
	r := n.ring[mkey(env, machine)]
	for i := len(r) - 1; i >= 0; i-- {
		if n.now().Sub(r[i].At) > ringLife {
			continue
		}
		if slices.Contains(r[i].Answers, addr) {
			out = append(out, r[i].Name)
		}
	}
	return out
}

// Recent lists the machine's recent lookups, the newest first.
func (n *Names) Recent(env, machine string) []Lookup {
	n.mu.Lock()
	defer n.mu.Unlock()
	r := n.ring[mkey(env, machine)]
	out := make([]Lookup, 0, len(r))
	for i := len(r) - 1; i >= 0; i-- {
		out = append(out, r[i])
	}
	return out
}

// Forget drops what is kept for a machine (it is gone), or for an environment when machine is empty.
func (n *Names) Forget(env, machine string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if machine != "" {
		delete(n.ring, mkey(env, machine))
		return
	}
	for k := range n.ring {
		if len(k) > len(env) && k[:len(env)+1] == env+"/" {
			delete(n.ring, k)
		}
	}
}
