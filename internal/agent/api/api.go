// Package api defines the wire types and paths of the guest agent's HTTP API.
//
// The API is internal to wei: it is spoken over a Unix socket in
// the guest, bridged through an Incus exec session, and it is versioned so a
// newer supervisor can talk to an older agent that is still running jobs.
// Everything the supervisor reads from the guest is untrusted; the host
// package validates it against the limits in this file.
package api

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/moriyoshi/wei/internal/kblayouts"
)

// APIVersion is bumped on incompatible changes to the wire format or to the
// on-disk job format. The supervisor defers an agent upgrade while jobs run
// only if the running agent reports the same version.
const APIVersion = 1

// BuildVersion is set at link time (-X) and shown by `version` and /v1/info.
var BuildVersion = "dev"

// Fixed guest paths.
const (
	InstallDir  = "/usr/local/lib/wei"
	InstallPath = InstallDir + "/wei-agent"
	// SealSuffix ends the name of the copy of the agent that the daemon writes next to the agent's own to run `wei-agent seal` (taking a machine's
	// identity out of the copy that a box is made from); the command removes its own file, so that no box carries it.
	SealSuffix  = ".seal"
	StateDir    = "/var/lib/wei-agent"
	RunDir      = "/run/wei-agent"
	SocketPath  = RunDir + "/agent.sock"
	ServiceName = "wei-agent"
	// DesktopRunBase holds one private (0700) runtime directory per desktop
	// user. It is not /run/user/UID: logind owns that and may mount over it.
	DesktopRunBase = "/run/wei-desktop"
)

// Request paths. Job-specific paths are built with JobPath and friends so
// callers never concatenate untrusted or unvalidated IDs by hand.
const (
	PathInfo    = "/v1/info"
	PathReady   = "/v1/ready"
	PathNetwork = "/v1/network"
	// PathMuxAttach is held open by `wei-agent mux` for as long as
	// its session lives; the agent learns from it that a session is connected.
	PathMuxAttach = "/v1/mux/attach"
	// PathMuxBye (POST) is sent by the same program when the host closed the
	// session on purpose (a goodbye frame): the body is MuxBye.
	PathMuxBye = "/v1/mux/bye"
	// PathShares: PUT the folders of the host that the agent mounts itself
	// (Windows; on Linux Incus's own agent mounts them).
	PathShares = "/v1/shares"
	PathUser   = "/v1/user"
	// PathSignIn: PUT the console's automatic sign-in of the machine's user (Windows only).
	PathSignIn = "/v1/signin"
	PathFiles  = "/v1/files"
	PathJobs   = "/v1/jobs"
	// Desktop: GET status, POST start, DELETE stop; apps and launch below it.
	PathDesktop            = "/v1/desktop"
	PathDesktopApps        = "/v1/desktop/apps"
	PathDesktopLaunch      = "/v1/desktop/launch"
	PathDesktopInstallDeps = "/v1/desktop/install-deps"
	PathDesktopWindows     = "/v1/desktop/windows"
	PathDesktopCapture     = "/v1/desktop/capture"
	PathDesktopArrange     = "/v1/desktop/arrange"
	PathDesktopOpen        = "/v1/desktop/open"      // POST: start an application and wait for its window
	PathDesktopSwitch      = "/v1/desktop/switch"    // POST: raise a window and give it the keyboard
	PathDesktopClose       = "/v1/desktop/close"     // POST: ask a window to close
	PathDesktopClipboard   = "/v1/desktop/clipboard" // POST: read, set or clear the clipboard; guard it
)

// JobPath returns /v1/jobs/{id}.
func JobPath(id string) string { return PathJobs + "/" + id }

// JobEventsPath returns /v1/jobs/{id}/events.
func JobEventsPath(id string) string { return JobPath(id) + "/events" }

// Limits shared by both sides.
const (
	MaxJSONBody        = 8 << 20   // request and reply bodies other than file streams
	MaxScriptBytes     = 4 << 20   // JobSpec.Script
	MaxEventData       = 32 << 10  // raw bytes of one output event
	MaxEventLine       = 128 << 10 // encoded event line, including base64 overhead
	DefaultOutputLimit = 16 << 20  // recorded output per job
	MaxOutputLimit     = 256 << 20
	DefaultCancelGrace = 10 * time.Second
	MaxCancelGrace     = 5 * time.Minute
	PingInterval       = 15 * time.Second // keep-alive on idle event streams
	MaxReadyWait       = 10 * time.Minute
	DefaultMaxUpload   = 1 << 30
)

var (
	jobIDRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	userNameRe = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	macRe      = regexp.MustCompile(`^([0-9a-f]{2}:){5}[0-9a-f]{2}$`)
	labelRe    = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
)

// ValidJobID reports whether id may be used as a job ID. The restriction keeps
// it usable as a directory name and a URL path segment without escaping.
func ValidJobID(id string) bool { return jobIDRe.MatchString(id) }

// ValidUserName reports whether name is an acceptable account name.
func ValidUserName(name string) bool { return userNameRe.MatchString(name) }

// NormalizeMAC lower-cases a MAC address and verifies its form.
func NormalizeMAC(s string) (string, error) {
	m := strings.ToLower(strings.TrimSpace(s))
	if !macRe.MatchString(m) {
		return "", fmt.Errorf("invalid MAC address %q", s)
	}
	return m, nil
}

// ValidHostname checks an RFC 1123 host or domain name that also fits the
// kernel's 64-byte limit.
func ValidHostname(h string) error {
	if h == "" || len(h) > 64 {
		return fmt.Errorf("hostname must be 1-64 characters")
	}
	for _, l := range strings.Split(h, ".") {
		if !labelRe.MatchString(l) {
			return fmt.Errorf("invalid hostname label %q", l)
		}
	}
	return nil
}

// Error is the body of every non-2xx reply.
type Error struct {
	Message string `json:"error"`
	Code    string `json:"code,omitempty"`
}

func (e *Error) Error() string { return e.Message }

// Error codes. Clients should switch on these, not on message text.
const (
	CodeBadRequest = "bad_request"
	CodeNotFound   = "not_found"
	CodeConflict   = "conflict"
	CodeTooLarge   = "too_large"
	CodeInternal   = "internal"
	CodeForbidden  = "forbidden"
	// CodeUnavailable: the host is not there to answer (volumes: a request that has nobody to ask).
	CodeUnavailable = "unavailable"
	// 409: the machine can't do what was asked of it (no /dev/net/tun for the
	// link, a Tailscale of its own, a system without the support).
	CodeUnsupported = "unsupported"
	CodeNoDesktop   = "no_desktop" // 409: no desktop is running
	// 409: a desktop is running but nobody is signed in to it (a machine that
	// shows its sign-in screen): there are no windows to list or drive until
	// someone signs in.
	CodeNoSession = "no_session"
	// 409: a console was asked for, and the session on the screen is not a
	// graphical one (a text console, or a session that is still starting).
	CodeNoGraphicalSession = "no_graphical_session"
	// 409: a console was asked for, and the session on the screen is
	// somebody this request may not start programs for (root; for a command,
	// anybody but the machine's own user).
	CodeOtherUser = "other_user"
	// 409: the desktop is showing a screen that programs and this agent cannot
	// draw on or drive (a consent or lock screen that runs apart from the
	// user's windows). Windows come back when it is gone.
	CodeSecureDesktop = "secure_desktop"
	CodeNoWindow      = "no_window" // 409: the window is gone, or never existed
	// 409: the window has a fixed size (its application allows no other) and
	// was asked to change it or to maximize.
	CodeFixedSize = "fixed_size"
	// 409: a person is moving or resizing the window with the pointer. They win.
	CodeUserBusy = "user_busy"
	// 409: the window belongs to a program that runs with more rights than
	// the agent's user (a Windows window of an elevated program: the system
	// does not let a program of lower integrity move it). Nothing was changed.
	CodeElevatedWindow = "elevated_window"
)

// VersionInfo is printed by `wei-agent version --json`. The
// supervisor runs it through exec to learn the hash of the installed file,
// which may differ from the running agent's.
type VersionInfo struct {
	Version    string `json:"version"`
	APIVersion int    `json:"api_version"`
	SHA256     string `json:"sha256"`
	Path       string `json:"path"`
	// Capabilities lists what the program can do beyond the API version (CapMux).
	Capabilities []string `json:"capabilities,omitempty"`
}

// Capabilities an agent reports in Info and VersionInfo.
const (
	// CapMux: `wei-agent mux` speaks the session protocol of
	// package mux (version 1). The host uses it where the Incus agent of the
	// machine can't take many new connections (Windows guests).
	CapMux = "mux/1"
	// CapTCP: the session's target "tcp" connects to a loopback port (see tcp.go).
	CapTCP = "tcp/1"

	// CapShell: the session's target "shell" runs a terminal (see shell.go).
	CapShell = "shell/1"
	// CapKeymaps: the desktop knows every layout of package kblayouts (an
	// agent without it knows us and jp only).
	CapKeymaps = "keymaps/1"
	// CapConsoleLaunch: the agent can list the applications of, and start
	// them in, the graphical session that is on the machine's screen (target
	// "console" of DesktopOpen and DesktopAppsQuery), whoever is signed in.
	CapConsoleLaunch = "console-launch/1"

	// CapCommandUser: the agent takes `command_user` with a `command` and
	// refuses (409, other_user) when the session the program would start in is
	// not that user's. A Windows agent says it when it checks this; the Linux
	// agent's check is part of CapConsoleLaunch.
	CapCommandUser = "command-user/1"

	// CapWindowArrange: the agent takes POST /v1/desktop/arrange on a machine
	// whose desktop is its console. A Linux agent has the call as soon as it
	// has a desktop, with no capability. A Windows agent says this when its
	// helper can move and resize windows; the daemon does not ask one that
	// doesn't.
	CapWindowArrange = "window-arrange/1"

	// CapClipboard: the agent takes POST /v1/desktop/clipboard on the
	// desktop it runs (a Linux guest). A machine whose desktop is its console
	// (Windows) says CapClipboardWindows instead, when its helper can do it.
	CapClipboard        = "clipboard/1"
	CapClipboardWindows = "clipboard-windows/1"

	// CapNetHosts: PUT /v1/network takes `hosts` and `isolated` (both agents: the Windows one keeps the block in its hosts file and accepts `isolated` without doing anything for it).
	CapNetHosts = "net-hosts/1"

	// CapNetGateway: PUT /v1/network takes `gateway` on an interface and `dns` (the transparent way out: a default route and a
	// resolver on the isolated network, the host's address there). Both agents (Linux and Windows) have it.
	CapNetGateway = "net-gateway/1"

	// CapNetPeersRouted: PUT /v1/network takes `peer_route` on an interface (routed peers: the interface has a /32 address, the host's
	// address on the isolated network is reached on-link, and the peers' network is reached through it, because the host's port
	// isolation never lets a frame go from one machine to another). Both agents (Linux: netlink; Windows: the IP Helper API, never run).
	CapNetPeersRouted = "net-peers-routed/1"
)

// HasCapability reports whether caps lists c.
func HasCapability(caps []string, c string) bool {
	for _, x := range caps {
		if x == c {
			return true
		}
	}
	return false
}

// MuxBye is the body of POST PathMuxBye.
type MuxBye struct {
	Reason int    `json:"reason"` // package mux: ByeRestart, ByeStopped, ByeHalting
	Text   string `json:"text,omitempty"`
}

// MuxInfo is what the agent knows of the host's sessions (mux) and of its
// watchdog over the Incus agent.
type MuxInfo struct {
	// Sessions is the number of sessions connected now.
	Sessions int `json:"sessions"`
	// WatchdogEnabled says whether the agent restarts the Incus agent when no
	// session comes back (Windows only; see docs/windows.md).
	WatchdogEnabled bool `json:"watchdog_enabled"`
	// Restarts counts the restarts the watchdog made since the agent started;
	// LastRestart is the time of the last one.
	Restarts    int       `json:"restarts,omitempty"`
	LastRestart time.Time `json:"last_restart,omitzero"`
	// GivenUp is true when the watchdog stopped after its last attempt.
	GivenUp bool `json:"given_up,omitempty"`
}

// Info is the reply to GET /v1/info.
type Info struct {
	AgentVersion string `json:"agent_version"`
	APIVersion   int    `json:"api_version"`
	ExeSHA256    string `json:"exe_sha256"`
	ExePath      string `json:"exe_path"`
	// InstallPath is the path the agent looked at for InstalledSHA256, and
	// InstalledSHA256 the hash of the file that is there now: unlike
	// ExeSHA256 (the program this process runs) it changes when the file is
	// replaced under a running agent. Empty when the file is missing.
	InstallPath     string      `json:"install_path,omitempty"`
	InstalledSHA256 string      `json:"installed_sha256,omitempty"`
	PID             int         `json:"pid"`
	StartedAt       time.Time   `json:"started_at"`
	Arch            string      `json:"arch"`
	Hostname        string      `json:"hostname"`
	Init            string      `json:"init"` // systemd, openrc, none, scm (the Windows service manager)
	OS              OSInfo      `json:"os"`
	Interfaces      []Interface `json:"interfaces"`
	RunningJobs     int         `json:"running_jobs"`
	Root            bool        `json:"root"`
	// Capabilities lists what the agent can do beyond the API version.
	Capabilities []string `json:"capabilities,omitempty"`
	Mux          *MuxInfo `json:"mux,omitempty"`
	// License is what a Windows guest says of its licence; absent from other
	// systems and from agents that predate it (unknown, not "licensed").
	License *License `json:"license,omitempty"`
}

// License is a Windows guest's edition and, for an evaluation, when it ends.
type License struct {
	// EditionID is the registry's EditionID, e.g. ServerStandardEval.
	EditionID string `json:"edition_id"`
	// ExpiresAt is when the evaluation ends, if the guest could tell.
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

// IsEvaluationEdition says whether a Windows EditionID names an evaluation
// edition (ServerStandardEval, ServerDatacenterEval, EnterpriseEval, ...).
func IsEvaluationEdition(id string) bool {
	return len(id) > 4 && strings.EqualFold(id[len(id)-4:], "eval")
}

// IsServerEdition says whether a Windows EditionID is a Windows Server one.
func IsServerEdition(id string) bool {
	return len(id) > 6 && strings.EqualFold(id[:6], "server")
}

// ValidEditionID says whether s is a plausible EditionID: letters, digits,
// dot, dash and underscore, 1 to 64 long. What a guest sends is checked with it.
func ValidEditionID(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	return true
}

// OSInfo holds selected os-release fields.
type OSInfo struct {
	ID         string `json:"id"`
	IDLike     string `json:"id_like,omitempty"`
	Name       string `json:"name,omitempty"`
	PrettyName string `json:"pretty_name,omitempty"`
	Version    string `json:"version,omitempty"`
	VersionID  string `json:"version_id,omitempty"`
	Kernel     string `json:"kernel,omitempty"`
}

// Interface describes a network interface as the guest sees it.
type Interface struct {
	Name      string   `json:"name"`
	MAC       string   `json:"mac"`
	Up        bool     `json:"up"`
	Loopback  bool     `json:"loopback,omitempty"`
	MTU       int      `json:"mtu,omitempty"`
	Addresses []string `json:"addresses"` // CIDR notation
}

// ReadyQuery is carried in the query string of GET /v1/ready.
type ReadyQuery struct {
	Timeout      time.Duration // 0 answers immediately
	Mounts       []string      // absolute mount points that must be mounted
	DefaultRoute bool          // require a default route
}

// BootState reports whether the guest finished booting.
type BootState struct {
	Done   bool   `json:"done"`
	Init   string `json:"init"`
	State  string `json:"state"`            // init's own word, e.g. "running", "degraded"
	Detail string `json:"detail,omitempty"` // why it is not done or how it was decided
}

// MountState is one requested mount point.
type MountState struct {
	Path    string `json:"path"`
	Mounted bool   `json:"mounted"`
	FSType  string `json:"fstype,omitempty"`
}

// RouteState reports the default route, per address family.
type RouteState struct {
	IPv4    bool   `json:"ipv4"`
	IPv6    bool   `json:"ipv6"`
	Gateway string `json:"gateway,omitempty"`
}

// PeerRoute is how the machine reaches its peers when no frame goes from one machine to another: the host's address Via is on the link
// itself (an on-link route to Via/32, so the interface's own address can be a /32 that has no neighbours), and Network, the peers' network,
// is reached through Via. The agent makes both routes with the metric of the default route it makes (and no other), records them, and
// removes them again, and only them, when they are no longer wanted. The default route through Gateway, when there is one, needs no
// subnet of the interface's addresses to hold Via: the on-link route does.
type PeerRoute struct {
	// Network is the peers' network in CIDR notation (10.99.N.0/24): an IPv4 network that contains Via.
	Network string `json:"network"`
	// Via is the host's address on the network: an IPv4 unicast address inside Network that is none of the interface's own.
	Via string `json:"via"`
}

// Ready is the reply to GET /v1/ready.
type Ready struct {
	Ready        bool             `json:"ready"`
	Boot         BootState        `json:"boot"`
	Network      NetworkReadiness `json:"network"`
	Mounts       []MountState     `json:"mounts,omitempty"`
	DefaultRoute RouteState       `json:"default_route"`
	Problems     []string         `json:"problems,omitempty"`
}

// NetworkReadiness compares configured interfaces with what they have.
type NetworkReadiness struct {
	Interfaces []Interface `json:"interfaces"`
	// Pending names configured interfaces that are missing or lack addresses.
	Pending []string `json:"pending,omitempty"`
}

// NetworkConfig is the body of PUT /v1/network. It replaces the whole desired
// state, which the agent persists and reapplies at start and after changes.
type NetworkConfig struct {
	Hostname   string            `json:"hostname,omitempty"`
	Interfaces []InterfaceConfig `json:"interfaces,omitempty"`
	// OpenPorts are the guest ports the host forwards to: a firewall that
	// would refuse them is told to let them in (Windows only; another system's
	// agent refuses a config that has any, naming this field). It is the whole
	// list: a port that is no longer in it has its rule removed again.
	OpenPorts []PortRule `json:"open_ports,omitempty"`
	// Hosts are names the machine gets for its peers: an isolated machine has no resolver, so the agent keeps a marked
	// block in the machine's hosts file (an agent without CapNetHosts refuses a request that has any, naming this field).
	// It is the whole list: what is no longer in it is removed again.
	Hosts []HostEntry `json:"hosts,omitempty"`
	// DNS are the resolvers of the machine, in the order they are asked (at most 3; IPv4 or IPv6 addresses). With them the agent
	// makes them the only resolvers of the machine and every name goes to them, and takes its own settings out again when the
	// list is empty. An agent without CapNetGateway refuses a request that has any, naming this field.
	DNS []string `json:"dns,omitempty"`
	// Isolated: the machine has no way to a network beyond its peers, and no DHCP server to wait for. The agent then
	// keeps the boot from waiting for a network that never comes (the wait-online services of systemd and NetworkManager
	// would hold it for two minutes). An agent without CapNetHosts refuses a request that says it, naming this field.
	Isolated bool `json:"isolated,omitempty"`
}

// HostEntry is one line of the hosts block: an address and the names it has.
type HostEntry struct {
	Address string   `json:"address"`
	Names   []string `json:"names"`
}

// PortRule is one guest port to let through the guest's firewall.
type PortRule struct {
	Port     int    `json:"port"`
	Protocol string `json:"protocol"` // tcp or udp
}

// InterfaceConfig configures one interface, found by MAC address because
// names differ between images and kernels.
type InterfaceConfig struct {
	MAC string `json:"mac"`
	// AutoConfig false leaves the interface entirely alone.
	AutoConfig bool `json:"auto_config"`
	// Addresses are fixed addresses in CIDR notation. With none, the interface
	// is treated as DHCP: the agent has no DHCP client and only reports what
	// the guest's own network manager assigned.
	Addresses []string `json:"addresses,omitempty"`
	// Gateway is an IPv4 address inside the subnet of one of Addresses: the agent makes it the interface's default route (the
	// metric is the lowest it can have so that it wins over a route the guest's own network manager made), and removes the route
	// again when it is no longer wanted. Needs Addresses (a DHCP or unmanaged interface refuses it) and CapNetGateway.
	Gateway string `json:"gateway,omitempty"`
	// PeerRoute is the route to the machine's peers on a network whose ports the host keeps from each other (routed peers). Needs Addresses (a
	// DHCP or unmanaged interface refuses it) and CapNetPeersRouted; an agent that lacks it refuses a request that has it, naming this field.
	PeerRoute *PeerRoute `json:"peer_route,omitempty"`
}

// NetworkStatus is the reply to PUT /v1/network.
type NetworkStatus struct {
	Hostname   string            `json:"hostname,omitempty"`
	Interfaces []InterfaceStatus `json:"interfaces"`
	// DNS says how the requested resolvers are in force: "systemd-resolved", "resolv.conf" or, when it could not be done,
	// "not set" (a warning says why). Empty when none were requested.
	DNS      string   `json:"dns,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

// ShareConfig is the body of PUT /v1/shares: all the folders of the host that
// the agent has to keep mounted (Windows). It replaces the whole list, which
// the agent persists and mounts again at every start.
type ShareConfig struct {
	Shares []Share `json:"shares"`
}

// Share is one virtiofs device of the machine and where it is to appear.
type Share struct {
	// Tag is the mount tag Incus gave the device ("incus_" and its name).
	Tag string `json:"tag"`
	// MountPoint is a Windows path: a drive ("Z:") or a folder ("C:\vagrant").
	MountPoint string `json:"mount_point"`
	// UID and GID are the ids the files are shown as owned by (the project
	// owner's on the host).
	UID int `json:"uid"`
	GID int `json:"gid"`
}

// ShareStatus is the reply to PUT /v1/shares.
type ShareStatus struct {
	Shares   []ShareState `json:"shares"`
	Warnings []string     `json:"warnings,omitempty"`
}

// ShareState says what became of one share.
type ShareState struct {
	Tag        string `json:"tag"`
	MountPoint string `json:"mount_point"`
	Mounted    bool   `json:"mounted"`
	// Error says why it is not mounted, when the agent knows.
	Error string `json:"error,omitempty"`
}

// Interface modes in InterfaceStatus.
const (
	ModeStatic    = "static"
	ModeDHCP      = "dhcp"
	ModeUnmanaged = "unmanaged"
)

// InterfaceStatus reports what was applied to one configured interface.
type InterfaceStatus struct {
	MAC       string   `json:"mac"`
	Name      string   `json:"name,omitempty"`
	Mode      string   `json:"mode"`
	Found     bool     `json:"found"`
	Up        bool     `json:"up"`
	Addresses []string `json:"addresses"` // everything the interface has now
	Applied   bool     `json:"applied"`   // every requested address is present
	// Routed: the requested gateway is the interface's default route now.
	Routed bool   `json:"routed,omitempty"`
	Error  string `json:"error,omitempty"`
}

// UserRequest is the body of PUT /v1/user.
type UserRequest struct {
	Name  string `json:"name"`
	UID   *int   `json:"uid,omitempty"`
	GID   *int   `json:"gid,omitempty"`
	Home  string `json:"home,omitempty"`
	Shell string `json:"shell,omitempty"`
	// Sudo grants passwordless sudo when sudo is installed.
	Sudo bool `json:"sudo"`
	// AuthorizedKeys are written into a marked block; keys outside it survive.
	AuthorizedKeys []string `json:"authorized_keys,omitempty"`
	// SSH starts and enables the SSH server if one is installed.
	SSH bool `json:"ssh"`
	// TakeIDs makes UID and GID wishes instead of requirements, for an
	// account that doesn't exist yet. Where they belong to another ordinary
	// account of the image that nothing is running as, that account is moved
	// to free ids; where that is not possible the new account gets ids of
	// its own, and UserStatus.Notes says why. Root's ids are never taken.
	TakeIDs bool `json:"take_ids,omitempty"`
}

// UserStatus is the reply to PUT /v1/user.
type UserStatus struct {
	Name     string    `json:"name"`
	UID      int       `json:"uid"`
	GID      int       `json:"gid"`
	Home     string    `json:"home"`
	Shell    string    `json:"shell"`
	Created  bool      `json:"created"`
	Sudo     SudoState `json:"sudo"`
	SSH      SSHState  `json:"ssh"`
	Warnings []string  `json:"warnings,omitempty"`
	// Notes say what was done about the ids TakeIDs asked for, and what was not.
	Notes []string `json:"notes,omitempty"`
}

// The states of SignInStatus.State.
const (
	// SignInOn: the account's password is the one the host holds and Windows signs the account in at boot.
	SignInOn = "on"
	// SignInOff: automatic sign-in is switched off (asked for); the password is as it was.
	SignInOff = "off"
	// SignInChanged: the account's password is not the one the host holds (somebody changed it) or the
	// agent can't tell that it is the one it set; nothing was changed. Reset takes the account back.
	SignInChanged = "changed"
)

// SignInRequest is the body of PUT /v1/signin: set the password of the machine's user and make Windows sign
// that user in on the console at boot. The password travels only here, in the body of this request; the agent
// never writes it to a log, a file, a command line or an answer, and keeps it only as the LSA secret that
// Winlogon reads. Windows machines only (anywhere else: 409 with Code unsupported).
type SignInRequest struct {
	Name string `json:"name"`
	// Enable false turns automatic sign-in off and removes the secret; the account's password is not touched.
	Enable bool `json:"enable"`
	// Password is the password to give the account (Enable only).
	Password string `json:"password,omitempty"`
	// Previous is the password the host believes the account has now, if it holds one. The agent sets Password
	// only if Previous is the account's password, or the account still has the random one that the agent made
	// when it created it, or Reset is set.
	Previous string `json:"previous,omitempty"`
	// Reset sets Password whatever the account has now: a person asked to take the account back.
	Reset bool `json:"reset,omitempty"`
	// Earlier are passwords the host set before Previous. A disk restored from a snapshot has one of them: the
	// agent then sets Password again (the account is the host's, not a person's).
	Earlier []string `json:"earlier,omitempty"`
	// Forget (with Enable false) also gives the account a new random password that nobody knows, as when the agent
	// made it: for a machine that becomes a box, which must never carry a password the host made.
	Forget bool `json:"forget,omitempty"`
}

// SignInStatus is the reply to PUT /v1/signin. It never holds a password.
type SignInStatus struct {
	Name  string `json:"name"`
	State string `json:"state"`
	// PasswordIsSet says that the account's password is the request's Password now.
	PasswordIsSet bool `json:"password_is_set"`
	// Detail is a sentence for a person: what was found or done.
	Detail string `json:"detail,omitempty"`
}

// SudoState reports the sudo drop-in.
type SudoState struct {
	Available  bool   `json:"available"` // sudo and visudo are installed
	Configured bool   `json:"configured"`
	Detail     string `json:"detail,omitempty"`
}

// SSHState reports the SSH server.
type SSHState struct {
	Available bool     `json:"available"` // an sshd binary is installed
	Running   bool     `json:"running"`   // something answers with an SSH banner on Port
	Enabled   bool     `json:"enabled"`   // set to start at boot (systemd/OpenRC only)
	Port      int      `json:"port,omitempty"`
	HostKeys  []string `json:"host_keys,omitempty"` // public keys, "type base64"
	Detail    string   `json:"detail,omitempty"`
}

// File kinds for FilesQuery.
const (
	KindFile = "file"
	KindDir  = "dir"
)

// FilesQuery is carried in the query string of POST /v1/files, whose body is a
// tar stream.
//
// Kind "file": the archive holds exactly one regular file. If Dest is an
// existing directory or ends in "/", the file goes inside it under its
// archive name; otherwise Dest is the file's path.
//
// Kind "dir": if Contents is true the archive is unpacked into Dest
// (created if needed). Otherwise the archive has one top-level directory X:
// when Dest is an existing directory (or ends in "/") the result is Dest/X,
// else Dest itself takes X's place. This matches scp -r and cp -r, which is
// what Vagrant's file provisioner relies on.
type FilesQuery struct {
	Dest     string
	User     string // empty means root
	Kind     string
	Contents bool
}

// FilesResult is the reply to POST /v1/files.
type FilesResult struct {
	Dest  string `json:"dest"` // where the file or directory ended up
	Files int    `json:"files"`
	Dirs  int    `json:"dirs"`
	Bytes int64  `json:"bytes"`
}

// JobRequest is the body of POST /v1/jobs. The client chooses the ID, so a
// retry after a lost reply starts nothing twice.
type JobRequest struct {
	ID   string  `json:"id"`
	Spec JobSpec `json:"spec"`
}

// JobSpec describes a job. Exactly one of Argv or Script must be set.
type JobSpec struct {
	Argv   []string          `json:"argv,omitempty"`
	Script string            `json:"script,omitempty"`
	Args   []string          `json:"args,omitempty"` // appended to Argv, or passed to the script
	Env    map[string]string `json:"env,omitempty"`
	Dir    string            `json:"dir,omitempty"`  // default: the user's home, else /
	User   string            `json:"user,omitempty"` // default: root (on Windows: LocalSystem)
	// Interpreter is how a Windows guest runs Script: InterpreterPowerShell
	// (the default) or InterpreterCmd for batch files. A Linux guest runs a
	// script by its #! line and refuses a non-empty Interpreter.
	Interpreter string `json:"interpreter,omitempty"`
	// MaxOutputBytes caps recorded output; beyond it a "truncated" event is
	// written and further output is discarded without failing the job.
	MaxOutputBytes int64 `json:"max_output_bytes,omitempty"`
}

// Validate checks a spec before it is sent or accepted.
func (s *JobSpec) Validate() error {
	if (len(s.Argv) == 0) == (s.Script == "") {
		return fmt.Errorf("exactly one of argv and script is required")
	}
	if len(s.Script) > MaxScriptBytes {
		return fmt.Errorf("script exceeds %d bytes", MaxScriptBytes)
	}
	if strings.ContainsRune(s.Script, 0) {
		return fmt.Errorf("script contains a NUL byte")
	}
	if len(s.Argv)+len(s.Args) > 4096 {
		return fmt.Errorf("too many arguments")
	}
	for _, a := range append(append([]string{}, s.Argv...), s.Args...) {
		if strings.ContainsRune(a, 0) || len(a) > 128<<10 {
			return fmt.Errorf("invalid argument")
		}
	}
	if len(s.Argv) > 0 && s.Argv[0] == "" {
		return fmt.Errorf("argv[0] is empty")
	}
	for k, v := range s.Env {
		if k == "" || strings.ContainsAny(k, "=\x00") || strings.ContainsRune(v, 0) {
			return fmt.Errorf("invalid environment variable %q", k)
		}
	}
	if len(s.Env) > 4096 {
		return fmt.Errorf("too many environment variables")
	}
	if s.Dir != "" && !IsAbsGuestPath(s.Dir) {
		return fmt.Errorf("dir must be absolute")
	}
	if s.User != "" && !ValidAccountName(s.User) {
		return fmt.Errorf("invalid user %q", s.User)
	}
	if err := ValidInterpreter(s.Interpreter); err != nil {
		return err
	}
	if s.Interpreter != "" && s.Script == "" {
		return fmt.Errorf("interpreter applies to a script, not to argv")
	}
	if s.MaxOutputBytes < 0 || s.MaxOutputBytes > MaxOutputLimit {
		return fmt.Errorf("max_output_bytes out of range")
	}
	return nil
}

// JobState is where a job is in its life.
type JobState string

// Job states. Everything except running is final.
const (
	JobRunning   JobState = "running"
	JobSucceeded JobState = "succeeded" // exit status 0
	JobFailed    JobState = "failed"    // non-zero exit, killed by a signal, or could not start
	JobCanceled  JobState = "canceled"
	// JobLost means the job was interrupted by something other than cancel:
	// a reboot, a container restart, or its runner being killed.
	JobLost JobState = "lost"
)

// Final reports whether the state can no longer change.
func (s JobState) Final() bool { return s != JobRunning }

// Known reports whether s is a state this version understands.
func (s JobState) Known() bool {
	switch s {
	case JobRunning, JobSucceeded, JobFailed, JobCanceled, JobLost:
		return true
	}
	return false
}

// Job is a job's status.
type Job struct {
	ID       string    `json:"id"`
	State    JobState  `json:"state"`
	User     string    `json:"user,omitempty"`
	Created  time.Time `json:"created"`
	Started  time.Time `json:"started,omitzero"`
	Finished time.Time `json:"finished,omitzero"`
	// ExitCode is nil unless the process exited normally.
	ExitCode *int   `json:"exit_code,omitempty"`
	Signal   string `json:"signal,omitempty"`
	Error    string `json:"error,omitempty"`
	// OutputBytes counts recorded output; Truncated is set once the cap hit.
	OutputBytes int64 `json:"output_bytes"`
	Truncated   bool  `json:"truncated,omitempty"`
	// LastEventID is the ID of the last recorded output event; it is only
	// meaningful once the job is final. The terminal "end" event has the ID
	// LastEventID+1.
	LastEventID uint64 `json:"last_event_id,omitempty"`
}

// Event streams.
const (
	StreamStdout    = "stdout"
	StreamStderr    = "stderr"
	StreamTruncated = "truncated" // output cap reached; later output is dropped
	StreamEnd       = "end"       // final event; Job holds the final status
	StreamPing      = "ping"      // keep-alive, ID 0, not part of the log
)

// JobEvent is one line of the NDJSON reply to GET /v1/jobs/{id}/events.
type JobEvent struct {
	ID     uint64 `json:"id"`
	Stream string `json:"stream"`
	Data   []byte `json:"data,omitempty"`
	Job    *Job   `json:"job,omitempty"`
}

// JobList is the reply to GET /v1/jobs.
type JobList struct {
	Jobs []Job `json:"jobs"`
}

// DesktopRequest is the body of POST /v1/desktop. The desktop runs as User,
// never as root. Zero Width and Height mean the default (1920x1080); Keymap is
// an xkb layout name from kblayouts ("us" when it is empty and the locale says nothing). Locale (optional, like "ja_JP.UTF-8") picks the
// language of application names; empty uses the guest's own setting.
type DesktopRequest struct {
	User   string `json:"user"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
	Keymap string `json:"keymap,omitempty"`
	Locale string `json:"locale,omitempty"`
}

// DesktopStatus is the reply to GET and POST /v1/desktop.
type DesktopStatus struct {
	Running bool   `json:"running"`
	User    string `json:"user,omitempty"`
	Width   int    `json:"width,omitempty"`
	Height  int    `json:"height,omitempty"`
	Keymap  string `json:"keymap,omitempty"`
	// LastKeymap is the layout the desktop had when it last ran, while it is not
	// running ("" before it ran, and from an agent without CapKeymaps). A start that
	// names no layout takes it.
	LastKeymap string `json:"last_keymap,omitempty"`
	// WaylandDisplay and RuntimeDir are what a program needs to draw on it.
	WaylandDisplay string `json:"wayland_display,omitempty"`
	RuntimeDir     string `json:"runtime_dir,omitempty"`
	// Error says why the desktop is not running when it ended or could not
	// start (the last crash, with the tail of its log).
	Error string `json:"error,omitempty"`
	// ExeSHA256 is the SHA-256 (lowercase hex) of the program the running
	// desktop process was started from. It differs from Info.ExeSHA256 when the
	// agent was replaced while the desktop ran: the desktop then runs older
	// code until it is stopped and started. Empty when unknown (a desktop
	// started before the agent recorded it, or a system without this).
	ExeSHA256 string `json:"exe_sha256,omitempty"`

	// Enabled is kept in the guest: the first start turns it on, stopping the
	// desktop turns it off. While it is on the agent starts the desktop again
	// at boot, with its last size, keymap and locale, and after a crash (a few
	// times; Error says why when it gave up). Running can be false while
	// Enabled is true.
	Enabled bool `json:"enabled,omitempty"`
	// DBusAddress is the desktop's session bus, when it has one.
	DBusAddress string `json:"dbus_address,omitempty"`
	// Missing names what is not installed in the machine and that the desktop
	// wants: DesktopDepDBus. InstallDesktopDeps installs it, when asked to.
	Missing []string `json:"missing,omitempty"`
	// Env is what a program needs to draw on the desktop, set in every
	// terminal of the machine's user: WAYLAND_DISPLAY (an absolute path, so
	// XDG_RUNTIME_DIR can stay what the system made it), DBUS_SESSION_BUS_ADDRESS
	// when there is a bus, and the toolkit hints. Only while Running. Set
	// XDG_RUNTIME_DIR to RuntimeDir only when the shell has none; never
	// replace one.
	Env map[string]string `json:"env,omitempty"`
	// ProfileScript is the file that gives login shells (ssh) those variables,
	// written while the desktop is enabled. A shell that was open before has to
	// load it: ". " followed by this path.
	ProfileScript string `json:"profile_script,omitempty"`
	// Notes are things the user should know, as sentences (for instance that a
	// file of ours could not be written because another one is in its place).
	Notes []string `json:"notes,omitempty"`
}

// What the desktop can ask to have installed (DesktopStatus.Missing).
const DesktopDepDBus = "dbus"

// DesktopInstall is the answer to the installation of what is missing.
type DesktopInstall struct {
	Installed []string `json:"installed,omitempty"` // what was missing and is there now
	Manager   string   `json:"manager,omitempty"`   // apt, dnf, apk, pacman or zypper
	Output    string   `json:"output,omitempty"`    // the end of the package manager's output
}

// DesktopApp is one launchable application of the machine's menu, or a program
// that has windows and is not in the menu (Unlisted). ID is an opaque string
// that only means something to the guest that made it (on Linux the desktop
// entry's ID); callers pass it back unchanged.
//
// A plain GET /v1/desktop/apps fills ID, Name and Comment only, as it always
// did. A request with a DesktopAppsQuery fills the rest too.
type DesktopApp struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Comment string `json:"comment,omitempty"`

	GenericName string   `json:"generic_name,omitempty"` // "Web Browser", in the user's language
	Categories  []string `json:"categories,omitempty"`   // the menu's categories, as the guest writes them ("Network", "WebBrowser")
	Keywords    []string `json:"keywords,omitempty"`     // the user's language only; a search looks at every language

	// Running is set when a window of the application is open. Windows are
	// their IDs (see DesktopWindow.App for how a window is tied to an
	// application), the lowest window first.
	Running bool     `json:"running,omitempty"`
	Windows []uint32 `json:"windows,omitempty"`

	// Unlisted marks a program that is not in the menu but has windows: ID is
	// empty, Name and Process are the name of its process. Such a program
	// cannot be started by ID.
	Unlisted bool   `json:"unlisted,omitempty"`
	Process  string `json:"process,omitempty"`
}

// DesktopApps is the reply to GET /v1/desktop/apps.
type DesktopApps struct {
	Apps []DesktopApp `json:"apps"`
	// Searched is set by an agent that understood a DesktopAppsQuery. An agent
	// that did not ignores the parameters and returns every application.
	Searched bool `json:"searched,omitempty"`
	// Total is the number of applications that matched, before Limit cut the
	// list.
	Total int `json:"total,omitempty"`
}

// DesktopAppsQuery are the query parameters of GET /v1/desktop/apps that make
// it a search. The search is done in the guest, because a desktop entry has
// its name, description and keywords in dozens of languages and a reply that
// carried all of them for hundreds of applications would be megabytes.
type DesktopAppsQuery struct {
	// Query is matched against the ID, the names, descriptions, generic names
	// and keywords of every language the entry has, and its categories. Every
	// word of it must match something; case, accents of Latin letters, width
	// and hiragana against katakana make no difference. Empty matches all.
	Query string
	// Running leaves out the applications that have no window.
	Running bool
	// Limit is the most applications returned (DefaultAppsLimit when 0). The
	// best matches come first: a name that starts with the query, then other
	// names, then the rest; running applications before the others.
	Limit int
	// Target is TargetDesktop (the default) or TargetConsole: the menu of the
	// session that is on the machine's screen, for whoever is signed in. The
	// windows of a console are not known, so Running is refused with it.
	Target string
}

// Where an application is started or listed (DesktopOpen.Target,
// DesktopAppsQuery.Target).
const (
	TargetDesktop = "desktop" // the agent's own desktop
	TargetConsole = "console" // the graphical session on the machine's screen
)

func validTarget(t string) error {
	switch t {
	case "", TargetDesktop, TargetConsole:
		return nil
	}
	return fmt.Errorf("target must be %q or %q", TargetDesktop, TargetConsole)
}

// Limits of a DesktopAppsQuery.
const (
	MaxAppsQuery     = 200
	DefaultAppsLimit = 30
	MaxAppsLimit     = 500
)

// Validate checks a search.
func (q *DesktopAppsQuery) Validate() error {
	if len(q.Query) > MaxAppsQuery || !utf8.ValidString(q.Query) || strings.ContainsRune(q.Query, 0) {
		return fmt.Errorf("query must be valid UTF-8 of at most %d bytes", MaxAppsQuery)
	}
	if q.Limit < 0 || q.Limit > MaxAppsLimit {
		return fmt.Errorf("limit must be 0-%d", MaxAppsLimit)
	}
	if err := validTarget(q.Target); err != nil {
		return err
	}
	if q.Target == TargetConsole && q.Running {
		return fmt.Errorf("running: the windows of a console are not known")
	}
	return nil
}

// Values encodes the search as the query string of PathDesktopApps.
func (q DesktopAppsQuery) Values() url.Values {
	v := url.Values{"search": {"1"}}
	if q.Query != "" {
		v.Set("query", q.Query)
	}
	if q.Running {
		v.Set("running", "1")
	}
	if q.Limit != 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	if q.Target != "" {
		v.Set("target", q.Target)
	}
	return v
}

// ParseAppsQuery is the guest's view of Values. ok is false when the request
// is not a search.
func ParseAppsQuery(v url.Values) (q DesktopAppsQuery, ok bool, err error) {
	if v.Get("search") == "" {
		return q, false, nil
	}
	q.Query = v.Get("query")
	q.Running = v.Get("running") == "1"
	q.Target = v.Get("target")
	if l := v.Get("limit"); l != "" {
		if q.Limit, err = strconv.Atoi(l); err != nil {
			return q, true, fmt.Errorf("limit must be a number")
		}
	}
	return q, true, q.Validate()
}

// DesktopLaunch is the body of POST /v1/desktop/launch: exactly one of App
// (an application id from DesktopApps) and Command (an argument vector, run
// without a shell).
type DesktopLaunch struct {
	App     string   `json:"app,omitempty"`
	Command []string `json:"command,omitempty"`
}

// DesktopWindow is a window on the desktop (a toplevel that is shown).
type DesktopWindow struct {
	// ID names the window while it exists. It is not reused while the desktop
	// runs; a new desktop starts again from 1.
	ID       uint32 `json:"id"`
	ParentID uint32 `json:"parent_id,omitempty"` // the window this one is a dialog of
	// Modal is set on a dialog that blocks its parent: the program said so
	// (on Linux, xdg_dialog_v1 set_modal; on Windows, the owner is disabled).
	// A child that does not block its parent (a find bar, a tool palette)
	// is not modal.
	Modal bool   `json:"modal,omitempty"`
	Title string `json:"title,omitempty"`
	AppID string `json:"app_id,omitempty"`
	// X, Y, Width and Height are in desktop pixels and cover what a person
	// sees as the window: with its frame when the desktop draws one, and
	// without the shadows an application draws around itself.
	X          int  `json:"x"`
	Y          int  `json:"y"`
	Width      int  `json:"width"`
	Height     int  `json:"height"`
	Focused    bool `json:"focused,omitempty"` // receives the keyboard
	Maximized  bool `json:"maximized,omitempty"`
	Fullscreen bool `json:"fullscreen,omitempty"`

	// LastUse says when a person or a program last used the window: a number
	// that grows with each use (a click, a switch, an application asking to be
	// shown), so that the window with the largest one is the one used last.
	// Zero is a window that was never given the keyboard.
	LastUse uint64 `json:"last_use,omitempty"`

	// Process is the name of the program that owns the window and PID its
	// process ID, as the guest's kernel reports them. Several windows can share a process and an
	// application can have several processes. They are guest text.
	Process string `json:"process,omitempty"`
	PID     int    `json:"pid,omitempty"`

	// App is the ID of the application (a DesktopApp) this window belongs to,
	// and AppMatch how sure that is. A link is never made up: without a match
	// both are empty. The levels, from the surest:
	//   id      the window's app_id is the entry's ID or its StartupWMClass
	//   launch  we started the program for that application and the window is
	//           of that launch (it passed our activation token, or it is the
	//           process we started) and its app_id says nothing else
	//   near    the app_id differs only in case or in how a reverse-DNS name is
	//           written ("org.gnome.TextEditor" and "texteditor")
	//   exe     the program's file is the one the entry runs
	// App is set only if exactly one application fits at the level reached.
	// When several fit alike (two entries run one program), App is empty and
	// AppAlso lists them (at most MaxAppAlso).
	App      string   `json:"app,omitempty"`
	AppMatch string   `json:"app_match,omitempty"`
	AppAlso  []string `json:"app_also,omitempty"`
	// Pending is only set in the answer to an arrange request: the
	// application did not draw at the new size within the time allowed
	// (ArrangeWait), so the rectangle is what the window had then.
	Pending bool `json:"pending,omitempty"`
}

// Levels of DesktopWindow.AppMatch.
const (
	MatchID     = "id"
	MatchLaunch = "launch"
	MatchNear   = "near"
	MatchExe    = "exe"
	MaxAppAlso  = 8
)

// WindowArrange is the body of POST /v1/desktop/arrange: change the size and
// position of a window, or maximize or restore it. Width and Height are those
// of DesktopWindow: the window as a person sees it, with the title bar and
// frame when the desktop draws them, without an application's own shadows. X
// and Y are the position of its top left corner. What is left out stays as it
// is. Resizing or moving a maximized or fullscreen window restores it first.
//
// An application can refuse or adjust a size (terminals snap to whole
// characters, many programs have a minimum or maximum), so the answer says what
// the window really has. A window with a fixed size is refused (CodeFixedSize);
// so is a window that a person is moving or resizing (CodeUserBusy). A window
// is kept where a person can reach its title: a position is moved inwards.
//
// On a Windows machine (CapWindowArrange) the same fields and the same answer
// hold, with these differences: the rectangle is the visible frame, not the
// invisible borders the system adds around it; a window of an elevated
// program is refused (CodeElevatedWindow); a program that does not answer
// does not hold the call up (DesktopWindow.Pending is set after ArrangeWait);
// and while the secure desktop is shown it is refused (CodeSecureDesktop).
type WindowArrange struct {
	ID       uint32 `json:"id"`
	Width    *int   `json:"width,omitempty"`
	Height   *int   `json:"height,omitempty"`
	X        *int   `json:"x,omitempty"`
	Y        *int   `json:"y,omitempty"`
	Maximize bool   `json:"maximize,omitempty"`
	Restore  bool   `json:"restore,omitempty"`
}

// ArrangeWait is how long the agent waits for an application to draw at its
// new size.
const ArrangeWait = 4 * time.Second

// Validate refuses what makes no sense, naming the field.
func (a *WindowArrange) Validate() error {
	if a.ID == 0 {
		return fmt.Errorf("id: a window id is required")
	}
	if a.Maximize && a.Restore {
		return fmt.Errorf("maximize and restore cannot be combined")
	}
	if a.Maximize && (a.Width != nil || a.Height != nil) {
		return fmt.Errorf("maximize cannot be combined with width or height")
	}
	if a.Maximize && (a.X != nil || a.Y != nil) {
		return fmt.Errorf("maximize cannot be combined with x or y")
	}
	if a.Width == nil && a.Height == nil && a.X == nil && a.Y == nil && !a.Maximize && !a.Restore {
		return fmt.Errorf("nothing to do: give width, height, x, y, maximize or restore")
	}
	if a.Width != nil && (*a.Width < 1 || *a.Width > DesktopMaxSize) {
		return fmt.Errorf("width must be 1-%d", DesktopMaxSize)
	}
	if a.Height != nil && (*a.Height < 1 || *a.Height > DesktopMaxSize) {
		return fmt.Errorf("height must be 1-%d", DesktopMaxSize)
	}
	if a.X != nil && (*a.X < -MaxDesktopCoord || *a.X > MaxDesktopCoord) {
		return fmt.Errorf("x must be within %d of 0", MaxDesktopCoord)
	}
	if a.Y != nil && (*a.Y < -MaxDesktopCoord || *a.Y > MaxDesktopCoord) {
		return fmt.Errorf("y must be within %d of 0", MaxDesktopCoord)
	}
	return nil
}

// ---- open, switch, close ----

// DesktopOpen is the body of POST /v1/desktop/open: start an application (or
// a command) and wait for the window that belongs to this start. Exactly one
// of App and Command, as in DesktopLaunch (the other fields of
// DesktopLaunch's Validate apply).
type DesktopOpen struct {
	App     string   `json:"app,omitempty"`
	Command []string `json:"command,omitempty"`
	// WaitMS is how long to wait for a window, 0 for DefaultOpenWaitMS. A
	// program that ended is still waited for a little, because many start by
	// handing over to a running instance and ending.
	WaitMS int `json:"wait_ms,omitempty"`
	// Target is TargetDesktop (the default) or TargetConsole: start it in the
	// graphical session that is on the machine's screen instead of the
	// agent's own desktop, as the user signed in there. The window can't be
	// followed: the outcome is OpenStarted, OpenExited or a refusal.
	Target string `json:"target,omitempty"`
	// CommandUser is for a Command on a console: the only user in whose
	// session it may start (the machine's own user). Without it a command is
	// refused: it is the daemon's to say whose terminal permission this is.
	// On Linux that is with TargetConsole; a Windows console is its desktop, so
	// there it comes with no target, and only from an agent with CapCommandUser.
	CommandUser string `json:"command_user,omitempty"`
}

// Limits of open and close.
const (
	DefaultOpenWaitMS  = 10000
	MaxOpenWaitMS      = 30000
	DefaultCloseWaitMS = 3000
	MaxCloseWaitMS     = 15000
	MaxOpenWindows     = 8
	MaxOpenOutput      = 600
)

// Validate checks an open request.
func (o *DesktopOpen) Validate() error {
	l := DesktopLaunch{App: o.App, Command: o.Command}
	if err := l.Validate(); err != nil {
		return err
	}
	if o.WaitMS < 0 || o.WaitMS > MaxOpenWaitMS {
		return fmt.Errorf("wait_ms must be 0-%d", MaxOpenWaitMS)
	}
	if err := validTarget(o.Target); err != nil {
		return err
	}
	if o.CommandUser != "" && !ValidUserName(o.CommandUser) {
		return fmt.Errorf("command_user is not a user name")
	}
	return nil
}

// Outcomes of DesktopOpened.Outcome.
const (
	// OpenWindow: a window appeared that belongs to this start.
	OpenWindow = "window"
	// OpenExisting: no new window, but a window of an application that was
	// already running was shown or raised for this start (a single-instance
	// program handed over). Window is that window.
	OpenExisting = "existing"
	// OpenNothing: nothing appeared in the time given. The program may still
	// be starting (Running).
	OpenNothing = "nothing"
	// OpenExited: the program ended before any window appeared, with ExitCode
	// (or Signal), and Output is the start of what it printed.
	OpenExited = "exited"
	// OpenStarted: only for a console, whose windows are not known: the
	// program was started in the session on the screen and still ran when
	// the wait ended. Whether and where it shows a window is for a
	// screenshot to say.
	OpenStarted = "started"
)

// How a window was tied to a start (DesktopOpened.Via), the surest first.
const (
	ViaToken   = "token"   // the program passed the activation token we gave it
	ViaProcess = "process" // the window's process is the one we started, or one of its descendants
	ViaApp     = "app"     // the window's application (see DesktopWindow.App) is the one we started
)

// DesktopOpened is the reply to open.
type DesktopOpened struct {
	Outcome string `json:"outcome"`
	// Window is the new window (the first one that is not a dialog), or for
	// OpenExisting the one that was shown. Windows are all windows of this
	// start, including Window, at most MaxOpenWindows.
	Window  *DesktopWindow  `json:"window,omitempty"`
	Windows []DesktopWindow `json:"windows,omitempty"`
	Via     string          `json:"via,omitempty"`
	PID     int             `json:"pid,omitempty"` // of the process we started
	Running bool            `json:"running"`       // that process was still running at the end
	Exited  bool            `json:"exited,omitempty"`
	// ExitCode and Signal tell how it ended, when it did (Signal is "" for a
	// normal exit). Output is the start of what it printed, as text.
	ExitCode int    `json:"exit_code,omitempty"`
	Signal   string `json:"signal,omitempty"`
	Output   string `json:"output,omitempty"`
	// User is, for a console, the user whose session it was started in (guest
	// text).
	User string `json:"user,omitempty"`
}

// WindowSwitch is the body of POST /v1/desktop/switch: raise a window with
// its dialogs and give it the keyboard (see DesktopSwitched for who gets it).
type WindowSwitch struct {
	ID uint32 `json:"id"`
}

// Validate checks a switch.
func (s *WindowSwitch) Validate() error {
	if s.ID == 0 {
		return fmt.Errorf("id: a window id is required")
	}
	return nil
}

// DesktopSwitched is the reply to a switch.
//
// The rule, for every guest: the window asked for gets the keyboard, exactly,
// unless it has an open dialog that blocks it (Modal): then the topmost
// modal dialog gets the keyboard, as a person would find it (the answer says
// so in Focus). Children that do not block their parent (a find bar, a tool
// palette, a second document with a parent set) never take the keyboard from
// the window that was asked for. They are listed in Children, so that the
// caller sees them, and raised with it. A caller that switches to an
// application chooses the window of the application with the largest
// LastUse (the family of a window that had the keyboard last counts as that
// window) and asks for it by ID.
//
// Window is the window asked for, Focus the one that has the keyboard now,
// Raised the windows put on top, the lowest first, Children every open window
// below Window (its dialogs, and theirs, at most MaxSwitchChildren), and
// Popups how many open menus were closed because they held the keyboard.
//
// Text that a person or an AI has committed with the input method before the
// switch is delivered to the window that had the keyboard then; text that is
// still being composed is dropped by the focus change.
type DesktopSwitched struct {
	Window   DesktopWindow   `json:"window"`
	Focus    DesktopWindow   `json:"focus"`
	Raised   []uint32        `json:"raised,omitempty"`
	Children []DesktopWindow `json:"children,omitempty"`
	Popups   int             `json:"popups,omitempty"`
}

// MaxSwitchChildren is the most windows listed in DesktopSwitched.Children.
const MaxSwitchChildren = 32

// WindowClose is the body of POST /v1/desktop/close: ask the window to close,
// as its close button does. Nothing is killed.
type WindowClose struct {
	ID     uint32 `json:"id"`
	WaitMS int    `json:"wait_ms,omitempty"` // 0 for DefaultCloseWaitMS
}

// Validate checks a close.
func (c *WindowClose) Validate() error {
	if c.ID == 0 {
		return fmt.Errorf("id: a window id is required")
	}
	if c.WaitMS < 0 || c.WaitMS > MaxCloseWaitMS {
		return fmt.Errorf("wait_ms must be 0-%d", MaxCloseWaitMS)
	}
	return nil
}

// Outcomes of DesktopClosed.Outcome.
const (
	CloseClosed  = "closed"  // the window is gone
	CloseDialog  = "dialog"  // the application opened a window instead ("Save changes?"): Dialogs
	CloseNothing = "nothing" // the window is still there and nothing new appeared in the time given
)

// DesktopClosed is the reply to a close. Window is the window asked to close
// when it is still open. Dialogs are the windows of the same program that
// appeared meanwhile, which is usually the question that stops the closing.
type DesktopClosed struct {
	Outcome string          `json:"outcome"`
	Window  *DesktopWindow  `json:"window,omitempty"`
	Dialogs []DesktopWindow `json:"dialogs,omitempty"`
}

// DesktopWindows lists the windows, the lowest first (the last one is on top).
type DesktopWindows struct {
	Width  int `json:"width"` // the desktop's size
	Height int `json:"height"`
	// Revision changes whenever anything in the list a person could see
	// changes: a window appears or goes, its title, rectangle, state, order or
	// application, who has the keyboard. It is set by agents that support
	// WindowsWatch and is not meaningful without it (0: not supported). It
	// says nothing about the number's size or order.
	Revision  uint64          `json:"revision,omitempty"`
	Windows   []DesktopWindow `json:"windows"`
	Truncated bool            `json:"truncated,omitempty"` // there were more than MaxDesktopWindows; the lowest are left out
}

// WindowsWatch are the query parameters of GET /v1/desktop/windows that make
// it a long poll: with After set to the Revision of a list the caller has, the
// agent answers when the list has a newer revision, or after WaitMS with the
// unchanged list. A revision other than the current one is answered at once.
// Without them the list is answered at once. An agent that does not know them
// answers at once with Revision 0, which the caller takes as "poll".
type WindowsWatch struct {
	After  uint64
	WaitMS int
}

// MaxWatchWaitMS is the longest a watch is held.
const MaxWatchWaitMS = 15000

// Validate checks a watch.
func (w WindowsWatch) Validate() error {
	if w.WaitMS < 0 || w.WaitMS > MaxWatchWaitMS {
		return fmt.Errorf("wait_ms must be 0-%d", MaxWatchWaitMS)
	}
	if w.After == 0 && w.WaitMS != 0 {
		return fmt.Errorf("wait_ms needs after (the revision of the list you have)")
	}
	return nil
}

// Values encodes the watch as the query string of PathDesktopWindows.
func (w WindowsWatch) Values() url.Values {
	v := url.Values{}
	if w.After != 0 {
		v.Set("after", strconv.FormatUint(w.After, 10))
	}
	if w.WaitMS != 0 {
		v.Set("wait_ms", strconv.Itoa(w.WaitMS))
	}
	return v
}

// ParseWindowsWatch is the guest's view of Values.
func ParseWindowsWatch(v url.Values) (w WindowsWatch, err error) {
	if a := v.Get("after"); a != "" {
		if w.After, err = strconv.ParseUint(a, 10, 64); err != nil {
			return w, fmt.Errorf("after must be a number")
		}
	}
	if m := v.Get("wait_ms"); m != "" {
		if w.WaitMS, err = strconv.Atoi(m); err != nil {
			return w, fmt.Errorf("wait_ms must be a number")
		}
	}
	return w, w.Validate()
}

// DesktopRect is a rectangle in pixels.
type DesktopRect struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

// DesktopCaptureRequest asks for a picture. With no Window it is the desktop,
// all of it or Region (in desktop coordinates). With a Window it is that
// window alone, as if no other window covered it or were there, with its own
// popups; Region then is in the picture's own coordinates, where 0,0 is the
// top left corner of the window's rectangle in DesktopWindow.
type DesktopCaptureRequest struct {
	Window uint32       `json:"window,omitempty"`
	Region *DesktopRect `json:"region,omitempty"`
}

// DesktopCapture is the answer: a PNG and where it is on the desktop. A window
// that is partly outside the desktop is cut off at its edge; a window's popups
// can make the picture larger than the window's rectangle.
type DesktopCapture struct {
	X            int    `json:"x"` // the desktop position of the picture's top left corner
	Y            int    `json:"y"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	ScreenWidth  int    `json:"screen_width"`
	ScreenHeight int    `json:"screen_height"`
	Window       uint32 `json:"window,omitempty"`
	PNG          []byte `json:"png"`
}

// Desktop limits.
const (
	MaxDesktopWindows  = 256
	DesktopInstallTime = 10 * time.Minute         // the limit for the package manager
	MaxDesktopCoord    = 1 << 22                  // a window's position and size are within this, either way
	MaxCapturePNG      = 16 << 20                 // a larger picture is refused: ask for a region
	MaxCaptureBody     = MaxCapturePNG*4/3 + 4096 // the reply, with the PNG as base64
	DesktopMinSize     = 320
	DesktopMaxSize     = 7680
	DesktopDefaultW    = 1920
	DesktopDefaultH    = 1080
	DesktopMaxPixels   = 3840 * 2160 // the screen is kept as 32-bit pixels and copied per viewer
	MaxDesktopApps     = 5000
	MaxDesktopTextLen  = 512
	MaxDesktopCommand  = 256 // arguments
	MaxDesktopArgBytes = 32 << 10
)

// The layouts every agent knows; the rest of package kblayouts is for an
// agent with CapKeymaps.
const (
	KeymapUS = "us"
	KeymapJP = "jp"
)

// Validate checks a start request.
func (r *DesktopRequest) Validate() error {
	if !ValidUserName(r.User) {
		return fmt.Errorf("invalid user %q", r.User)
	}
	if r.User == "root" {
		return fmt.Errorf("the desktop never runs as root")
	}
	if (r.Width != 0 && (r.Width < DesktopMinSize || r.Width > DesktopMaxSize)) ||
		(r.Height != 0 && (r.Height < DesktopMinSize || r.Height > DesktopMaxSize)) {
		return fmt.Errorf("width and height must be %d-%d", DesktopMinSize, DesktopMaxSize)
	}
	if w, h := r.Size(); w*h > DesktopMaxPixels {
		return fmt.Errorf("a %dx%d screen is too large (at most %d pixels)", w, h, DesktopMaxPixels)
	}
	if r.Keymap != "" {
		if err := kblayouts.Validate("keymap", r.Keymap); err != nil {
			return err
		}
	}
	if r.Locale != "" && !ValidLocale(r.Locale) {
		return fmt.Errorf("invalid locale")
	}
	return nil
}

// Validate checks a launch request.
func (l *DesktopLaunch) Validate() error {
	if (l.App == "") == (len(l.Command) == 0) {
		return fmt.Errorf("exactly one of app and command is required")
	}
	if len(l.App) > 255 || strings.ContainsAny(l.App, "\x00/\n") {
		return fmt.Errorf("invalid app id")
	}
	if len(l.Command) > MaxDesktopCommand {
		return fmt.Errorf("too many arguments")
	}
	total := 0
	for _, a := range l.Command {
		total += len(a)
		if strings.ContainsRune(a, 0) {
			return fmt.Errorf("invalid argument")
		}
	}
	if total > MaxDesktopArgBytes {
		return fmt.Errorf("command too long")
	}
	if len(l.Command) > 0 && l.Command[0] == "" {
		return fmt.Errorf("command[0] is empty")
	}
	return nil
}

// Validate checks a capture request. Whether the region lies inside the
// desktop or the window is for the desktop to say.
func (r *DesktopCaptureRequest) Validate() error {
	if g := r.Region; g != nil {
		if g.X < 0 || g.Y < 0 || g.Width < 1 || g.Height < 1 ||
			g.Width > DesktopMaxSize || g.Height > DesktopMaxSize || g.X > DesktopMaxSize || g.Y > DesktopMaxSize {
			return fmt.Errorf("region: x and y must be 0 or more and width and height 1-%d", DesktopMaxSize)
		}
		if g.Width*g.Height > DesktopMaxPixels {
			return fmt.Errorf("region: too large (at most %d pixels)", DesktopMaxPixels)
		}
	}
	return nil
}

// Size returns the requested size with the defaults filled in.
func (r *DesktopRequest) Size() (int, int) {
	w, h := r.Width, r.Height
	if w == 0 {
		w = DesktopDefaultW
	}
	if h == 0 {
		h = DesktopDefaultH
	}
	return w, h
}

// ValidLocale reports whether s looks like a locale name such as ja_JP.UTF-8.
func ValidLocale(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '.' || r == '-' || r == '@') {
			return false
		}
	}
	return true
}

// ---- clipboard ----

// Clipboard actions and selections.
const (
	ClipRead  = "read"
	ClipSet   = "set"
	ClipClear = "clear"
	// ClipGuard is the daemon's: it tells the agent that an AI client holds
	// the screen (Bar) or no longer does. Barring removes the text that a
	// person's computer put on the clipboard and keeps a person's text from
	// getting onto it until the bar ends or its lease runs out.
	ClipGuard = "guard"

	SelClipboard = "clipboard"
	SelPrimary   = "primary"
)

// MaxClipboardText is the most bytes of clipboard text that is set or read
// in one call: the limit of the viewer link.
const MaxClipboardText = 1 << 20

// MaxClipboardLease is the longest a bar lasts without being renewed.
const MaxClipboardLease = 10 * time.Minute

// ClipboardRequest is the body of POST /v1/desktop/clipboard.
//
// ClipRead answers with what is on the selection: Max is how many bytes of text
// the caller wants at most (0 means MaxClipboardText). ClipSet puts Text on
// the selection, replacing what was there; the text stays until something
// replaces it, as long as the desktop runs. ClipClear empties it. ClipGuard
// is described at ClipGuard: Bar true starts (or renews) the bar for LeaseS
// seconds, false ends it; the answer says whether a person's text was removed.
// A person's text is what the viewer's clipboard sharing offered.
type ClipboardRequest struct {
	Action    string  `json:"action"`
	Selection string  `json:"selection,omitempty"` // SelClipboard (default) or SelPrimary
	Text      *string `json:"text,omitempty"`
	Max       int     `json:"max,omitempty"`
	Bar       bool    `json:"bar,omitempty"`
	LeaseS    int     `json:"lease_s,omitempty"`
}

// Validate refuses what makes no sense, naming the field.
func (r *ClipboardRequest) Validate() error {
	switch r.Selection {
	case "", SelClipboard, SelPrimary:
	default:
		return fmt.Errorf("selection: %q is neither %q nor %q", r.Selection, SelClipboard, SelPrimary)
	}
	if r.Max < 0 || r.Max > MaxClipboardText {
		return fmt.Errorf("max: must be 0-%d", MaxClipboardText)
	}
	switch r.Action {
	case ClipRead, ClipClear:
		if r.Text != nil {
			return fmt.Errorf("text: only set takes text")
		}
	case ClipSet:
		if r.Text == nil {
			return fmt.Errorf("text: set needs text")
		}
		if len(*r.Text) > MaxClipboardText {
			return fmt.Errorf("text: %d bytes is more than the %d that fit", len(*r.Text), MaxClipboardText)
		}
		if !utf8.ValidString(*r.Text) {
			return fmt.Errorf("text: not valid UTF-8")
		}
	case ClipGuard:
		if r.Bar && (r.LeaseS < 1 || time.Duration(r.LeaseS)*time.Second > MaxClipboardLease) {
			return fmt.Errorf("lease_s: must be 1-%d", int(MaxClipboardLease/time.Second))
		}
	default:
		return fmt.Errorf("action: %q is not read, set, clear or guard", r.Action)
	}
	return nil
}

// What a read found (ClipboardReply.Outcome).
const (
	ClipText    = "text"     // Text is the text (maybe cut)
	ClipEmpty   = "empty"    // nothing is on the selection
	ClipPicture = "picture"  // a picture and no text
	ClipFiles   = "files"    // files and no text
	ClipOther   = "other"    // something that is not text
	ClipPrivate = "private"  // the program marked it as private (a password): not read
	ClipNoReply = "no_reply" // the owner did not answer in time
	ClipGone    = "gone"     // the owner has gone
	ClipBadText = "bad_text" // the owner sent what is not UTF-8
	ClipDone    = "done"     // answer of set, clear and guard
)

// ClipboardReply is the answer to a ClipboardRequest. Of a read, Outcome says
// what was found; Text is set for ClipText: at most Max bytes, cut at a
// character, with Size the whole size when it is known (Unbounded says the owner
// sent more than MaxClipboardText bytes and Size is then 0). A picture, files or
// something else that is not text is the Outcome itself: no content is read.
// Cleared is of a guard: a person's text was removed from the clipboard or the
// primary selection.
type ClipboardReply struct {
	Outcome   string `json:"outcome"`
	Text      string `json:"text,omitempty"`
	Size      int    `json:"size,omitempty"`
	Cut       bool   `json:"cut,omitempty"`
	Unbounded bool   `json:"unbounded,omitempty"`
	Cleared   bool   `json:"cleared,omitempty"`
}
