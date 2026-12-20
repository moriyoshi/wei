// Package api holds the Go types of the provisioning API contract in
// openapi.yaml, which is authoritative. Request types decode strictly and
// validate everything (see validate.go); response types are plain data.
//
// Defaults are applied when decoding, so a decoded value is complete. Types
// whose defaults are not the Go zero value have New* constructors: build
// requests with them, otherwise a Go false would travel as an explicit
// "autostart": false instead of the contract's default of true.
package api

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Version is the API version string reported by GET /.
const Version = "1.0"

// Constrained string types. The validator attaches the contract's pattern to
// the type itself (see typeConstraints), so every field and slice element of
// that type is checked the same way.
type (
	// Name names an environment, machine or snapshot.
	Name string
	// BoxName is an Incus image or the name of an added box.
	BoxName string
	// UploadID is the SHA-256 of an upload's content, in lower-case hex.
	UploadID string
	// GuestPath is an absolute path inside a machine.
	GuestPath string
	// HostPath is an absolute path on the daemon's host.
	HostPath string
	// ProvisionerName is unique within a machine.
	ProvisionerName string
)

// Enumerations.
type (
	MachineType   string
	ProtocolName  string
	RunPolicy     string
	ProvisionMode string
	MachineState  string
	ProvStatus    string
	OpStatus      string
	OpAction      string
	EventKind     string
	StateKind     string
	OutputStream  string
)

const (
	MachineContainer MachineType = "container"
	MachineVM        MachineType = "vm"

	ProtocolTCP ProtocolName = "tcp"
	ProtocolUDP ProtocolName = "udp"

	RunOnce   RunPolicy = "once"
	RunAlways RunPolicy = "always"
	RunNever  RunPolicy = "never"

	ProvisionAuto   ProvisionMode = "auto"
	ProvisionAlways ProvisionMode = "always"
	ProvisionNever  ProvisionMode = "never"

	StateNotCreated MachineState = "not_created"
	StateRunning    MachineState = "running"
	StatePoweroff   MachineState = "poweroff"
	StateSaved      MachineState = "saved"
	StateError      MachineState = "error"

	ProvPending   ProvStatus = "pending"
	ProvRunning   ProvStatus = "running"
	ProvSucceeded ProvStatus = "succeeded"
	ProvFailed    ProvStatus = "failed"
	ProvCancelled ProvStatus = "cancelled"

	OpRunning   OpStatus = "running"
	OpSucceeded OpStatus = "succeeded"
	OpFailed    OpStatus = "failed"
	OpCancelled OpStatus = "cancelled"

	ActionUp              OpAction = "up"
	ActionHalt            OpAction = "halt"
	ActionReload          OpAction = "reload"
	ActionSuspend         OpAction = "suspend"
	ActionResume          OpAction = "resume"
	ActionDestroy         OpAction = "destroy"
	ActionProvision       OpAction = "provision"
	ActionUpload          OpAction = "upload"
	ActionPackage         OpAction = "package"
	ActionSnapshotSave    OpAction = "snapshot_save"
	ActionSnapshotRestore OpAction = "snapshot_restore"
	ActionSnapshotDelete  OpAction = "snapshot_delete"
	ActionBoxAdd          OpAction = "box_add"
	ActionBoxRemove       OpAction = "box_remove"
	// ActionBoxCreate builds a box: a Windows box from an installation ISO, or a box of the catalog.
	ActionBoxCreate OpAction = "box_create"
	// ActionDesktopInstallDeps installs what the desktop is missing.
	ActionDesktopInstallDeps OpAction = "desktop_install_deps"
	// ActionAppRestart restarts the application of a machine made from a box that knows its launcher (POST .../:restart-app).
	ActionAppRestart OpAction = "app_restart"

	EventStep     EventKind = "step"
	EventProgress EventKind = "progress"
	EventOutput   EventKind = "output"
	EventDone     EventKind = "done"

	StateKindSnapshot           StateKind = "snapshot"
	StateKindEnvironment        StateKind = "environment"
	StateKindEnvironmentRemoved StateKind = "environment_removed"
	StateKindOperation          StateKind = "operation"
	StateKindBoxes              StateKind = "boxes"
	StateKindServer             StateKind = "server"
	StateKindTailnet            StateKind = "tailnet"
	StateKindEgress             StateKind = "egress"
	StateKindSSHAgent           StateKind = "ssh_agent"
	StateKindIntrospection      StateKind = "introspection"
	StateKindVolumes            StateKind = "volumes"
	StateKindPlugins            StateKind = "plugins"
	StateKindChanges            StateKind = "changes"

	StreamStdout OutputStream = "stdout"
	StreamStderr OutputStream = "stderr"
)

// --- Envelope -------------------------------------------------------------

// SyncEnvelope is the Incus response envelope for successful responses.
type SyncEnvelope struct {
	Type       string          `json:"type"`
	Status     string          `json:"status"`
	StatusCode int             `json:"status_code"`
	Metadata   json.RawMessage `json:"metadata,omitempty"`
}

// ErrorEnvelope is the Incus response envelope for errors.
type ErrorEnvelope struct {
	Type      string         `json:"type"`
	Error     string         `json:"error"`
	ErrorCode int            `json:"error_code"`
	Metadata  *ErrorMetadata `json:"metadata,omitempty"`
}

// ErrorMetadata carries the machine-readable part of an error.
type ErrorMetadata struct {
	// Fields lists the fields at fault, for 400.
	Fields FieldErrors `json:"fields,omitempty"`
	// Operation is the operation that holds the machine, for 409.
	Operation string `json:"operation,omitempty"`
	// Code is a machine-readable reason (ErrorCode*), for the errors that
	// have one.
	Code string `json:"code,omitempty"`
	// Received is how many bytes of an upload in pieces the daemon has, for
	// CodeUploadOffset: the next piece starts there.
	Received *int64 `json:"received,omitempty"`
	// Pending is, for CodeAlreadyDecided, the question as it stands: its decision, scope and decided_by are the answer taken first.
	Pending *EgressPending `json:"pending,omitempty"`
}

// Error codes in ErrorMetadata.Code.
const (
	// CodeScreenInUse: the machine's console is open elsewhere (409).
	CodeScreenInUse = "screen_in_use"
	// CodeScreenUnavailable: the screen can't be opened in the machine's
	// state (409).
	CodeScreenUnavailable = "screen_unavailable"
	// CodeLogStoreUnavailable: the program that keeps the logs is not running or does
	// not answer (`503`). The machines' journals keep what they write meanwhile.
	CodeLogStoreUnavailable = "log_store_unavailable"
	// CodeScreenNotHeld: a watch was asked for and no AI client holds the
	// screen (409).
	CodeScreenNotHeld = "screen_not_held"
	// CodeScreenWatchersFull: the screen has the most watchers it allows, or
	// the daemon the most watches (409).
	CodeScreenWatchersFull = "screen_watchers_full"
	// CodeUserBusy: a person is moving or resizing a window with the pointer
	// (409).
	CodeUserBusy = "user_busy"
	// CodeNoSession: a desktop runs but nobody is signed in (409).
	CodeNoSession = "no_session"
	// CodeSecureDesktop: the desktop shows a screen no program may touch (409).
	CodeSecureDesktop = "secure_desktop"
	// CodeTooManyTerminals: the limit of kept web terminals is reached (409).
	CodeTooManyTerminals = "too_many_terminals"
	// CodeTailnetOff: the Tailscale feature is not turned on in the daemon's
	// configuration (409).
	CodeTailnetOff = "tailnet_off"
	// CodeTailnetLocked: the daemon's configuration file settles whether the Tailscale
	// feature is on (tailscale.enabled), so the API does not change it.
	CodeTailnetLocked = "tailnet_locked"
	// CodeMachineNotCreated: the machine has not been made yet (409).
	CodeMachineNotCreated = "machine_not_created"
	// CodeInsecureOrigin: the request came over plain http at an address that is not loopback; a secret is not taken there (403).
	CodeInsecureOrigin = "insecure_origin"
	// CodeTooManyAttempts: the same kind of attempt was made too often (429).
	CodeTooManyAttempts = "too_many_attempts"
	// CodeNoSignIn: the machine has no console sign-in password to give: not a Windows machine, or none was set (409).
	CodeNoSignIn = "no_sign_in"
	// CodeTerminalOpen: a terminal is open on a Windows machine, and replacing its guest agent may end it (409). Said again with force.
	CodeTerminalOpen = "terminal_open"
	// CodeProgramAway: the host program that keeps the keys is not running, or did not answer in time (503).
	CodeProgramAway = "program_away"
	// CodeUploadOffset: a piece of an upload in pieces came at an offset that
	// isn't the next one; the error's session field tells where to go on (409).
	CodeUploadOffset = "upload_offset"
	// CodeUploadLimit: too many upload sessions, or too many bytes in them (429).
	CodeUploadLimit = "upload_limit"
	// CodeNoSpace: not enough free disk space (507).
	CodeNoSpace = "no_space"
	// CodeISORefused: the file isn't an installation ISO we can use; the message says why (422).
	CodeISORefused = "iso_refused"
	// CodeLicenceNotAccepted: the licence wasn't accepted, or the hash isn't that of the text shown (400).
	CodeLicenceNotAccepted = "licence_not_accepted"
)

// FieldError names one invalid field by JSON pointer.
type FieldError struct {
	Pointer string `json:"pointer"`
	Reason  string `json:"reason"`
	// Code, when there is one, names the kind of refusal (egress_refused_destination, egress_cap, isolation_forced).
	Code string `json:"code,omitempty"`
}

// FieldErrors is a list of problems with a request.
type FieldErrors []FieldError

func (e FieldErrors) Error() string {
	parts := make([]string, len(e))
	for i, f := range e {
		p := f.Pointer
		if p == "" {
			p = "(body)"
		}
		parts[i] = p + ": " + f.Reason
	}
	return strings.Join(parts, "; ")
}

// --- Spec -----------------------------------------------------------------

// EnvironmentSpec is the resolved Vagrantfile.
type EnvironmentSpec struct {
	// ProjectPath and Owner are only needed by machines with synced folders.
	// An environment launched from a box has no project folder, so an empty
	// ProjectPath means "none": nothing may treat it as a path.
	ProjectPath HostPath `json:"project_path,omitempty"`
	// Owner is DefaultOwner when the request left it out, never root: a
	// machine without synced folders ignores it, and root would make the SSH
	// user try to take root's ids if folders were added later.
	Owner    Owner         `json:"owner"`
	Machines []MachineSpec `json:"machines" api:"required,minitems=1"`
	// HostSteps are triggers and provisioners only the CLI can run.
	HostSteps []HostStep `json:"host_steps,omitempty"`
	// Volumes are the environment's volumes that the Vagrantfile declares (docs/volumes.md).
	Volumes []VolumeSpec `json:"volumes,omitempty"`
	// Plugins are the plugins the Vagrantfile depends on (`config.wei.plugins`, docs/plugins.md). They are proposals: a person turns a plugin
	// on after reading what it requires, and a Vagrantfile never does it. A name is a plugin the daemon ships; an object {name, sha256, url} proposes a
	// third-party package by its digest (the url is only said, never fetched). A plugin's settings are not in a Vagrantfile.
	Plugins []PluginRef `json:"plugins,omitempty"`
	// Gossip is what the Vagrantfile says of the environment's Gossip repository (`config.wei.gossip.remotes`): remotes it proposes. They are proposals
	// too: nothing of them is in force until a person confirms them (docs/gossip.md).
	Gossip *EnvironmentGossipSpec `json:"gossip,omitempty"`

	// ownerAbsent records that the JSON had no owner, which synced folders
	// don't allow. It is lost by marshalling, which always writes the owner.
	ownerAbsent bool
}

// DefaultOwner is the owner of synced files when a spec doesn't say. It is the
// first regular user's ID on most Linux hosts, and never root.
var DefaultOwner = Owner{UID: 1000, GID: 1000}

// UnmarshalJSON gives an absent owner the default.
func (s *EnvironmentSpec) UnmarshalJSON(b []byte) error {
	type plain EnvironmentSpec
	var probe struct {
		Owner json.RawMessage `json:"owner"`
	}
	_ = json.Unmarshal(b, &probe) // a malformed body fails below
	q := plain{Owner: DefaultOwner}
	if err := json.Unmarshal(b, &q); err != nil {
		return err
	}
	*s = EnvironmentSpec(q)
	s.ownerAbsent = len(probe.Owner) == 0
	return nil
}

// Owner is the host user who owns synced files.
type Owner struct {
	UID int `json:"uid" api:"required,min=0"`
	GID int `json:"gid" api:"required,min=0"`
}

// HostStep describes work the CLI does itself.
type HostStep struct {
	Machine     Name   `json:"machine,omitempty"`
	Description string `json:"description" api:"required,minlen=1,maxlen=1024"`
}

// MachineSpec is one machine.
type MachineSpec struct {
	Name       Name        `json:"name" api:"required"`
	Box        BoxName     `json:"box" api:"required,minlen=1,maxlen=255"`
	BoxVersion string      `json:"box_version,omitempty" api:"maxlen=64"`
	Type       MachineType `json:"type,omitempty"`
	Hostname   string      `json:"hostname,omitempty" api:"maxlen=253,pattern=hostname"`
	Primary    bool        `json:"primary,omitempty"`
	Autostart  bool        `json:"autostart"`
	// Logs: keep the machine's journal. nil is "not said": a person's choice
	// (LogSettings) or the default, off, applies.
	Logs *bool `json:"logs,omitempty"`
	// Telemetry: take the OpenTelemetry (logs, traces, metrics) that applications in the machine send to
	// 127.0.0.1:4318. nil is "not said": a person's choice (TelemetrySettings) or the default, off, applies.
	Telemetry *bool `json:"telemetry,omitempty"`
	// TelemetryEbpf: trace the machine's HTTP and gRPC services with OpenTelemetry eBPF Instrumentation (OBI). It needs
	// Telemetry true. nil is "not said": a person's choice (setMachineTelemetryEbpf) or the default, off, applies.
	TelemetryEbpf *bool `json:"telemetry_ebpf,omitempty"`
	// AutoSignIn: a Windows machine's user is signed in on the console at boot (the default when nil). Only a
	// Windows machine (config.vm.guest = :windows) may say it.
	AutoSignIn *bool `json:"auto_sign_in,omitempty"`
	// AgentAutoUpdate: whether the daemon replaces this machine's old guest agent by itself. nil is the daemon's setting
	// (agent.auto_update, on by default).
	AgentAutoUpdate *bool `json:"agent_auto_update,omitempty"`
	// Egress: how isolated the machine's network is (EgressSpec). nil is "not said": isolation none, or what the
	// daemon forces (egress.force_isolation).
	Egress *EgressSpec `json:"egress,omitempty"`
	// Introspection: whether the machine has the guest agent's MCP endpoint, and the grants its Vagrantfile asks for (IntrospectionSpec).
	Introspection *IntrospectionSpec `json:"introspection,omitempty"`
	// Certificates: whether the machine wants to hold certificates for the names it owns, and the names it wants besides (CertificatesSpec). A proposal.
	Certificates *CertificatesSpec `json:"certificates,omitempty"`
	// Gossip: how the machine reaches the environment's Gossip repository (GossipSpec). Absent: https.
	Gossip *GossipSpec `json:"gossip,omitempty"`
	// Tailnet: what the Vagrantfile asks of the tailnet (TailnetSpec): asks for Funnel, which wait for a person. It never makes the machine a member.
	Tailnet *TailnetSpec `json:"tailnet,omitempty"`
	// USB lists the host's USB devices the Vagrantfile wishes the machine to have (USBSpec). The daemon takes them only when its
	// usb.spec is honor; otherwise a spec with an entry is refused (USBSpecErrors). Changing the list does not make the machine out of date.
	USB                []USBSpec         `json:"usb,omitempty"`
	CPUs               int               `json:"cpus,omitempty" api:"min=1,max=4096"`
	MemoryMiB          int               `json:"memory_mib,omitempty" api:"min=64,max=67108864"`
	DiskGiB            int               `json:"disk_gib,omitempty" api:"min=1,max=1048576"`
	BootTimeoutSeconds int               `json:"boot_timeout_seconds,omitempty" api:"min=1,max=86400"`
	SSH                SSHSpec           `json:"ssh"`
	Networks           []NetworkSpec     `json:"networks,omitempty"`
	SyncedFolders      []SyncedFolder    `json:"synced_folders,omitempty"`
	Provisioners       []ProvisionerSpec `json:"provisioners,omitempty"`
	IncusConfig        map[string]string `json:"incus_config,omitempty" api:"keypattern=incuskey,elemmaxlen=8192"`
	// Parameters are the answers a box asks for (`i.parameter "database", "shop"`); the box's entry declares which it has (Parameter), and the
	// daemon checks each answer against it. `password` of a service is a fixed password: it goes into the machine's credentials volume and
	// is never returned (Redacted). An answer is the value as a string, at most MaxParameterValue characters.
	Parameters map[string]string `json:"parameters,omitempty" api:"keypattern=parameter,elemmaxlen=5464"`
}

// Isolation says how much of the host's network a machine has (EgressSpec.Isolation). The values are ordered:
// each says more than the one before.
type Isolation string

// The isolation levels.
const (
	// IsolationNone: the profile's network card, as ever.
	IsolationNone Isolation = "none"
	// IsolationPeers: a card on a bridge of the environment's own that the host does not answer on, shared with the
	// environment's other isolated machines.
	IsolationPeers Isolation = "peers"
	// IsolationAlone: no network card at all.
	IsolationAlone Isolation = "alone"
)

// Rank orders the levels (none 0, peers 1, alone 2); an unknown or empty one is 0.
func (i Isolation) Rank() int {
	switch i {
	case IsolationPeers:
		return 1
	case IsolationAlone:
		return 2
	}
	return 0
}

// EgressVia is how an isolated machine may reach the internet.
type EgressVia string

// The ways out (docs/egress.md). When a spec does not say, `peers` has EgressTransparent and `alone` has EgressProxy.
const (
	EgressProxy       EgressVia = "proxy"
	EgressTransparent EgressVia = "transparent"
	EgressNone        EgressVia = "none"
)

// PeerNetwork is how the machines of an environment's isolated network stand toward one another (EgressSpec.PeerNetwork;
// .agents/docs/design/peers-isolation.md). One level for the whole environment: the machines share a bridge.
type PeerNetwork string

// The levels of the peers' network. When a spec does not say, `peers` has PeerFiltered.
const (
	// PeerFiltered: the host pins what each machine's port may send (its own MAC and address, ARP and IPv4 only, no DHCP server, no
	// router advertisement), so that a machine cannot pass for a peer or for the gateway. The machines still share one Ethernet segment
	// and reach each other's ports directly.
	PeerFiltered PeerNetwork = "filtered"
	// PeerRouted: everything filtered does, and no frame goes from one machine to another (the ports are isolated from each other); the host
	// routes between them, and its firewall can say which machine reaches which. Opt-in.
	PeerRouted PeerNetwork = "routed"
	// PeerOpen: one unfiltered segment, as the first version had it: a machine can spoof, poison and redirect its peers.
	PeerOpen PeerNetwork = "open"
)

// EgressSpec is the machine's `egress` object.
type EgressSpec struct {
	Isolation Isolation `json:"isolation,omitempty"`
	Via       EgressVia `json:"via,omitempty"`
	// PeerNetwork is how the machines of the environment stand toward each other, for isolation peers (default filtered).
	PeerNetwork PeerNetwork `json:"peer_network,omitempty"`
	// ProxyPort is the loopback port of the proxy in the machine (default 3128).
	ProxyPort int `json:"proxy_port,omitempty" api:"min=1024,max=65535"`
	// BytesPerSecond is the most the machine may carry through the host, in each direction, for all its connections: a token
	// bucket in the relay (the daemon's egress.limits.bytes_per_second applies too, and the lower holds). 0: the project says none.
	BytesPerSecond int64 `json:"bytes_per_second,omitempty" api:"min=1024,max=1099511627776"`
	// Ask: false means nobody is asked about a destination no rule covers: it is refused (a CI run). nil is true.
	Ask *bool `json:"ask,omitempty"`
	// Allow lists destinations (and denials) the project says; the daemon honours them within its cap (egress.spec_rules).
	Allow []EgressRuleSpec `json:"allow,omitempty"`
	// PeerDefault is `deny` when the project makes the environment's routed peers restricted (only what an allow rule says); `allow` or empty says nothing.
	PeerDefault string `json:"peer_default,omitempty" api:"enum=allow|deny"`
	// PeerRules are the rules between the machines of the environment that this machine's block lists (routed peers only).
	PeerRules []PeerRuleRequest `json:"peer_rules,omitempty" api:"maxitems=200"`
}

// EffectiveIsolation is the level a spec asks for: its own, or none.
func (m MachineSpec) EffectiveIsolation() Isolation {
	if m.Egress == nil || m.Egress.Isolation == "" {
		return IsolationNone
	}
	return m.Egress.Isolation
}

// EffectiveVia is the way out the machine has: the one it says, or the default of its isolation (transparent for peers, which
// have a card to carry it, and the proxy for alone, which have none); none for a machine that is not isolated.
func (m MachineSpec) EffectiveVia() EgressVia {
	iso := m.EffectiveIsolation()
	switch {
	case iso == IsolationNone:
		return EgressNone
	case m.Egress != nil && m.Egress.Via != "":
		return m.Egress.Via
	case iso == IsolationPeers:
		return EgressTransparent
	}
	return EgressProxy
}

// EffectivePeerNetwork is the level of the peers' network the machine has: its own, or filtered (the default of peers); empty for a
// machine that is not on an isolated network of peers.
func (m MachineSpec) EffectivePeerNetwork() PeerNetwork {
	switch {
	case m.EffectiveIsolation() != IsolationPeers:
		return ""
	case m.Egress != nil && m.Egress.PeerNetwork != "":
		return m.Egress.PeerNetwork
	}
	return PeerFiltered
}

// ViaIsDefault says that the way out is the default of the isolation, not what the spec said.
func (m MachineSpec) ViaIsDefault() bool {
	return m.EffectiveIsolation() != IsolationNone && (m.Egress == nil || m.Egress.Via == "")
}

// Default values that aren't the Go zero value.
const (
	DefaultBootTimeoutSeconds = 300
	DefaultSSHUser            = "vagrant"
	DefaultPrefixLength       = 24
)

// NewMachineSpec returns a machine with the contract's defaults.
func NewMachineSpec(name Name, box BoxName) MachineSpec {
	return MachineSpec{
		Name: name, Box: box, Type: MachineContainer, Autostart: true,
		BootTimeoutSeconds: DefaultBootTimeoutSeconds,
		SSH:                SSHSpec{User: DefaultSSHUser},
	}
}

// UnmarshalJSON applies defaults before decoding, so absent fields keep them.
func (m *MachineSpec) UnmarshalJSON(b []byte) error {
	type plain MachineSpec
	p := plain(NewMachineSpec("", ""))
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*m = MachineSpec(p)
	return nil
}

// SSHSpec configures SSH access.
type SSHSpec struct {
	User         string `json:"user,omitempty" api:"pattern=sshuser"`
	ForwardAgent bool   `json:"forward_agent,omitempty"`
	// Agent is the policy of the forwarded agent (docs/ssh-agent.md); it needs ForwardAgent.
	Agent          *SSHAgentSpec `json:"agent,omitempty"`
	AuthorizedKeys []string      `json:"authorized_keys,omitempty" api:"elemminlen=1,elemmaxlen=8192,elempattern=oneline"`
}

// UnmarshalJSON applies the default user.
func (s *SSHSpec) UnmarshalJSON(b []byte) error {
	type plain SSHSpec
	p := plain{User: DefaultSSHUser}
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*s = SSHSpec(p)
	return nil
}

// NetworkSpec is a forwarded port or a private network, chosen by `type`.
// Exactly one field is set.
type NetworkSpec struct {
	Forwarded *ForwardedPort
	Private   *PrivateNetwork
}

// Network type discriminators.
const (
	NetForwardedPort   = "forwarded_port"
	NetPrivateNetwork  = "private_network"
	ProvShell          = "shell"
	ProvFile           = "file"
	ProvAnsibleLocal   = "ansible_local"
	discriminatorField = "type"
)

// ForwardedPort maps a host port to a guest port.
type ForwardedPort struct {
	Type        string       `json:"type" api:"required,enum=forwarded_port"`
	ID          string       `json:"id,omitempty" api:"maxlen=128"`
	Guest       int          `json:"guest" api:"required,min=1,max=65535"`
	Host        int          `json:"host" api:"required,min=1,max=65535"`
	HostIP      string       `json:"host_ip,omitempty"`
	Protocol    ProtocolName `json:"protocol,omitempty"`
	AutoCorrect bool         `json:"auto_correct,omitempty"`
}

// PrivateNetwork attaches a machine to a managed bridge.
type PrivateNetwork struct {
	Type         string `json:"type" api:"required,enum=private_network"`
	IP           string `json:"ip,omitempty"`
	PrefixLength int    `json:"prefix_length,omitempty" api:"min=8,max=30"`
	AutoConfig   bool   `json:"auto_config"`
}

// NewPrivateNetwork returns a private network with the contract's defaults.
func NewPrivateNetwork(ip string) PrivateNetwork {
	return PrivateNetwork{Type: NetPrivateNetwork, IP: ip, PrefixLength: DefaultPrefixLength, AutoConfig: true}
}

// NewForwardedPort returns a TCP forwarded port.
func NewForwardedPort(guest, host int) ForwardedPort {
	return ForwardedPort{Type: NetForwardedPort, Guest: guest, Host: host, Protocol: ProtocolTCP}
}

// UnmarshalJSON applies defaults.
func (p *PrivateNetwork) UnmarshalJSON(b []byte) error {
	type plain PrivateNetwork
	q := plain(NewPrivateNetwork(""))
	if err := json.Unmarshal(b, &q); err != nil {
		return err
	}
	*p = PrivateNetwork(q)
	return nil
}

// UnmarshalJSON applies defaults.
func (p *ForwardedPort) UnmarshalJSON(b []byte) error {
	type plain ForwardedPort
	q := plain{Protocol: ProtocolTCP}
	if err := json.Unmarshal(b, &q); err != nil {
		return err
	}
	*p = ForwardedPort(q)
	return nil
}

func (NetworkSpec) variants() (string, map[string]any) {
	return discriminatorField, map[string]any{NetForwardedPort: ForwardedPort{}, NetPrivateNetwork: PrivateNetwork{}}
}

// MarshalJSON writes the set variant.
func (n NetworkSpec) MarshalJSON() ([]byte, error) {
	switch {
	case n.Forwarded != nil:
		f := *n.Forwarded
		f.Type = NetForwardedPort
		return json.Marshal(f)
	case n.Private != nil:
		p := *n.Private
		p.Type = NetPrivateNetwork
		return json.Marshal(p)
	}
	return nil, fmt.Errorf("api: empty NetworkSpec")
}

// UnmarshalJSON picks the variant by `type`.
func (n *NetworkSpec) UnmarshalJSON(b []byte) error {
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(b, &head); err != nil {
		return err
	}
	*n = NetworkSpec{}
	switch head.Type {
	case NetForwardedPort:
		n.Forwarded = new(ForwardedPort)
		return json.Unmarshal(b, n.Forwarded)
	case NetPrivateNetwork:
		n.Private = new(PrivateNetwork)
		return json.Unmarshal(b, n.Private)
	}
	return fmt.Errorf("api: unknown network type %q", head.Type)
}

// SyncedFolder shares a host folder with a machine.
type SyncedFolder struct {
	Host   HostPath  `json:"host" api:"required"`
	Guest  GuestPath `json:"guest" api:"required"`
	Create bool      `json:"create,omitempty"`
	// Optional lets a Windows machine start without the folder when its guest
	// agent can't mount it; the machine's Notes say so.
	Optional bool   `json:"optional,omitempty"`
	ReadOnly bool   `json:"read_only,omitempty"`
	Owner    string `json:"owner,omitempty" api:"pattern=username"`
	Group    string `json:"group,omitempty" api:"pattern=username"`
}

// ProvisionerSpec is a shell, file or ansible_local provisioner, chosen by
// `type`. Exactly one field is set.
type ProvisionerSpec struct {
	Shell   *ShellProvisioner
	File    *FileProvisioner
	Ansible *AnsibleLocalProvisioner
}

// ShellProvisioner runs a script in the guest.
type ShellProvisioner struct {
	Type         string            `json:"type" api:"required,enum=shell"`
	Name         ProvisionerName   `json:"name" api:"required"`
	Run          RunPolicy         `json:"run,omitempty"`
	Script       string            `json:"script" api:"required,maxlen=4194304"`
	Args         []string          `json:"args,omitempty"`
	Env          map[string]string `json:"env,omitempty" api:"keypattern=envname,elemmaxlen=131072"`
	SensitiveEnv []string          `json:"sensitive_env,omitempty" api:"elempattern=envname"`
	Privileged   bool              `json:"privileged"`
	Reboot       bool              `json:"reboot,omitempty"`
	// Interpreter is how a Windows machine runs the script: "powershell" (when
	// empty) or "cmd". Other machines refuse it.
	Interpreter string `json:"interpreter,omitempty" api:"enum=powershell|cmd"`
}

// The interpreters of a shell provisioner on a Windows machine.
const (
	InterpreterPowerShell = "powershell"
	InterpreterCmd        = "cmd"
)

// NewShellProvisioner returns a shell provisioner with the contract's defaults.
func NewShellProvisioner(name ProvisionerName, script string) ShellProvisioner {
	return ShellProvisioner{Type: ProvShell, Name: name, Run: RunOnce, Script: script, Privileged: true}
}

// UnmarshalJSON applies defaults.
func (p *ShellProvisioner) UnmarshalJSON(b []byte) error {
	type plain ShellProvisioner
	q := plain(NewShellProvisioner("", ""))
	if err := json.Unmarshal(b, &q); err != nil {
		return err
	}
	*p = ShellProvisioner(q)
	return nil
}

// FileProvisioner unpacks an upload in the guest.
type FileProvisioner struct {
	Type        string          `json:"type" api:"required,enum=file"`
	Name        ProvisionerName `json:"name" api:"required"`
	Run         RunPolicy       `json:"run,omitempty"`
	Upload      UploadID        `json:"upload" api:"required"`
	Destination GuestPath       `json:"destination" api:"required"`
}

// UnmarshalJSON applies defaults.
func (p *FileProvisioner) UnmarshalJSON(b []byte) error {
	type plain FileProvisioner
	q := plain{Run: RunOnce}
	if err := json.Unmarshal(b, &q); err != nil {
		return err
	}
	*p = FileProvisioner(q)
	return nil
}

// AnsibleLocalProvisioner runs Ansible inside the guest.
type AnsibleLocalProvisioner struct {
	Type             string          `json:"type" api:"required,enum=ansible_local"`
	Name             ProvisionerName `json:"name" api:"required"`
	Run              RunPolicy       `json:"run,omitempty"`
	Upload           UploadID        `json:"upload,omitempty"`
	ProvisioningPath GuestPath       `json:"provisioning_path,omitempty"`
	Playbook         string          `json:"playbook" api:"required,minlen=1,maxlen=4096"`
	InventoryPath    string          `json:"inventory_path,omitempty" api:"maxlen=4096"`
	Limit            string          `json:"limit,omitempty" api:"maxlen=4096"`
	Tags             []string        `json:"tags,omitempty"`
	SkipTags         []string        `json:"skip_tags,omitempty"`
	ExtraVars        map[string]any  `json:"extra_vars,omitempty"`
	GalaxyRoleFile   string          `json:"galaxy_role_file,omitempty" api:"maxlen=4096"`
	Become           bool            `json:"become,omitempty"`
	Install          bool            `json:"install"`
	RawArguments     []string        `json:"raw_arguments,omitempty"`
}

// NewAnsibleLocal returns an ansible_local provisioner with defaults.
func NewAnsibleLocal(name ProvisionerName, playbook string) AnsibleLocalProvisioner {
	return AnsibleLocalProvisioner{Type: ProvAnsibleLocal, Name: name, Run: RunOnce, Playbook: playbook, Install: true}
}

// UnmarshalJSON applies defaults.
func (p *AnsibleLocalProvisioner) UnmarshalJSON(b []byte) error {
	type plain AnsibleLocalProvisioner
	q := plain(NewAnsibleLocal("", ""))
	if err := json.Unmarshal(b, &q); err != nil {
		return err
	}
	*p = AnsibleLocalProvisioner(q)
	return nil
}

func (ProvisionerSpec) variants() (string, map[string]any) {
	return discriminatorField, map[string]any{
		ProvShell: ShellProvisioner{}, ProvFile: FileProvisioner{}, ProvAnsibleLocal: AnsibleLocalProvisioner{},
	}
}

// Name returns the provisioner's name.
func (p ProvisionerSpec) Name() ProvisionerName {
	switch {
	case p.Shell != nil:
		return p.Shell.Name
	case p.File != nil:
		return p.File.Name
	case p.Ansible != nil:
		return p.Ansible.Name
	}
	return ""
}

// Type returns "shell", "file" or "ansible_local", or "" if empty.
func (p ProvisionerSpec) Type() string {
	switch {
	case p.Shell != nil:
		return ProvShell
	case p.File != nil:
		return ProvFile
	case p.Ansible != nil:
		return ProvAnsibleLocal
	}
	return ""
}

// RunPolicy returns when the provisioner runs.
func (p ProvisionerSpec) RunPolicy() RunPolicy {
	var r RunPolicy
	switch {
	case p.Shell != nil:
		r = p.Shell.Run
	case p.File != nil:
		r = p.File.Run
	case p.Ansible != nil:
		r = p.Ansible.Run
	}
	if r == "" {
		return RunOnce
	}
	return r
}

// MarshalJSON writes the set variant.
func (p ProvisionerSpec) MarshalJSON() ([]byte, error) {
	switch {
	case p.Shell != nil:
		v := *p.Shell
		v.Type = ProvShell
		return json.Marshal(v)
	case p.File != nil:
		v := *p.File
		v.Type = ProvFile
		return json.Marshal(v)
	case p.Ansible != nil:
		v := *p.Ansible
		v.Type = ProvAnsibleLocal
		return json.Marshal(v)
	}
	return nil, fmt.Errorf("api: empty ProvisionerSpec")
}

// UnmarshalJSON picks the variant by `type`.
func (p *ProvisionerSpec) UnmarshalJSON(b []byte) error {
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(b, &head); err != nil {
		return err
	}
	*p = ProvisionerSpec{}
	switch head.Type {
	case ProvShell:
		p.Shell = new(ShellProvisioner)
		return json.Unmarshal(b, p.Shell)
	case ProvFile:
		p.File = new(FileProvisioner)
		return json.Unmarshal(b, p.File)
	case ProvAnsibleLocal:
		p.Ansible = new(AnsibleLocalProvisioner)
		return json.Unmarshal(b, p.Ansible)
	}
	return fmt.Errorf("api: unknown provisioner type %q", head.Type)
}

// --- Requests -------------------------------------------------------------

// ProvisioningRequest is the body of :up and :reload.
type ProvisioningRequest struct {
	Machines  []Name        `json:"machines,omitempty"`
	Provision ProvisionMode `json:"provision,omitempty"`
	Only      []string      `json:"only,omitempty"`
	Parallel  bool          `json:"parallel"`
	// RestartApp (`:up` only): when a machine's application is pending a restart after the parameters are applied, restart it too.
	// Without it the application is never restarted unasked (a halted machine, which was just started, is the one exception).
	RestartApp bool `json:"restart_app,omitempty"`
}

// NewProvisioningRequest returns a request with the contract's defaults.
func NewProvisioningRequest() ProvisioningRequest {
	return ProvisioningRequest{Provision: ProvisionAuto, Parallel: true}
}

// UnmarshalJSON applies defaults.
func (r *ProvisioningRequest) UnmarshalJSON(b []byte) error {
	type plain ProvisioningRequest
	q := plain(NewProvisioningRequest())
	if err := json.Unmarshal(b, &q); err != nil {
		return err
	}
	*r = ProvisioningRequest(q)
	return nil
}

// ProvisionRequest is the body of :provision.
type ProvisionRequest struct {
	Machines []Name   `json:"machines,omitempty"`
	Only     []string `json:"only,omitempty"`
	Parallel bool     `json:"parallel"`
}

// NewProvisionRequest returns a request with defaults.
func NewProvisionRequest() ProvisionRequest { return ProvisionRequest{Parallel: true} }

// UnmarshalJSON applies defaults.
func (r *ProvisionRequest) UnmarshalJSON(b []byte) error {
	type plain ProvisionRequest
	q := plain(NewProvisionRequest())
	if err := json.Unmarshal(b, &q); err != nil {
		return err
	}
	*r = ProvisionRequest(q)
	return nil
}

// StoppingRequest is the body of :halt and :destroy.
type StoppingRequest struct {
	Machines []Name `json:"machines,omitempty"`
	Force    bool   `json:"force,omitempty"`
	Parallel bool   `json:"parallel"`
}

// NewStoppingRequest returns a request with defaults.
func NewStoppingRequest() StoppingRequest { return StoppingRequest{Parallel: true} }

// UnmarshalJSON applies defaults.
func (r *StoppingRequest) UnmarshalJSON(b []byte) error {
	type plain StoppingRequest
	q := plain(NewStoppingRequest())
	if err := json.Unmarshal(b, &q); err != nil {
		return err
	}
	*r = StoppingRequest(q)
	return nil
}

// SelectionRequest is the body of :suspend and :resume.
type SelectionRequest struct {
	Machines []Name `json:"machines,omitempty"`
}

// UploadRequest is the body of machines/{m}/:upload.
type UploadRequest struct {
	Upload      UploadID  `json:"upload" api:"required"`
	Destination GuestPath `json:"destination" api:"required"`
}

// PackageRequest is the body of machines/{m}/:package.
type PackageRequest struct {
	Box BoxName `json:"box" api:"required,minlen=1,maxlen=255"`
	// Live makes the box from an Incus snapshot of a running machine (crash-consistent). StopFirst halts the machine first, cleanly, and
	// leaves it halted. A halted machine needs neither; a running one needs one of them (.agents/docs/design/box-from-environment.md).
	Live      bool `json:"live,omitempty"`
	StopFirst bool `json:"stop_first,omitempty"`
	// SuggestedPlugins become the box's suggestions (as BoxAdd.SuggestedPlugins): built-in plugins, each once.
	SuggestedPlugins []string `json:"suggested_plugins,omitempty" api:"maxitems=8,elempattern=pluginname"`
}

// SnapshotSaveRequest is the body of PUT snapshots/{name}.
type SnapshotSaveRequest struct {
	Force bool `json:"force,omitempty"`
}

// SnapshotRestoreRequest is the body of snapshots/{name}/:restore.
type SnapshotRestoreRequest struct {
	Start     bool          `json:"start"`
	Provision ProvisionMode `json:"provision,omitempty"`
}

// NewSnapshotRestoreRequest returns a request with defaults.
func NewSnapshotRestoreRequest() SnapshotRestoreRequest {
	return SnapshotRestoreRequest{Start: true, Provision: ProvisionAuto}
}

// UnmarshalJSON applies defaults.
func (r *SnapshotRestoreRequest) UnmarshalJSON(b []byte) error {
	type plain SnapshotRestoreRequest
	q := plain(NewSnapshotRestoreRequest())
	if err := json.Unmarshal(b, &q); err != nil {
		return err
	}
	*r = SnapshotRestoreRequest(q)
	return nil
}

// EnvSnapshotSaveRequest is the body of PUT environments/{env}/snapshots/{name}.
type EnvSnapshotSaveRequest struct {
	// Machines are the machines to cover; empty means every machine that exists.
	Machines []Name `json:"machines,omitempty"`
	// Force replaces snapshots with the same name.
	Force bool `json:"force,omitempty"`
	// Pause freezes the running machines while the snapshots are made, so that
	// they all show the same moment. It is on unless the request turns it off.
	Pause bool `json:"pause"`
}

// NewEnvSnapshotSaveRequest returns a request with defaults.
func NewEnvSnapshotSaveRequest() EnvSnapshotSaveRequest { return EnvSnapshotSaveRequest{Pause: true} }

// UnmarshalJSON applies defaults.
func (r *EnvSnapshotSaveRequest) UnmarshalJSON(b []byte) error {
	type plain EnvSnapshotSaveRequest
	q := plain(NewEnvSnapshotSaveRequest())
	if err := json.Unmarshal(b, &q); err != nil {
		return err
	}
	*r = EnvSnapshotSaveRequest(q)
	return nil
}

// EnvSnapshotRestoreRequest is the body of environments/{env}/snapshots/{name}/:restore.
type EnvSnapshotRestoreRequest struct {
	// Machines are the machines to restore; empty means every machine that exists.
	Machines  []Name        `json:"machines,omitempty"`
	Start     bool          `json:"start"`
	Provision ProvisionMode `json:"provision,omitempty"`
}

// NewEnvSnapshotRestoreRequest returns a request with defaults.
func NewEnvSnapshotRestoreRequest() EnvSnapshotRestoreRequest {
	return EnvSnapshotRestoreRequest{Start: true, Provision: ProvisionAuto}
}

// UnmarshalJSON applies defaults.
func (r *EnvSnapshotRestoreRequest) UnmarshalJSON(b []byte) error {
	type plain EnvSnapshotRestoreRequest
	q := plain(NewEnvSnapshotRestoreRequest())
	if err := json.Unmarshal(b, &q); err != nil {
		return err
	}
	*r = EnvSnapshotRestoreRequest(q)
	return nil
}

// BoxLaunch is the body of POST /boxes/{id}/:launch.
type BoxLaunch struct {
	Name           Name            `json:"name" api:"required"`
	CPUs           int             `json:"cpus,omitempty" api:"min=1,max=4096"`
	MemoryMiB      int             `json:"memory_mib,omitempty" api:"min=64,max=67108864"`
	DiskGiB        int             `json:"disk_gib,omitempty" api:"min=1,max=1048576"`
	ForwardedPorts []ForwardedPort `json:"forwarded_ports,omitempty"`
	Egress         *EgressSpec     `json:"egress,omitempty"`
	// ForwardAgent turns on forwarding of the person's ssh-agent into the machine; SSHAgent says how (docs/ssh-agent.md).
	ForwardAgent bool          `json:"forward_agent,omitempty"`
	SSHAgent     *SSHAgentSpec `json:"ssh_agent,omitempty"`
	// Parameters are the answers for the box's machine-time parameters (Box.Parameters); the daemon checks them against the declaration.
	Parameters map[string]string `json:"parameters,omitempty" api:"keypattern=parameter,elemmaxlen=5464"`
	// Plugins are turned on in the new environment, each with the person's word on its manifest (docs/plugins.md, .agents/docs/design/launch-plugins.md).
	// The daemon checks every entry before it makes anything.
	Plugins []LaunchPlugin `json:"plugins,omitempty" api:"maxitems=8"`
}

// The codes of `POST /environments/{env}/:add-machine` that say why an environment takes no machine this way (both 409).
const (
	// CodeMachinesFromVagrantfile: the environment has a project, and its machines are its Vagrantfile's: add the machine there.
	CodeMachinesFromVagrantfile = "machines_from_vagrantfile"
	// CodeNotLaunched: the environment was not made by launching a box (a client put its spec): put the spec with the machine added.
	CodeNotLaunched = "environment_not_launched"
	// CodeObiNotInstalled: eBPF tracing was asked for and the optional package `wei-obi` is not installed: there is no OBI program (virtual machines) or
	// no running wei-obi service (containers) on this computer (409). The message names the package.
	CodeObiNotInstalled = "obi_not_installed"
)

// MachineAdd is the body of POST /environments/{env}/:add-machine: one more machine in an environment that a box launch made
// (.agents/docs/design/add-machine.md). The fields are a launch's, for the one machine; the plugins of the environment that are on serve it
// by their own rules (a built-in plugin serves every machine), and PluginMachines asks for the new machine to be added to the machine list of
// the plugins that have one.
type MachineAdd struct {
	// Box is the box's `id` (as in the path of `POST /boxes/{id}/:launch`): the machine is created from that image.
	Box            string            `json:"box" api:"required,pattern=boxid"`
	Name           Name              `json:"name" api:"required"`
	CPUs           int               `json:"cpus,omitempty" api:"min=1,max=4096"`
	MemoryMiB      int               `json:"memory_mib,omitempty" api:"min=64,max=67108864"`
	DiskGiB        int               `json:"disk_gib,omitempty" api:"min=1,max=1048576"`
	ForwardedPorts []ForwardedPort   `json:"forwarded_ports,omitempty"`
	Egress         *EgressSpec       `json:"egress,omitempty"`
	ForwardAgent   bool              `json:"forward_agent,omitempty"`
	SSHAgent       *SSHAgentSpec     `json:"ssh_agent,omitempty"`
	Parameters     map[string]string `json:"parameters,omitempty" api:"keypattern=parameter,elemmaxlen=5464"`
	// PluginMachines names the plugins of the environment that serve a list of machines (a third-party plugin's `machines.names`) whose list the
	// new machine joins. The person decides, plugin by plugin; a plugin that is not named keeps its list, and the machine can't reach it.
	PluginMachines []string `json:"plugin_machines,omitempty" api:"maxitems=8,elempattern=pluginname"`
}

// UnmarshalJSON makes every forwarded port a forwarded port: the body has no `type` field for them.
func (a *MachineAdd) UnmarshalJSON(b []byte) error {
	type plain MachineAdd
	var q plain
	if err := json.Unmarshal(b, &q); err != nil {
		return err
	}
	for i := range q.ForwardedPorts {
		q.ForwardedPorts[i].Type = NetForwardedPort
	}
	*a = MachineAdd(q)
	return nil
}

// Launch is the request that makes the same machine a launch would, which is how the machine's fields are validated and turned into a spec.
func (a MachineAdd) Launch() BoxLaunch {
	return BoxLaunch{Name: a.Name, CPUs: a.CPUs, MemoryMiB: a.MemoryMiB, DiskGiB: a.DiskGiB, ForwardedPorts: a.ForwardedPorts, Egress: a.Egress,
		ForwardAgent: a.ForwardAgent, SSHAgent: a.SSHAgent, Parameters: a.Parameters}
}

// MachineSpec returns the machine the request adds, made from the box: its name, type and version come from the box, as a launch's do.
func (a MachineAdd) MachineSpec(b Box) MachineSpec { return a.Launch().LaunchSpec(b).Machines[0] }

// LaunchPlugin is one plugin a launch turns on: what PluginSetRequest says with Enabled true, for a plugin of a new environment.
type LaunchPlugin struct {
	Name string `json:"name" api:"required,pattern=pluginname"`
	// Accept is the manifest hash the person saw.
	Accept string `json:"accept" api:"required,minlen=1,maxlen=128"`
	// Package is the digest of a third-party package (needed for one, refused for a built-in plugin).
	Package string `json:"package,omitempty" api:"pattern=sha256"`
	// Machines is which machines may reach a plugin that serves machines: the launch's one machine, or all.
	Machines *PluginMachines `json:"machines,omitempty"`
}

// SetRequest is the call that turns the plugin on in the new environment.
func (p LaunchPlugin) SetRequest() PluginSetRequest {
	return PluginSetRequest{Enabled: true, Accept: p.Accept, Package: p.Package, Machines: p.Machines}
}

// UnmarshalJSON makes every forwarded port a forwarded port: the body has no
// `type` field for them.
func (l *BoxLaunch) UnmarshalJSON(b []byte) error {
	type plain BoxLaunch
	var q plain
	if err := json.Unmarshal(b, &q); err != nil {
		return err
	}
	for i := range q.ForwardedPorts {
		q.ForwardedPorts[i].Type = NetForwardedPort
	}
	*l = BoxLaunch(q)
	return nil
}

// LaunchSpec returns the environment a launch creates: one machine named like
// the environment, made from the box. Name, type and version come from the
// box, so the machine finds exactly that image.
func (l BoxLaunch) LaunchSpec(b Box) EnvironmentSpec {
	m := NewMachineSpec(l.Name, b.Name)
	m.Type, m.BoxVersion = b.Type, b.Version
	if m.Type == "" {
		m.Type = MachineContainer
	}
	m.CPUs, m.MemoryMiB, m.DiskGiB = l.CPUs, l.MemoryMiB, l.DiskGiB
	m.Egress = l.Egress
	m.Parameters = l.Parameters
	m.SSH.ForwardAgent, m.SSH.Agent = l.ForwardAgent, l.SSHAgent
	for _, p := range l.ForwardedPorts {
		p := p
		p.Type = NetForwardedPort
		m.Networks = append(m.Networks, NetworkSpec{Forwarded: &p})
	}
	return EnvironmentSpec{Owner: DefaultOwner, Machines: []MachineSpec{m}}
}

// BoxAdd is the body of POST /boxes.
type BoxAdd struct {
	Name           BoxName     `json:"name" api:"required,minlen=1,maxlen=255"`
	Type           MachineType `json:"type,omitempty"`
	Version        string      `json:"version,omitempty" api:"maxlen=64"`
	URL            string      `json:"url,omitempty" api:"pattern=https,maxlen=4096"`
	Upload         UploadID    `json:"upload,omitempty"`
	ChecksumSHA256 string      `json:"checksum_sha256,omitempty" api:"pattern=sha256"`
	Force          bool        `json:"force,omitempty"`
	// SuggestedPlugins are the plugins the box suggests turning on in a machine made from it (docs/catalog.md, .agents/docs/design/box-plugin-suggestions.md).
	// A suggestion turns nothing on: the launch dialog offers them, ticked, and the person accepts each manifest.
	SuggestedPlugins []string `json:"suggested_plugins,omitempty" api:"maxitems=8,elempattern=pluginname"`
}

// MaxSuggestedPlugins is how many plugins a box may suggest (what a launch turns on at most).
const MaxSuggestedPlugins = 8

// BoxSuggestedPlugins is the body of PUT /boxes/{id}/suggested-plugins: the plugins the box suggests, replacing the list there was. An empty list
// says the box suggests none, a catalog entry's own suggestions included.
type BoxSuggestedPlugins struct {
	SuggestedPlugins []string `json:"suggested_plugins" api:"required,maxitems=8,elempattern=pluginname"`
}

// CheckSuggestedPlugins says what is wrong with a list of suggested plugins, naming the field under base ("/suggested_plugins"): a name listed twice.
// The shape of each name and the count are the decoder's; whether the daemon has the plugin is the daemon's to say.
func CheckSuggestedPlugins(base string, names []string) FieldErrors {
	var out FieldErrors
	seen := map[string]bool{}
	for i, n := range names {
		if seen[n] {
			out = append(out, FieldError{Pointer: base + "/" + strconv.Itoa(i), Reason: fmt.Sprintf("%s is listed twice", n)})
		}
		seen[n] = true
	}
	return out
}

// UnmarshalJSON applies defaults.
func (r *BoxAdd) UnmarshalJSON(b []byte) error {
	type plain BoxAdd
	q := plain{Type: MachineContainer}
	if err := json.Unmarshal(b, &q); err != nil {
		return err
	}
	*r = BoxAdd(q)
	return nil
}

// LoginRequest is the body of POST /sessions.
type LoginRequest struct {
	LoginToken string `json:"login_token" api:"required,minlen=1,maxlen=512"`
}

// --- State ----------------------------------------------------------------

// Server is the body of GET /.
type Server struct {
	Version    string         `json:"version"`
	APIVersion string         `json:"api_version"`
	Features   ServerFeatures `json:"features"`
	Host       ServerHost     `json:"host"`
	// AgentUpdates says how the guests' update of their own agent over the network stands (absent from a daemon without it).
	AgentUpdates *ServerAgentUpdates `json:"agent_updates,omitempty"`
}

// ServerAgentUpdates is where the daemon listens for guest agents that fetch their own update (agent.update_over_network).
type ServerAgentUpdates struct {
	// State: "on" (listening on at least one bridge of ours), "idle" (on, but there is nothing to listen on: see Reason) or "off".
	State  string   `json:"state"`
	Listen []string `json:"listen,omitempty"`
	Port   int      `json:"port"`
	Reason string   `json:"reason,omitempty"`
}

// ServerFeatures lists optional capabilities.
type ServerFeatures struct {
	VM         bool `json:"vm"`
	IncusOSAPI bool `json:"incusos_api"`
}

// ServerHost describes the host.
type ServerHost struct {
	OSName           string         `json:"os_name"`
	IncusVersion     string         `json:"incus_version"`
	IncusReady       bool           `json:"incus_ready"`
	IncusError       string         `json:"incus_error,omitempty"`
	CPUs             int            `json:"cpus"`
	MemoryTotalBytes int64          `json:"memory_total_bytes"`
	MemoryUsedBytes  int64          `json:"memory_used_bytes"`
	Storage          *ServerStorage `json:"storage,omitempty"`
}

// ServerStorage describes the storage pool in use.
type ServerStorage struct {
	Pool       string `json:"pool,omitempty"`
	Driver     string `json:"driver,omitempty"`
	TotalBytes int64  `json:"total_bytes,omitempty"`
	UsedBytes  int64  `json:"used_bytes,omitempty"`
}

// Environment is an environment and its machines' state.
type Environment struct {
	Name Name `json:"name"`
	// ProjectPath is empty for an environment without a project folder.
	ProjectPath HostPath `json:"project_path,omitempty"`
	// LaunchedFrom names the box the environment was launched from.
	LaunchedFrom  BoxName   `json:"launched_from,omitempty"`
	SpecUpdatedAt time.Time `json:"spec_updated_at"`
	HostSteps     bool      `json:"host_steps"`
	Machines      []Machine `json:"machines"`
}

// Machine is a machine's state.
type Machine struct {
	Name        Name         `json:"name"`
	State       MachineState `json:"state"`
	Error       string       `json:"error,omitempty"`
	Type        MachineType  `json:"type"`
	Box         BoxName      `json:"box"`
	Autostart   bool         `json:"autostart"`
	Instance    string       `json:"instance,omitempty"`
	CreatedAt   *time.Time   `json:"created_at,omitempty"`
	Orphaned    bool         `json:"orphaned"`
	SpecPending bool         `json:"spec_pending"`
	// Isolation and EgressVia say how isolated the machine's network is and how it reaches the internet (docs/egress.md); absent
	// for a machine that is not isolated.
	Isolation Isolation `json:"isolation,omitempty"`
	EgressVia EgressVia `json:"egress_via,omitempty"`
	// PeerNetwork is the level of the peers' network of a machine with isolation peers (filtered, routed or open); absent for any other.
	PeerNetwork PeerNetwork `json:"peer_network,omitempty"`
	Notes       []string    `json:"notes,omitempty"`
	// IncusConfig is what the machine's `incus_config` has that is not on the daemon's list of safe options (docs/vagrant-compat.md): the
	// keys that wait for a person or were declined, and those a person allowed. Absent when there are none of either.
	IncusConfig *MachineIncusConfig `json:"incus_config,omitempty"`
	// SignIn is the console's automatic sign-in of a Windows machine; absent for any other.
	SignIn *ConsoleSignIn `json:"console_sign_in,omitempty"`
	// WindowsLicense is what the guest said of its Windows licence when it was last asked; absent for any other machine,
	// for an agent that does not say, and until the machine's agent was asked.
	WindowsLicense *WindowsLicense `json:"windows_license,omitempty"`
	Operation      string          `json:"operation,omitempty"`
	Agent          *AgentInfo      `json:"agent,omitempty"`
	Addresses      []string        `json:"addresses,omitempty"`
	// AddressSource says where Addresses came from; present when there are addresses.
	AddressSource AddressSource     `json:"address_source,omitempty"`
	Ports         []PortMapping     `json:"ports,omitempty"`
	SyncedFolder  []SyncedFolder    `json:"synced_folders,omitempty"`
	Provisioners  []ProvisionerInfo `json:"provisioners,omitempty"`
	// SSH says whether the machine has an SSH server that wei can use, and why not when it has none. Present for a running machine
	// (SSHUnknown until its set-up has looked); absent for any other.
	SSH *SSHStatus `json:"ssh,omitempty"`
	// Service says how the service of a machine made from a box of the catalog that is one stands (ServiceStatus); absent for any
	// other machine.
	Service *ServiceStatus `json:"service,omitempty"`
	// Lifecycle is what the machine's box knows of its application and where it stands (a restart that waits, the hook that ran last);
	// absent for a machine whose box does not say.
	Lifecycle *MachineLifecycle `json:"lifecycle,omitempty"`
	// Parameters are the answers the machine has, with what a change of each needs; absent for a machine whose box has none.
	Parameters []MachineParameter `json:"parameters,omitempty"`
	// USB lists the host's USB devices that wei attached to the machine (an Incus `usb` device of the instance). Absent when there are none.
	USB []USBAttachment `json:"usb,omitempty"`
}

// SSHServerState is where a machine's SSH server stands.
type SSHServerState string

const (
	// SSHRunning: an SSH server answers in the machine and is forwarded; `ssh-config` works.
	SSHRunning SSHServerState = "running"
	// SSHStopped: an SSH server is installed in the machine and does not answer (stopped, or not started yet).
	SSHStopped SSHServerState = "stopped"
	// SSHAbsent: no SSH server is installed in the machine.
	SSHAbsent SSHServerState = "absent"
	// SSHUnsupported: this kind of machine has no SSH server of ours (a Windows machine); the agent is the way in.
	SSHUnsupported SSHServerState = "unsupported"
	// SSHUnknown: the machine's setup has not found out yet.
	SSHUnknown SSHServerState = "unknown"
)

// SSHStatus is a machine's SSH server, as the daemon last learnt of it from the guest agent.
type SSHStatus struct {
	// Server is true when an SSH server runs and is forwarded, so that `ssh-config` and `ssh` work.
	Server bool           `json:"server"`
	State  SSHServerState `json:"state"`
	// Detail is a sentence for a person: why there is no server, or what was found.
	Detail string `json:"detail,omitempty"`
	// Watching says that the guest agent tells the daemon when an SSH server appears, stops or goes away, so that nobody has to
	// run `provision` for the daemon to find it. False for a machine whose agent is older than that (`provision` finds it).
	Watching bool `json:"watching"`
}

// WindowsLicense is a Windows machine's edition, and for an evaluation how long it has left.
type WindowsLicense struct {
	// Edition is the guest's EditionID, e.g. ServerStandardEval; only letters, digits, dot, dash and underscore.
	Edition string `json:"edition"`
	// Evaluation: the edition is an evaluation one (its ID ends in "Eval").
	Evaluation bool `json:"evaluation"`
	// Server: a Windows Server edition (its ID starts with "Server"), else a client Windows.
	Server bool `json:"server"`
	// ExpiresAt is when the evaluation ends, when the guest could tell.
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	// DaysLeft is the whole days until ExpiresAt, counted when the machine was read; 0 once it is over.
	DaysLeft *int `json:"days_left,omitempty"`
	// Expired: ExpiresAt is in the past.
	Expired bool `json:"expired,omitempty"`
}

// AddressSource is where a machine's addresses were read from.
type AddressSource string

const (
	// AddressSourceIncus: Incus's instance state (Incus's own agent in the guest, or the container).
	AddressSourceIncus AddressSource = "incus"
	// AddressSourceAgent: the interfaces our own guest agent reported.
	AddressSourceAgent AddressSource = "agent"
	// AddressSourceDHCPLease: the DHCP leases of the managed network the machine's card is on, because Incus had no addresses.
	AddressSourceDHCPLease AddressSource = "dhcp-lease"
)

// AgentInfo describes the guest agent.
type AgentInfo struct {
	Version string `json:"version"`
	Current bool   `json:"current"`
	// RunningVersion is the version the machine's agent reported when it was last asked ("" until then).
	RunningVersion string `json:"running_version,omitempty"`
	// Update is where the replacing of the agent stands.
	Update *AgentUpdate `json:"update,omitempty"`
}

// AgentUpdateState says where the replacing of a guest agent stands.
type AgentUpdateState string

const (
	AgentUpdateCurrent     AgentUpdateState = "current"
	AgentUpdateWaiting     AgentUpdateState = "waiting"
	AgentUpdateUpdating    AgentUpdateState = "updating"
	AgentUpdateFailed      AgentUpdateState = "failed"
	AgentUpdateUnreachable AgentUpdateState = "unreachable"
	AgentUpdateDisabled    AgentUpdateState = "disabled"
)

// AgentUpdateReason is why an update waits, failed or cannot start.
type AgentUpdateReason string

const (
	AgentReasonJobs            AgentUpdateReason = "jobs"
	AgentReasonOperation       AgentUpdateReason = "operation"
	AgentReasonWindowsTerminal AgentUpdateReason = "windows_terminal"
	AgentReasonHoldoff         AgentUpdateReason = "holdoff"
	AgentReasonQueued          AgentUpdateReason = "queued"
	AgentReasonIncusAgent      AgentUpdateReason = "incus_agent"
	AgentReasonRolledBack      AgentUpdateReason = "rolled_back"
	AgentReasonError           AgentUpdateReason = "error"
)

// AgentUpdate is the state of a machine's guest agent update (agent.update of a machine).
type AgentUpdate struct {
	State     AgentUpdateState  `json:"state"`
	Reason    AgentUpdateReason `json:"reason,omitempty"`
	Detail    string            `json:"detail,omitempty"`
	Jobs      int               `json:"jobs,omitempty"`
	NextTryAt *time.Time        `json:"next_try_at,omitempty"`
}

// UpdateAgentRequest is the body of POST .../:update-agent.
type UpdateAgentRequest struct {
	// Force updates although a terminal is open on a Windows machine.
	Force bool `json:"force,omitempty"`
}

// PortMapping is a live forwarded port.
type PortMapping struct {
	Guest    int          `json:"guest"`
	Host     int          `json:"host"`
	HostIP   string       `json:"host_ip"`
	Protocol ProtocolName `json:"protocol"`
	// RequestedHost is the port the spec asked for; Corrected means Host differs.
	RequestedHost int  `json:"requested_host"`
	Corrected     bool `json:"corrected"`
}

// ProvisionerInfo is a provisioner's last result.
type ProvisionerInfo struct {
	Name       ProvisionerName `json:"name"`
	Type       string          `json:"type"`
	Run        RunPolicy       `json:"run"`
	Status     ProvStatus      `json:"status"`
	ExitCode   *int            `json:"exit_code,omitempty"`
	FinishedAt *time.Time      `json:"finished_at,omitempty"`
	Operation  string          `json:"operation,omitempty"`
}

// SSHConfig is the body of ssh-config: how to reach a machine's SSH server, with nothing secret in it.
type SSHConfig struct {
	Host         string   `json:"host"`
	Port         int      `json:"port"`
	User         string   `json:"user"`
	HostKeys     []string `json:"host_keys"`
	ForwardAgent bool     `json:"forward_agent"`
}

// SSHKey is the body of ssh-key: the machine's private key, which no other answer, event or list carries.
type SSHKey struct {
	PrivateKey string `json:"private_key"`
}

// Snapshot is a machine snapshot.
type Snapshot struct {
	Name      Name      `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	Stateful  bool      `json:"stateful"`
}

// EnvironmentSnapshot is the snapshots of one name across an environment's
// machines. It has no existence of its own: it is what Incus holds.
type EnvironmentSnapshot struct {
	Name Name `json:"name"`
	// CreatedAt is when the newest of its snapshots was made.
	CreatedAt time.Time `json:"created_at"`
	// Complete says every machine that exists has the snapshot.
	Complete bool                         `json:"complete"`
	Machines []EnvironmentSnapshotMachine `json:"machines"`
}

// EnvironmentSnapshotMachine is one machine's part of an EnvironmentSnapshot.
type EnvironmentSnapshotMachine struct {
	Name      Name      `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

// SnapshotTempPrefix starts the names of snapshots that are only a step towards
// another. They are never listed, and no snapshot can be given such a name.
const SnapshotTempPrefix = "provision-tmp-"

// Box is an installed box.
type Box struct {
	ID          string      `json:"id"`
	Name        BoxName     `json:"name"`
	Version     string      `json:"version,omitempty"`
	Type        MachineType `json:"type"`
	Description string      `json:"description,omitempty"`
	SizeBytes   int64       `json:"size_bytes"`
	AddedAt     time.Time   `json:"added_at"`
	// EvaluationUntil is set for a box made from an evaluation version of
	// Windows: the day its machines stop being licensed to run.
	EvaluationUntil *time.Time `json:"evaluation_until,omitempty"`
	// Catalog is set for a box that the catalog built.
	Catalog *BoxCatalogRef `json:"catalog,omitempty"`
	// Parameters are what a machine made from the box is asked for (a catalog box: its entry's declaration). The text is the box's
	// own: show it as text only.
	Parameters []Parameter `json:"parameters,omitempty"`
	// Lifecycle is what the box knows of its application (a catalog box: its entry's declaration). The text is the box's own: show it
	// as text only.
	Lifecycle *LifecycleDecl `json:"lifecycle,omitempty"`
	// SuggestedPlugins are the plugins the box suggests turning on in a machine made from it: what a person chose when adding it, or changed
	// since, or else what the catalog entry that built it says. The launch dialog offers them ticked. A suggestion turns nothing on, and
	// names a plugin this daemon may not have (the dialog shows it as unavailable).
	SuggestedPlugins []string `json:"suggested_plugins,omitempty"`
}

// UploadResult is the body of POST /uploads.
type UploadResult struct {
	ID   UploadID `json:"id"`
	Size int64    `json:"size"`
}

// Secret is a short-lived token (session or terminal ticket).
type Secret struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

// LoginLink is the body of POST /login-links.
type LoginLink struct {
	// URL is the link at the address that was asked for: the first public
	// URL when the request named none and there is one, else the loopback one.
	URL string `json:"url"`
	// LoopbackURL is the same login at the loopback address, set when URL is
	// at a public URL and the request named none.
	LoopbackURL string    `json:"loopback_url,omitempty"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// Public URL sources.
const (
	PublicURLConfig  = "config"
	PublicURLRuntime = "runtime"
)

// PublicURL is an address, other than the loopback listener's own, at which
// the web UI is accepted.
type PublicURL struct {
	URL string `json:"url"`
	// Source is "config" (ui.public_urls; it has no expiry) or "runtime"
	// (added through the API socket; lost when the daemon stops).
	Source    string     `json:"source"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

// Limits of a run-time public URL's lifetime, in seconds.
const (
	PublicURLDefaultTTL = 3600
	PublicURLMaxTTL     = 24 * 3600
	PublicURLMax        = 16
)

// PublicURLRequest is the body of POST /public-urls.
type PublicURLRequest struct {
	URL        string `json:"url" api:"required,minlen=1,maxlen=512"`
	TTLSeconds int    `json:"ttl_seconds,omitempty" api:"min=1,max=86400"`
}

// --- Operations -----------------------------------------------------------

// Operation is a long-running task.
type Operation struct {
	ID          string     `json:"id"`
	Action      OpAction   `json:"action"`
	Status      OpStatus   `json:"status"`
	Environment Name       `json:"environment,omitempty"`
	Machines    []Name     `json:"machines,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	FinishedAt  *time.Time `json:"finished_at,omitempty"`
	Error       string     `json:"error,omitempty"`
}

// OperationEvent is one SSE data payload of an operation's event stream.
// Which fields are set depends on Kind.
type OperationEvent struct {
	Kind        EventKind
	Time        time.Time
	Machine     Name
	Message     string
	Percent     *int
	Provisioner ProvisionerName
	Stream      OutputStream
	Data        []byte
	Operation   *Operation
}

type operationEventWire struct {
	Kind        EventKind       `json:"kind"`
	Time        time.Time       `json:"time"`
	Machine     Name            `json:"machine,omitempty"`
	Message     *string         `json:"message,omitempty"`
	Percent     *int            `json:"percent,omitempty"`
	Provisioner ProvisionerName `json:"provisioner,omitempty"`
	Stream      OutputStream    `json:"stream,omitempty"`
	Data        *[]byte         `json:"data,omitempty"`
	Operation   *Operation      `json:"operation,omitempty"`
}

// MarshalJSON emits exactly the fields the contract defines for the kind.
func (e OperationEvent) MarshalJSON() ([]byte, error) {
	w := operationEventWire{Kind: e.Kind, Time: e.Time}
	switch e.Kind {
	case EventStep:
		w.Machine, w.Message = e.Machine, &e.Message
	case EventProgress:
		w.Machine, w.Message, w.Percent = e.Machine, &e.Message, e.Percent
	case EventOutput:
		d := e.Data
		if d == nil {
			d = []byte{}
		}
		w.Machine, w.Provisioner, w.Stream, w.Data = e.Machine, e.Provisioner, e.Stream, &d
	case EventDone:
		w.Operation = e.Operation
	default:
		return nil, fmt.Errorf("api: unknown operation event kind %q", e.Kind)
	}
	return json.Marshal(w)
}

// UnmarshalJSON reads an event.
func (e *OperationEvent) UnmarshalJSON(b []byte) error {
	var w operationEventWire
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	*e = OperationEvent{Kind: w.Kind, Time: w.Time, Machine: w.Machine, Percent: w.Percent,
		Provisioner: w.Provisioner, Stream: w.Stream, Operation: w.Operation}
	if w.Message != nil {
		e.Message = *w.Message
	}
	if w.Data != nil {
		e.Data = *w.Data
	}
	return nil
}

// StateEvent is one SSE data payload of GET /events.
type StateEvent struct {
	Kind          StateKind
	Server        *Server                // snapshot, server
	Environments  []Environment          // snapshot
	Operations    []Operation            // snapshot: running operations
	Environment   *Environment           // environment
	Name          Name                   // environment_removed
	Operation     *Operation             // operation
	Tailnet       *TailnetOverview       // tailnet
	Egress        *EgressOverview        // egress
	SSHAgent      *SSHAgentOverview      // ssh_agent
	Introspection *IntrospectionOverview // introspection
	Volumes       *VolumesOverview       // volumes
	Plugins       *PluginsOverview       // plugins
	Latest        string                 // changes: the id of the newest entry of the change log
}

type stateEventWire struct {
	Kind          StateKind              `json:"kind"`
	Server        *Server                `json:"server,omitempty"`
	Environments  []Environment          `json:"environments,omitempty"`
	Operations    []Operation            `json:"operations,omitempty"`
	Environment   *Environment           `json:"environment,omitempty"`
	Name          Name                   `json:"name,omitempty"`
	Operation     *Operation             `json:"operation,omitempty"`
	Tailnet       *TailnetOverview       `json:"tailnet,omitempty"`
	Egress        *EgressOverview        `json:"egress,omitempty"`
	SSHAgent      *SSHAgentOverview      `json:"ssh_agent,omitempty"`
	Introspection *IntrospectionOverview `json:"introspection,omitempty"`
	Volumes       *VolumesOverview       `json:"volumes,omitempty"`
	Plugins       *PluginsOverview       `json:"plugins,omitempty"`
	Latest        string                 `json:"latest,omitempty"`
}

// MarshalJSON emits exactly the fields the contract defines for the kind.
func (e StateEvent) MarshalJSON() ([]byte, error) {
	switch e.Kind {
	case StateKindSnapshot:
		envs, ops := e.Environments, e.Operations
		if envs == nil {
			envs = []Environment{}
		}
		if ops == nil {
			ops = []Operation{}
		}
		srv := Server{}
		if e.Server != nil {
			srv = *e.Server
		}
		return json.Marshal(struct {
			Kind         StateKind     `json:"kind"`
			Server       Server        `json:"server"`
			Environments []Environment `json:"environments"`
			Operations   []Operation   `json:"operations"`
		}{e.Kind, srv, envs, ops})
	case StateKindServer:
		srv := Server{}
		if e.Server != nil {
			srv = *e.Server
		}
		return json.Marshal(struct {
			Kind   StateKind `json:"kind"`
			Server Server    `json:"server"`
		}{e.Kind, srv})
	case StateKindEnvironment:
		return json.Marshal(stateEventWire{Kind: e.Kind, Environment: e.Environment})
	case StateKindEnvironmentRemoved:
		return json.Marshal(stateEventWire{Kind: e.Kind, Name: e.Name})
	case StateKindOperation:
		return json.Marshal(stateEventWire{Kind: e.Kind, Operation: e.Operation})
	case StateKindBoxes:
		return json.Marshal(stateEventWire{Kind: e.Kind})
	case StateKindTailnet:
		t := TailnetOverview{Problems: []string{}, Machines: []TailnetMachine{}}
		if e.Tailnet != nil {
			t = *e.Tailnet
		}
		return json.Marshal(struct {
			Kind    StateKind       `json:"kind"`
			Tailnet TailnetOverview `json:"tailnet"`
		}{e.Kind, t})
	case StateKindEgress:
		o := EgressOverview{Pending: []EgressPending{}, Authorities: []EgressAuthority{}, UpstreamRequests: []CertUpstreamRequest{}}
		if e.Egress != nil {
			o = *e.Egress
			if o.Authorities == nil {
				o.Authorities = []EgressAuthority{}
			}
			if o.UpstreamRequests == nil {
				o.UpstreamRequests = []CertUpstreamRequest{}
			}
		}
		return json.Marshal(struct {
			Kind   StateKind      `json:"kind"`
			Egress EgressOverview `json:"egress"`
		}{e.Kind, o})
	case StateKindSSHAgent:
		o := SSHAgentOverview{Pending: []SSHAgentAsked{}}
		if e.SSHAgent != nil {
			o = *e.SSHAgent
		}
		return json.Marshal(struct {
			Kind     StateKind        `json:"kind"`
			SSHAgent SSHAgentOverview `json:"ssh_agent"`
		}{e.Kind, o})
	case StateKindIntrospection:
		o := IntrospectionOverview{Groups: []IntrospectionGroup{}, NeverGrantable: []IntrospectionNever{}, Machines: []IntrospectionMachineSummary{}}
		if e.Introspection != nil {
			o = *e.Introspection
		}
		return json.Marshal(struct {
			Kind          StateKind             `json:"kind"`
			Introspection IntrospectionOverview `json:"introspection"`
		}{e.Kind, o})
	case StateKindVolumes:
		o := VolumesOverview{Volumes: []Volume{}}
		if e.Volumes != nil {
			o = *e.Volumes
			if o.Volumes == nil {
				o.Volumes = []Volume{}
			}
		}
		return json.Marshal(struct {
			Kind    StateKind       `json:"kind"`
			Volumes VolumesOverview `json:"volumes"`
		}{e.Kind, o})
	case StateKindPlugins:
		o := PluginsOverview{Environments: []PluginEnvironment{}, Proposals: []PluginProposal{}}
		if e.Plugins != nil {
			o = *e.Plugins
			if o.Environments == nil {
				o.Environments = []PluginEnvironment{}
			}
			if o.Proposals == nil {
				o.Proposals = []PluginProposal{}
			}
		}
		return json.Marshal(struct {
			Kind    StateKind       `json:"kind"`
			Plugins PluginsOverview `json:"plugins"`
		}{e.Kind, o})
	case StateKindChanges:
		return json.Marshal(struct {
			Kind   StateKind `json:"kind"`
			Latest string    `json:"latest"`
		}{e.Kind, e.Latest})
	}
	return nil, fmt.Errorf("api: unknown state event kind %q", e.Kind)
}

// UnmarshalJSON reads an event.
func (e *StateEvent) UnmarshalJSON(b []byte) error {
	var w stateEventWire
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	*e = StateEvent(w)
	return nil
}

// TerminalSize is a terminal's dimensions.
type TerminalSize struct {
	Cols int `json:"cols"`
	Rows int `json:"rows"`
}

// TerminalControl is a text message on the terminal WebSocket. The client
// sends Resize; the server sends Exit just before closing.
//
// The WebSocket that watches a terminal session (a terminal that an MCP
// client opened) uses the same messages and more. A watcher sends TakeOver to
// type, and Release to stop; the server announces who types with Controller,
// says how many bytes a slow watcher missed with Lost, and ends with Exit or
// Ended.
type TerminalControl struct {
	Resize     *TerminalSize      `json:"resize,omitempty"`
	Exit       *int               `json:"exit,omitempty"`
	TakeOver   bool               `json:"take_over,omitempty"`
	Release    bool               `json:"release,omitempty"`
	Controller TerminalController `json:"controller,omitempty"`
	Lost       int64              `json:"lost,omitempty"`
	Ended      string             `json:"ended,omitempty"`
	// Size and Viewers are what the server tells a viewer of a web terminal:
	// the terminal's size when it isn't the one the viewer asked for, and how
	// many viewers are attached.
	Size    *TerminalSize `json:"size,omitempty"`
	Viewers *int          `json:"viewers,omitempty"`
}

// --- Terminal sessions and MCP tokens ---------------------------------------

// TerminalController says who types into a terminal session.
type TerminalController string

// Who types.
const (
	// ControllerClient is the one that opened the session: an MCP client.
	ControllerClient TerminalController = "client"
	// ControllerPerson is a person who took the keyboard from the web UI.
	ControllerPerson TerminalController = "person"
)

// TerminalSessionState is where a terminal session is in its life.
type TerminalSessionState string

// The states of a terminal session.
const (
	TerminalRunning TerminalSessionState = "running"
	// TerminalExited: the shell ended by itself; ExitCode says how.
	TerminalExited TerminalSessionState = "exited"
	// TerminalEnded: the session was closed, idle too long, or lost its
	// machine; Reason says which.
	TerminalEnded TerminalSessionState = "ended"
)

// TerminalSessionInfo describes a terminal session. The handle (ID) is a name,
// not a permission: whoever asks must also own the session.
type TerminalSessionInfo struct {
	ID          string               `json:"id"`
	Environment Name                 `json:"environment"`
	Machine     Name                 `json:"machine"`
	Owner       string               `json:"owner"`
	Client      string               `json:"client,omitempty"`
	State       TerminalSessionState `json:"state"`
	ExitCode    *int                 `json:"exit_code,omitempty"`
	Reason      string               `json:"reason,omitempty"`
	Cols        int                  `json:"cols"`
	Rows        int                  `json:"rows"`
	CreatedAt   time.Time            `json:"created_at"`
	LastUsedAt  time.Time            `json:"last_used_at"`
	Position    int64                `json:"position"`
	Controller  TerminalController   `json:"controller"`
	Watchers    int                  `json:"watchers"`
	KeptUntil   *time.Time           `json:"kept_until,omitempty"`
}

// WebTerminal describes a terminal that the daemon keeps for the web UI. It
// carries no owner and no client: these are people's, and a different set from
// the terminal sessions of MCP clients.
type WebTerminal struct {
	ID          string               `json:"id"`
	Environment Name                 `json:"environment"`
	Machine     Name                 `json:"machine"`
	State       TerminalSessionState `json:"state"`
	ExitCode    *int                 `json:"exit_code,omitempty"`
	Reason      string               `json:"reason,omitempty"`
	Cols        int                  `json:"cols"`
	Rows        int                  `json:"rows"`
	CreatedAt   time.Time            `json:"created_at"`
	LastUsedAt  time.Time            `json:"last_used_at"`
	Viewers     int                  `json:"viewers"`
	// DetachedSince is set while a running terminal has no viewer, and
	// ExpiresAt is when it ends if nobody comes back.
	DetachedSince *time.Time `json:"detached_since,omitempty"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
	KeptUntil     *time.Time `json:"kept_until,omitempty"`
	// FullScreen says that a full-screen program shows.
	FullScreen bool `json:"full_screen"`
}

// WebTerminalList is the body of GET web-terminals.
type WebTerminalList struct {
	// DetachMinutes is how long a terminal without a viewer is kept.
	DetachMinutes int           `json:"detach_minutes"`
	Terminals     []WebTerminal `json:"terminals"`
}

// WebTerminalRequest is the body of POST web-terminals.
type WebTerminalRequest struct {
	Cols int `json:"cols,omitempty"`
	Rows int `json:"rows,omitempty"`
}

// TerminalSessionList is the body of GET terminal-sessions.
type TerminalSessionList struct {
	Sessions []TerminalSessionInfo `json:"sessions"`
}

// MCPScreenState says whether a screen that an MCP client holds is in use.
type MCPScreenState string

// The states of an MCPScreenInfo.
const (
	MCPScreenOpen  MCPScreenState = "open"
	MCPScreenEnded MCPScreenState = "ended"
)

// MCPScreenInfo describes a screen (a VM console or a desktop) that a client
// of the MCP endpoint holds. The handle (ID) is a name, not a permission:
// whoever asks must also own the screen.
type MCPScreenInfo struct {
	ID          string         `json:"id"`
	Environment Name           `json:"environment"`
	Machine     Name           `json:"machine"`
	Kind        ScreenKind     `json:"kind"`
	Owner       string         `json:"owner"`
	Client      string         `json:"client,omitempty"`
	State       MCPScreenState `json:"state"`
	Reason      string         `json:"reason,omitempty"`
	Width       int            `json:"width,omitempty"`
	Height      int            `json:"height,omitempty"`
	CreatedAt   time.Time      `json:"created_at"`
	LastUsedAt  time.Time      `json:"last_used_at"`
	KeptUntil   *time.Time     `json:"kept_until,omitempty"`
	// Watchers is how many people watch the screen now (the client is not
	// told).
	Watchers int `json:"watchers,omitempty"`
	// ClipboardReadAt is when the client last read the screen's clipboard (never its content).
	ClipboardReadAt *time.Time `json:"clipboard_read_at,omitempty"`
}

// MCPScreenList is the body of GET mcp/screens.
type MCPScreenList struct {
	Screens []MCPScreenInfo `json:"screens"`
}

// MCPAllow is a kind of tool a token or caller may use.
type MCPAllow string

// The kinds of tool.
const (
	AllowTerminal MCPAllow = "terminal"
	AllowScreen   MCPAllow = "screen"
	// AllowObserve reads what machines wrote (logs, traces, metrics) and how much they use; it opens no terminal.
	AllowObserve MCPAllow = "observe"
)

// AllEnvironments in MCPTokenRequest.Environments stands for every environment.
const AllEnvironments = "*"

// MCP token limits.
const (
	MCPTokenDefaultTTL = 30 * 24 * time.Hour
	MCPTokenMaxTTL     = 365 * 24 * time.Hour
)

// MCPTokenRequest is the body of POST mcp/tokens.
type MCPTokenRequest struct {
	Name         string     `json:"name,omitempty" api:"maxlen=64,pattern=printable"`
	Environments []string   `json:"environments" api:"required,minitems=1,elemmaxlen=63"`
	Allow        []MCPAllow `json:"allow" api:"required,minitems=1,elemenum=terminal|screen|observe"`
	// ExpiresIn is the lifetime in seconds: 60 to one year, 30 days if zero.
	ExpiresIn int `json:"expires_in,omitempty" api:"min=60,max=31536000"`
}

// MCPToken describes a token, never its secret.
type MCPToken struct {
	ID           string     `json:"id"`
	Name         string     `json:"name,omitempty"`
	Environments []string   `json:"environments"`
	Allow        []MCPAllow `json:"allow"`
	CreatedAt    time.Time  `json:"created_at"`
	ExpiresAt    time.Time  `json:"expires_at"`
	LastUsedAt   *time.Time `json:"last_used_at,omitempty"`
}

// MCPTokenCreated is a new token with its secret, shown once.
type MCPTokenCreated struct {
	MCPToken
	Token string `json:"token"`
	// MCPURL is the address that serves /mcp with this token: the web UI's address followed by
	// /mcp. Empty when the web UI is off or its address is not known.
	MCPURL string `json:"mcp_url,omitempty"`
}

// --- Tailnet --------------------------------------------------------------

// TailnetRequest is the body of PUT environments/{env}/machines/{machine}/tailnet:
// what a person chooses when a machine joins the tailnet. A missing field is its
// default: both directions, the tailnet's names, no SSH of the tailnet, a
// membership for this machine and not for its name.
type TailnetRequest struct {
	IncomingOnly bool  `json:"incoming_only,omitempty"`
	DNS          *bool `json:"dns,omitempty"`
	SSH          bool  `json:"ssh,omitempty"`
	// FollowRecreate: the membership goes by the machine's name, so a machine
	// that `up` makes again under it joins without being asked again.
	FollowRecreate bool `json:"follow_recreate,omitempty"`
}

// WantsDNS is DNS with its default (true).
func (r TailnetRequest) WantsDNS() bool { return r.DNS == nil || *r.DNS }

// TailnetState says how a machine's membership is doing.
type TailnetState string

// The states of a membership.
const (
	TailnetOff         TailnetState = "off"
	TailnetPending     TailnetState = "pending"
	TailnetUp          TailnetState = "up"
	TailnetLinkDown    TailnetState = "link_down"
	TailnetHalted      TailnetState = "halted"
	TailnetReplaced    TailnetState = "replaced"
	TailnetMissing     TailnetState = "missing"
	TailnetProgramAway TailnetState = "program_away"
	TailnetError       TailnetState = "error"
)

// TailnetMachine is one machine's membership.
type TailnetMachine struct {
	Environment    Name         `json:"environment"`
	Machine        Name         `json:"machine"`
	Enabled        bool         `json:"enabled"`
	State          TailnetState `json:"state"`
	Node           string       `json:"node,omitempty"`
	Assigned       string       `json:"assigned,omitempty"`
	IP4            string       `json:"ip4,omitempty"`
	IP6            string       `json:"ip6,omitempty"`
	IncomingOnly   bool         `json:"incoming_only"`
	DNS            bool         `json:"dns"`
	SSH            bool         `json:"ssh"`
	FollowRecreate bool         `json:"follow_recreate"`
	DNSStatus      string       `json:"dns_status,omitempty"`
	Message        string       `json:"message,omitempty"`
	EnabledAt      *time.Time   `json:"enabled_at,omitempty"`
	// Key says which auth key made the device join: "environment" (the key of the machine's environment) or "host" (the
	// host-wide key). Empty until the device has joined, and for a device that joined before this was recorded.
	Key string `json:"key,omitempty"`
	// Tailnet is the name of the network this device is on (its MagicDNS suffix). Environments with their own keys can be on
	// other networks than the rest.
	Tailnet string `json:"tailnet,omitempty"`
	// Funnel is the machine's open Funnel rules (docs/tailscale.md): the service is reachable from the internet while one is there, which
	// every place that shows the machine says ("Public"). Absent when there is none.
	Funnel []TailnetFunnelRule `json:"funnel,omitempty"`
}

// TailnetProgram says whether the host program is there.
type TailnetProgram struct {
	Connected bool       `json:"connected"`
	LastSeen  *time.Time `json:"last_seen,omitempty"`
}

// TailnetAuthKeyRequest is the body of PUT /tailnet/auth-key. The key is never sent back, logged or put into an error.
type TailnetAuthKeyRequest struct {
	AuthKey string `json:"auth_key"`
}

// TailnetAuthKey is the answer of GET, PUT and DELETE /tailnet/auth-key: whether a key is kept.
type TailnetAuthKey struct {
	AuthKeySet bool `json:"auth_key_set"`
}

// TailnetEnvKeyRequest is the body of PUT /environments/{env}/tailnet/auth-key. The key is never sent back, logged or put into
// an error.
type TailnetEnvKeyRequest struct {
	AuthKey string `json:"auth_key"`
	// Ephemeral: the devices that join with this key are ephemeral (they go from the network when they are offline).
	Ephemeral bool `json:"ephemeral,omitempty"`
}

// TailnetEnvKey is the answer of GET, PUT and DELETE /environments/{env}/tailnet/auth-key.
type TailnetEnvKey struct {
	Environment Name `json:"environment"`
	// AuthKeySet: the environment has a key of its own, which its machines use when they join (else the host-wide key).
	AuthKeySet bool       `json:"auth_key_set"`
	Ephemeral  bool       `json:"ephemeral,omitempty"`
	SetAt      *time.Time `json:"set_at,omitempty"`
	// Held: the host program has the key (false while it has not reported, or has lost it; set it again then).
	Held bool `json:"held"`
	// Tailnet is the network that the environment's devices are on, once one has joined.
	Tailnet string `json:"tailnet,omitempty"`
}

// TailnetSwitchRequest is the body of PUT /tailnet: turn the feature on or off.
type TailnetSwitchRequest struct {
	Enabled bool `json:"enabled"`
}

// TailnetOverview is GET /tailnet and the payload of the tailnet event.
type TailnetOverview struct {
	// Configured: the feature is on (the narrow socket is open and the host program's service is started by the daemon).
	Configured bool `json:"configured"`
	// Locked is "on" or "off" when tailscale.enabled in the configuration file settles it, so PUT /tailnet can't change it.
	Locked string `json:"locked,omitempty"`
	// ServiceError is why the daemon could not start the host program's service, as systemd said it.
	ServiceError string         `json:"service_error,omitempty"`
	Program      TailnetProgram `json:"program"`
	Tailnet      string         `json:"tailnet,omitempty"`
	// AuthKeySet says that the auth key file is there; the key itself is never given back.
	AuthKeySet bool             `json:"auth_key_set"`
	Problems   []string         `json:"problems"`
	Machines   []TailnetMachine `json:"machines"`
	// EnvironmentKeys are the environments that have an auth key of their own.
	EnvironmentKeys []TailnetEnvKey `json:"environment_keys"`
	// EnvironmentDefaults are the environments that put the machines added to them later on the tailnet, with the settings kept here.
	EnvironmentDefaults []TailnetEnvDefault `json:"environment_defaults"`
	// FunnelRequests are the Funnel rules that Vagrantfiles ask for and nobody has opened (with the state of each), and FunnelForbidden says
	// that the daemon's configuration forbids Funnel (tailscale.funnel: forbid).
	FunnelRequests  []TailnetFunnelAsk `json:"funnel_requests,omitempty"`
	FunnelForbidden bool               `json:"funnel_forbidden,omitempty"`
}

// TailnetSettings is what a membership is made of (the choices of TailnetRequest, with the default of dns written out).
type TailnetSettings struct {
	IncomingOnly   bool `json:"incoming_only"`
	DNS            bool `json:"dns"`
	SSH            bool `json:"ssh"`
	FollowRecreate bool `json:"follow_recreate"`
}

// TailnetEnvDefault is an environment's standing choice: a machine that is made, or made again, in the environment joins the
// tailnet with these settings. It is the daemon's own state, not the Vagrantfile's.
type TailnetEnvDefault struct {
	Environment Name            `json:"environment"`
	Settings    TailnetSettings `json:"settings"`
	SetAt       *time.Time      `json:"set_at,omitempty"`
}

// TailnetMembersRequest is the body of PUT /environments/{env}/tailnet/members: one set of settings for every machine of the
// environment.
type TailnetMembersRequest struct {
	Settings TailnetRequest `json:"settings"`
	// IncludeFuture makes the settings the environment's default too: a machine added or made again later joins with them. False
	// (or absent) also ends a default that the environment has.
	IncludeFuture bool `json:"include_future,omitempty"`
}

// TailnetMemberResult is what happened to one machine of a bulk change.
type TailnetMemberResult struct {
	Machine Name `json:"machine"`
	OK      bool `json:"ok"`
	// Error says why it did not work (ok is false), with the code the single-machine route would give.
	Error *TailnetMemberError `json:"error,omitempty"`
	// Member is the machine's membership after a successful enable.
	Member *TailnetMachine `json:"member,omitempty"`
}

// TailnetMemberError is a refusal of one machine in a bulk change.
type TailnetMemberError struct {
	Code    string `json:"code,omitempty"`
	Message string `json:"message"`
}

// TailnetMembersResult is the answer of PUT and DELETE /environments/{env}/tailnet/members: one result per machine, and the
// environment's default as it is now.
type TailnetMembersResult struct {
	Environment Name                  `json:"environment"`
	Results     []TailnetMemberResult `json:"results"`
	Default     *TailnetEnvDefault    `json:"default,omitempty"`
}

// --- Screens --------------------------------------------------------------

// ScreenKind is the kind of a graphical screen.
type ScreenKind string

// The screen kinds.
const (
	// ScreenConsole is a virtual machine's own display (Incus's vga console).
	ScreenConsole ScreenKind = "console"
	// ScreenDesktop is a Wayland desktop that runs in the guest.
	ScreenDesktop ScreenKind = "desktop"
)

// Limits of a screen session, in the contract.
const (
	// ScreenMaxChannels is how many channels one session may have open.
	ScreenMaxChannels = 8
	// ScreenFirstChannelTimeout is how long a new session waits for its
	// first channel.
	ScreenFirstChannelTimeout = 30 * time.Second
	// ScreenIdleTimeout is how long a session lives with no channel open.
	ScreenIdleTimeout = 10 * time.Second
)

// ScreenSize is a screen's size in pixels.
type ScreenSize struct {
	Width  int `json:"width" api:"required,min=320,max=8192"`
	Height int `json:"height" api:"required,min=200,max=8192"`
}

// ScreenInfo says whether one kind of screen can be opened.
type ScreenInfo struct {
	Kind      ScreenKind `json:"kind"`
	Available bool       `json:"available"`
	// Windows says whether a screen of this kind can list windows and act on
	// them, as the engine's Screen.HasWindows does: pages ask this, not the kind.
	Windows bool        `json:"windows"`
	Reason  string      `json:"reason,omitempty"`
	Running *bool       `json:"running,omitempty"`
	Size    *ScreenSize `json:"size,omitempty"`
	Keymap  string      `json:"keymap,omitempty"`
	// LastKeymap is the layout the desktop had when it last ran, while it is
	// not running. Absent: it never ran (or the agent is too old to say). A start
	// that names no layout takes it, ahead of any guess from a locale.
	LastKeymap string `json:"last_keymap,omitempty"`
	// Outdated: the running desktop was started from an older guest program
	// than the agent that answers (stop and start it to get the new one).
	Outdated bool `json:"outdated,omitempty"`
	// Enabled and Missing are for the desktop. Enabled is the machine's
	// state, kept in the guest: set by the first start, cleared by stop.
	// Missing names what the desktop lacks ("dbus"); InstallDesktopDeps
	// fixes it.
	Enabled *bool    `json:"enabled,omitempty"`
	Missing []string `json:"missing,omitempty"`
	// ProfileScript is the file in the guest that gives its login shells the
	// desktop's variables while the desktop is enabled, for a person to read
	// about; empty when there is none.
	ProfileScript string `json:"profile_script,omitempty"`
}

// DesktopKeymapRequest is the body of POST desktop/:keymap. The layout is one
// of GET /keyboard-layouts; the validation is Validate's (kblayouts), which
// names the field.
type DesktopKeymapRequest struct {
	Keymap string `json:"keymap" api:"required"`
}

// KeyboardLayout is one entry of GET /keyboard-layouts.
type KeyboardLayout struct {
	ID          string   `json:"id"`
	Description string   `json:"description"`
	Indicator   string   `json:"indicator"`
	Languages   []string `json:"languages"`
	Countries   []string `json:"countries"`
	Extra       bool     `json:"extra"`
}

// KeyboardLayoutList is the body of GET /keyboard-layouts.
type KeyboardLayoutList struct {
	Layouts []KeyboardLayout `json:"layouts"`
}

// ScreenList is the body of GET screens.
type ScreenList struct {
	Screens []ScreenInfo `json:"screens"`
}

// ScreenRequest is the body of POST screens.
type ScreenRequest struct {
	Kind   ScreenKind `json:"kind" api:"required"`
	Width  int        `json:"width,omitempty" api:"min=320,max=8192"`
	Height int        `json:"height,omitempty" api:"min=200,max=8192"`
	// Keymap is a layout of GET /keyboard-layouts; empty: inferred from the
	// locale by the guest.
	Keymap string `json:"keymap,omitempty"`
	// Locale is the language of the desktop's application names, such as
	// "ja_JP.UTF-8"; empty keeps the guest's own setting. Desktop only.
	Locale string `json:"locale,omitempty" api:"maxlen=64,pattern=locale"`
	// TakeOver ends what is in the way: another session of a console, and for
	// either kind the use an MCP client makes of the screen.
	TakeOver bool `json:"take_over,omitempty"`
	// Watch opens a read-only view of the screen an AI client holds, instead
	// of the screen: nothing a viewer sends reaches the machine, and the
	// client's own use is not disturbed. Not with the other fields.
	Watch bool `json:"watch,omitempty"`
}

// ScreenSession is a screen session as POST screens returns it. Ticket and
// Password are secrets.
type ScreenSession struct {
	ID        string     `json:"id"`
	Kind      ScreenKind `json:"kind"`
	Ticket    string     `json:"ticket"`
	Password  string     `json:"password"`
	ExpiresAt time.Time  `json:"expires_at"`
	// ReadOnly is true for a watch.
	ReadOnly bool `json:"read_only,omitempty"`
	// Client names the AI client that holds the screen, for a watch. It is
	// the client's own claim, cleaned and cut short.
	Client string `json:"client,omitempty"`
}

// ScreenRelayStats is what the daemon saw of a session's display channel while the numbers were asked for
// (GET screens/{id}/stats): how the data came from the machine and how it went on to the browser. A
// chunk is what the daemon read from the machine in one go (at most 64 KiB) and wrote as one WebSocket
// message. Times are milliseconds.
type ScreenRelayStats struct {
	// Collecting is true: the daemon records only while asked, from the first request on, and
	// this answer covers the time since then (or since a reset).
	Collecting    bool    `json:"collecting"`
	WindowSeconds float64 `json:"window_seconds"`
	// Chunks, BytesIn (from the machine) and BytesOut (to the browser), and the rates over the window.
	Chunks         int64   `json:"chunks"`
	BytesIn        int64   `json:"bytes_in"`
	BytesOut       int64   `json:"bytes_out"`
	BytesInPerSec  float64 `json:"bytes_in_per_sec"`
	BytesOutPerSec float64 `json:"bytes_out_per_sec"`
	// WaitP50 and WaitP95 and WaitMax: how long the daemon waited for the machine's next chunk, not
	// counting the time it spent writing the last one to the browser.
	WaitP50 float64 `json:"wait_p50_ms"`
	WaitP95 float64 `json:"wait_p95_ms"`
	WaitMax float64 `json:"wait_max_ms"`
	// WaitOver33, WaitOver50 and WaitOver100 count waits longer than that; pauses of 2 s and more
	// (a screen that is still) are Idle and not counted there.
	WaitOver33  int64 `json:"wait_over_33ms"`
	WaitOver50  int64 `json:"wait_over_50ms"`
	WaitOver100 int64 `json:"wait_over_100ms"`
	Idle        int64 `json:"idle_pauses"`
	// RelayP50, RelayP95 and RelayMax: from a chunk's arrival in the daemon to the end of its write to the browser's
	// WebSocket. It is long when the browser's connection does not take the data as fast as it comes.
	RelayP50 float64 `json:"relay_p50_ms"`
	RelayP95 float64 `json:"relay_p95_ms"`
	RelayMax float64 `json:"relay_max_ms"`
	// SlowWrites counts writes that took 20 ms or more, and MaxChunk is the most bytes that waited to be written.
	SlowWrites int64 `json:"slow_writes"`
	MaxChunk   int   `json:"max_chunk_bytes"`
	// AudioBytes is the sound relayed to the browser in this session so far (the playback channel), whatever the window.
	AudioBytes int64 `json:"audio_bytes,omitempty"`
}

// WebSocket close codes of a screen channel that the viewer is meant to read
// (the application range). The reason that goes with them is in words.
const (
	// ScreenCloseTakenOver: an AI client took the screen over from this
	// session; a watch of its screen can be opened at once.
	ScreenCloseTakenOver = 4001
	// ScreenCloseClientFinished: a watch's client no longer holds the screen
	// (it closed it, it idled out, its token ended, a person closed it, or
	// another client took it): the screen can be opened by a person.
	ScreenCloseClientFinished = 4010
	// ScreenClosePersonTookOver: a watch ended because a person took the
	// screen over from the client.
	ScreenClosePersonTookOver = 4011
)

// ScreenMaxWatchersPerScreen is how many watchers one held screen has, and
// ScreenMaxWatches how many watches the daemon holds in all. Watches are not
// counted among the other screen sessions.
const (
	ScreenMaxWatchersPerScreen = 8
	ScreenMaxWatches           = 32
)

// DesktopApp is an application a desktop can launch, or a program that has
// windows and isn't in the menu (Unlisted). Every text but ID is the guest's.
type DesktopApp struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Comment     string   `json:"comment,omitempty"`
	GenericName string   `json:"generic_name,omitempty"`
	Categories  []string `json:"categories,omitempty"`
	Keywords    []string `json:"keywords,omitempty"`
	Running     bool     `json:"running,omitempty"`
	Windows     []uint32 `json:"windows,omitempty"`
	Unlisted    bool     `json:"unlisted,omitempty"`
	Process     string   `json:"process,omitempty"`
}

// DesktopApps is the body of GET desktop/apps. Total is the number of
// applications that matched a search, before the limit; it is absent when the
// guest's agent doesn't search.
type DesktopApps struct {
	Apps  []DesktopApp `json:"apps"`
	Total int          `json:"total,omitempty"`
}

// DesktopLaunch is the body of desktop/:launch: exactly one of App and
// Command, and how long to wait for the window (WaitMS, 0 for 10 seconds).
type DesktopLaunch struct {
	App     string   `json:"app,omitempty" api:"maxlen=200"`
	Command []string `json:"command,omitempty" api:"elemminlen=1,elemmaxlen=4096"`
	WaitMS  int      `json:"wait_ms,omitempty" api:"min=0,max=30000"`
}

// DesktopWindow is a shown window of a desktop.
type DesktopWindow struct {
	ID         uint32   `json:"id"`
	ParentID   uint32   `json:"parent_id,omitempty"`
	Modal      bool     `json:"modal,omitempty"`
	Title      string   `json:"title,omitempty"`
	AppID      string   `json:"app_id,omitempty"`
	X          int      `json:"x"`
	Y          int      `json:"y"`
	Width      int      `json:"width"`
	Height     int      `json:"height"`
	Focused    bool     `json:"focused,omitempty"`
	Maximized  bool     `json:"maximized,omitempty"`
	Fullscreen bool     `json:"fullscreen,omitempty"`
	LastUse    uint64   `json:"last_use,omitempty"`
	Process    string   `json:"process,omitempty"`
	PID        int      `json:"pid,omitempty"`
	App        string   `json:"app,omitempty"`
	AppMatch   string   `json:"app_match,omitempty"`
	AppAlso    []string `json:"app_also,omitempty"`
	Pending    bool     `json:"pending,omitempty"`
}

// DesktopWindows is the body of GET desktop/windows.
type DesktopWindows struct {
	Width     int             `json:"width"`
	Height    int             `json:"height"`
	Revision  uint64          `json:"revision,omitempty"`
	Windows   []DesktopWindow `json:"windows"`
	Truncated bool            `json:"truncated,omitempty"`
}

// DesktopOpened is the answer of desktop/:launch.
type DesktopOpened struct {
	Outcome  string          `json:"outcome"`
	Window   *DesktopWindow  `json:"window,omitempty"`
	Windows  []DesktopWindow `json:"windows,omitempty"`
	Via      string          `json:"via,omitempty"`
	PID      int             `json:"pid,omitempty"`
	Running  bool            `json:"running"`
	Exited   bool            `json:"exited,omitempty"`
	ExitCode int             `json:"exit_code,omitempty"`
	Signal   string          `json:"signal,omitempty"`
	Output   string          `json:"output,omitempty"`
}

// DesktopSwitch is the body of desktop/:switch.
type DesktopSwitch struct {
	Window int `json:"window" api:"required,min=1,max=4294967295"`
}

// DesktopSwitched is its answer: Focus is the window that has the keyboard
// now.
type DesktopSwitched struct {
	Window DesktopWindow `json:"window"`
	Focus  DesktopWindow `json:"focus"`
	Raised []uint32      `json:"raised,omitempty"`
	// Children are the open windows below Window, its dialogs and theirs.
	Children []DesktopWindow `json:"children,omitempty"`
	Popups   int             `json:"popups,omitempty"`
}

// DesktopClose is the body of desktop/:close.
type DesktopClose struct {
	Window int `json:"window" api:"required,min=1,max=4294967295"`
	WaitMS int `json:"wait_ms,omitempty" api:"min=0,max=15000"`
}

// DesktopClosed is its answer.
type DesktopClosed struct {
	Outcome string          `json:"outcome"`
	Window  *DesktopWindow  `json:"window,omitempty"`
	Dialogs []DesktopWindow `json:"dialogs,omitempty"`
}
