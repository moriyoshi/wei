// Package isolatetest is a Controller for tests: a table that is in force or not, as the real one would say.
package isolatetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"sync"

	"github.com/moriyoshi/wei/internal/isolate"
)

// Fake is the host's firewall as the daemon sees it.
type Fake struct {
	mu      sync.Mutex
	bridges map[string]bool
	// Down: every call fails, as with the program not running.
	down error
	// Weak: Verify says the table is not in force, as after the table was removed by another tool.
	weak  bool
	calls []string
	// transparent is the transparent way out each bridge was given; missing is what Features says the kernel lacks.
	transparent map[string]isolate.Transparent
	missing     []string
	// ports are the cards whose ports each bridge holds; portsMissing is what Features says the kernel lacks for them; noChain makes
	// VerifyPort say that the chain of a port is not in force (the interface never came, or another tool removed the table).
	ports        map[string][]isolate.Port
	portsMissing []string
	noChain      map[string]bool
	// routed is the routed peers each bridge was given; routedMissing is what Features says routed peers lack.
	routed        map[string]isolate.Routed
	routedMissing []string
	// rulesMissing is what Features says the rules between peers lack; stats are the counters Stats answers for a bridge.
	rulesMissing []string
	stats        map[string]isolate.Stats
	// denied is what Denied answers for a bridge.
	denied map[string]isolate.Denied
}

// New returns a fake with no bridges.
func New() *Fake {
	return &Fake{bridges: map[string]bool{}, transparent: map[string]isolate.Transparent{}, ports: map[string][]isolate.Port{}, noChain: map[string]bool{}, routed: map[string]isolate.Routed{}, stats: map[string]isolate.Stats{}, denied: map[string]isolate.Denied{}}
}

// SetRoutedMissing makes Features say that this computer lacks these parts for routed peers (as isolate.FeatSysctl; nil: none).
func (f *Fake) SetRoutedMissing(m ...string) { f.mu.Lock(); f.routedMissing = m; f.mu.Unlock() }

// SetRulesMissing makes Features say that this computer lacks these parts for rules between routed peers (as isolate.FeatConntrackNL; nil: none),
// and a restricted bridge or a deny rule is refused.
func (f *Fake) SetRulesMissing(m ...string) { f.mu.Lock(); f.rulesMissing = m; f.mu.Unlock() }

// SetStats sets the counters Stats answers for a bridge.
func (f *Fake) SetStats(b string, st isolate.Stats) { f.mu.Lock(); f.stats[b] = st; f.mu.Unlock() }

// SetDenied sets the lists Denied answers for a bridge.
func (f *Fake) SetDenied(b string, d isolate.Denied) { f.mu.Lock(); f.denied[b] = d; f.mu.Unlock() }

// RoutedOf is the routed peers a bridge has been given (false: none).
func (f *Fake) RoutedOf(b string) (isolate.Routed, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.routed[b]
	return r, ok
}

// SetPortsMissing makes Features say that the kernel lacks these parts for filtered peers (as isolate.FeatNetdevIngress; nil: none).
func (f *Fake) SetPortsMissing(m ...string) { f.mu.Lock(); f.portsMissing = m; f.mu.Unlock() }

// SetNoChain makes VerifyPort fail for a port, as when its interface never came or its chain was removed (false: it works again).
func (f *Fake) SetNoChain(port string, v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if v {
		f.noChain[port] = true
	} else {
		delete(f.noChain, port)
	}
}

// PortsOf is the cards whose ports a bridge holds, in the order sent.
func (f *Fake) PortsOf(b string) []isolate.Port {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]isolate.Port(nil), f.ports[b]...)
}

// SetMissing makes Features say that the kernel lacks these parts (as isolate.FeatNAT; nil: it lacks none).
func (f *Fake) SetMissing(m ...string) { f.mu.Lock(); f.missing = m; f.mu.Unlock() }

// TransparentOf is the transparent way out a bridge has been given (false: none).
func (f *Fake) TransparentOf(b string) (isolate.Transparent, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.transparent[b]
	return t, ok
}

// SetDown makes every call fail with err (nil: they work again).
func (f *Fake) SetDown(err error) { f.mu.Lock(); f.down = err; f.mu.Unlock() }

// SetWeak makes Verify say that nothing is enforced (Add and Remove still work).
func (f *Fake) SetWeak(v bool) { f.mu.Lock(); f.weak = v; f.mu.Unlock() }

// Bridges lists the bridges that are isolated now.
func (f *Fake) Bridges() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for b := range f.bridges {
		out = append(out, b)
	}
	sort.Strings(out)
	return out
}

// Calls lists "add NAME", "remove NAME" and "verify NAME" in the order they came.
func (f *Fake) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// Has reports whether the bridge is isolated.
func (f *Fake) Has(b string) bool { f.mu.Lock(); defer f.mu.Unlock(); return f.bridges[b] }

func (f *Fake) begin(op, b string) error {
	f.calls = append(f.calls, op+" "+b)
	if f.down != nil {
		return f.down
	}
	if !isolate.ValidBridge(b) {
		return fmt.Errorf("%q is not the name of an isolated network", b)
	}
	return nil
}

// Add implements isolate.Controller.
func (f *Fake) Add(ctx context.Context, b string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("add", b); err != nil {
		return err
	}
	f.bridges[b] = true
	return nil
}

// Remove implements isolate.Controller.
func (f *Fake) Remove(ctx context.Context, b string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("remove", b); err != nil {
		return err
	}
	delete(f.bridges, b)
	delete(f.transparent, b)
	delete(f.ports, b)
	delete(f.routed, b)
	delete(f.stats, b)
	return nil
}

// Verify implements isolate.Controller.
func (f *Fake) Verify(ctx context.Context, b string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("verify", b); err != nil {
		return err
	}
	if f.weak || !f.bridges[b] {
		return errors.New(b + " is not in the set of isolated bridges")
	}
	return nil
}

// Transparent implements isolate.Controller. Like the program, it takes the way out only for a bridge that was added, and only
// what isolate.Transparent.Validate accepts.
func (f *Fake) Transparent(ctx context.Context, b string, t *isolate.Transparent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("transparent", b); err != nil {
		return err
	}
	if !f.bridges[b] {
		return fmt.Errorf("%s is not an isolated network of the program's (add it first)", b)
	}
	if t == nil {
		delete(f.transparent, b)
		return nil
	}
	if err := t.Validate(); err != nil {
		return err
	}
	c := *t
	c.Cards = append([]isolate.Card(nil), t.Cards...)
	f.transparent[b] = c
	return nil
}

// Features implements isolate.Controller.
func (f *Fake) Features(ctx context.Context) (isolate.Features, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "features")
	if f.down != nil {
		return isolate.Features{}, f.down
	}
	return isolate.Features{Missing: append([]string(nil), f.missing...), PortsMissing: append([]string(nil), f.portsMissing...), RoutedMissing: append([]string(nil), f.routedMissing...),
		RulesMissing: append([]string(nil), f.rulesMissing...)}, nil
}

// Ports implements isolate.Controller. Like the program, it takes ports only for a bridge that was added, and only what
// isolate.ValidatePorts accepts, and no name that another bridge has.
func (f *Fake) Ports(ctx context.Context, b string, ports []isolate.Port) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("ports", b); err != nil {
		return err
	}
	if !f.bridges[b] {
		return fmt.Errorf("%s is not an isolated network of the program's (add it first)", b)
	}
	if err := isolate.ValidatePorts(ports); err != nil {
		return err
	}
	for other, ps := range f.ports {
		for _, p := range ps {
			for _, q := range ports {
				if other != b && p.Name == q.Name {
					return fmt.Errorf("the port %s is already a port of the network %s", q.Name, other)
				}
			}
		}
	}
	if len(ports) == 0 {
		delete(f.ports, b)
		return nil
	}
	f.ports[b] = append([]isolate.Port(nil), ports...)
	return nil
}

// Routed implements isolate.Controller. Like the program, it takes routed peers only for a bridge that was added, only what isolate.Routed.Validate
// accepts, and not where Features says the computer can't.
func (f *Fake) Routed(ctx context.Context, b string, r *isolate.Routed) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("routed", b); err != nil {
		return err
	}
	if !f.bridges[b] {
		return fmt.Errorf("%s is not an isolated network of the program's (add it first)", b)
	}
	if r == nil {
		delete(f.routed, b)
		return nil
	}
	if len(f.routedMissing) > 0 {
		return fmt.Errorf("this program can't hold routed peers: %v", f.routedMissing)
	}
	if err := r.Validate(); err != nil {
		return err
	}
	if r.Closed() && len(f.rulesMissing) > 0 {
		return fmt.Errorf("this program can't hold restricted routed peers or deny rules: %v", f.rulesMissing)
	}
	c := *r
	c.Rules = make([]isolate.PeerRule, len(r.Rules))
	for i, p := range r.Rules {
		p.Ports = append([]isolate.PortRange(nil), p.Ports...)
		c.Rules[i] = p
	}
	f.routed[b] = c
	return nil
}

// Stats implements isolate.Controller: the counters set with SetStats, with a counter of zero for each rule of the bridge that has none.
func (f *Fake) Stats(ctx context.Context, b string) (*isolate.Stats, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("stats", b); err != nil {
		return nil, err
	}
	if !f.bridges[b] {
		return nil, fmt.Errorf("%s is not an isolated network of the program's (add it first)", b)
	}
	st := f.stats[b]
	st.Rules = append([]isolate.RuleStat(nil), st.Rules...)
	for _, r := range f.routed[b].Rules {
		if !slices.ContainsFunc(st.Rules, func(x isolate.RuleStat) bool { return x.ID == r.ID }) {
			st.Rules = append(st.Rules, isolate.RuleStat{ID: r.ID})
		}
	}
	return &st, nil
}

// Denied implements isolate.Controller: the lists set with SetDenied.
func (f *Fake) Denied(ctx context.Context, b string) (*isolate.Denied, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("denied", b); err != nil {
		return nil, err
	}
	if !f.bridges[b] {
		return nil, fmt.Errorf("%s is not an isolated network of the program's (add it first)", b)
	}
	d := f.denied[b]
	d.Entries = append([]isolate.DeniedEntry(nil), d.Entries...)
	return &d, nil
}

// VerifyPort implements isolate.Controller.
func (f *Fake) VerifyPort(ctx context.Context, b, port string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("verifyport", b); err != nil {
		return err
	}
	f.calls[len(f.calls)-1] += " " + port
	for _, p := range f.ports[b] {
		if p.Name == port {
			if f.noChain[port] {
				return fmt.Errorf("the interface %s does not exist", port)
			}
			return nil
		}
	}
	return fmt.Errorf("the port %s is not one of %s's (the ports were not sent, or the machine is not filtered)", port, b)
}

var _ isolate.Controller = (*Fake)(nil)
