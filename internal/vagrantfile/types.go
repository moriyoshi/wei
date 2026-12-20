// Package vagrantfile evaluates a Vagrantfile and returns what it configures.
//
// A Vagrantfile is a Ruby program, so a Ruby runs it, with a small library of
// ours (embedded, no gems) that provides the Vagrant configuration objects.
// Ruby only evaluates and reports: defaults, file reading, mapping to the
// provisioning API and all decisions are made in Go, by the CLI.
//
// Everything here was written from Vagrant's public documentation. Don't copy
// code from Vagrant: since version 2.4 its licence doesn't allow this use.
//
// No Ruby has to be installed: the program has one inside it (builtin.go), and that is
// what reads a Vagrantfile. The computer's Ruby (host_ruby.go) is used only when a
// Vagrantfile needs something that the built-in one lacks, or when the user asks for it
// with WEI_RUBY. Load (load.go) decides.
package vagrantfile

// Config is an evaluated Vagrantfile, with the outer configuration already
// merged into each machine in Vagrant's order.
type Config struct {
	Machines []Machine `json:"machines"`
	// Triggers of the outer configuration; each machine also has its own.
	Triggers []Trigger `json:"triggers,omitempty"`
	// Volumes are the `config.volume` lines of the whole Vagrantfile: volumes of the environment, for the machines they name.
	Volumes []Volume `json:"volumes,omitempty"`
	// Plugins are the names in config.vagrant.plugins. wei installs
	// none of them, so a Warning is reported as well.
	Plugins []string `json:"plugins,omitempty"`
	// WeiPlugins are the names in `config.wei.plugins`: the plugins of the daemon that the Vagrantfile depends on. They are proposals for a
	// person to confirm; a Vagrantfile never turns a plugin on.
	WeiPlugins []WeiPlugin `json:"wei_plugins,omitempty"`
	// WeiGossipRemotes are the remotes in `config.wei.gossip.remotes`: repositories outside the environment that its Gossip fetches from, with the push
	// policy. Proposals, like the plugins: a person confirms them, and a Vagrantfile carries no credential.
	WeiGossipRemotes []WeiGossipRemote `json:"wei_gossip_remotes,omitempty"`
	// Sensitive are the values of config.vagrant.sensitive: text that the CLI
	// should hide from its output.
	Sensitive []string `json:"sensitive,omitempty"`
	// Warnings are for settings that were accepted but have no effect.
	Warnings []Problem `json:"warnings,omitempty"`
	// Problems are settings we can't honour. The CLI refuses to go on.
	Problems []Problem `json:"problems,omitempty"`
}

// Problem points at a line of the Vagrantfile.
type Problem struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Setting string `json:"setting"` // such as "config.vm.network public_network"
	Message string `json:"message"`
}

// Machine is one config.vm.define, or "default" when there is none. Pointers
// are nil for settings the Vagrantfile didn't touch.
type Machine struct {
	Name            string   `json:"name"`
	Line            int      `json:"line,omitempty"` // of the config.vm.define; 0 for "default"
	Primary         bool     `json:"primary"`
	Autostart       bool     `json:"autostart"`
	Box             string   `json:"box"`
	BoxURL          []string `json:"box_url,omitempty"`
	BoxVersion      string   `json:"box_version,omitempty"`
	BoxChecksum     string   `json:"box_checksum,omitempty"`
	BoxChecksumType string   `json:"box_checksum_type,omitempty"`
	BoxCheckUpdate  *bool    `json:"box_check_update,omitempty"`
	Hostname        string   `json:"hostname,omitempty"`
	BootTimeout     *int     `json:"boot_timeout,omitempty"`
	Guest           string   `json:"guest,omitempty"`        // config.vm.guest: "linux" or "windows"
	Communicator    string   `json:"communicator,omitempty"` // "ssh" or "winrm" (accepted, not used)
	PostUpMessage   string   `json:"post_up_message,omitempty"`
	CPUs            *int     `json:"cpus,omitempty"`
	MemoryMiB       *int     `json:"memory_mib,omitempty"`
	DiskGiB         *int     `json:"disk_gib,omitempty"`
	// Logs is `logs` of the provider block: true or false when the Vagrantfile says,
	// nil when it says nothing (a person's choice, or off, stands).
	Logs *bool `json:"logs,omitempty"`
	// Telemetry is `telemetry` of the provider block, with the same meaning as Logs.
	Telemetry *bool `json:"telemetry,omitempty"`
	// TelemetryEbpf is `telemetry_ebpf` of the provider block: eBPF tracing of the machine's services (OBI); it needs Telemetry.
	TelemetryEbpf *bool `json:"telemetry_ebpf,omitempty"`
	// AutoSignIn is `auto_sign_in` of the provider block: false turns a Windows machine's console sign-in off.
	AutoSignIn *bool `json:"auto_sign_in,omitempty"`
	// AgentAutoUpdate is `agent_auto_update` of the provider block: false stops the daemon from replacing this machine's old guest agent by itself.
	AgentAutoUpdate *bool `json:"agent_auto_update,omitempty"`
	// Isolation is `isolation` of the provider block ("none", "peers", "alone"; empty when it says nothing) and Egress its
	// `egress` ("none" is all this version has).
	Isolation string `json:"isolation,omitempty"`
	Egress    string `json:"egress,omitempty"`
	// PeerNetwork is `peer_network` of the provider block ("filtered", "routed" or "open"; empty when it says nothing): how the machines of
	// an environment on isolation peers stand toward each other.
	PeerNetwork string `json:"peer_network,omitempty"`
	// PeerDefault is `peer_default` ("allow" or "deny"), and PeerRules the `peer_rules` of the provider block: the rules between the machines of a routed
	// environment, as written (the mapping reads the strings).
	PeerDefault string     `json:"peer_default,omitempty"`
	PeerRules   []PeerRule `json:"peer_rules,omitempty"`
	// EgressProxyPort, EgressAsk and EgressRules are `egress_proxy_port`, `egress_ask`, and the rules of `egress_allow` and
	// `egress_deny` of the provider block.
	EgressProxyPort *int `json:"egress_proxy_port,omitempty"`
	// EgressBytesPerSecond is `egress_bytes_per_second`: the most the machine may carry through the host, in each direction.
	EgressBytesPerSecond *int64       `json:"egress_bytes_per_second,omitempty"`
	EgressAsk            *bool        `json:"egress_ask,omitempty"`
	EgressRules          []EgressRule `json:"egress_rules,omitempty"`
	// Volumes are the volumes of `volume` in the provider block: this machine is a member of each.
	Volumes []Volume `json:"volumes,omitempty"`
	// Parameters are the `parameter` lines of the provider block: the answers for what the machine's box asks for, in the order written.
	Parameters []Parameter `json:"parameters,omitempty"`
	// SSHAgent is `ssh_agent` of the provider block: what the machine's forwarded SSH agent may do (with ssh.forward_agent).
	SSHAgent *SSHAgent `json:"ssh_agent,omitempty"`
	// MCP is `mcp` of the provider block (the machine's MCP endpoint is on); Introspection is `introspection`: what the machine's AI agent
	// asks to use of the host's MCP tools (requests, which a person adopts).
	MCP           *bool                  `json:"mcp,omitempty"`
	Introspection []IntrospectionRequest `json:"introspection,omitempty"`
	// Certificates is `certificates` of the provider block: the machine wants to hold certificates for its own names and for Names besides (a
	// request, which a person adopts).
	Certificates *CertificatesRequest `json:"certificates,omitempty"`
	// Gossip is `gossip` of the provider block: how the machine reaches the environment's Gossip repository (transport https or mount).
	Gossip *GossipRequest `json:"gossip,omitempty"`
	// TailnetFunnel is `tailnet_funnel` of the provider block: the machine asks for its ports to be public through Tailscale Funnel (an ask,
	// which a person allows by typing the public address; docs/tailscale.md).
	TailnetFunnel []TailnetFunnelRequest `json:"tailnet_funnel,omitempty"`
	// USB is the `usb` lines of the provider block: host USB devices the machine is to have (the daemon takes them only under usb.spec: honor).
	USB          []USBDevice       `json:"usb,omitempty"`
	VM           *bool             `json:"vm,omitempty"` // provider block: type = "vm" or "container"
	IncusConfig  map[string]string `json:"incus_config,omitempty"`
	SSH          SSH               `json:"ssh"`
	Networks     []Network         `json:"networks,omitempty"`
	Folders      []Folder          `json:"folders,omitempty"`
	Provisioners []Provisioner     `json:"provisioners,omitempty"`
	Triggers     []Trigger         `json:"triggers,omitempty"`
}

// Parameter is a `parameter` line of the provider block: the name and where the answer comes from. This package records; the CLI reads an
// environment variable or a file when it maps the Vagrantfile (a Vagrantfile is read where it is kept, and the value is not text of it).
type Parameter struct {
	Name string `json:"name"`
	// Value is the answer written as text; nil when it is read from the environment or a file.
	Value *string `json:"value,omitempty"`
	// FromEnv is the environment variable (`from_env:`, or `ENV["NAME"]` as the value); FromFile a file of the project (`from_file:`) and
	// Encoding what its content is given as ("base64", or empty for UTF-8 text).
	FromEnv  string `json:"from_env,omitempty"`
	FromFile string `json:"from_file,omitempty"`
	Encoding string `json:"encoding,omitempty"`
	// Line is where the Vagrantfile says it.
	Line int `json:"line,omitempty"`
}

// SSHAgent is the hash that `ssh_agent` takes: keys (fingerprints), hosts (known_hosts-style entries or bare names), confirm
// ("each" or "never") and source ("any", "cli" or "daemon"). Everything is as written.
type SSHAgent struct {
	Keys    []string `json:"keys,omitempty"`
	Hosts   []string `json:"hosts,omitempty"`
	Confirm string   `json:"confirm,omitempty"`
	Source  string   `json:"source,omitempty"`
}

// TailnetFunnelRequest is one entry of `tailnet_funnel`: a public port (443, 8443 or 10000) and the machine's port it reaches.
type TailnetFunnelRequest struct {
	PublicPort  int `json:"public_port"`
	MachinePort int `json:"machine_port"`
}

// GossipRequest is `gossip`: the transport the machine asks for, and what its agent gathers and when.
type GossipRequest struct {
	Transport string `json:"transport,omitempty"`
	// Gather is "manual" or "interval"; Interval the seconds between gathers of "interval".
	Gather   string `json:"gather,omitempty"`
	Interval int    `json:"interval_seconds,omitempty"`
	// Paths are the working trees to gather, and Notes the notes sources of their own.
	Paths []GossipPathRequest  `json:"paths,omitempty"`
	Notes []GossipNotesRequest `json:"notes,omitempty"`
}

// GossipPathRequest is one tree of `gossip` paths.
type GossipPathRequest struct {
	Path    string   `json:"path"`
	Name    string   `json:"name,omitempty"`
	Notes   []string `json:"notes,omitempty"`
	Private []string `json:"private,omitempty"`
}

// GossipNotesRequest is one notes source of `gossip` notes.
type GossipNotesRequest struct {
	Path    string `json:"path"`
	Name    string `json:"name"`
	Private bool   `json:"private,omitempty"`
}

// CertificatesRequest is `certificates`: the names the machine wants to hold certificates for besides its own.
type CertificatesRequest struct {
	Names []string `json:"names"`
}

// IntrospectionRequest is one entry of `introspection`: a tool or group, a scope (empty: self) and, for "machines", their names. Everything
// is as written; the daemon judges it.
type IntrospectionRequest struct {
	Tool     string   `json:"tool"`
	Scope    string   `json:"scope,omitempty"`
	Machines []string `json:"machines,omitempty"`
}

type SSH struct {
	Username     string   `json:"username,omitempty"`
	ForwardAgent bool     `json:"forward_agent,omitempty"`
	ForwardX11   bool     `json:"forward_x11,omitempty"`
	Shell        string   `json:"shell,omitempty"`
	ExtraArgs    []string `json:"extra_args,omitempty"`
}

// Network has Kind "forwarded_port" or "private_network".
type Network struct {
	Kind        string `json:"kind"`
	ID          string `json:"id,omitempty"`
	Guest       int    `json:"guest,omitempty"`
	Host        int    `json:"host,omitempty"`
	HostIP      string `json:"host_ip,omitempty"`
	GuestIP     string `json:"guest_ip,omitempty"`
	Protocol    string `json:"protocol,omitempty"`
	AutoCorrect bool   `json:"auto_correct,omitempty"`
	IP          string `json:"ip,omitempty"` // empty: DHCP
	Netmask     string `json:"netmask,omitempty"`
	AutoConfig  *bool  `json:"auto_config,omitempty"`
	Line        int    `json:"line"`
}

// Folder is a synced folder. The default "." on "/vagrant" is listed like any
// other, and disabled folders are listed with Disabled set.
type Folder struct {
	Host         string   `json:"host"` // as written: may be relative or start with ~
	Guest        string   `json:"guest"`
	ID           string   `json:"id,omitempty"`
	Type         string   `json:"type,omitempty"` // "", "rsync", "nfs", ...
	Create       bool     `json:"create,omitempty"`
	Disabled     bool     `json:"disabled,omitempty"`
	Owner        string   `json:"owner,omitempty"`
	Group        string   `json:"group,omitempty"`
	MountOptions []string `json:"mount_options,omitempty"`
	// Options are the settings of a synced folder type that have no field here,
	// as written: rsync__exclude, nfs_version, smb_username and so on.
	Options map[string]any `json:"options,omitempty"`
	Line    int            `json:"line"`
}

// Provisioner keeps its options as written in Options; Type is "shell",
// "file", "ansible_local", "ansible" or another name that the CLI refuses.
type Provisioner struct {
	Type    string         `json:"type"`
	Name    string         `json:"name,omitempty"` // empty when unnamed
	Run     string         `json:"run,omitempty"`  // "once", "always", "never"
	Before  string         `json:"before,omitempty"`
	After   string         `json:"after,omitempty"`
	Options map[string]any `json:"options,omitempty"`
	Line    int            `json:"line"`
}

// Trigger is a config.trigger block. Its Ruby blocks can't be run later, when
// the Ruby process is gone, so those are reported as Problems.
type Trigger struct {
	When    string   `json:"when"` // "before" or "after"
	Actions []string `json:"actions"`
	Name    string   `json:"name,omitempty"`
	Info    string   `json:"info,omitempty"`
	Warn    string   `json:"warn,omitempty"`
	Type    string   `json:"type,omitempty"`     // "action", "command" or "hook"; "" is a machine trigger
	OnError string   `json:"on_error,omitempty"` // "halt" (default) or "continue"
	// OnlyOn has machine names; a regular expression of the Vagrantfile is
	// already expanded to the names of the machines that it matches.
	OnlyOn    []string       `json:"only_on,omitempty"`
	Ignore    []string       `json:"ignore,omitempty"`
	ExitCodes []int          `json:"exit_codes,omitempty"`
	Abort     *int           `json:"abort,omitempty"`
	Run       map[string]any `json:"run,omitempty"`        // on the host: inline or path, args, env
	RunRemote map[string]any `json:"run_remote,omitempty"` // in the guest: shell provisioner options
	Line      int            `json:"line"`
}

// USBDevice is a line of `usb`: the ids as written (lower-cased) and an optional serial number.
type USBDevice struct {
	VendorID  string `json:"vendor_id"`
	ProductID string `json:"product_id"`
	Serial    string `json:"serial,omitempty"`
	Line      int    `json:"line,omitempty"`
}

// PeerRule is a rule of `peer_rules`: a string of the grammar of `wei peers allow` in Rule ("web -> db:5432"), or the parts of a hash. Action is allow
// for a string (a hash says its own).
type PeerRule struct {
	Action string   `json:"action"`
	Rule   string   `json:"rule,omitempty"`
	From   string   `json:"from,omitempty"`
	To     string   `json:"to,omitempty"`
	Proto  string   `json:"proto,omitempty"`
	Ports  []string `json:"ports,omitempty"`
	Line   int      `json:"line,omitempty"`
}

// EgressRule is a rule of `egress_allow` or `egress_deny`.
type EgressRule struct {
	Action       string   `json:"action"`
	Host         string   `json:"host"`
	Proto        string   `json:"proto,omitempty"`
	Ports        []int    `json:"ports,omitempty"`
	Protocol     string   `json:"protocol,omitempty"`
	ECH          string   `json:"ech,omitempty"`
	Methods      []string `json:"methods,omitempty"`
	PathPrefixes []string `json:"path_prefixes,omitempty"`
	Inspect      bool     `json:"inspect,omitempty"`
	ClientCert   string   `json:"client_cert,omitempty"`
	During       string   `json:"during,omitempty"`
	ExpiresIn    int      `json:"expires_in,omitempty"`
	UntilStop    bool     `json:"until_stop,omitempty"`
	Line         int      `json:"line,omitempty"`
}

// Volume is a `volume` of the provider block: the machine is a member of the environment's volume of that name, and says what it
// wants of the volume (every machine that names it must say the same size and kind).
type Volume struct {
	Name   string `json:"name"`
	Kind   string `json:"kind,omitempty"`
	Size   int64  `json:"size,omitempty"`
	Path   string `json:"path,omitempty"`
	Access string `json:"access,omitempty"`
	Mount  string `json:"mount,omitempty"`
	Owner  string `json:"owner,omitempty"`
	Mode   string `json:"mode,omitempty"`
	// Files are the files of a config volume: the name in the volume and the project file it is read from.
	Files map[string]string `json:"files,omitempty"`
	// Members are the machines of a `config.volume`, by name or pattern (a provider block's volume is the machine's own).
	Members []string `json:"members,omitempty"`
	Line    int      `json:"line,omitempty"`
}

// WeiPlugin is an entry of `config.wei.plugins`: a plugin of the daemon by its name, or a third-party package by the digest of its file (and, as a hint
// for a person, where it can be had: it is never fetched).
type WeiPlugin struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256,omitempty"`
	URL    string `json:"url,omitempty"`
}

// WeiGossipRemote is an entry of `config.wei.gossip.remotes`. The field names are the API's (api.GossipRemoteSpec); whether the address, the name and the
// rules are allowed is for api.EnvironmentGossipErrors to say.
type WeiGossipRemote struct {
	Name  string              `json:"name"`
	URL   string              `json:"url"`
	Fetch *WeiGossipFetch     `json:"fetch,omitempty"`
	Push  []WeiGossipPushRule `json:"push,omitempty"`
}

// WeiGossipFetch is `fetch` of a remote: given, it is on (unless it says enabled: false).
type WeiGossipFetch struct {
	Enabled      bool `json:"enabled"`
	EverySeconds int  `json:"every_seconds,omitempty"`
}

// WeiGossipPushRule is one rule of a remote's `push` policy, with the API's field names (api.GossipPushRule).
type WeiGossipPushRule struct {
	From      string              `json:"from,omitempty"`
	Machine   string              `json:"machine,omitempty"`
	Label     string              `json:"label,omitempty"`
	Kind      string              `json:"kind,omitempty"`
	To        string              `json:"to,omitempty"`
	Where     *WeiGossipPushWhere `json:"where,omitempty"`
	Action    string              `json:"action,omitempty"`
	Protected string              `json:"protected,omitempty"`
	Sign      string              `json:"sign,omitempty"`
	Key       string              `json:"key,omitempty"`
	Override  string              `json:"override,omitempty"`
	Rate      int                 `json:"rate,omitempty"`
}

// WeiGossipPushWhere are the bounds of a push rule (api.GossipPushWhere).
type WeiGossipPushWhere struct {
	Commits int   `json:"commits,omitempty"`
	Files   int   `json:"files,omitempty"`
	Bytes   int64 `json:"bytes,omitempty"`
	FF      bool  `json:"ff,omitempty"`
}
