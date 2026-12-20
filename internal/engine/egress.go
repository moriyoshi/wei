package engine

import (
	"context"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// EgressMachine is an isolated machine, as the egress service needs to know it.
type EgressMachine struct {
	Env, Machine string
	// ID is the identity of the instance: a machine made again under the same name has another.
	ID      string
	Running bool
	// Isolation, Via and ProxyPort are what the machine was made with.
	Isolation api.Isolation
	Via       api.EgressVia
	ProxyPort int
	// ViaDefault says that Via is the default of the isolation, not what the spec said.
	ViaDefault bool
	// PeerNetwork is the level of the peers' network the machine was made with (peers only).
	PeerNetwork api.PeerNetwork
	// Address is the machine's address on its environment's isolated network ("" for alone), and Gateway the host's address
	// there, which is where the transparent way out is served.
	Address string
	Gateway string
	// NoProxy lists what the machine's programs must not send to the proxy: the network of its peers, and their names.
	NoProxy []string
}

// Egresser is what the egress service (internal/egress) needs of an engine: the isolated machines, and the proxy of one.
type Egresser interface {
	// EgressMachines lists every isolated machine. Before the engine has read Incus it is an error.
	EgressMachines(ctx context.Context) ([]EgressMachine, error)
	// EgressAttach sets the proxy up in a running machine and opens the control session of it (the host's end). The errors
	// of a machine that can't have the proxy are host.ErrAgentTooOld and host.ErrEgressUnsupported.
	EgressAttach(ctx context.Context, env, machine string, p agentapi.EgressProxy) (*mux.Session, *agentapi.EgressStatus, error)
	// EgressDetach takes the proxy out of a machine and has its agent put the settings back. A machine that can't be reached is
	// not an error: the agent puts them back when it next hears from the daemon.
	EgressDetach(ctx context.Context, env, machine string) error
	// EgressTransparent tells the agent of a running machine its route and resolver for the transparent way out (again: the
	// call is idempotent) and returns what the agent made of it. host.ErrAgentTooOld is an agent that can't set them. An
	// error that is not that one means the machine could not be reached or the agent did not apply what it was told.
	EgressTransparent(ctx context.Context, env, machine string) (*agentapi.NetworkStatus, error)
	// TransparentUnavailable says why the transparent way out can't be carried on this computer (the firewall program, a part
	// of the kernel), or "" when it can.
	TransparentUnavailable(ctx context.Context) string
	// PeerFilterUnavailable says why this computer can't filter the ports of an isolated network (peer_network filtered: the firewall
	// program, the netdev ingress hook of the kernel), or "" when it can.
	PeerFilterUnavailable(ctx context.Context) string
	// PeerRoutedUnavailable says why this computer can't route between the machines of an isolated network (peer_network routed: everything
	// that filtered needs, the host's firewall holding the pairs and the one forwarding setting of the bridge, and an Incus that can isolate
	// the ports of a bridge), or "" when it can.
	PeerRoutedUnavailable(ctx context.Context) string
	// EgressInstallCA has the agent of a running machine put an environment's CA certificate in the machine's trust store
	// (kind is agentapi.EgressCAInspection for HTTPS inspection or EgressCAEnvironment for the environment's own names; idempotent). host.ErrAgentTooOld
	// and host.ErrEgressUnsupported are the machines that can't.
	EgressInstallCA(ctx context.Context, env, machine, kind string, ca agentapi.EgressCAConfig) (*agentapi.EgressCAStatus, error)
	// EgressRemoveCA takes it out again. A machine that has none, or whose agent can't, is not an error; one that is gone is
	// engine.NotFound.
	EgressRemoveCA(ctx context.Context, env, machine, kind string) error
}

// BuildEgress is what the engine asks of the egress service to isolate the temporary machine that builds a box of the catalog:
// the machine has no network at all, reaches the world only through the proxy its guest agent runs, and the proxy lets through
// the destinations the recipe lists and nothing else. The daemon fills it in (internal/daemon); nil means a build is refused.
type BuildEgress interface {
	// Enabled says whether the service can isolate a machine (egress.enabled), and why not when it can't.
	Enabled() (ok bool, reason string)
	// Allow gives the machine these allow rules and no others, and says nobody is asked about anything else: what no rule
	// covers is refused. The errors are of the rules that were not kept.
	Allow(env, machine string, rules []api.EgressRuleSpec) []error
	// Attached says whether the machine's proxy is attached now and, when it is not, what the service says is the matter.
	Attached(env, machine string) (ok bool, reason string)
	// Forget drops the rules and the lookups of the environment.
	Forget(env string)
}

// CatalogBuildEnvironment is the name of the daemon-owned environment (api.DaemonOwned) that the egress service shows the build
// machines of the catalog in. It is "daemon:catalog-build": not a name that a person can give an environment, so a person's
// environment called "catalog-build" shares nothing with it (no rules, no machines, no agent).
const CatalogBuildEnvironment = api.DaemonOwnedPrefix + "catalog-build"

// ResolverMachine is a machine, isolated or not, as the egress service needs to know it to give it a resolver (the DNS server of its guest
// agent for the environment's zone, .agents/docs/design/agent-resolver.md).
type ResolverMachine struct {
	Env, Machine string
	// ID is the identity of the instance: a machine made again under the same name has another.
	ID      string
	Running bool
	// Isolation and Via are what the machine was made with (none for a machine that was not isolated; Via is empty then).
	Isolation api.Isolation
	Via       api.EgressVia
	// Hostname is the machine's host name in the guest (the spec's, or the machine's name made into one).
	Hostname string
	// Address is where its peers reach it: its address on the environment's isolated network (`peers`), or the address Incus gave it
	// (isolation `none`, from the instance's state while it runs). Empty for `alone` and for a machine that has none yet.
	Address string
}

// Resolverer is what the egress service needs of an engine to keep the machines' resolvers: the machines, and the agent's resolver of one.
// The engine of Incus and the fake engine have it; an engine that has not does not give the machines names.
type Resolverer interface {
	// ResolverMachines lists the machines of every environment.
	ResolverMachines(ctx context.Context) ([]ResolverMachine, error)
	// ResolverSet sets the resolver of a running machine (idempotent) and returns what the agent made of it. host.ErrAgentTooOld and
	// host.ErrResolverUnsupported are the answers of a machine that can't.
	ResolverSet(ctx context.Context, env, machine string, cfg agentapi.ResolverConfig) (*agentapi.ResolverStatus, error)
	// ResolverStatus asks the agent what its resolver is.
	ResolverStatus(ctx context.Context, env, machine string) (*agentapi.ResolverStatus, error)
	// ResolverRemove has the agent stop its resolver and put back what it found. A machine that can't be reached, or has none, is not an error.
	ResolverRemove(ctx context.Context, env, machine string) error
	// ResolverAttach opens the control session of a running machine's resolver (the host's end): the agent opens a stream for every question about a name
	// outside the zone. host.ErrAgentTooOld and host.ErrResolverUnsupported are the answers of a machine that can't.
	ResolverAttach(ctx context.Context, env, machine string) (*mux.Session, error)
}

// PeerPolicy is what the host's firewall holds for the routed peers of an environment: the mode and the rules, by the names of the machines.
type PeerPolicy struct {
	Restricted bool
	Rules      []api.PeerRule
}

// PeerState is what the host says of an environment's routed peers.
type PeerState struct {
	// Exists: the environment's isolated network is there. Marked: it says restricted.
	Exists, Marked bool
	// Enforced: the host's table is what it was told; Reason says why not.
	Enforced   bool
	Reason     string
	CutPending bool
	// Hits are the packets each rule matched, by id; Drops what the end of the rules dropped.
	Hits  map[string]uint64
	Bytes map[string]uint64
	Drops api.PeerDrops
}

// PeerDeniedEntry is a tuple that the host's firewall listed as denied between two machines of an environment, by their names (the engine turns the
// addresses into names from what it holds of its own machines, never from what a guest said). Packets is how many times the firewall listed it, and
// Expires the seconds that are left before it forgets it.
type PeerDeniedEntry struct {
	From, To, Proto string
	Port            int
	Packets         uint64
	Expires         int
}

// PeerDenied is what the host listed as denied for an environment's bridge; Full says that the list is full (the counters count the rest).
type PeerDenied struct {
	Entries []PeerDeniedEntry
	Full    bool
}

// Peerer is what the rules between the machines of an environment need of an engine; an engine that is not one holds none.
type Peerer interface {
	// PeerApply makes the host hold the policy for the environment's isolated network, and marks the network as restricted or not. A network that
	// is not made yet holds it from the first start (nothing is done now).
	PeerApply(ctx context.Context, env string, p PeerPolicy) error
	// PeerState reads what the host holds.
	PeerState(ctx context.Context, env string) (PeerState, error)
	// PeerDenied reads what the host listed as denied between the environment's machines.
	PeerDenied(ctx context.Context, env string) (PeerDenied, error)
}
