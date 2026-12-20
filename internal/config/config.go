// Package config loads the daemon's YAML configuration.
//
// The daemon contains no host-specific code; everything that varies by host
// (the WSL distro, a plain Debian box) is a setting here.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/egress/dest"
	"github.com/moriyoshi/wei/internal/introspect/catalog"
	"github.com/moriyoshi/wei/internal/plugin/urlpattern"
	"github.com/moriyoshi/wei/internal/product"
)

// Config is the content of config.yaml.
type Config struct {
	// IncusOSAPI serves the IncusOS-compatible API. It switches incusd into
	// IncusOS mode, which disables some of its features, so it is off by
	// default.
	IncusOSAPI bool `yaml:"incusos_api"`
	// Bootstrap creates the pool, bridge and default profile on first start.
	// Off by default so an existing Incus setup is never touched.
	Bootstrap bool `yaml:"bootstrap"`
	// Storage selects where instances live.
	Storage Storage `yaml:"storage"`
	// ForwardAddress is where forwarded ports listen unless the spec says
	// otherwise.
	ForwardAddress string `yaml:"forward_address"`
	// UI configures the loopback web UI listener.
	UI UI `yaml:"ui"`
	// Metrics configures the sampler of what machines use.
	Metrics Metrics `yaml:"metrics"`
	// Logs configures where the logs of machines are kept.
	Logs Logs `yaml:"logs"`
	// Changes configures the change log (docs/web-ui.md, Activity).
	Changes Changes `yaml:"changes"`
	// Tailscale lets a person make machines members of a Tailscale network.
	Tailscale Tailscale `yaml:"tailscale"`
	// Agent configures how the guests' agents are kept up to date.
	Agent Agent `yaml:"agent"`
	// Egress holds what the administrator decides about isolated machines (docs/egress.md).
	Egress Egress `yaml:"egress"`
	// SSHAgent configures forwarding of an ssh-agent into machines (docs/ssh-agent.md).
	SSHAgent SSHAgent `yaml:"ssh_agent"`
	// Introspection configures the MCP endpoint that a machine's guest agent can serve to an AI agent in the machine (docs/introspection.md).
	Introspection Introspection `yaml:"introspection"`
	// USB configures attaching the host's USB devices to machines (docs/usb.md).
	USB USB `yaml:"usb"`
	// IncusConfig holds what the administrator adds to the list of Incus options that a Vagrantfile may set on a machine without asking
	// (docs/configuration.md, "Incus options in a Vagrantfile").
	IncusConfig IncusConfig `yaml:"incus_config"`
	// Volumes holds what the administrator decides about volumes (docs/volumes.md).
	Volumes Volumes `yaml:"volumes"`
	// Plugins holds what the administrator decides about the daemon's plugins (docs/plugins.md).
	Plugins Plugins `yaml:"plugins"`
}

// Plugins holds the settings of the plugin facility. They are the daemon's, for every plugin alike: a plugin is first-party and a person
// has no reason to tune one differently from another.
type Plugins struct {
	Restart PluginRestart `yaml:"restart"`
	// ThirdParty is what the administrator decides about plugins that a person installs from a package (docs/plugins.md).
	ThirdParty PluginsThirdParty `yaml:"third_party"`
}

// PluginsThirdParty is the policy for third-party plugins. Every number is a whole number; 0 is the default.
type PluginsThirdParty struct {
	// Mode is "any" (the default: a person's install, with a digest and an acceptance, is the gate), "allowlist" (only a package whose digest `allow`
	// lists, or that a key on the trust list signed, is installed) or "off" (nothing is installed or run; installed packages are listed and can be removed).
	Mode string `yaml:"mode"`
	// Sources are the install routes that work: "file" (an upload by a person) and "url" (the daemon's own fetch, which also needs URLAllow). Empty is
	// both.
	Sources []string `yaml:"sources"`
	// URLAllow lists the addresses the daemon may fetch a package from, as patterns such as https://plugins.example.com/** (internal/plugin/urlpattern).
	// Empty: the daemon fetches nothing. The daemon's fetch never connects to a loopback, private, link-local or its own address, whatever this says.
	URLAllow []string `yaml:"url_allow"`
	// RequireSignature refuses every package that is not signed by a key on the trust list.
	RequireSignature bool `yaml:"require_signature"`
	// Allow is what mode allowlist lets in besides a package signed by a trusted key: `sha256:HEX` digests, and `key:SHA256:...` fingerprints, which
	// narrow the trusted keys that count to those listed (none listed: every trusted key counts).
	Allow []string `yaml:"allow"`
	// MaxPerEnvironment (default 4), MaxMemoryMiB (1024), MaxCPUs (2), MaxVolumeMiB (1024), MaxPackageMiB (1024), MaxImageMiB (2048) and
	// MaxImageEntries (200000) bound what a package may ask for and what a person may turn on.
	MaxPerEnvironment int `yaml:"max_per_environment"`
	MaxMemoryMiB      int `yaml:"max_memory_mib"`
	MaxCPUs           int `yaml:"max_cpus"`
	MaxVolumeMiB      int `yaml:"max_volume_mib"`
	MaxPackageMiB     int `yaml:"max_package_mib"`
	MaxImageMiB       int `yaml:"max_image_mib"`
	MaxImageEntries   int `yaml:"max_image_entries"`
	// MaxWatches (default 4096) is how many inotify watches one plugin may have on a pool that can't enforce a disk limit (-1: none). Past it the
	// plugin's folders are counted by walking all of them, which is dearer, and the plugin's status says it is unwatched. DiskWalkSeconds (default 30,
	// 1 to 3600) is how long one exact count of a plugin's folders may take before it stops and says it is incomplete.
	MaxWatches      int `yaml:"max_watches"`
	DiskWalkSeconds int `yaml:"disk_walk_seconds"`
	// RequireDiskQuota refuses a plugin on a storage pool that can't enforce a disk limit (a `dir` pool). false (the default): it runs there, the
	// limit is soft, and the review says so.
	RequireDiskQuota bool `yaml:"require_disk_quota"`
	// Forbid narrows what a third party may ask the daemon for (machines.list). It can't add what the table refuses.
	Forbid []string `yaml:"forbid"`
}

// PluginRestart is how a plugin whose process or container ended is started again, and when the daemon gives up. Every number is a whole
// number; 0 is the default.
type PluginRestart struct {
	// InitialSeconds is the wait before the first start again (1 to 300; default 1). Each failure in a row doubles it.
	InitialSeconds int `yaml:"initial_seconds"`
	// MaxSeconds is the longest wait (1 to 3600, and not less than InitialSeconds; default 30).
	MaxSeconds int `yaml:"max_seconds"`
	// MaxFastFailures is how many starts in a row that fail fast (within FastSeconds) put the plugin in the state error, from which only a
	// new enable starts it (1 to 1000; default 5). There is no "never": the breaker can't be turned off, only set high.
	MaxFastFailures int `yaml:"max_fast_failures"`
	// FastSeconds is how long a start must have lasted to not count as a fast failure (1 to 86400; default 30). A plugin that ran longer
	// before it ended begins again from the first wait.
	FastSeconds int `yaml:"fast_seconds"`
}

// Effective values.
func (r PluginRestart) Initial() time.Duration { return seconds(r.InitialSeconds, 1) }
func (r PluginRestart) Max() time.Duration     { return seconds(r.MaxSeconds, 30) }
func (r PluginRestart) Fast() time.Duration    { return seconds(r.FastSeconds, 30) }
func (r PluginRestart) Trip() int {
	if r.MaxFastFailures == 0 {
		return 5
	}
	return r.MaxFastFailures
}

func seconds(v, def int) time.Duration {
	if v == 0 {
		v = def
	}
	return time.Duration(v) * time.Second
}

// MaxVolumesTotalBytes is the largest volumes.max_total_bytes (1 PiB).
const MaxVolumesTotalBytes = 1 << 50

// Volumes holds the settings of the volumes feature.
type Volumes struct {
	// AskNonMembers: a program in a machine that asks (wei-agent volume mount) for a volume its machine is not a member of makes a card that
	// a person answers (allow once, add the machine as a member, deny). false (the default): such a request is refused.
	AskNonMembers bool `yaml:"ask_nonmembers"`
	// MaxTotalBytes is the most that the sizes of all the shared volumes of all environments may add up to; 0 (the default) sets no limit. A
	// volume or a size that would go over it is refused, naming the size. Volumes that exist when it is lowered are kept.
	MaxTotalBytes int64 `yaml:"max_total_bytes"`
}

// IncusConfig is the administrator's say on the `incus_config` of Vagrantfiles. The daemon applies the options on its built-in list of safe
// ones and asks a person about the rest; this adds to the list, for every machine of the daemon alike.
type IncusConfig struct {
	// Allow adds options to the list: an exact key (`limits.hugepages.2MB`) or a prefix written `name.*` (`linux.sysctl.*`), the value
	// unchecked. The daemon's own keys can't be added, and a key that could undo the isolation of an isolated machine is still refused
	// for one (and is not asked about). Empty: the built-in list only.
	Allow []string `yaml:"allow"`
}

// USB holds what an administrator decides about the host's USB devices going into machines. Only a person attaches; a Vagrantfile's
// wishes count only under spec: honor.
type USB struct {
	// Enabled: false turns the feature off (every USB route answers usb_off). nil: on.
	Enabled *bool `yaml:"enabled"`
	// Spec is what the daemon does with the `usb` entries of a Vagrantfile: "refuse" (the default: a spec that has one is refused,
	// naming the field) or "honor" (`up` attaches them).
	Spec string `yaml:"spec"`
	// AllowIsolated: a machine whose network is isolated (egress) may have USB devices. A USB network adapter would give it a way out
	// that egress doesn't see, so the default is false.
	AllowIsolated bool `yaml:"allow_isolated"`
	// Allow and Deny are lists of `vendor:product` (four hexadecimal digits each, `*` for either side). When Allow is not empty only
	// the devices it lists can be attached; a device Deny lists never can.
	Allow []string `yaml:"allow"`
	Deny  []string `yaml:"deny"`
}

// On says whether the feature is on.
func (u USB) On() bool { return u.Enabled == nil || *u.Enabled }

// SpecHonored says whether a Vagrantfile's `usb` entries are taken.
func (u USB) SpecHonored() bool { return u.Spec == api.USBSpecHonor }

// USBPatternOK says whether s is a `vendor:product` pattern: four hexadecimal digits or `*` on each side.
func USBPatternOK(s string) bool {
	v, p, ok := strings.Cut(s, ":")
	if !ok {
		return false
	}
	for _, x := range []string{v, p} {
		if x != "*" && !api.ValidUSBID(x) {
			return false
		}
	}
	return true
}

// USBPatternMatches says whether the pattern (see USBPatternOK) covers the device with these ids.
func USBPatternMatches(pattern, vendor, product string) bool {
	v, p, _ := strings.Cut(pattern, ":")
	return (v == "*" || v == vendor) && (p == "*" || p == product)
}

// Introspection holds what an administrator decides about machines using the host's MCP tools. A machine's endpoint is off, and its
// list of grants empty, until a person (or, under spec: honor, its Vagrantfile) says otherwise.
type Introspection struct {
	// Enabled: false turns the feature off for every machine. nil: on.
	Enabled *bool `yaml:"enabled"`
	// Spec is what the daemon does with the requests in a Vagrantfile: "propose" (the default: they are shown to a person, who adopts
	// them), "honor" (they are grants; what can never be granted, and scopes beyond the environment, are still refused) or "ignore".
	Spec string `yaml:"spec"`
	// AllowTools caps every grant: tool or group names (empty: every grantable tool). MaxScope caps the scope: "self", "machines" or
	// "environment" (empty: environment).
	AllowTools []string `yaml:"allow_tools"`
	MaxScope   string   `yaml:"max_scope"`
	// LogEntries is how many calls the audit keeps in memory for `wei introspect log` (0: 2000).
	LogEntries int `yaml:"log_entries"`
	// CallsPerMinute (0: 300), Concurrent (0: 8) and CallSeconds (0: 300) limit one machine's calls.
	CallsPerMinute int `yaml:"calls_per_minute"`
	Concurrent     int `yaml:"concurrent"`
	CallSeconds    int `yaml:"call_seconds"`
}

// On says whether the feature is on.
func (i Introspection) On() bool { return i.Enabled == nil || *i.Enabled }

// SSHAgent holds the settings of ssh-agent forwarding. A machine opts in by itself (its Vagrantfile's config.ssh.forward_agent or the
// web UI); what is here is the daemon's own agent, if it has one, and the limits.
type SSHAgent struct {
	// Enabled: false turns the feature off for every machine. nil: on.
	Enabled *bool `yaml:"enabled"`
	// Socket is the Unix socket of an agent that machines (that opted in) may use through the daemon, for every session of theirs: web
	// terminals and provisioners included. Command is an alternative: a program whose standard input and output speak the agent
	// protocol, started for each connection (a relay to a Windows service's named pipe, say). At most one. Neither is the daemon's own
	// SSH_AUTH_SOCK, which is never used.
	Socket  string   `yaml:"socket"`
	Command []string `yaml:"command"`
	// KnownHosts are the files in which a bare host name of a machine's `hosts` policy is looked up (empty: /etc/ssh/ssh_known_hosts).
	KnownHosts []string `yaml:"known_hosts"`
	// ConfirmSeconds is how long a signature waits for a person (0: 60). MaxGrantMinutes caps "allow for N minutes" (0: 60).
	ConfirmSeconds  int `yaml:"confirm_seconds"`
	MaxGrantMinutes int `yaml:"max_grant_minutes"`
	// RefuseLeases: true takes no agent from a command line (wei ssh, wei exec); only the daemon's own is used.
	RefuseLeases bool `yaml:"refuse_leases"`
}

// On says whether the feature is on.
func (a SSHAgent) On() bool { return a.Enabled == nil || *a.Enabled }

// DefaultKnownHosts is where bare names of a machine's `hosts` are resolved when ssh_agent.known_hosts says nothing.
const DefaultKnownHosts = "/etc/ssh/ssh_known_hosts"

// DefaultIsolateSocket is where the host program of the isolation (wei-isolate) listens.
const DefaultIsolateSocket = "/run/wei-isolate/isolate.sock"

// Egress holds the settings of isolated machines. Isolation is a machine's own choice (the Vagrantfile, the launch form); this
// is what an administrator can fix for every machine.
type Egress struct {
	// ForceIsolation is the weakest isolation a machine may have: "none" (the default: any), "peers" or "alone". A machine
	// that says less is refused, naming the field; one that says nothing is isolated at that level.
	ForceIsolation string `yaml:"force_isolation"`
	// AllowOpenPeers: false refuses `peer_network: open` (the machines of an environment on one unfiltered segment, where a machine can
	// spoof its peers). nil: true. The same shape as force_isolation: a team that wants it off says so.
	AllowOpenPeers *bool `yaml:"allow_open_peers"`
	// IsolateSocket is where the program that holds the host's firewall table for isolated networks listens (empty:
	// DefaultIsolateSocket). Machines with isolation "peers" need it; "alone" never does.
	IsolateSocket string `yaml:"isolate_socket"`
	// Enabled: false turns the ways out off (no machine may have `via: proxy`), nil: on. Isolation itself stays.
	Enabled *bool `yaml:"enabled"`
	// AllowVia lists the ways out machines may ask for: "proxy" and "transparent" (empty: both).
	AllowVia []string `yaml:"allow_via"`
	// TransparentPort is where the daemon listens, on each isolated network's gateway address, for the TCP connections that
	// the host's firewall redirects there (0: DefaultTransparentPort); TransparentDNSPort is the same for the DNS (UDP and
	// TCP; 0: DefaultTransparentDNSPort). Both are high ports, on addresses of the isolated networks only.
	TransparentPort    int `yaml:"transparent_port"`
	TransparentDNSPort int `yaml:"transparent_dns_port"`
	// Ask: false never asks a person; a destination no rule covers is refused. nil: asks.
	Ask *bool `yaml:"ask"`
	// HoldSeconds is how long a connection waits for a person (0: 120).
	HoldSeconds int `yaml:"hold_seconds"`
	// OnceSeconds is how long "allow once" lasts (0: 300).
	OnceSeconds int `yaml:"once_seconds"`
	// InspectWaitSeconds is how long a connection that a rule inspects waits for the environment's certificate manager (the certs plugin) when
	// it is starting or stopped (0 to 300; 0 refuses at once; nil: 30). A plugin that is off or has failed is never waited for.
	InspectWaitSeconds *int `yaml:"inspect_wait_seconds"`
	// SpecRules is what to do with the allow rules of a Vagrantfile: "honor" (the default, within the cap), "propose" (they wait
	// for a person to adopt them) or "ignore".
	SpecRules string `yaml:"spec_rules"`
	// Cap limits what can be allowed, by anybody and any means.
	Cap EgressCap `yaml:"cap"`
	// Limits are the safety caps; 0 is the default of each.
	Limits EgressLimits `yaml:"limits"`
	// DNS says how the resolver of the transparent way out judges a lookup.
	DNS EgressDNS `yaml:"dns"`
	// Peers are the settings of the rules between the machines of an environment (routed peers).
	Peers EgressPeers `yaml:"peers"`
}

// EgressPeers is what an administrator sets for the rules between the machines of an environment.
type EgressPeers struct {
	// MaxRules is the most rules between machines an environment may have (0: 200; at most 1000, which the host's firewall program holds).
	MaxRules int `yaml:"max_rules"`
}

// EgressDNS is what the daemon's resolver for machines with the transparent way out does with a lookup.
type EgressDNS struct {
	// Gate is "strict" (the default: a lookup of a name that no rule decides raises a question, like a connection) or "connect" (such a
	// lookup is answered without one, and the question comes with the connection).
	Gate string `yaml:"gate"`
	// Limits are the budgets of the names that no rule covers (they only exist with the gate "connect": under "strict" such a name is a
	// question for a person). 0 in a field is its default; -1 turns that budget off.
	Limits EgressDNSLimits `yaml:"limits"`
}

// EgressDNSLimits bound how many different names a machine may look up in a minute that no rule covers. The defaults are proposals that were not
// measured against the traffic of a development machine.
type EgressDNSLimits struct {
	// UnmatchedNamesPerMinute is the most different names a minute (0: 120; -1: no limit).
	UnmatchedNamesPerMinute int `yaml:"unmatched_names_per_minute"`
	// LongLabelNamesPerMinute is the most of those a minute that have a label of 40 characters or more (0: 20; -1: no limit).
	LongLabelNamesPerMinute int `yaml:"long_label_names_per_minute"`
}

// The values of egress.dns.gate.
const (
	DNSGateStrict  = "strict"
	DNSGateConnect = "connect"
)

// DNSGateOrDefault is the gate with the default filled in.
func (e Egress) DNSGateOrDefault() string {
	if e.DNS.Gate == "" {
		return DNSGateStrict
	}
	return e.DNS.Gate
}

// EgressCap is what an administrator lets anybody allow. The destinations that are always refused (the host's own addresses,
// private ranges, loopback, link-local) are refused whatever is said here: nothing in this file widens them.
type EgressCap struct {
	// Allow, when not empty, is the only set of destinations (names, *.names, **.names, addresses, CIDRs) that rules may allow.
	Allow []string `yaml:"allow"`
	// Deny lists destinations that are refused whatever a rule says.
	Deny []string `yaml:"deny"`
	// Ports, when not empty, is the only set of ports that rules may allow.
	Ports []int `yaml:"ports"`
	// MaxRulesPerEnv is the most rules an environment may have (0: 200).
	MaxRulesPerEnv int `yaml:"max_rules_per_env"`
}

// EgressLimits are the caps that keep one machine from using up the daemon.
type EgressLimits struct {
	ConnectionsPerMachine int `yaml:"connections_per_machine"`
	PendingPerMachine     int `yaml:"pending_per_machine"`
	ConnectionsTotal      int `yaml:"connections_total"`
	PendingTotal          int `yaml:"pending_total"`
	// BytesPerSecond is the most one machine may carry through the host, in each direction (0: no limit). A machine's spec can ask
	// for less.
	BytesPerSecond int `yaml:"bytes_per_second"`
}

// On says whether machines may have a way out.
func (e Egress) On() bool { return e.Enabled == nil || *e.Enabled }

// OpenPeersAllowed says whether a machine may ask for `peer_network: open`.
func (e Egress) OpenPeersAllowed() bool { return e.AllowOpenPeers == nil || *e.AllowOpenPeers }

// AsksPerson says whether a destination that no rule covers is put to a person.
func (e Egress) AsksPerson() bool { return e.Ask == nil || *e.Ask }

// Level is the forced isolation as the contract names it (the empty value is none).
func (e Egress) Level() api.Isolation {
	if e.ForceIsolation == "" {
		return api.IsolationNone
	}
	return api.Isolation(e.ForceIsolation)
}

// The wait of a connection that a rule inspects for a certificate manager that is starting or stopped (egress.inspect_wait_seconds).
const (
	DefaultInspectWaitSeconds = 30
	MaxInspectWaitSeconds     = 300
)

// InspectWait is egress.inspect_wait_seconds with the default filled in (a value of 0 is kept: it means not to wait).
func (e Egress) InspectWait() int {
	if e.InspectWaitSeconds == nil {
		return DefaultInspectWaitSeconds
	}
	return *e.InspectWaitSeconds
}

// The ports of the transparent way out when the configuration names none.
const (
	DefaultTransparentPort    = 3129
	DefaultTransparentDNSPort = 5300
)

// TransparentPorts are the two ports of the daemon's transparent way out: the connections, and the DNS.
func (e Egress) TransparentPorts() (conn, dns int) {
	conn, dns = e.TransparentPort, e.TransparentDNSPort
	if conn == 0 {
		conn = DefaultTransparentPort
	}
	if dns == 0 {
		dns = DefaultTransparentDNSPort
	}
	return conn, dns
}

// Via lists the ways out that machines may have, in the words of the contract.
func (e Egress) Via() []api.EgressVia {
	if len(e.AllowVia) == 0 {
		return []api.EgressVia{api.EgressProxy, api.EgressTransparent}
	}
	out := make([]api.EgressVia, len(e.AllowVia))
	for i, v := range e.AllowVia {
		out[i] = api.EgressVia(v)
	}
	return out
}

// Socket is the path of the isolation program's socket.
func (e Egress) Socket() string {
	if e.IsolateSocket == "" {
		return DefaultIsolateSocket
	}
	return e.IsolateSocket
}

// Agent holds the settings about the guest agents.
type Agent struct {
	// AutoUpdate: the daemon replaces a machine's old guest agent by itself (the default). false: only `up` and
	// "Update now" do. A machine's own agent_auto_update (Vagrantfile) overrides it.
	AutoUpdate *bool `yaml:"auto_update"`
	// UpdateOverNetwork: guest agents may fetch their own update from the daemon, over the Incus bridges the daemon made
	// (on by default; false stops the daemon from listening for it). See docs/guest-agent.md.
	UpdateOverNetwork *bool `yaml:"update_over_network"`
}

// UpdatesOverNetwork says whether the daemon serves agent updates to guests on the bridges it made.
func (a Agent) UpdatesOverNetwork() bool { return a.UpdateOverNetwork == nil || *a.UpdateOverNetwork }

// AutoUpdates says whether old guest agents are replaced by the daemon by itself.
func (a Agent) AutoUpdates() bool { return a.AutoUpdate == nil || *a.AutoUpdate }

// Changes holds the settings of the change log: one file of lines of JSON in the state directory that rotates by size.
type Changes struct {
	// FileMiB is the size at which the file is rotated (1 to 1024; 0: 16).
	FileMiB int `yaml:"file_mib"`
	// Files is how many files are kept, the active one and the older ones (1 to 64; 0: 4). The log takes at most FileMiB x Files.
	Files int `yaml:"files"`
}

// Kind is the store kind that Logs.Store names: the empty value is "plugin".
func (l Logs) Kind() string {
	if l.Store == "" {
		return "plugin"
	}
	return l.Store
}

// Logs holds the settings of the log store (step 2 of the observability design).
// Logs are off for every machine until a person or the Vagrantfile turns them on.
type Logs struct {
	// Store says what keeps the records. "plugin" (the default; empty means it too) is the plugin `logs` of the environment (the IMBH store, which ships
	// in the package wei): each environment that turns it on keeps its machines' logs, traces and metrics in it, and an environment that has not turned it
	// on keeps nothing and says so. "off": nothing keeps logs, and the API of the logs answers 501. "memory" is for tests and trials: the records are lost
	// when the daemon stops, and take memory up to MaxMiB.
	Store string `yaml:"store"`
	// RetentionHours is how long records are kept, for store "memory" (1 to 8760; 0: 168, seven days). The plugin has settings of its own.
	RetentionHours int `yaml:"retention_hours"`
	// MaxMiB bounds what the store holds in all, each machine having a share, for store "memory"
	// (16 to 1048576; 0: 512).
	MaxMiB int `yaml:"max_mib"`
	// MemoryScanBudget, for store "memory" only, makes a search look at that many records at a time and
	// hand back what it found, even none, with a next page: what the store program does when a search
	// runs out of time. For tests of what reads the pages (0: no limit).
	MemoryScanBudget int `yaml:"memory_scan_budget"`
}

// Tailscale holds the settings of the feature that makes machines members of
// a Tailscale network (docs/tailscale.md). Off by default: nothing is opened,
// started or listed, and the daemon says nothing about it.
type Tailscale struct {
	// Enabled settles the feature in the file. Absent, a person decides: `wei tailnet on` or the switch on the
	// Tailnet page of the web UI (kept in the daemon's state; off until then). true turns it on at every start, and false keeps it
	// off, and the API can't change either. On, the daemon opens the narrow socket for the host program
	// (wei-tailscale), starts the program's service and lets a person turn machines on.
	Enabled *bool `yaml:"enabled"`
	// ManageService: the daemon starts and stops the host program's systemd service together with the feature (absent: true when
	// systemd runs the computer). false leaves the program to whoever starts it (a program of one's own, tests).
	ManageService *bool `yaml:"manage_service"`
	// AuthKeyFile is where the host program's auth key is (empty: the default,
	// /etc/wei/tailscale.authkey). The program reads
	// it itself (its service takes the default); the daemon only looks that it
	// is there and not readable by others, to tell a person what is missing.
	AuthKeyFile string `yaml:"authkey_file"`
	// Funnel says whether a person may make a machine's service public on the internet with Tailscale Funnel (docs/tailscale.md):
	// "allow" (the default; only a person opens a rule, with the public address typed) or "forbid" (no rule is opened, the Vagrantfile's
	// asks are shown as forbidden, and a rule that was open is closed).
	Funnel string `yaml:"funnel"`
}

// FunnelForbidden says whether the configuration forbids Funnel.
func (t Tailscale) FunnelForbidden() bool { return t.Funnel == "forbid" }

// Lock says what the file decides: "on" or "off", or "" when a person decides.
func (t Tailscale) Lock() string {
	switch {
	case t.Enabled == nil:
		return ""
	case *t.Enabled:
		return "on"
	}
	return "off"
}

// Manages says whether the daemon starts and stops the program's service.
func (t Tailscale) Manages() bool { return t.ManageService == nil || *t.ManageService }

// Metrics holds the settings of the sampler that keeps the charts' figures.
type Metrics struct {
	// Disabled stops the sampler: Incus's metrics are not read and no series
	// are kept.
	Disabled bool `yaml:"disabled"`
	// IntervalSeconds is the time between samples (5 to 300; 0: 15). With
	// many machines the sampler takes longer than this, so that Incus spends
	// the same small share of a processor on it.
	IntervalSeconds int `yaml:"interval_seconds"`
}

// Storage holds storage settings.
type Storage struct {
	// Pool is the Incus storage pool for new machines. Empty means the pool
	// of Incus's default profile.
	Pool string `yaml:"pool"`
	// Path is the new directory in which bootstrap creates the pool (for
	// example a directory on a btrfs mount). Required when bootstrap is on,
	// ignored otherwise.
	Path string `yaml:"path"`
}

// UI holds web UI settings.
type UI struct {
	// Listen is a loopback IP and port. Empty turns the web UI off.
	Listen string `yaml:"listen"`
	// PublicURLs are the other addresses at which the UI is reached: an SSH
	// tunnel on another port, a reverse proxy, HTTPS in front. Each is an
	// absolute http or https URL with no path. Empty means only the loopback
	// listener's own address is accepted.
	PublicURLs []string `yaml:"public_urls"`
	// Terminals limits the shells that the web UI keeps for people.
	Terminals Terminals `yaml:"terminals"`
}

// Terminals holds the settings of the web UI's kept terminals. Zero means the
// default.
type Terminals struct {
	// DetachMinutes is how long a terminal that nobody looks at is kept
	// (default 10).
	DetachMinutes int `yaml:"detach_minutes"`
	// Max is how many may be running in all (default 8) and MaxPerMachine on
	// one machine (default 4).
	Max           int `yaml:"max"`
	MaxPerMachine int `yaml:"max_per_machine"`
}

// Default returns the configuration used when no file exists.
func Default() Config {
	return Config{
		ForwardAddress: product.DefaultForwardAddress,
		UI:             UI{Listen: product.DefaultUIListen},
	}
}

// Load reads path. A missing file is not an error: it yields the defaults, so
// the daemon runs on any Incus host without configuration. Unknown keys are
// an error, because a misspelt setting that is silently ignored (say
// "bootstrap" spelt wrong) would leave the host in a state nobody asked for.
func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Default(), nil
	}
	if err != nil {
		return Config{}, fmt.Errorf("read config: %w", err)
	}
	c, err := Parse(data)
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// Parse decodes and validates configuration text.
func Parse(data []byte) (Config, error) {
	c := Default()
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil && !errors.Is(err, io.EOF) {
		return Config{}, fmt.Errorf("invalid config: %w", err)
	} else if err == nil {
		// Only one document is meaningful; a second one is a mistake.
		var extra yaml.Node
		if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
			return Config{}, errors.New("invalid config: more than one YAML document")
		}
	}
	if err := c.Validate(); err != nil {
		return Config{}, err
	}
	return c, nil
}

var poolName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,62}$`)

// Validate checks every setting.
func (c Config) Validate() error {
	var errs []error
	if c.Storage.Pool != "" && !poolName.MatchString(c.Storage.Pool) {
		errs = append(errs, fmt.Errorf("storage.pool: %q is not a valid pool name", c.Storage.Pool))
	}
	if c.Bootstrap && c.Storage.Path == "" {
		errs = append(errs, errors.New("storage.path: required when bootstrap is on; it is the directory where the storage pool is created"))
	}
	if c.Storage.Path != "" && !filepath.IsAbs(c.Storage.Path) {
		errs = append(errs, fmt.Errorf("storage.path: %q is not an absolute path", c.Storage.Path))
	}
	if _, err := netip.ParseAddr(c.ForwardAddress); err != nil {
		errs = append(errs, fmt.Errorf("forward_address: %q is not an IP address", c.ForwardAddress))
	}
	if err := ValidateListen(c.UI.Listen); err != nil {
		errs = append(errs, fmt.Errorf("ui.listen: %w", err))
	}
	if _, err := c.PublicURLs(); err != nil {
		errs = append(errs, err)
	}
	if len(c.UI.PublicURLs) > 0 && c.UI.Listen == "" {
		errs = append(errs, errors.New("ui.public_urls: set, but the web UI is off (ui.listen is empty)"))
	}
	for _, f := range []struct {
		key      string
		v, limit int
	}{{"ui.terminals.detach_minutes", c.UI.Terminals.DetachMinutes, 24 * 60}, {"ui.terminals.max", c.UI.Terminals.Max, 64}, {"ui.terminals.max_per_machine", c.UI.Terminals.MaxPerMachine, 32}} {
		if f.v < 0 || f.v > f.limit {
			errs = append(errs, fmt.Errorf("%s: %d is not between 0 (the default) and %d", f.key, f.v, f.limit))
		}
	}
	switch c.Tailscale.Funnel {
	case "", "allow", "forbid":
	default:
		errs = append(errs, fmt.Errorf("tailscale.funnel: %q is not allow or forbid", c.Tailscale.Funnel))
	}
	if c.Tailscale.AuthKeyFile != "" && !filepath.IsAbs(c.Tailscale.AuthKeyFile) {
		errs = append(errs, fmt.Errorf("tailscale.authkey_file: %q is not an absolute path", c.Tailscale.AuthKeyFile))
	}
	if v := c.Changes.FileMiB; v != 0 && (v < 1 || v > 1024) {
		errs = append(errs, fmt.Errorf("changes.file_mib: %d is not between 1 and 1024 (0 is the default, 16)", v))
	}
	if v := c.Changes.Files; v != 0 && (v < 1 || v > 64) {
		errs = append(errs, fmt.Errorf("changes.files: %d is not between 1 and 64 (0 is the default, 4)", v))
	}
	if v := c.Metrics.IntervalSeconds; v != 0 && (v < 5 || v > 300) {
		errs = append(errs, fmt.Errorf("metrics.interval_seconds: %d is not between 5 and 300 (0 is the default, 15)", v))
	}
	switch c.Logs.Store {
	case "", "plugin", "off", "memory":
	default:
		errs = append(errs, fmt.Errorf("logs.store: %q is not one of plugin (the default: the plugin logs of each environment), off (keep no logs), or memory (for tests)", c.Logs.Store))
	}
	if v := c.Logs.RetentionHours; v != 0 && (v < 1 || v > 8760) {
		errs = append(errs, fmt.Errorf("logs.retention_hours: %d is not between 1 and 8760 (0 is the default, 168)", v))
	}
	if v := c.Logs.MemoryScanBudget; v != 0 && (c.Logs.Kind() != "memory" || v < 1) {
		errs = append(errs, fmt.Errorf("logs.memory_scan_budget: only for logs.store memory, and 1 or more"))
	}
	if v := c.Logs.MaxMiB; v != 0 && (v < 16 || v > 1<<20) {
		errs = append(errs, fmt.Errorf("logs.max_mib: %d is not between 16 and 1048576 (0 is the default, 512)", v))
	}
	if c.SSHAgent.Socket != "" && len(c.SSHAgent.Command) > 0 {
		errs = append(errs, fmt.Errorf("ssh_agent.socket and ssh_agent.command are both set: name one"))
	}
	if v := c.SSHAgent.Socket; v != "" && !filepath.IsAbs(v) {
		errs = append(errs, fmt.Errorf("ssh_agent.socket: %q is not an absolute path", v))
	}
	if len(c.SSHAgent.Command) > 0 && (c.SSHAgent.Command[0] == "" || !filepath.IsAbs(c.SSHAgent.Command[0])) {
		errs = append(errs, fmt.Errorf("ssh_agent.command: the program must be an absolute path (the first word of the list)"))
	}
	for _, f := range c.SSHAgent.KnownHosts {
		if !filepath.IsAbs(f) {
			errs = append(errs, fmt.Errorf("ssh_agent.known_hosts: %q is not an absolute path", f))
		}
	}
	if v := c.SSHAgent.ConfirmSeconds; v != 0 && (v < 5 || v > 3600) {
		errs = append(errs, fmt.Errorf("ssh_agent.confirm_seconds: %d is not between 5 and 3600 (0 is the default, 60)", v))
	}
	if v := c.SSHAgent.MaxGrantMinutes; v != 0 && (v < 1 || v > 1440) {
		errs = append(errs, fmt.Errorf("ssh_agent.max_grant_minutes: %d is not between 1 and 1440 (0 is the default, 60)", v))
	}
	if v := c.Volumes.MaxTotalBytes; v != 0 && (v < api.MinVolumeSize || v > MaxVolumesTotalBytes) {
		errs = append(errs, fmt.Errorf("volumes.max_total_bytes: %d is not between %d (1 MiB) and %d (1 PiB) bytes (0 is the default: no limit)", v, api.MinVolumeSize, int64(MaxVolumesTotalBytes)))
	}
	for _, f := range []struct {
		key      string
		v, limit int
	}{{"plugins.restart.initial_seconds", c.Plugins.Restart.InitialSeconds, 300}, {"plugins.restart.max_seconds", c.Plugins.Restart.MaxSeconds, 3600},
		{"plugins.restart.max_fast_failures", c.Plugins.Restart.MaxFastFailures, 1000}, {"plugins.restart.fast_seconds", c.Plugins.Restart.FastSeconds, 86400}} {
		if f.v < 0 || f.v > f.limit {
			errs = append(errs, fmt.Errorf("%s: %d is not between 1 and %d (0 is the default)", f.key, f.v, f.limit))
		}
	}
	if r := c.Plugins.Restart; r.InitialSeconds >= 0 && r.MaxSeconds >= 0 && r.Max() < r.Initial() {
		errs = append(errs, fmt.Errorf("plugins.restart.max_seconds: %d is less than the first wait, plugins.restart.initial_seconds (%d)", int(r.Max()/time.Second), int(r.Initial()/time.Second)))
	}
	errs = append(errs, c.Plugins.ThirdParty.check()...)
	switch c.Introspection.Spec {
	case "", "propose", "honor", "ignore":
	default:
		errs = append(errs, fmt.Errorf("introspection.spec: %q is not one of propose (the default: a Vagrantfile's requests are shown to a person), honor or ignore", c.Introspection.Spec))
	}
	for _, pat := range c.IncusConfig.Allow {
		if err := api.CheckIncusPattern(pat); err != nil {
			errs = append(errs, fmt.Errorf("incus_config.allow: %w", err))
		}
	}
	switch c.USB.Spec {
	case "", api.USBSpecRefuse, api.USBSpecHonor:
	default:
		errs = append(errs, fmt.Errorf("usb.spec: %q is not one of refuse (the default: a Vagrantfile's usb entries are refused) or honor", c.USB.Spec))
	}
	for _, l := range []struct {
		name string
		list []string
	}{{"allow", c.USB.Allow}, {"deny", c.USB.Deny}} {
		for _, pat := range l.list {
			if !USBPatternOK(pat) {
				errs = append(errs, fmt.Errorf("usb.%s: %q is not vendor:product (four lower-case hexadecimal digits each, or * for either)", l.name, pat))
			}
		}
	}
	switch c.Introspection.MaxScope {
	case "", "self", "machines", "environment":
	default:
		errs = append(errs, fmt.Errorf("introspection.max_scope: %q is not one of self, machines or environment (the default)", c.Introspection.MaxScope))
	}
	for _, n := range c.Introspection.AllowTools {
		if err := catalog.CheckName(n); err != nil {
			errs = append(errs, fmt.Errorf("introspection.allow_tools: %w", err))
		}
	}
	for name, v := range map[string]struct{ n, min, max int }{"log_entries": {c.Introspection.LogEntries, 10, 1000000}, "calls_per_minute": {c.Introspection.CallsPerMinute, 1, 100000},
		"concurrent": {c.Introspection.Concurrent, 1, 256}, "call_seconds": {c.Introspection.CallSeconds, 1, 86400}} {
		if v.n != 0 && (v.n < v.min || v.n > v.max) {
			errs = append(errs, fmt.Errorf("introspection.%s: %d is not between %d and %d (0 is the default)", name, v.n, v.min, v.max))
		}
	}
	switch c.Egress.ForceIsolation {
	case "", "none", "peers", "alone":
	default:
		errs = append(errs, fmt.Errorf("egress.force_isolation: %q is not one of none (the default: a machine may have the host's network), peers or alone", c.Egress.ForceIsolation))
	}
	if c.Egress.IsolateSocket != "" && !filepath.IsAbs(c.Egress.IsolateSocket) {
		errs = append(errs, fmt.Errorf("egress.isolate_socket: %q is not an absolute path", c.Egress.IsolateSocket))
	}
	for _, v := range c.Egress.AllowVia {
		if v != "proxy" && v != "transparent" {
			errs = append(errs, fmt.Errorf("egress.allow_via: %q is not a way out: proxy and transparent are", v))
		}
	}
	for name, v := range map[string]int{"transparent_port": c.Egress.TransparentPort, "transparent_dns_port": c.Egress.TransparentDNSPort} {
		if v != 0 && (v < 1024 || v > 65535) {
			errs = append(errs, fmt.Errorf("egress.%s: %d is not between 1024 and 65535 (0 is the default)", name, v))
		}
	}
	if a, b := c.Egress.TransparentPorts(); a == b {
		errs = append(errs, fmt.Errorf("egress.transparent_port and egress.transparent_dns_port are both %d", a))
	}
	switch c.Egress.SpecRules {
	case "", "honor", "propose", "ignore":
	default:
		errs = append(errs, fmt.Errorf("egress.spec_rules: %q is not one of honor (the default: the allow rules of a Vagrantfile apply, within egress.cap), propose (they wait for a person to adopt them) or ignore", c.Egress.SpecRules))
	}
	if v := c.Egress.HoldSeconds; v != 0 && (v < 5 || v > 3600) {
		errs = append(errs, fmt.Errorf("egress.hold_seconds: %d is not between 5 and 3600 (0 is the default, 120)", v))
	}
	if v := c.Egress.InspectWaitSeconds; v != nil && (*v < 0 || *v > MaxInspectWaitSeconds) {
		errs = append(errs, fmt.Errorf("egress.inspect_wait_seconds: %d is not between 0 and %d (0 refuses at once; not set is %d)", *v, MaxInspectWaitSeconds, DefaultInspectWaitSeconds))
	}
	if v := c.Egress.OnceSeconds; v != 0 && (v < 10 || v > 86400) {
		errs = append(errs, fmt.Errorf("egress.once_seconds: %d is not between 10 and 86400 (0 is the default, 300)", v))
	}
	for i, h := range append(slices.Clone(c.Egress.Cap.Allow), c.Egress.Cap.Deny...) {
		if _, err := dest.ParsePattern(h); err != nil {
			which := "egress.cap.allow"
			if i >= len(c.Egress.Cap.Allow) {
				which = "egress.cap.deny"
			}
			errs = append(errs, fmt.Errorf("%s: %q is not a name, *.name, **.name, an address, a CIDR or *: %v", which, h, err))
		}
	}
	for _, port := range c.Egress.Cap.Ports {
		if port < 1 || port > 65535 {
			errs = append(errs, fmt.Errorf("egress.cap.ports: %d is not a port", port))
		}
	}
	if v := c.Egress.Cap.MaxRulesPerEnv; v != 0 && (v < 1 || v > 5000) {
		errs = append(errs, fmt.Errorf("egress.cap.max_rules_per_env: %d is not between 1 and 5000 (0 is the default, 200)", v))
	}
	if v := c.Egress.Peers.MaxRules; v != 0 && (v < 1 || v > 1000) {
		errs = append(errs, fmt.Errorf("egress.peers.max_rules: %d is not between 1 and 1000 (0 is the default, 200)", v))
	}
	for _, l := range []struct {
		name string
		v    int
	}{{"connections_per_machine", c.Egress.Limits.ConnectionsPerMachine}, {"pending_per_machine", c.Egress.Limits.PendingPerMachine},
		{"connections_total", c.Egress.Limits.ConnectionsTotal}, {"pending_total", c.Egress.Limits.PendingTotal}} {
		if l.v < 0 || l.v > 100000 {
			errs = append(errs, fmt.Errorf("egress.limits.%s: %d is not between 1 and 100000 (0 is the default)", l.name, l.v))
		}
	}
	if v := c.Egress.Limits.BytesPerSecond; v != 0 && (v < 1024 || int64(v) > 1<<40) {
		errs = append(errs, fmt.Errorf("egress.limits.bytes_per_second: %d is not between 1024 and 1099511627776 bytes a second (0 is no limit)", v))
	}
	for _, l := range []struct {
		name string
		v    int
	}{{"unmatched_names_per_minute", c.Egress.DNS.Limits.UnmatchedNamesPerMinute}, {"long_label_names_per_minute", c.Egress.DNS.Limits.LongLabelNamesPerMinute}} {
		if l.v < -1 || l.v > 100000 {
			errs = append(errs, fmt.Errorf("egress.dns.limits.%s: %d is not between 1 and 100000 (0 is the default, -1 is no limit)", l.name, l.v))
		}
	}
	switch c.Egress.DNS.Gate {
	case "", DNSGateStrict, DNSGateConnect:
	default:
		errs = append(errs, fmt.Errorf("egress.dns.gate: %q is not strict (the default: a lookup of a name no rule decides raises a question) or connect (it is answered, and the question comes with the connection)", c.Egress.DNS.Gate))
	}
	return errors.Join(errs...)
}

// ValidateListen accepts an empty string (UI off) or "IP:port" where IP is a
// loopback literal. Hostnames are refused: "localhost" may resolve to
// something else, and anything that isn't loopback would expose a
// root-equivalent API to the network. Port 0 lets the OS pick, which tests
// and the login link (it prints the real port) cope with.
func ValidateListen(addr string) error {
	if addr == "" {
		return nil
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%q is not IP:port", addr)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("%q is not an IP address", host)
	}
	if !ip.IsLoopback() {
		return fmt.Errorf("%s is not a loopback address; only loopback is allowed", ip)
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return fmt.Errorf("%q is not a valid port", port)
	}
	return nil
}

func clipConfigText(s string) string {
	if len(s) > 80 {
		s = s[:80] + "..."
	}
	return s
}

// AllowEntryOK says whether an entry of plugins.third_party.allow is well formed: `sha256:` and 64 lower-case hexadecimal digits, or `key:SHA256:` and
// the 43 characters of a key's fingerprint.
func AllowEntryOK(a string) bool {
	if h, ok := strings.CutPrefix(a, "sha256:"); ok {
		return len(h) == 64 && strings.Trim(h, "0123456789abcdef") == ""
	}
	if f, ok := strings.CutPrefix(a, "key:SHA256:"); ok {
		return len(f) == 43 && strings.Trim(f, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/") == ""
	}
	return false
}

// ThirdPartyCallbacks are the callbacks a third-party plugin may ask for at all: the only ones `plugins.third_party.forbid` may name.
var ThirdPartyCallbacks = []string{"machines.list"}

func (t PluginsThirdParty) check() []error {
	var errs []error
	switch t.Mode {
	case "", "any", "off":
	case "allowlist":
	default:
		errs = append(errs, fmt.Errorf("plugins.third_party.mode: %q is not any (the default), allowlist or off", t.Mode))
	}
	hasURL := len(t.Sources) == 0
	for i, src := range t.Sources {
		switch src {
		case "file":
		case "url":
			hasURL = true
		default:
			errs = append(errs, fmt.Errorf("plugins.third_party.sources/%d: %q is not an install route (file or url)", i, src))
		}
	}
	if len(t.URLAllow) > 0 && !hasURL {
		errs = append(errs, fmt.Errorf("plugins.third_party.url_allow: lists addresses, and plugins.third_party.sources does not list url"))
	}
	if len(t.URLAllow) > 64 {
		errs = append(errs, fmt.Errorf("plugins.third_party.url_allow: has more than 64 patterns"))
	}
	if _, err := urlpattern.ParseAll(t.URLAllow); err != nil {
		errs = append(errs, fmt.Errorf("plugins.third_party.url_allow%v", err))
	}
	if len(t.Allow) > 1024 {
		errs = append(errs, fmt.Errorf("plugins.third_party.allow: has more than 1024 entries"))
	}
	for i, a := range t.Allow {
		if !AllowEntryOK(a) {
			errs = append(errs, fmt.Errorf("plugins.third_party.allow/%d: %q is not sha256:<64 hexadecimal digits> or key:SHA256:<a key's fingerprint>", i, clipConfigText(a)))
		}
	}
	if t.Mode == "allowlist" && t.RequireSignature && len(t.Allow) > 0 {
		for i, a := range t.Allow {
			if strings.HasPrefix(a, "sha256:") {
				errs = append(errs, fmt.Errorf("plugins.third_party.allow/%d: a digest can't let a package in while require_signature is on, which asks for a signature of every package: list a key, or turn require_signature off", i))
			}
		}
	}
	for _, f := range []struct {
		key      string
		v, limit int
	}{{"max_per_environment", t.MaxPerEnvironment, 64}, {"max_memory_mib", t.MaxMemoryMiB, 4096}, {"max_cpus", t.MaxCPUs, 8}, {"max_volume_mib", t.MaxVolumeMiB, 1 << 20},
		{"max_package_mib", t.MaxPackageMiB, 1 << 16}, {"max_image_mib", t.MaxImageMiB, 1 << 20}, {"max_image_entries", t.MaxImageEntries, 5_000_000}} {
		if f.v < 0 || f.v > f.limit {
			errs = append(errs, fmt.Errorf("plugins.third_party.%s: %d is not between 1 and %d (0 is the default)", f.key, f.v, f.limit))
		}
	}
	if t.MaxWatches < -1 || t.MaxWatches > 1<<20 {
		errs = append(errs, fmt.Errorf("plugins.third_party.max_watches: %d is not between 1 and %d (0 is the default, -1 is no watches)", t.MaxWatches, 1<<20))
	}
	if t.DiskWalkSeconds < 0 || t.DiskWalkSeconds > 3600 {
		errs = append(errs, fmt.Errorf("plugins.third_party.disk_walk_seconds: %d is not between 1 and 3600 (0 is the default)", t.DiskWalkSeconds))
	}
	for i, c := range t.Forbid {
		if !slices.Contains(ThirdPartyCallbacks, c) {
			errs = append(errs, fmt.Errorf("plugins.third_party.forbid/%d: %q is not a callback a third party may ask for (%s)", i, c, strings.Join(ThirdPartyCallbacks, ", ")))
		}
	}
	return errs
}
