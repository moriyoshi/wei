// Package introspect is the daemon's side of the machine's MCP endpoint (docs/introspection.md, .agents/docs/design/introspection.md):
// the grants a person (or, if the daemon honors it, a Vagrantfile) gave a machine, the gateway that answers the MCP traffic of the
// machine's AI agent with exactly the host tools those grants name, and the audit of every call.
//
// Identity comes from the transport: a connection arrives on the control session of one machine's agent, so the machine is known
// before a byte is read, and nothing the machine sends can name another one. Everything the machine sends is untrusted input: its size,
// its rate and its concurrency are bounded, and each argument that names a machine is judged against the grant's scope.
package introspect

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/introspect/catalog"
	"github.com/moriyoshi/wei/internal/mcpauth"
)

// Ident is a machine: its environment and its name.
type Ident struct{ Env, Machine string }

func (i Ident) String() string { return i.Env + "/" + i.Machine }

// Owner is what the machine's terminals and screens belong to, in the tools' own bookkeeping: one owner for each machine, so a handle
// is the machine's own and nobody else's, and what it opened outlives one run of `wei-agent mcp`.
func (i Ident) Owner() string { return "introspect:" + i.Env + "/" + i.Machine }

// Reach is how far one tool reaches for one machine: the union of its grants.
type Reach struct {
	// Environment: every machine of the environment.
	Environment bool
	// Machines are the machines named (the machine itself included when it was granted at scope self).
	Machines map[string]bool
}

// Allows says whether machine is within reach.
func (r Reach) Allows(machine string) bool { return r.Environment || r.Machines[machine] }

// Kind is the narrowest scope that says what the reach is for self: self, machines or environment.
func (r Reach) Kind(self string) catalog.Scope {
	switch {
	case r.Environment:
		return catalog.Environment
	case len(r.Machines) == 1 && r.Machines[self]:
		return catalog.Self
	default:
		return catalog.Machines
	}
}

// Names is the machines of a reach that is not the whole environment, sorted.
func (r Reach) Names() []string {
	var out []string
	for m := range r.Machines {
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}

// String is the reach as the audit says it: self, environment, or machines:a,b.
func (r Reach) String(self string) string {
	switch k := r.Kind(self); k {
	case catalog.Machines:
		return "machines:" + strings.Join(r.Names(), ",")
	default:
		return string(k)
	}
}

// Caps is what the daemon's configuration lets any grant be.
type Caps struct {
	// AllowTools, when not empty, lists the tools and groups that can be granted at all. A tool of an allowed group is allowed.
	AllowTools []string
	// MaxScope, when set, is the widest scope any grant can have.
	MaxScope catalog.Scope
}

// Check says why a grant is held back by the caps, or "".
func (c Caps) Check(g api.IntrospectionGrant) string {
	if len(c.AllowTools) > 0 && !c.allowed(g.Tool) {
		return fmt.Sprintf("introspection.allow_tools of the daemon does not list %q (it lists: %s)", g.Tool, strings.Join(c.AllowTools, ", "))
	}
	if c.MaxScope.Valid() && catalog.Scope(g.Scope).Rank() > c.MaxScope.Rank() {
		return fmt.Sprintf("introspection.max_scope of the daemon is %s, and the grant is %s", c.MaxScope, g.Scope)
	}
	return ""
}

func (c Caps) allowed(name string) bool {
	if slices.Contains(c.AllowTools, name) {
		return true
	}
	if t, ok := catalog.LookupTool(name); ok {
		return slices.Contains(c.AllowTools, t.Group)
	}
	return false
}

// Effective is what a set of grants comes to for one machine: for each tool, its reach.
type Effective map[string]Reach

// Resolve turns grants into reaches. A grant that the caps hold back, that names something the table does not know, that is wider than
// its tool allows, or that is not well formed is skipped: the function never gives more than a grant that passed catalog.CheckGrant
// would. Several grants of one tool add up.
func Resolve(self Ident, grants []api.IntrospectionGrant, caps Caps) Effective {
	eff := Effective{}
	for _, g := range grants {
		if g.Check() != nil || caps.Check(g) != "" {
			continue
		}
		for _, t := range catalog.Expand(g.Tool) {
			max, _ := catalog.MaxScope(t.Name)
			if catalog.Scope(g.Scope).Rank() > max.Rank() {
				continue
			}
			r := eff[t.Name]
			if r.Machines == nil {
				r.Machines = map[string]bool{}
			}
			switch catalog.Scope(g.Scope) {
			case catalog.Self:
				r.Machines[self.Machine] = true
			case catalog.Environment:
				r.Environment = true
			case catalog.Machines:
				for _, m := range g.Machines {
					r.Machines[string(m)] = true
				}
			}
			eff[t.Name] = r
		}
	}
	return eff
}

// Caller is who the tools see: one owner per machine, allowed the kinds of tool that the grants have, in the machine's environment only.
// The tools check this themselves, so a mistake in what the gateway lets through still cannot cross an environment or reach a kind of tool
// that no grant named.
func (e Effective) Caller(self Ident) mcpauth.Caller {
	var kinds []api.MCPAllow
	add := func(k api.MCPAllow) {
		if !slices.Contains(kinds, k) {
			kinds = append(kinds, k)
		}
	}
	for name := range e {
		t, ok := catalog.LookupTool(name)
		if !ok {
			continue
		}
		switch t.Group {
		case "observe":
			add(api.AllowObserve)
		case "terminal":
			add(api.AllowTerminal)
		case "screen-view", "screen-control":
			add(api.AllowScreen)
		}
	}
	slices.Sort(kinds)
	return mcpauth.Caller{Owner: self.Owner(), Name: self.String() + " (introspection)", Allow: kinds, Environments: []string{self.Env}}
}
