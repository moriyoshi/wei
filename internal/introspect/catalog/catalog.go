// Package catalog is the table of what a machine's introspection endpoint may be granted (docs/introspection.md,
// .agents/docs/design/introspection.md): the host's MCP tools by name, the groups they are granted in, how each takes the machine it
// acts on, and the names that can never be granted.
//
// It holds no policy state and imports nothing of the daemon, so that the validation of a spec (package api) and the gateway use the
// same table. A tool that is not in the table is not grantable: the rule is "default deny", and a test of package introspect compares
// the table with the tools the host's MCP server really registers, so a new tool cannot be granted by accident.
package catalog

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Scope is how far a grant reaches.
type Scope string

// The scopes. A grant never reaches beyond the machine's own environment.
const (
	// Self: only the machine that holds the grant.
	Self Scope = "self"
	// Environment: every machine of the machine's own environment.
	Environment Scope = "environment"
	// Machines: the named machines of the machine's own environment (the machine itself may be one of them).
	Machines Scope = "machines"
)

// Valid says whether s is one of the three.
func (s Scope) Valid() bool { return s == Self || s == Environment || s == Machines }

// rank orders the scopes by reach (self 0, machines 1, environment 2).
func (s Scope) Rank() int {
	switch s {
	case Self:
		return 0
	case Machines:
		return 1
	case Environment:
		return 2
	}
	return -1
}

// Shape is how a tool says which machine it acts on.
type Shape int

// The shapes of a tool's arguments. The gateway fixes the machine arguments according to the scope: a tool of shape Machine or
// OptMachine has them rewritten or refused, a tool of shape Handle acts on what a handle that the same caller opened says (and the
// gateway checks that machine against the scope), a tool of shape None names none.
const (
	// None: no machine argument, and no handle (machines_list, terminal_list, screen_list).
	None Shape = iota
	// Machine: `environment` and `machine`, both required.
	Machine
	// OptMachine: `environment` and `machine`, both optional (no machine means every machine of the scope).
	OptMachine
	// Handle: a handle (term_..., screen ids) from an open call of the same caller.
	Handle
)

// Tool is one grantable tool of the host's MCP server.
type Tool struct {
	Name  string
	Group string
	// Acting: the tool changes something in a machine (types, clicks, starts a shell, launches a program, sets the clipboard), as
	// opposed to reading. Acting tools can only be granted for the machine itself.
	Acting bool
	Shape  Shape
	// Pinned names arguments that no grant may set: the gateway removes them from the schema and refuses a call that passes them
	// with another value than the one given here.
	Pinned map[string]any
	// Plugin names the first-party plugin whose manifest declares the tool ("" for a tool of the host's MCP server). A plugin's tools have rows of
	// their own (PluginTools): a test compares them with the manifests, as another compares the host's rows with its server's.
	Plugin string
}

// Group is a named set of tools that are granted together.
type Group struct {
	Name        string
	Description string
	// Acting: the group's tools act (see Tool.Acting).
	Acting bool
	// MaxScope is the widest scope a grant of the group may have.
	MaxScope Scope
}

var groups = []Group{
	{Name: "observe", MaxScope: Environment, Description: "Read logs, traces, application metrics and usage figures, and list machines. Read only."},
	{Name: "screen-view", MaxScope: Environment, Description: "Look at screens: open one, take screenshots, list windows and applications, listen to the machine's sound. Opening a screen can start the machine's desktop and takes it from a person who uses it only if that person is not there."},
	{Name: "terminal", Acting: true, MaxScope: Self, Description: "Open terminals in the machine itself, type into them, read them and run scripts against them."},
	{Name: "screen-control", Acting: true, MaxScope: Self, Description: "Use the machine's own desktop: click and type, launch and switch applications, arrange windows, use the clipboard, run screen scripts."},
	{Name: "gossip", MaxScope: Environment, Description: "Read the environment's Gossip repository: which machines have which branches, a branch's commits and its change. Read only; what comes back is what other machines wrote."},
	{Name: "gossip-sync", Acting: true, MaxScope: Self, Description: "Ask Gossip to compose the shared notes now from what the machines have gathered. It pushes nothing outside the environment."},
	{Name: "jobs", Acting: true, MaxScope: Self, Description: "Ask the environment's job queue for a slot for the machine itself to run heavy work in, and give it back. It runs nothing and caps nothing: the lease is cooperative."},
	{Name: "jobs-view", MaxScope: Self, Description: "Read the environment's job queue: the slots, the memory budget, and who runs and waits. Read only. For the machine itself only: what it shows of other machines' jobs (their names) is what those machines wrote."},
	{Name: "certs", MaxScope: Environment, Description: "Read the environment's certificate manager: its root and issuers (fingerprints and dates), the names a machine may hold certificates for, and the machines' own certificates (serial numbers, names, dates, whether live or revoked). Never a key or a certificate, never what HTTPS inspection issued, never what a person trusts. Read only; granting, issuing and revoking are a person's."},
	{Name: "certs-coverage", MaxScope: Self, Description: "Read which programs in the machine trust the environment's root, as the machine's own agent reported it. Read only. For the machine itself only: the report is that machine's own words about itself, and another machine's would be a stranger's text in this one's context."},
}

var tools = []Tool{
	{Name: "machines_list", Group: "observe", Shape: None},
	{Name: "observe_status", Group: "observe", Shape: OptMachine},
	{Name: "logs_search", Group: "observe", Shape: Machine},
	{Name: "traces_search", Group: "observe", Shape: Machine},
	{Name: "trace_get", Group: "observe", Shape: Machine},
	{Name: "metrics_list", Group: "observe", Shape: Machine},
	{Name: "metrics_query", Group: "observe", Shape: Machine},
	{Name: "usage_get", Group: "observe", Shape: Machine},

	{Name: "screen_open", Group: "screen-view", Shape: Machine, Pinned: map[string]any{"take_over": false}},
	{Name: "screen_list", Group: "screen-view", Shape: None},
	{Name: "screen_close", Group: "screen-view", Shape: Handle},
	{Name: "screen_windows", Group: "screen-view", Shape: Handle},
	{Name: "screen_apps", Group: "screen-view", Shape: Handle},
	{Name: "screen_screenshot", Group: "screen-view", Shape: Handle},
	{Name: "screen_scrollbars", Group: "screen-view", Shape: Handle},
	{Name: "screen_audio_capture", Group: "screen-view", Shape: Handle},

	{Name: "terminal_open", Group: "terminal", Acting: true, Shape: Machine},
	{Name: "terminal_list", Group: "terminal", Acting: true, Shape: None},
	{Name: "terminal_close", Group: "terminal", Acting: true, Shape: Handle},
	{Name: "terminal_send", Group: "terminal", Acting: true, Shape: Handle},
	{Name: "terminal_read", Group: "terminal", Acting: true, Shape: Handle},
	{Name: "terminal_script", Group: "terminal", Acting: true, Shape: Handle},

	{Name: "screen_input", Group: "screen-control", Acting: true, Shape: Handle},
	{Name: "screen_window_arrange", Group: "screen-control", Acting: true, Shape: Handle},
	{Name: "screen_app_launch", Group: "screen-control", Acting: true, Shape: Handle},
	{Name: "screen_window_switch", Group: "screen-control", Acting: true, Shape: Handle},
	{Name: "screen_clipboard", Group: "screen-control", Acting: true, Shape: Handle},
	{Name: "screen_script", Group: "screen-control", Acting: true, Shape: Handle},
}

// pluginTools are the tools that first-party plugins declare in their manifests (an endpoint with an `mcp` tool): their own table, as the plugin's
// tools are another provider's (internal/introspect/provider_plugin.go). A tool a manifest declares that has no row here is not listed and can't be
// granted, and a test fails for it; so does a row that no manifest declares. Gossip's tools are reads (the group `gossip`) and one that composes the
// shared notes (`gossip-sync`, which acts, so for the machine itself only). None pushes, approves or chooses a destination: those names are never
// grantable (neverRules). The certificate manager's are three reads: two (`certs`) of what the plugin itself holds, up to the whole environment, and
// one (`certs-coverage`) of what a machine's agent reported of itself, for that machine only. Nothing issues, imports, revokes, grants or trusts.
var pluginTools = []Tool{
	{Name: "gossip_status", Group: "gossip", Shape: OptMachine, Plugin: "gossip"},
	{Name: "gossip_branches", Group: "gossip", Shape: OptMachine, Plugin: "gossip"},
	{Name: "gossip_log", Group: "gossip", Shape: Machine, Plugin: "gossip"},
	{Name: "gossip_diff", Group: "gossip", Shape: Machine, Plugin: "gossip"},
	{Name: "gossip_sync", Group: "gossip-sync", Acting: true, Shape: None, Plugin: "gossip"},
	{Name: "job_acquire", Group: "jobs", Acting: true, Shape: None, Plugin: "jobs"},
	{Name: "job_release", Group: "jobs", Acting: true, Shape: None, Plugin: "jobs"},
	{Name: "job_status", Group: "jobs-view", Shape: None, Plugin: "jobs"},
	{Name: "certs_status", Group: "certs", Shape: OptMachine, Plugin: "certs"},
	{Name: "certs_list", Group: "certs", Shape: OptMachine, Plugin: "certs"},
	{Name: "certs_trust_coverage", Group: "certs-coverage", Shape: OptMachine, Plugin: "certs"},
}

// Groups returns the groups in the order they are documented.
func Groups() []Group { return slices.Clone(groups) }

// Tools returns every grantable tool of the host's MCP server.
func Tools() []Tool { return slices.Clone(tools) }

// PluginTools returns every grantable tool of the plugins.
func PluginTools() []Tool { return slices.Clone(pluginTools) }

// LookupTool finds a grantable tool, the host's or a plugin's.
func LookupTool(name string) (Tool, bool) {
	for _, t := range tools {
		if t.Name == name {
			return t, true
		}
	}
	return LookupPluginTool(name)
}

// LookupPluginTool finds a grantable tool of a plugin.
func LookupPluginTool(name string) (Tool, bool) {
	for _, t := range pluginTools {
		if t.Name == name {
			return t, true
		}
	}
	return Tool{}, false
}

// LookupGroup finds a group.
func LookupGroup(name string) (Group, bool) {
	for _, g := range groups {
		if g.Name == name {
			return g, true
		}
	}
	return Group{}, false
}

// GroupTools lists the tools of a group.
func GroupTools(name string) []Tool {
	var out []Tool
	for _, t := range tools {
		if t.Group == name {
			out = append(out, t)
		}
	}
	for _, t := range pluginTools {
		if t.Group == name {
			out = append(out, t)
		}
	}
	return out
}

// Expand returns the tools that a name stands for: a tool, or a group's tools. Nothing for an unknown name.
func Expand(name string) []Tool {
	if t, ok := LookupTool(name); ok {
		return []Tool{t}
	}
	return GroupTools(name)
}

// MaxScope is the widest scope a tool or a group may be granted at.
func MaxScope(name string) (Scope, bool) {
	if g, ok := LookupGroup(name); ok {
		return g.MaxScope, true
	}
	if t, ok := LookupTool(name); ok {
		g, _ := LookupGroup(t.Group)
		return g.MaxScope, true
	}
	return "", false
}

// Never says why a tool can never be granted, when its name says it is one that no machine may ever have. A name that is neither
// grantable nor here is refused as unknown (the table is the allow list; this one gives the reason for names that are
// likely to be asked for).
func Never(name string) (reason string, never bool) {
	n := strings.ToLower(name)
	for _, r := range neverRules {
		if r.exact && n == r.match || !r.exact && strings.HasPrefix(n, r.match) {
			return r.reason, true
		}
	}
	return "", false
}

// NeverRule is one line of the list of what is never grantable.
type NeverRule struct {
	// Match is a tool name, or the start of names when Prefix is true.
	Match  string
	Prefix bool
	Reason string
}

type neverRule struct {
	match  string
	exact  bool
	reason string
}

var neverRules = []neverRule{
	{"token", false, "it manages MCP tokens"},
	{"mcp_token", false, "it manages MCP tokens"},
	{"egress", false, "it decides what a machine may reach on the network; only a person decides that"},
	{"ssh_agent", false, "it decides what a machine may sign with a person's key; only a person decides that"},
	{"sshagent", false, "it decides what a machine may sign with a person's key; only a person decides that"},
	{"introspect", false, "it changes what machines may do through this endpoint; only a person does that"},
	{"policy", false, "it changes a policy"},
	{"settings", false, "it changes settings"},
	{"config", false, "it changes settings"},
	{"daemon", false, "it reaches the daemon itself"},
	{"machine_", false, "it creates, changes or destroys machines (the only machine tool that can be granted is machines_list)"},
	{"environment", false, "it creates, changes or destroys environments"},
	{"snapshot", false, "it takes, restores or deletes snapshots"},
	{"box", false, "it manages boxes"},
	{"destroy", false, "it destroys machines"},
	{"delete", false, "it deletes things"},
	{"host_", false, "it reaches the host"},
	{"exec", false, "it runs commands outside the machine"},
	{"file_", false, "it reaches files on the host"},
	{"upload", false, "it reaches files on the host"},
	{"usb", false, "it attaches the host's USB devices to machines; only a person does that"},
	{"plugin_", false, "it manages plugins"},
	{"gossip_push", false, "it pushes outside the host; only a person does that"},
	{"gossip_upstream", false, "it chooses where changes are pushed; only a person does that"},
	{"gossip_remote", false, "it chooses where Gossip fetches from and pushes to; only a person does that"},
	{"gossip_fetch", false, "it reaches the network through a remote; only a person starts that"},
	{"gossip_credential", false, "it handles a remote's credential; only a person does that"},
	{"gossip_approve", false, "it answers a card that asks a person whether a push may go; only a person answers"},
	{"gossip_decline", false, "it answers a card that asks a person whether a push may go; only a person answers"},
	{"gossip_decide", false, "it answers a card that asks a person whether a push may go; only a person answers"},
	{"gossip_sign", false, "it signs with a person's key; only a person's own agent does that"},
	{"certs_issue", false, "it makes a certificate for a machine; only a person does that (a machine asks for its own with wei-agent cert get)"},
	{"certs_import", false, "it handles a client certificate and its private key; only a person does that"},
	{"certs_client", false, "it handles a client certificate and its private key; only a person does that"},
	{"certs_key", false, "it handles a private key; no AI agent does that"},
	{"certs_revoke", false, "it revokes a certificate; only a person does that"},
	{"certs_grant", false, "it decides which names a machine may hold certificates for; only a person does that"},
	{"certs_adopt", false, "it answers a Vagrantfile's request for names; only a person answers"},
	{"certs_decline", false, "it answers a Vagrantfile's request for names; only a person answers"},
	{"certs_decide", false, "it answers a question that asks a person; only a person answers"},
	{"certs_policy", false, "it changes how long certificates last; only a person does that"},
	{"certs_rotate", false, "it replaces the environment's root; only a person does that"},
	{"certs_outage", false, "it decides what inspected connections do while the certificate manager is down; only a person does that"},
	{"certs_trust_add", false, "it widens what HTTPS inspection accepts from servers; only a person does that"},
	{"certs_trust_rm", false, "it narrows or widens what HTTPS inspection accepts from servers; only a person does that"},
	{"certs_trust_remove", false, "it narrows or widens what HTTPS inspection accepts from servers; only a person does that"},
	{"certs_trust_pin", false, "it widens what HTTPS inspection accepts from servers; only a person does that"},
	{"certs_trust_anchor", false, "it widens what HTTPS inspection accepts from servers; only a person does that"},
	{"certs_trust_decide", false, "it answers a question that asks a person whether to trust a server's authority; only a person answers"},
	{"certs_sign", false, "it signs with an authority's key; no AI agent does that"},
}

// NeverList is the list, for the people and the API that show it.
func NeverList() []NeverRule {
	out := make([]NeverRule, len(neverRules))
	for i, r := range neverRules {
		out[i] = NeverRule{Match: r.match, Prefix: !r.exact, Reason: r.reason}
	}
	return out
}

// CheckName says whether name can be granted: a tool or a group of the table. The error says why not, naming it.
func CheckName(name string) error {
	if _, ok := LookupTool(name); ok {
		return nil
	}
	if _, ok := LookupGroup(name); ok {
		return nil
	}
	if why, never := Never(name); never {
		return fmt.Errorf("%q can never be granted: %s", name, why)
	}
	return fmt.Errorf("%q is not a tool or a group that can be granted (groups: %s; tools: %s)", name, strings.Join(groupNames(), ", "), strings.Join(toolNames(), ", "))
}

func groupNames() []string {
	var n []string
	for _, g := range groups {
		n = append(n, g.Name)
	}
	return n
}

func toolNames() []string {
	var n []string
	for _, t := range tools {
		n = append(n, t.Name)
	}
	for _, t := range pluginTools {
		n = append(n, t.Name)
	}
	sort.Strings(n)
	return n
}

// CheckGrant checks one grant as a person or a Vagrantfile writes it: the name, the scope the name allows, and the machines. The
// error names what is wrong in words that can be shown as they are.
func CheckGrant(name string, scope Scope, machines []string) error {
	if err := CheckName(name); err != nil {
		return err
	}
	if !scope.Valid() {
		return fmt.Errorf("scope %q is not one of self, environment, machines", string(scope))
	}
	max, _ := MaxScope(name)
	if scope.Rank() > max.Rank() {
		if max == Self {
			acting := false
			if g, ok := LookupGroup(name); ok {
				acting = g.Acting
			} else if t, ok := LookupTool(name); ok {
				acting = t.Acting
			}
			if !acting {
				return fmt.Errorf("%q can be granted for the machine itself only (scope self): what it reads is that machine's own account of itself, and it can't be pointed at another machine", name)
			}
			return fmt.Errorf("%q acts in a machine, so it can be granted for the machine itself only (scope self): it can't be pointed at another machine", name)
		}
		return fmt.Errorf("%q can be granted at scope %s at most", name, max)
	}
	switch scope {
	case Machines:
		if len(machines) == 0 {
			return fmt.Errorf("scope machines needs the names of the machines")
		}
		if len(machines) > 32 {
			return fmt.Errorf("at most 32 machines can be named")
		}
	default:
		if len(machines) > 0 {
			return fmt.Errorf("scope %s names no machines (only scope machines does)", scope)
		}
	}
	return nil
}
