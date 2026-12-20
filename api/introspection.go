package api

import (
	"fmt"
	"slices"
	"time"

	"github.com/moriyoshi/wei/internal/introspect/catalog"
)

// Introspection: the AI agent inside a machine reaches the host's MCP tools that the machine's grants name, through the guest agent's MCP
// endpoint (docs/introspection.md, .agents/docs/design/introspection.md). These are the shapes of the routes of tag `introspection` in
// openapi.yaml; the spec's part is MachineSpec.Introspection.

// IntrospectionScope says how far a grant reaches. A grant never reaches beyond the machine's own environment.
type IntrospectionScope string

// The scopes.
const (
	IntrospectSelf        IntrospectionScope = IntrospectionScope(catalog.Self)
	IntrospectEnvironment IntrospectionScope = IntrospectionScope(catalog.Environment)
	IntrospectMachines    IntrospectionScope = IntrospectionScope(catalog.Machines)
)

// IntrospectionGrant is a tool, or a group of tools, at a scope.
type IntrospectionGrant struct {
	Tool     string             `json:"tool" api:"required,minlen=1,maxlen=64,pattern=printable"`
	Scope    IntrospectionScope `json:"scope" api:"required,enum=self|environment|machines"`
	Machines []Name             `json:"machines,omitempty"`
}

// Check judges the grant as it stands: the name, the scope the name allows and the machines named.
func (g IntrospectionGrant) Check() error {
	ms := make([]string, len(g.Machines))
	for i, m := range g.Machines {
		ms[i] = string(m)
	}
	return catalog.CheckGrant(g.Tool, catalog.Scope(g.Scope), ms)
}

// Key is the grant's identity: the same tool at the same scope on the same machines.
func (g IntrospectionGrant) Key() string {
	ms := make([]string, len(g.Machines))
	for i, m := range g.Machines {
		ms[i] = string(m)
	}
	slices.Sort(ms)
	k := g.Tool + "@" + string(g.Scope)
	for i, m := range slices.Compact(ms) {
		if i == 0 {
			k += ":"
		} else {
			k += ","
		}
		k += m
	}
	return k
}

// IntrospectionSpec is the machine's `introspection` object: what its Vagrantfile says.
type IntrospectionSpec struct {
	// Endpoint: the machine's endpoint is on (`mcp = true`). It is on, too, when there are requests and the daemon doesn't ignore them.
	Endpoint *bool `json:"endpoint,omitempty"`
	// Requests are proposals for a person to adopt, unless the daemon's introspection.spec is honor; with ignore they are shown as ignored.
	Requests []IntrospectionGrant `json:"requests,omitempty"`
}

// MaxIntrospectionRequests bounds a spec's list.
const MaxIntrospectionRequests = 64

// validateIntrospection checks the spec's part: each request is a grant that could ever be made (a tool or group of the table, a scope
// the name allows), so that a Vagrantfile that asks for what can never be given is refused, naming the field.
func (m *MachineSpec) validateIntrospection(c *collector, mp string) {
	in := m.Introspection
	if in == nil {
		return
	}
	if len(in.Requests) > MaxIntrospectionRequests {
		c.add(mp+"/introspection/requests", "at most %d requests", MaxIntrospectionRequests)
	}
	for i, g := range in.Requests {
		p := fmt.Sprintf("%s/introspection/requests/%d", mp, i)
		if len(g.Machines) > 32 {
			c.add(p+"/machines", "at most 32 machines can be named")
			continue
		}
		if err := catalog.CheckName(g.Tool); err != nil {
			c.addCode(p+"/tool", CodeIntrospectionNever, "%v", err)
			continue
		}
		if err := g.Check(); err != nil {
			ptr := "/scope"
			if g.Scope == IntrospectMachines || len(g.Machines) > 0 {
				ptr = "/machines"
			}
			c.add(p+ptr, "%v", err)
			continue
		}
		for j, n := range g.Machines {
			if !ValidName(string(n)) {
				c.add(fmt.Sprintf("%s/machines/%d", p, j), "%q is not a machine name", string(n))
			}
		}
	}
}

// IntrospectionGrantEntry is a grant that is in force (or held back by the daemon's caps).
type IntrospectionGrantEntry struct {
	Tool     string             `json:"tool"`
	Scope    IntrospectionScope `json:"scope"`
	Machines []string           `json:"machines,omitempty"`
	// Origin is person, or vagrantfile (the daemon honors requests).
	Origin string    `json:"origin"`
	By     string    `json:"by,omitempty"`
	At     time.Time `json:"at,omitzero"`
	// Tools are the tools the grant stands for.
	Tools []string `json:"tools,omitempty"`
	// Capped is why the grant has no effect (the daemon's introspection.allow_tools or max_scope holds it back).
	Capped string `json:"capped,omitempty"`
}

// IntrospectionProposalState is where a proposal stands.
type IntrospectionProposalState string

// The states of a proposal.
const (
	ProposalPending  IntrospectionProposalState = "pending"
	ProposalAdopted  IntrospectionProposalState = "adopted"
	ProposalDeclined IntrospectionProposalState = "declined"
	ProposalIgnored  IntrospectionProposalState = "ignored"
	ProposalInvalid  IntrospectionProposalState = "invalid"
	ProposalCapped   IntrospectionProposalState = "capped"
)

// IntrospectionProposal is what a Vagrantfile asked for.
type IntrospectionProposal struct {
	ID       string                     `json:"id"`
	Tool     string                     `json:"tool"`
	Scope    IntrospectionScope         `json:"scope"`
	Machines []string                   `json:"machines,omitempty"`
	State    IntrospectionProposalState `json:"state"`
	Problem  string                     `json:"problem,omitempty"`
}

// IntrospectionEndpoint says how the machine's endpoint is doing.
type IntrospectionEndpoint struct {
	On     bool   `json:"on"`
	Origin string `json:"origin"` // none, vagrantfile, person
	// State is off, waiting, connected, unsupported, disabled or error.
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	Socket string `json:"socket,omitempty"`
}

// IntrospectionCounters counts what the endpoint was asked.
type IntrospectionCounters struct {
	Calls   int       `json:"calls"`
	Refused int       `json:"refused"`
	Errors  int       `json:"errors"`
	LastAt  time.Time `json:"last_at,omitzero"`
}

// IntrospectionMachine is GET .../introspection.
type IntrospectionMachine struct {
	Environment string                    `json:"environment"`
	Machine     string                    `json:"machine"`
	Endpoint    IntrospectionEndpoint     `json:"endpoint"`
	Grants      []IntrospectionGrantEntry `json:"grants"`
	Proposals   []IntrospectionProposal   `json:"proposals"`
	Counters    IntrospectionCounters     `json:"counters"`
}

// IntrospectionEndpointRequest is the body of PUT .../introspection: nil goes back to what the Vagrantfile says.
type IntrospectionEndpointRequest struct {
	Enabled *bool `json:"enabled"`
}

// IntrospectionProposalDecision is the body of POST .../introspection/proposals.
type IntrospectionProposalDecision struct {
	Decision string `json:"decision" api:"required,enum=adopt|decline"`
	ID       string `json:"id,omitempty" api:"maxlen=128"`
}

// IntrospectionGroup is a row of the table of what can be granted.
type IntrospectionGroup struct {
	Name        string             `json:"name"`
	Description string             `json:"description"`
	Acting      bool               `json:"acting"`
	MaxScope    IntrospectionScope `json:"max_scope"`
	Tools       []string           `json:"tools"`
}

// IntrospectionNever is a row of the list of what can never be granted.
type IntrospectionNever struct {
	Match  string `json:"match"`
	Prefix bool   `json:"prefix"`
	Reason string `json:"reason"`
}

// IntrospectionMachineSummary is a machine's line in the overview.
type IntrospectionMachineSummary struct {
	Environment string                `json:"environment"`
	Machine     string                `json:"machine"`
	Endpoint    IntrospectionEndpoint `json:"endpoint"`
	Grants      int                   `json:"grants"`
	Proposals   int                   `json:"proposals"`
}

// IntrospectionOverview is GET /introspection.
type IntrospectionOverview struct {
	Enabled bool `json:"enabled"`
	// SpecPolicy is what the daemon does with a Vagrantfile's requests: propose, honor or ignore.
	SpecPolicy     string                        `json:"spec_policy"`
	AllowTools     []string                      `json:"allow_tools,omitempty"`
	MaxScope       IntrospectionScope            `json:"max_scope,omitempty"`
	Groups         []IntrospectionGroup          `json:"groups"`
	NeverGrantable []IntrospectionNever          `json:"never_grantable"`
	Machines       []IntrospectionMachineSummary `json:"machines"`
}

// IntrospectionLogEntry is one call.
type IntrospectionLogEntry struct {
	Time        time.Time `json:"time"`
	Environment string    `json:"environment"`
	Machine     string    `json:"machine"`
	Method      string    `json:"method"`
	Tool        string    `json:"tool,omitempty"`
	Scope       string    `json:"scope,omitempty"`
	// Result is ok, refused, invalid, error, timeout, limited, too_large or cancelled.
	Result   string `json:"result"`
	Detail   string `json:"detail,omitempty"`
	Ms       int    `json:"ms,omitempty"`
	InBytes  int    `json:"in_bytes,omitempty"`
	OutBytes int    `json:"out_bytes,omitempty"`
}

// IntrospectionLog is GET /introspection/log.
type IntrospectionLog struct {
	Entries []IntrospectionLogEntry `json:"entries"`
}

// Error codes of the introspection routes.
const (
	// CodeIntrospectionOff: the daemon's introspection feature is switched off (409).
	CodeIntrospectionOff = "introspection_off"
	// CodeIntrospectionCap: the daemon's introspection.allow_tools or max_scope does not allow the grant (409).
	CodeIntrospectionCap = "introspection_cap"
	// CodeIntrospectionNever is the code of a field error: the tool is not one that can be granted, or can never be (400).
	CodeIntrospectionNever = "introspection_never"
)
