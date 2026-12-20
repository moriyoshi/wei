// Package manifest is a plugin's manifest as data, and what reads and checks it: the validator, the permission list and its words, the
// third-party table and names (thirdparty.go), and the package file's pack and inspect (pack.go). It is a leaf: it imports neither the
// engine nor Incus, so the CLI can read a package with it (cmd/wei/deps_test.go). The service that runs plugins is internal/plugin, which
// has these names too (manifest_alias.go).
//
// The manifest is what a plugin says it is and what it may do. A first-party plugin's is a Go value compiled into the daemon, checked by
// one validator when the daemon starts, and pinned into the instance by its hash, so that an update is a visible change.
package manifest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/plugin/imagecheck"
)

// The callers an endpoint may list.
var knownCallers = []string{api.PluginCallerMachine, api.PluginCallerPerson, api.PluginCallerDaemon, api.PluginCallerMCP}

// KnownCallbacks are the calls a plugin may ask of the daemon. Only these are built: a manifest that lists another is refused.
var KnownCallbacks = []string{CallbackMachinesList, CallbackCertsIssueService, CallbackGossipMachineConfig, CallbackSignSSHSIG, CallbackEgressTrustCoverage}

// KnownNeeds are the features that may call a plugin.
var KnownNeeds = []string{"egress-inspection"}

// CallbackMachinesList is the callback that lists the machines of the plugin's environment and their states.
const CallbackMachinesList = "machines.list"

// CallbackCertsIssueService is the callback by which a plugin gets a certificate for its own name in the environment's zone (`<plugin>.<zone>`): the
// plugin makes its key and a certificate request, the daemon forwards the request to the environment's `certs` plugin, which signs it for that one
// name (the daemon says which plugin asked; the request can't change it). The key never leaves the plugin.
const CallbackCertsIssueService = "certs.issue-service"

// CallbackGossipMachineConfig is the callback by which the Gossip plugin asks what a machine's spec says of gathering (its trees, its notes sources, when it
// gathers) and which folders it shares with the host: the plugin gives it to the machine's agent, which can't have it from anyone else. Only the plugin
// `gossip` of the daemon is answered, and only about machines of its own environment.
const CallbackGossipMachineConfig = "gossip.machine-config"

// CallbackSignSSHSIG is the callback by which the Gossip plugin has a commit signed (.agents/docs/design/gossip.md, "G5"): the plugin sends the commit's text, the
// daemon checks that a push that a person or a rule let go is under way and that the text is one of its commits, signs it in the SSH signature format with a
// key of its own agent, in the namespace `git` and no other, and returns the signature. The plugin never holds a private key and can't have any other thing signed.
// Only the plugin `gossip` of the daemon is answered.
const CallbackSignSSHSIG = "sign.sshsig"

// CallbackEgressTrustCoverage is the callback by which the `certs` plugin asks what the machines of its own environment's agents reported of which
// programs trust the environment's root (the trust coverage, .agents/docs/design/cert-manager-plugin.md, "As built: phase 6"): the plugin answers an AI
// agent's `certs_trust_coverage` with it. The report is the agents' own account of their machines, which the daemon has already cut and made plain text;
// it is read-only and about the plugin's own environment. Only the plugin `certs` of the daemon is answered.
const CallbackEgressTrustCoverage = "egress.trust-coverage"

// Limits of a manifest.
const (
	MaxEndpoints = 32
	MaxVolumes   = 4
	// DefaultMaxRequest and the others are what an endpoint that says nothing gets.
	DefaultMaxRequest  = 1 << 20
	MaxMaxRequest      = 64 << 20
	DefaultMaxResponse = 4 << 20
	MaxMaxResponse     = 256 << 20
	DefaultRate        = 600
	MaxRate            = 100000
	DefaultConcurrent  = 8
	MaxConcurrent      = 64
	DefaultIdleSeconds = 300
	MaxIdleSeconds     = 3600
	DefaultMemoryMiB   = 128
	MaxMemoryMiB       = 4096
	MaxCPUs            = 8
	// MaxProcesses is the most processes and threads a third-party plugin may ask for.
	MaxProcesses = 512
	// MaxPathLen bounds an endpoint's path.
	MaxPathLen = 256
)

// Listener kinds: how a machine reaches an endpoint.
const (
	ListenSocket   = "socket"
	ListenLoopback = "loopback"
)

// Listener is where in the machine an endpoint is reached: a Unix socket of the machine's user (made by the agent as a relay), or a port of
// the machine's loopback (any user of the machine can connect to it).
type Listener struct {
	Kind string `json:"kind"`
	// Port is the loopback port in the machine (1024 to 65535); 0 for a socket.
	Port int `json:"port,omitempty"`
}

// String is how the API says it: "socket" or "loopback:PORT".
func (l Listener) String() string {
	if l.Kind == ListenLoopback {
		return fmt.Sprintf("%s:%d", ListenLoopback, l.Port)
	}
	return l.Kind
}

// Endpoint is one thing a plugin lets callers do.
type Endpoint struct {
	Name string `json:"name"`
	// Kind is api.PluginEndpointHTTP (the daemon reads the request, and checks method and path) or api.PluginEndpointStream (it carries bytes,
	// after one first line that says who calls).
	Kind    string   `json:"kind"`
	Callers []string `json:"callers"`
	// Methods and Path are an http endpoint's: Path is exact, or a prefix when it ends in "/".
	Methods []string `json:"methods,omitempty"`
	Path    string   `json:"path,omitempty"`
	// Listener is how a machine reaches it.
	Listener Listener `json:"listener"`
	// PluginPort is, for a stream, the port the plugin listens on for it in its container (an http endpoint is served on Manifest.Port).
	PluginPort int `json:"plugin_port,omitempty"`
	// Limits: zero is the default.
	MaxRequest  int64 `json:"max_request,omitempty"`
	MaxResponse int64 `json:"max_response,omitempty"`
	Rate        int   `json:"rate,omitempty"`
	Concurrent  int   `json:"concurrent,omitempty"`
	// IdleSeconds ends a stream that carries nothing for that long.
	IdleSeconds int `json:"idle_seconds,omitempty"`
	// ZoneName says that a machine reaches the endpoint by the name `<plugin>.<zone>`, which the guest agent maps to the machine's loopback (a marked
	// block of /etc/hosts that goes with the relay). Only a loopback endpoint can have one.
	ZoneName bool `json:"zone_name,omitempty"`
	// PortSetting names the plugin's setting (one of Settings) with which a person changes the loopback port of the endpoint in the machines; the
	// listener's port is the default.
	PortSetting string `json:"port_setting,omitempty"`
	// MCP, when set, makes the endpoint a tool of the machines' MCP endpoint too (mcp.go). Callers must list mcp.
	MCP *MCPTool `json:"mcp,omitempty"`
}

// Image is where a plugin's container comes from (.agents/docs/design/gossip.md, "The image"). The zero value is the embedded image: made in memory
// from the one program the daemon carries, which is the container's init and the plugin (what `certs` has). A box image is a box of the built-in
// catalogue (an entry with `plugin_image`) that the daemon builds on this host; the program is not in it, the daemon pushes it at every start.
type Image struct {
	// Kind is "" or api.PluginImageEmbedded, or api.PluginImageBox.
	Kind string `json:"kind,omitempty"`
	// Entry is the catalogue entry of a box image (its key, "gossip-image": the box is wei/gossip-image).
	Entry string `json:"entry,omitempty"`
	// NeedsPrograms are the programs the box must contain, as `git>=2.39`: the program checks them at the first start (--selftest).
	NeedsPrograms []string `json:"needs_programs,omitempty"`
}

// IsBox says whether the image is a box of the catalogue.
func (i Image) IsBox() bool { return i.Kind == api.PluginImageBox }

// Needs parses NeedsPrograms (Validate has checked them).
func (i Image) Needs() []imagecheck.Need {
	var out []imagecheck.Need
	for _, s := range i.NeedsPrograms {
		if n, err := imagecheck.ParseNeed(s); err == nil {
			out = append(out, n)
		}
	}
	return out
}

// MaxNeedsPrograms bounds a box image's needs.
const MaxNeedsPrograms = 8

// Volume is a volume of the environment that the plugin keeps data in.
type Volume struct {
	// Name is the plugin's own name ("data").
	Name string `json:"name"`
	// Path is where the container has it.
	Path       string `json:"path"`
	QuotaBytes int64  `json:"quota_bytes"`
}

// The selectors of a volume template: which machines of the environment the daemon gives the template's volume to.
const (
	// SelectMountTransport picks the machines whose spec asks for the plugin's shared mount (`gossip.transport: mount`) and can have it.
	SelectMountTransport = "mount-transport"
)

// KnownSelectors are the selectors a template may name.
var KnownSelectors = []string{SelectMountTransport}

// VolumeTemplate is a volume of the environment that the daemon makes for the plugin and gives members by a rule, so that the plugin never decides
// who has it (.agents/docs/design/gossip.md, "A shared mount"). With Per "environment" there is one volume that every selected machine is a member of;
// with Per "machine" one volume for each selected machine, named `wei-plugin-<plugin>-<template>-<machine>`, that only that machine is a member of.
// The plugin's container has the volume too, with PluginAccess, at PluginPath (Per "machine": at PluginPath/<machine>); the machines have it at
// MachinePath with MachineAccess. A person accepts it as the permission `volume:<name>`.
type VolumeTemplate struct {
	Name          string `json:"name"`
	Per           string `json:"per"`
	Select        string `json:"select"`
	PluginPath    string `json:"plugin_path"`
	PluginAccess  string `json:"plugin_access"`
	MachinePath   string `json:"machine_path"`
	MachineAccess string `json:"machine_access"`
	QuotaBytes    int64  `json:"quota_bytes"`
	// Mode is the octal mode of the volume's root folder when Incus makes it ("" is Incus's own, 0711 for root alone): a folder that a machine's
	// users write in and the plugin reads is "1777".
	Mode string `json:"mode,omitempty"`
}

// VolumeFor is the name of the volume of an environment that holds the template's volume for a machine (machine is "" for Per "environment").
func (m Manifest) VolumeFor(t VolumeTemplate, machine string) string {
	if t.Per == api.PluginTemplateMachine {
		return VolumeObject(m.Name, t.Name) + "-" + machine
	}
	return VolumeObject(m.Name, t.Name)
}

// minTemplateMachineName is how long a machine's name a per-machine template must leave room for in the volume's name; a machine with a longer name than the
// room is not given the volume (the service says so on its link).
const minTemplateMachineName = 20

// MaxVolumeTemplates bounds a manifest's templates.
const MaxVolumeTemplates = 4

// Manifest is what a plugin is. Every field is checked by Validate.
type Manifest struct {
	// Name is the plugin's name: lower case, a relay name (api.CheckRelayName), and neither "mcp" nor "callback".
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	// Command is the plugin's process in its container (argv, the first absolute); the agent there runs it as a job.
	Command []string `json:"command"`
	// Image says where the container comes from; the zero value is the embedded image.
	Image Image `json:"image,omitzero"`
	// Port is where the plugin's http API listens on its container's loopback; the daemon dials it with the agent's tcp/1.
	Port    int      `json:"port,omitempty"`
	Volumes []Volume `json:"volumes"`
	// VolumeTemplates are the volumes the daemon makes and gives members by a rule (VolumeTemplate).
	VolumeTemplates []VolumeTemplate `json:"volume_templates,omitempty"`
	Endpoints       []Endpoint       `json:"endpoints"`
	// Callbacks are what the plugin may ask of the daemon (KnownCallbacks).
	Callbacks []string `json:"callbacks,omitempty"`
	// Egress is where the plugin asks to reach on the network, as `host:port` (a name, `*.name` or `**.name`, and a port), and `daemon` (the daemon may
	// make rules for the plugin's features: a Gossip remote). Empty: the plugin has no way out at all. It never has a network card: its container's agent
	// listens on its loopback and the daemon judges every connection (.agents/docs/design/plugin-egress.md). Only a plugin of the daemon's own may list any.
	Egress []string `json:"egress,omitempty"`
	// Needs are the features that call the plugin (KnownNeeds).
	Needs     []string `json:"needs,omitempty"`
	MemoryMiB int      `json:"memory_mib,omitempty"`
	CPUs      int      `json:"cpus,omitempty"`
	// MemorySetting names an int setting (of SettingDefs) whose value, in MiB, is the container's memory instead of MemoryMiB, which is its default: a
	// person raises the memory of a busy environment's plugin. First-party only (a package's manifest has no such field). MemoryFor says the figure.
	MemorySetting string `json:"memory_setting,omitempty"`
	// Processes bounds the processes and threads of a third-party plugin (0 for a first-party one, which has no such limit; thirdparty.go).
	Processes int `json:"processes,omitempty"`
	// Permissions is the list of what the plugin requires, which a person reads and accepts when turning it on (permission.go). The manifest
	// writes it out itself, and Validate checks that it is exactly what the rest of the manifest uses (no more, no less), so that a plugin
	// can't use a thing it did not list. The hash covers it.
	Permissions []string `json:"permissions"`
	// Health is the name of the http endpoint that answers the plugin's health: a GET, for the daemon, that says at most api.MaxHealthBodyBytes
	// (health.go). Every plugin has one.
	Health string `json:"health"`
	// Settings are the names of the config keys the plugin has; a person's config with another key is refused.
	Settings []string `json:"settings,omitempty"`
	// SettingDefs are the typed settings of a third-party plugin (settings.go): their names are Settings.
	SettingDefs []api.PluginSetting `json:"setting_defs,omitempty"`
	// OTLPSink makes the plugin a sink for the machines' OpenTelemetry (sink.go): which endpoints take which signal. A plugin with it serves machines (the
	// person says which), though no machine calls it.
	OTLPSink *OTLPSink `json:"otlp_sink,omitempty"`
	// OTLPQuery makes the plugin a log store that answers the daemon's reads (query.go); first-party only. ReadsWhileStopped lets a person's read start a
	// stopped store and keeps it up for the minutes after the last read (only with OTLPQuery).
	OTLPQuery         *OTLPQuery `json:"otlp_query,omitempty"`
	ReadsWhileStopped bool       `json:"reads_while_stopped,omitempty"`
	// Skills are the instructions the plugin gives the machines' coding agents (skills.go). The text is not here: each file is named with its size and its
	// SHA-256, so the hash covers it, and the daemon holds the text (the package's, or the daemon's own).
	Skills []Skill `json:"skills,omitempty"`
}

// Normalize returns a copy with every default applied.
func (m Manifest) Normalize() Manifest {
	n := m
	n.Command = slices.Clone(m.Command)
	n.Volumes = slices.Clone(m.Volumes)
	n.VolumeTemplates = slices.Clone(m.VolumeTemplates)
	n.Callbacks = slices.Clone(m.Callbacks)
	n.Egress = slices.Clone(m.Egress)
	n.Needs = slices.Clone(m.Needs)
	n.Settings = slices.Clone(m.Settings)
	n.SettingDefs = slices.Clone(m.SettingDefs)
	n.Image.NeedsPrograms = slices.Clone(m.Image.NeedsPrograms)
	n.Permissions = slices.Clone(m.Permissions)
	n.OTLPSink = cloneSink(m.OTLPSink)
	n.OTLPQuery = cloneQuery(m.OTLPQuery)
	n.Skills = cloneSkills(m.Skills)
	slices.Sort(n.Permissions)
	n.Endpoints = make([]Endpoint, len(m.Endpoints))
	for i, e := range m.Endpoints {
		e.Callers = slices.Clone(e.Callers)
		e.Methods = slices.Clone(e.Methods)
		if e.MaxRequest == 0 {
			e.MaxRequest = DefaultMaxRequest
		}
		if e.MaxResponse == 0 {
			e.MaxResponse = DefaultMaxResponse
		}
		if e.Rate == 0 {
			e.Rate = DefaultRate
		}
		if e.Concurrent == 0 {
			e.Concurrent = DefaultConcurrent
		}
		if e.Kind == api.PluginEndpointStream && e.IdleSeconds == 0 {
			e.IdleSeconds = DefaultIdleSeconds
		}
		n.Endpoints[i] = e
	}
	if n.MemoryMiB == 0 {
		n.MemoryMiB = DefaultMemoryMiB
	}
	if n.CPUs == 0 {
		n.CPUs = 1
	}
	return n
}

// Validate says what is wrong with a manifest, naming the field. The daemon validates every manifest it ships when it starts, and a plugin
// whose manifest is refused is not offered.
func (m Manifest) Validate() error {
	if err := agentapi.CheckRelayName(m.Name); err != nil {
		return fmt.Errorf("name: %w", err)
	}
	if m.Name == agentapi.MCPRelay || m.Name == CallbackRelay {
		return fmt.Errorf("name: %q is the name of a relay of the daemon's own", m.Name)
	}
	if !api.ValidName(api.PluginVolumeName(m.Name)) {
		return fmt.Errorf("name: %q does not make a volume name", m.Name)
	}
	if m.Title == "" || len(m.Title) > 80 || strings.ContainsAny(m.Title, "\r\n\x00") {
		return fmt.Errorf("title: is not 1 to 80 characters on one line")
	}
	if m.Description == "" || len(m.Description) > 1000 || strings.ContainsRune(m.Description, 0) {
		return fmt.Errorf("description: is not 1 to 1000 characters")
	}
	if len(m.Command) == 0 || !strings.HasPrefix(m.Command[0], "/") {
		return fmt.Errorf("command: the first word is not an absolute path")
	}
	for i, a := range m.Command {
		if len(a) > 256 || strings.ContainsRune(a, 0) {
			return fmt.Errorf("command/%d: is not a short word", i)
		}
	}
	if err := m.checkImage(); err != nil {
		return err
	}
	if len(m.Volumes) > MaxVolumes {
		return fmt.Errorf("volumes: more than %d", MaxVolumes)
	}
	names, paths := map[string]bool{}, map[string]bool{}
	for i, v := range m.Volumes {
		if err := checkLabel(v.Name); err != nil {
			return fmt.Errorf("volumes/%d/name: %w", i, err)
		}
		if names[v.Name] {
			return fmt.Errorf("volumes/%d/name: %q is used twice", i, v.Name)
		}
		names[v.Name] = true
		if !api.ValidName(VolumeObject(m.Name, v.Name)) {
			return fmt.Errorf("volumes/%d/name: %q does not make a volume name", i, v.Name)
		}
		if !strings.HasPrefix(v.Path, "/") || path.Clean(v.Path) != v.Path || v.Path == "/" || len(v.Path) > 128 {
			return fmt.Errorf("volumes/%d/path: %q is not a clean absolute path below /", i, v.Path)
		}
		for _, sys := range []string{"/proc", "/sys", "/dev", "/run", "/etc", "/bin", "/sbin", "/usr", "/lib", "/boot"} {
			if v.Path == sys || strings.HasPrefix(v.Path, sys+"/") {
				return fmt.Errorf("volumes/%d/path: %q is under %s, which belongs to the container's system", i, v.Path, sys)
			}
		}
		if paths[v.Path] {
			return fmt.Errorf("volumes/%d/path: %q is used twice", i, v.Path)
		}
		paths[v.Path] = true
		if v.QuotaBytes < api.MinVolumeSize || v.QuotaBytes > api.MaxVolumeSize {
			return fmt.Errorf("volumes/%d/quota_bytes: %d is not between %d and %d", i, v.QuotaBytes, api.MinVolumeSize, api.MaxVolumeSize)
		}
	}
	if err := m.checkTemplates(names, paths); err != nil {
		return err
	}
	if err := m.checkSkills(); err != nil {
		return err
	}
	if len(m.Endpoints) > MaxEndpoints {
		return fmt.Errorf("endpoints: more than %d", MaxEndpoints)
	}
	ports := map[int]string{}
	enames := map[string]bool{}
	hasHTTP := false
	tools := map[string]string{}
	for i, e := range m.Normalize().Endpoints {
		at := fmt.Sprintf("endpoints/%d", i)
		if err := checkLabel(e.Name); err != nil {
			return fmt.Errorf("%s/name: %w", at, err)
		}
		if enames[e.Name] {
			return fmt.Errorf("%s/name: %q is used twice", at, e.Name)
		}
		enames[e.Name] = true
		if len(e.Callers) == 0 {
			return fmt.Errorf("%s/callers: says no caller; an endpoint nobody may call is not one", at)
		}
		seen := map[string]bool{}
		for _, c := range e.Callers {
			if !slices.Contains(knownCallers, c) {
				return fmt.Errorf("%s/callers: %q is not machine, person, daemon or mcp", at, c)
			}
			if seen[c] {
				return fmt.Errorf("%s/callers: %q is listed twice", at, c)
			}
			seen[c] = true
		}
		switch e.Kind {
		case api.PluginEndpointHTTP:
			hasHTTP = true
			if len(e.Methods) == 0 {
				return fmt.Errorf("%s/methods: an http endpoint lists its methods", at)
			}
			for _, me := range e.Methods {
				if !slices.Contains([]string{"GET", "POST", "PUT", "DELETE", "PATCH", "HEAD"}, me) {
					return fmt.Errorf("%s/methods: %q is not GET, POST, PUT, DELETE, PATCH or HEAD", at, me)
				}
			}
			if err := checkPath(e.Path); err != nil {
				return fmt.Errorf("%s/path: %w", at, err)
			}
			if e.PluginPort != 0 {
				return fmt.Errorf("%s/plugin_port: only a stream has one (an http endpoint is served on the manifest's port)", at)
			}
		case api.PluginEndpointStream:
			if len(e.Methods) != 0 || e.Path != "" {
				return fmt.Errorf("%s: a stream has no methods and no path: the daemon does not read it", at)
			}
			if e.PluginPort < 1024 || e.PluginPort > 65535 {
				return fmt.Errorf("%s/plugin_port: %d is not a port from 1024", at, e.PluginPort)
			}
			if o, dup := ports[e.PluginPort]; dup {
				return fmt.Errorf("%s/plugin_port: %d is the port of %s", at, e.PluginPort, o)
			}
			ports[e.PluginPort] = e.Name
			if e.IdleSeconds < 1 || e.IdleSeconds > MaxIdleSeconds {
				return fmt.Errorf("%s/idle_seconds: %d is not between 1 and %d", at, e.IdleSeconds, MaxIdleSeconds)
			}
		default:
			return fmt.Errorf("%s/kind: %q is not http or stream", at, e.Kind)
		}
		switch e.Listener.Kind {
		case ListenSocket:
			if e.Listener.Port != 0 {
				return fmt.Errorf("%s/listener/port: a socket has no port", at)
			}
			if e.Kind == api.PluginEndpointStream {
				// Each stream has a relay of its own, named from the endpoint: its name must be one.
				if err := agentapi.CheckRelayName(m.Name + "-" + e.Name); err != nil {
					return fmt.Errorf("%s/name: the relay %q: %w", at, m.Name+"-"+e.Name, err)
				}
			}
		case ListenLoopback:
			if e.Listener.Port < 1024 || e.Listener.Port > 65535 {
				return fmt.Errorf("%s/listener/port: %d is not a port from 1024", at, e.Listener.Port)
			}
			if o, dup := ports[-e.Listener.Port]; dup {
				return fmt.Errorf("%s/listener/port: %d is the machine port of %s", at, e.Listener.Port, o)
			}
			ports[-e.Listener.Port] = e.Name
			if err := agentapi.CheckRelayName(m.Name + "-" + e.Name); err != nil {
				return fmt.Errorf("%s/name: the relay %q: %w", at, m.Name+"-"+e.Name, err)
			}
		default:
			return fmt.Errorf("%s/listener/kind: %q is not socket or loopback", at, e.Listener.Kind)
		}
		if e.ZoneName && e.Listener.Kind != ListenLoopback {
			return fmt.Errorf("%s/zone_name: only an endpoint on a loopback port has a name in the zone", at)
		}
		if e.PortSetting != "" {
			if e.Listener.Kind != ListenLoopback {
				return fmt.Errorf("%s/port_setting: only an endpoint on a loopback port has a port to set", at)
			}
			if !slices.Contains(m.Settings, e.PortSetting) {
				return fmt.Errorf("%s/port_setting: %q is not one of the plugin's settings", at, e.PortSetting)
			}
		}
		if err := e.checkMCP(at, tools); err != nil {
			return err
		}
		if e.MaxRequest < 0 || e.MaxRequest > MaxMaxRequest {
			return fmt.Errorf("%s/max_request: %d is not between 1 and %d", at, e.MaxRequest, int64(MaxMaxRequest))
		}
		if e.MaxResponse < 0 || e.MaxResponse > MaxMaxResponse {
			return fmt.Errorf("%s/max_response: %d is not between 1 and %d", at, e.MaxResponse, int64(MaxMaxResponse))
		}
		if e.Rate < 0 || e.Rate > MaxRate {
			return fmt.Errorf("%s/rate: %d is not between 1 and %d a minute", at, e.Rate, MaxRate)
		}
		if e.Concurrent < 0 || e.Concurrent > MaxConcurrent {
			return fmt.Errorf("%s/concurrent: %d is not between 1 and %d", at, e.Concurrent, MaxConcurrent)
		}
	}
	if hasHTTP && (m.Port < 1024 || m.Port > 65535) {
		return fmt.Errorf("port: %d is not a port from 1024, and the plugin has http endpoints", m.Port)
	}
	if !hasHTTP && m.Port != 0 {
		return fmt.Errorf("port: the plugin has no http endpoint to serve on it")
	}
	if _, dup := ports[m.Port]; dup && hasHTTP {
		return fmt.Errorf("port: %d is also the port of the stream %s", m.Port, ports[m.Port])
	}
	for _, c := range m.Callbacks {
		if !slices.Contains(KnownCallbacks, c) {
			return fmt.Errorf("callbacks: %q is not a call the daemon answers (%s)", c, strings.Join(KnownCallbacks, ", "))
		}
	}
	if len(m.Egress) > api.MaxPluginEgressFirstParty {
		return fmt.Errorf("egress: more than %d entries", api.MaxPluginEgressFirstParty)
	}
	seenEgress := map[string]bool{}
	for i, e := range m.Egress {
		// A plugin of the daemon's own (a third party's package may not list any: thirdparty.go) names where it may reach: host:port, or `daemon`.
		canon, err := api.ParsePluginEgress(e, false)
		if err != nil {
			return fmt.Errorf("egress/%d: %v", i, err)
		}
		if canon != e {
			return fmt.Errorf("egress/%d: %q is written %q", i, e, canon)
		}
		if seenEgress[e] {
			return fmt.Errorf("egress/%d: %q is listed twice", i, e)
		}
		seenEgress[e] = true
	}
	for _, n := range m.Needs {
		if !slices.Contains(KnownNeeds, n) {
			return fmt.Errorf("needs: %q is not a feature of the daemon (%s)", n, strings.Join(KnownNeeds, ", "))
		}
	}
	if m.MemoryMiB < 0 || m.MemoryMiB > MaxMemoryMiB {
		return fmt.Errorf("memory_mib: %d is not between 16 and %d", m.MemoryMiB, MaxMemoryMiB)
	}
	if m.MemoryMiB != 0 && m.MemoryMiB < 16 {
		return fmt.Errorf("memory_mib: %d is less than 16", m.MemoryMiB)
	}
	if m.Processes < 0 || m.Processes > MaxProcesses {
		return fmt.Errorf("processes: %d is not between 1 and %d", m.Processes, MaxProcesses)
	}
	if m.CPUs < 0 || m.CPUs > MaxCPUs {
		return fmt.Errorf("cpus: %d is not between 1 and %d", m.CPUs, MaxCPUs)
	}
	if err := m.checkSettingDefs(); err != nil {
		return err
	}
	if err := m.checkMemorySetting(); err != nil {
		return err
	}
	for _, s := range m.Settings {
		if err := checkLabel(s); err != nil {
			return fmt.Errorf("settings: %w", err)
		}
	}
	if err := m.checkHealth(); err != nil {
		return err
	}
	if err := m.checkOTLPSink(); err != nil {
		return err
	}
	if err := m.checkOTLPQuery(); err != nil {
		return err
	}
	return m.checkPermissions()
}

var templateModeRe = regexp.MustCompile(`^[0-7]{3,4}$`)

// checkTemplates checks the volume templates: names that differ from the volumes' (a permission is `volume:<name>`), paths in the container that
// are clean and do not meet one another, the machines' paths the way a volume's member is held to, accesses, quota and mode.
func (m Manifest) checkTemplates(names, paths map[string]bool) error {
	if len(m.VolumeTemplates) > MaxVolumeTemplates {
		return fmt.Errorf("volume_templates: more than %d", MaxVolumeTemplates)
	}
	var plugPaths []string
	for p := range paths {
		plugPaths = append(plugPaths, p)
	}
	for i, t := range m.VolumeTemplates {
		at := fmt.Sprintf("volume_templates/%d", i)
		if err := checkLabel(t.Name); err != nil {
			return fmt.Errorf("%s/name: %w", at, err)
		}
		if names[t.Name] {
			return fmt.Errorf("%s/name: %q is the name of a volume or a template already (a permission is volume:NAME)", at, t.Name)
		}
		names[t.Name] = true
		if !api.ValidName(VolumeObject(m.Name, t.Name)) {
			return fmt.Errorf("%s/name: %q does not make a volume name", at, t.Name)
		}
		if t.Per == api.PluginTemplateMachine && !api.ValidName(VolumeObject(m.Name, t.Name)+"-"+strings.Repeat("m", minTemplateMachineName)) {
			return fmt.Errorf("%s/name: %q is too long for a machine's name of %d characters to be added to it (a volume's name is 63 characters at most)", at, t.Name, minTemplateMachineName)
		}
		switch t.Per {
		case api.PluginTemplateEnvironment, api.PluginTemplateMachine:
		default:
			return fmt.Errorf("%s/per: %q is not environment or machine", at, t.Per)
		}
		if !slices.Contains(KnownSelectors, t.Select) {
			return fmt.Errorf("%s/select: %q is not a selector of the daemon (%s)", at, t.Select, strings.Join(KnownSelectors, ", "))
		}
		if !strings.HasPrefix(t.PluginPath, "/") || path.Clean(t.PluginPath) != t.PluginPath || t.PluginPath == "/" || len(t.PluginPath) > 128 {
			return fmt.Errorf("%s/plugin_path: %q is not a clean absolute path below /", at, t.PluginPath)
		}
		for _, sys := range []string{"/proc", "/sys", "/dev", "/run", "/etc", "/bin", "/sbin", "/usr", "/lib", "/boot"} {
			if t.PluginPath == sys || strings.HasPrefix(t.PluginPath, sys+"/") {
				return fmt.Errorf("%s/plugin_path: %q is under %s, which belongs to the container's system", at, t.PluginPath, sys)
			}
		}
		for _, other := range plugPaths {
			if t.PluginPath == other || strings.HasPrefix(t.PluginPath, other+"/") || strings.HasPrefix(other, t.PluginPath+"/") {
				return fmt.Errorf("%s/plugin_path: %q meets %q: two volumes can't be one inside the other", at, t.PluginPath, other)
			}
		}
		plugPaths = append(plugPaths, t.PluginPath)
		if why := api.CheckVolumePath(t.MachinePath); t.MachinePath == "" || why != "" {
			return fmt.Errorf("%s/machine_path: %q %s", at, t.MachinePath, orStr(why, "is not a path"))
		}
		for field, v := range map[string]string{"plugin_access": t.PluginAccess, "machine_access": t.MachineAccess} {
			if v != string(api.VolumeRO) && v != string(api.VolumeRW) {
				return fmt.Errorf("%s/%s: %q is not ro or rw", at, field, v)
			}
		}
		if t.PluginAccess == string(api.VolumeRO) && t.MachineAccess == string(api.VolumeRO) {
			return fmt.Errorf("%s: nobody can write the volume: plugin_access and machine_access are both ro", at)
		}
		if t.QuotaBytes < api.MinVolumeSize || t.QuotaBytes > api.MaxVolumeSize {
			return fmt.Errorf("%s/quota_bytes: %d is not between %d and %d", at, t.QuotaBytes, api.MinVolumeSize, api.MaxVolumeSize)
		}
		if t.Mode != "" && !templateModeRe.MatchString(t.Mode) {
			return fmt.Errorf("%s/mode: %q is not an octal mode of three or four digits", at, t.Mode)
		}
	}
	return nil
}

func orStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// checkImage is the manifest's check of its image: the kind, and for a box the entry, the programs it needs and the place of the program.
func (m Manifest) checkImage() error {
	switch m.Image.Kind {
	case "", api.PluginImageEmbedded:
		if m.Image.Entry != "" {
			return fmt.Errorf("image/entry: only a box image names a catalogue entry")
		}
		if len(m.Image.NeedsPrograms) > 0 {
			return fmt.Errorf("image/needs_programs: only a box image needs programs (an embedded image has the plugin's program and nothing else)")
		}
	case api.PluginImageBox:
		if !entryNameRe.MatchString(m.Image.Entry) {
			return fmt.Errorf("image/entry: %q is not the name of a catalogue entry", m.Image.Entry)
		}
		if len(m.Image.NeedsPrograms) > MaxNeedsPrograms {
			return fmt.Errorf("image/needs_programs: more than %d", MaxNeedsPrograms)
		}
		seen := map[string]bool{}
		for i, s := range m.Image.NeedsPrograms {
			n, err := imagecheck.ParseNeed(s)
			if err != nil {
				return fmt.Errorf("image/needs_programs/%d: %w", i, err)
			}
			if seen[n.Name] {
				return fmt.Errorf("image/needs_programs/%d: %q is listed twice", i, n.Name)
			}
			seen[n.Name] = true
		}
		// The program is pushed to a place the box has no say in: the daemon starts what it put there, nothing else.
		if len(m.Command) == 0 || m.Command[0] != imagecheck.ProgramPath(m.Name) {
			return fmt.Errorf("command/0: a box image's program is pushed to %s, and the command starts it", imagecheck.ProgramPath(m.Name))
		}
	case api.PluginImagePackage:
		if m.Image.Entry != "" || len(m.Image.NeedsPrograms) > 0 {
			return fmt.Errorf("image: a package's image has no catalogue entry and needs no programs")
		}
	default:
		return fmt.Errorf("image/kind: %q is not embedded, box or package", m.Image.Kind)
	}
	return nil
}

var entryNameRe = regexp.MustCompile(`^[a-z](-?[a-z0-9]){0,30}$`)

func checkLabel(s string) error {
	if s == "" || len(s) > 24 {
		return fmt.Errorf("%q is not 1 to 24 characters", s)
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || (c >= '0' && c <= '9' || c == '-') && i > 0) {
			return fmt.Errorf("%q is not lower-case letters, digits and hyphens, a letter first", s)
		}
	}
	if strings.HasSuffix(s, "-") || strings.Contains(s, "--") {
		return fmt.Errorf("%q has a hyphen at its end or two in a row", s)
	}
	return nil
}

func checkPath(p string) error {
	if p == "" || len(p) > MaxPathLen || !strings.HasPrefix(p, "/") {
		return fmt.Errorf("%q is not a path that begins with / (at most %d characters)", p, MaxPathLen)
	}
	for i := 0; i < len(p); i++ {
		if c := p[i]; c <= ' ' || c == 0x7f || c == '?' || c == '#' || c == '%' || c == '\\' {
			return fmt.Errorf("%q has a character that is not allowed in a path of a manifest", p)
		}
	}
	body := strings.TrimSuffix(p, "/")
	if body == "" {
		return nil // "/" is a prefix of everything
	}
	if path.Clean(body) != body {
		return fmt.Errorf("%q is not a clean path (no //, no . or .. segment)", p)
	}
	return nil
}

// CallbackRelay is the name of the relay in a plugin's container by which the plugin asks the daemon.
const CallbackRelay = "callback"

// VolumeObject is the name of the volume of an environment that holds one of a plugin's volumes: "wei-plugin-certs" for the one called data,
// "wei-plugin-certs-<name>" for another.
func VolumeObject(plugin, vol string) string {
	if vol == "data" {
		return api.PluginVolumeName(plugin)
	}
	return api.PluginVolumeName(plugin) + "-" + vol
}

// LegacyVolumeObject is the name such a volume had before 2026-12-26 (api.PluginLegacyVolumePrefix).
func LegacyVolumeObject(plugin, vol string) string {
	if vol == "data" {
		return api.PluginLegacyVolumeName(plugin)
	}
	return api.PluginLegacyVolumeName(plugin) + "-" + vol
}

// VolumeName is the name of the volume of an environment that holds v.
func (m Manifest) VolumeName(v Volume) string { return VolumeObject(m.Name, v.Name) }

// Relay is one relay that the daemon asks of a machine's agent for a plugin: a socket or a port in the machine, and the endpoints behind it.
type Relay struct {
	// Name is the relay's name in the agent (and in the stream's target).
	Name string
	// Endpoints are the manifest's endpoints behind it (many http endpoints share the plugin's socket).
	Endpoints []Endpoint
	Listener  Listener
	// Stream says that the relay's endpoint is a stream.
	Stream bool
	// ZoneName and PortSetting are the endpoint's (a relay with them has that one endpoint).
	ZoneName    bool
	PortSetting string
}

// RelaysOf lists the relays a machine gets for the plugin: one named after the plugin that holds the http endpoints reached on the socket,
// and one named "<plugin>-<endpoint>" for each stream and each endpoint reached on a loopback port. An endpoint that no machine may call
// gets none: a plugin whose endpoints are for people and the daemon puts nothing in the machines.
func RelaysOf(m Manifest) []Relay {
	var out []Relay
	sock := -1
	for _, e := range m.Normalize().Endpoints {
		if !slices.Contains(e.Callers, api.PluginCallerMachine) {
			continue // nothing in a machine may call it: the machine gets no socket for it
		}
		switch {
		case e.Kind == api.PluginEndpointHTTP && e.Listener.Kind == ListenSocket:
			if sock < 0 {
				out = append(out, Relay{Name: m.Name, Listener: Listener{Kind: ListenSocket}})
				sock = len(out) - 1
			}
			out[sock].Endpoints = append(out[sock].Endpoints, e)
		default:
			out = append(out, Relay{Name: m.Name + "-" + e.Name, Endpoints: []Endpoint{e}, Listener: e.Listener, Stream: e.Kind == api.PluginEndpointStream,
				ZoneName: e.ZoneName, PortSetting: e.PortSetting})
		}
	}
	return out
}

// Hash identifies the manifest together with the image it goes with: a plugin updated in either is another hash, which a person confirms
// again before it runs, and which the instance carries so that an update is a visible change.
func (m Manifest) Hash(imageDigest string) string {
	b, _ := json.Marshal(m.Normalize())
	h := sha256.New()
	h.Write(b)
	h.Write([]byte{0})
	h.Write([]byte(imageDigest))
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// View is what the API says of the manifest. recipe is the recipe hash of a box image's entry on this computer ("" for the others).
func (m Manifest) View(imageDigest, recipe string) api.PluginManifest {
	n := m.Normalize()
	decl := api.PluginImageDecl{Kind: api.PluginImageEmbedded, NeedsPrograms: slices.Clone(n.Image.NeedsPrograms)}
	if n.Image.IsBox() {
		decl.Kind, decl.Entry, decl.RecipeHash = api.PluginImageBox, n.Image.Entry, recipe
	}
	if n.Image.Kind == api.PluginImagePackage {
		decl.Kind = api.PluginImagePackage
	}
	if decl.NeedsPrograms == nil {
		decl.NeedsPrograms = []string{}
	}
	v := api.PluginManifest{Hash: m.Hash(imageDigest), Image: decl, Volumes: []api.PluginVolume{}, Endpoints: []api.PluginEndpoint{}, Callbacks: slices.Clone(n.Callbacks), Egress: slices.Clone(n.Egress),
		Permissions: n.PermissionViews(), HealthEndpoint: n.Health, Needs: slices.Clone(n.Needs), MemoryMiB: n.MemoryMiB, CPUs: n.CPUs}
	for _, vol := range n.Volumes {
		v.Volumes = append(v.Volumes, api.PluginVolume{Name: vol.Name, Volume: n.VolumeName(vol), Path: vol.Path, QuotaBytes: vol.QuotaBytes})
	}
	for _, t := range n.VolumeTemplates {
		v.VolumeTemplates = append(v.VolumeTemplates, api.PluginVolumeTemplate{Name: t.Name, Per: t.Per, Select: t.Select, PluginPath: t.PluginPath, PluginAccess: t.PluginAccess,
			MachinePath: t.MachinePath, MachineAccess: t.MachineAccess, QuotaBytes: t.QuotaBytes})
	}
	for _, e := range n.Endpoints {
		v.Endpoints = append(v.Endpoints, api.PluginEndpoint{Name: e.Name, Kind: e.Kind, Callers: slices.Clone(e.Callers), Methods: slices.Clone(e.Methods), Path: e.Path,
			Listener: e.Listener.String(), MaxRequestBytes: e.MaxRequest, MaxResponseBytes: e.MaxResponse, RatePerMinute: e.Rate, Concurrent: e.Concurrent,
			ZoneName: e.ZoneName, PortSetting: e.PortSetting})
	}
	if n.Image.Kind == api.PluginImagePackage {
		l := n.Limits()
		v.Limits = &l
	}
	v.Settings = slices.Clone(n.SettingDefs)
	v.OTLPSink = n.OTLPSink.View()
	v.OTLPQuery = n.OTLPQuery.View()
	v.ReadsWhileStopped = n.ReadsWhileStopped
	v.Skills = n.SkillViews()
	if v.Callbacks == nil {
		v.Callbacks = []string{}
	}
	if v.Egress == nil {
		v.Egress = []string{}
	}
	if v.Needs == nil {
		v.Needs = []string{}
	}
	return v
}
