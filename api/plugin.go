package api

import (
	"fmt"
	"strings"
	"time"
)

// The objects of the plugin mechanism (.agents/docs/design/plugins.md): a plugin is a service of one environment, a container the daemon
// makes from an image it ships, with a volume of the environment for its data and an API that machines and the host reach only through the
// daemon. Every field is described in openapi.yaml, and api/plugin_contract_test.go compares the two.

// Plugin states.
const (
	// PluginOff: the plugin is not enabled in the environment.
	PluginOff = "off"
	// PluginStarting: it is enabled and the container or the process is being started.
	PluginStarting = "starting"
	// PluginRunning: the container runs and the plugin's API answers.
	PluginRunning = "running"
	// PluginStopped: it is enabled and waits for what it is kept running for (a running machine in the environment).
	PluginStopped = "stopped"
	// PluginError: it failed to start the given number of times and is not retried until a person acts (a new enable, or an update).
	PluginError = "error"
)

// Callers of a plugin's endpoints, as the daemon says them in the Wei-Caller header (and, for a stream, in the first line).
const (
	PluginCallerMachine = "machine"
	PluginCallerPerson  = "person"
	PluginCallerDaemon  = "daemon"
	PluginCallerMCP     = "mcp"
)

// Kinds of a plugin's endpoints.
const (
	PluginEndpointHTTP   = "http"
	PluginEndpointStream = "stream"
)

// The state of a plugin's link with a machine of the environment: whether the machine's agent carries the plugin's socket.
const (
	PluginLinkConnected   = "connected"
	PluginLinkWaiting     = "waiting"
	PluginLinkUnsupported = "unsupported"
	PluginLinkError       = "error"
)

// Codes of the plugins feature.
const (
	// CodePluginsUnavailable: the daemon has no plugin service (409).
	CodePluginsUnavailable = "plugins_unavailable"
	// CodePluginUnknown: no plugin of that name ships with this daemon (404).
	CodePluginUnknown = "plugin_unknown"
	// CodePluginOff: the plugin is not enabled in the environment (409).
	CodePluginOff = "plugin_off"
	// CodePluginDown: the plugin is enabled and does not answer: it is starting, stopped or failed (503).
	CodePluginDown = "plugin_down"
	// CodePluginBadAnswer: the plugin is running and answered with what the daemon does not pass on: a status outside 200-599, or a
	// Content-Encoding other than identity (502). The plugin is up, so it is not CodePluginDown.
	CodePluginBadAnswer = "plugin_bad_answer"
	// CodeEndpointRefused: the plugin's manifest does not allow the call: an endpoint, a method, a path or a caller it does not list (403).
	CodeEndpointRefused = "endpoint_refused"
	// CodePluginLimit: a limit of the endpoint stopped the call: a request or an answer too large, too many at once, too fast (429, 413 or 502).
	CodePluginLimit = "plugin_limit"
	// CodeVolumePluginOwned: a person can't change or delete a volume that an enabled plugin keeps its data in (409).
	CodeVolumePluginOwned = "volume_plugin_owned"
	// The codes of third-party plugins (docs/plugins.md).
	CodeThirdPartyDisabled = "third_party_disabled"
	CodeDigestMismatch     = "digest_mismatch"
	CodeBundleInvalid      = "bundle_invalid"
	CodeNameReserved       = "plugin_name_reserved"
	CodePermissionRefused  = "permission_refused"
	CodePackageCorrupt     = "package_corrupt"
	CodePackageUnknown     = "package_unknown"
	CodePluginInUse        = "plugin_in_use"
	CodeNameConflict       = "name_conflict"
	CodePoolWithoutQuotas  = "pool_without_quotas"
	CodeImageInvalid       = "image_invalid"
)

// Limits of the plugins feature.
const (
	// MaxPluginCallBody bounds what a person's call through the API may send and read back: 1 MiB each way, whatever the manifest allows
	// (the API is a debugging tool for the plugin, not a data path).
	MaxPluginCallBody = 1 << 20
	// MaxPluginHeaders and MaxPluginHeaderBytes bound the headers of a call.
	MaxPluginHeaders     = 32
	MaxPluginHeaderBytes = 4096
	// PluginVolumePrefix begins the name of the volume a plugin keeps its data in: "wei-plugin-certs". (Before 2026-12-26 it was "plugin-";
	// nothing was released, so there is no migration: PluginLegacyVolumePrefix is only what `disable --delete-data` also removes.)
	PluginVolumePrefix       = "wei-plugin-"
	PluginLegacyVolumePrefix = "plugin-"
	// MaxPluginsInSpec is the most plugins a Vagrantfile may list (config.wei.plugins).
	MaxPluginsInSpec = 8
	// The limits of what a plugin says of its health, as the daemon keeps it: the plugin is first-party, but the daemon parses what it says
	// as it parses anything a guest says.
	MaxHealthChecks      = 32
	MaxHealthDetail      = 200
	MaxHealthHistory     = 50
	MaxHealthBodyBytes   = 16 << 10
	MaxHealthCheckName   = 40
	MaxHealthUnit        = 16
	MaxPluginReason      = 300
	MaxPluginPermissions = 32
)

// Health of a plugin, and of each check it reports.
const (
	PluginHealthOK       = "ok"
	PluginHealthDegraded = "degraded"
	PluginHealthFailing  = "failing"
)

// PluginHealthRank orders the states: a larger one is worse. A state that is not one of the three is the worst (it is not trusted).
func PluginHealthRank(state string) int {
	switch state {
	case PluginHealthOK:
		return 0
	case PluginHealthDegraded:
		return 1
	}
	return 2
}

// CheckPluginName says whether s is the shape of a plugin's name (lower-case letters, digits and hyphens, a letter first, at most 24): what a
// Vagrantfile may list. Whether the daemon ships a plugin of that name is the daemon's to say.
func CheckPluginName(s string) error {
	if s == "" || len(s) > 24 {
		return fmt.Errorf("is not 1 to 24 characters")
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || (c >= '0' && c <= '9' || c == '-') && i > 0) {
			return fmt.Errorf("is not a plugin's name (lower-case letters, digits and hyphens, a letter first)")
		}
	}
	if strings.HasSuffix(s, "-") || strings.Contains(s, "--") {
		return fmt.Errorf("is not a plugin's name (no hyphen at its end or two in a row)")
	}
	return nil
}

// Proposals: what a Vagrantfile's `config.wei.plugins` leaves of a plugin that a person has not turned on.
const (
	// PluginProposalPending: the Vagrantfile lists the plugin, it is off, and nobody has declined.
	PluginProposalPending = "pending"
	// PluginProposalDeclined: a person declined it. It stays declined while the Vagrantfile lists it; a line removed and written again is a new proposal.
	PluginProposalDeclined = "declined"
)

// Permission kinds: what a plugin may be given. A plugin's manifest lists the ones it needs (PluginManifest.Permissions); a person accepts the
// list when turning the plugin on, and the daemon refuses at run time what is not in the accepted list.
const (
	PermissionVolume   = "volume"
	PermissionCallback = "callback"
	PermissionMachines = "serves-machines"
	PermissionAgents   = "serves-agents"
	PermissionEgress   = "egress"
	PermissionFeature  = "feature"
	// PermissionOTLPSink: the plugin receives the OpenTelemetry (logs, traces, metrics) of the machines it serves, from the daemon, as the machines'
	// applications sent it (.agents/docs/design/observability-plugins.md, "O1 as built"). The id is `otlp-sink:logs+traces+metrics` (the signals it takes).
	PermissionOTLPSink = "otlp-sink"
)

// PluginVolumeName is the name of the volume of an environment that holds a plugin's data.
func PluginVolumeName(plugin string) string { return PluginVolumePrefix + plugin }

// PluginLegacyVolumeName is the name that volume had before 2026-12-26.
func PluginLegacyVolumeName(plugin string) string { return PluginLegacyVolumePrefix + plugin }

// PluginVolumeSource is the `source` of that volume.
func PluginVolumeSource(plugin string) string { return "plugin:" + plugin }

// CatalogVolumeSource is the `source` of the credentials volumes that a service of the catalog makes for a machine. It has the shape of a
// plugin's source, but it is not a plugin's data.
const CatalogVolumeSource = "plugin:catalog"

// PluginOfSource returns the plugin whose data a volume of that `source` holds, or "" for any other volume (a person's, a Vagrantfile's, the
// catalog's credentials). The data of a plugin is deleted, never kept, when its environment is removed (docs/plugins.md).
func PluginOfSource(source string) string {
	p, ok := strings.CutPrefix(source, "plugin:")
	if !ok || source == CatalogVolumeSource {
		return ""
	}
	return p
}

// PluginEndpoint is one thing a plugin lets callers do, as its manifest says.
type PluginEndpoint struct {
	Name string `json:"name"`
	// Kind is http (the daemon reads the request) or stream (the daemon carries bytes).
	Kind string `json:"kind"`
	// Callers are who may call: machine, person, daemon, mcp.
	Callers []string `json:"callers"`
	// Methods and Path are what an http endpoint answers (Path ending in "/" is a prefix); empty for a stream.
	Methods []string `json:"methods,omitempty"`
	Path    string   `json:"path,omitempty"`
	// Listener says how a machine reaches it: "socket" (a Unix socket of the machine's user) or "loopback:PORT".
	Listener string `json:"listener"`
	// MaxRequestBytes and MaxResponseBytes are the limits of one call; RatePerMinute and Concurrent bound the calls of one caller.
	MaxRequestBytes  int64 `json:"max_request_bytes"`
	MaxResponseBytes int64 `json:"max_response_bytes"`
	RatePerMinute    int   `json:"rate_per_minute"`
	Concurrent       int   `json:"concurrent"`
	// ZoneName: the machine reaches the endpoint by `<plugin>.<zone>`, which its agent maps to the machine's loopback. PortSetting is the plugin's
	// setting that changes the port the endpoint listens on in the machines.
	ZoneName    bool   `json:"zone_name,omitempty"`
	PortSetting string `json:"port_setting,omitempty"`
}

// PluginVolume is a volume a plugin keeps data in.
type PluginVolume struct {
	// Name is the plugin's own name for it ("data"), Volume the volume of the environment that holds it ("plugin-certs"), Path where the
	// container has it.
	Name       string `json:"name"`
	Volume     string `json:"volume"`
	Path       string `json:"path"`
	QuotaBytes int64  `json:"quota_bytes"`
}

// PluginVolumeTemplate is a volume of the environment that the daemon makes for a plugin and gives members by a rule: one for the environment that every
// selected machine is a member of (Per "environment"), or one for each selected machine that only it is a member of (Per "machine"). The plugin's
// container has it too, with PluginAccess; the machines have it with MachineAccess.
type PluginVolumeTemplate struct {
	Name          string `json:"name"`
	Per           string `json:"per"`
	Select        string `json:"select,omitempty"`
	PluginPath    string `json:"plugin_path"`
	PluginAccess  string `json:"plugin_access"`
	MachinePath   string `json:"machine_path"`
	MachineAccess string `json:"machine_access"`
	QuotaBytes    int64  `json:"quota_bytes"`
}

// The kinds of a volume template.
const (
	PluginTemplateEnvironment = "environment"
	PluginTemplateMachine     = "machine"
)

// PluginManifest is what a plugin says it is and what it may do: what a person confirms when turning it on. It is the plugin's compiled-in
// manifest, shown and never negotiated.
type PluginManifest struct {
	// Hash identifies this manifest and the image that goes with it; enabling says it back as `accept`.
	Hash string `json:"hash"`
	// Image says where the container comes from.
	Image   PluginImageDecl `json:"image"`
	Volumes []PluginVolume  `json:"volumes"`
	// VolumeTemplates are the volumes the daemon makes and gives members by a rule, for the machines that ask for the plugin's shared mount.
	VolumeTemplates []PluginVolumeTemplate `json:"volume_templates,omitempty"`
	Endpoints       []PluginEndpoint       `json:"endpoints"`
	// Callbacks are what the plugin may ask of the daemon: nothing else.
	Callbacks []string `json:"callbacks"`
	// Egress is what the plugin may ask to reach on the network (nothing: it has no network card).
	Egress []string `json:"egress"`
	// Permissions are what the plugin requires, in words, with the id the daemon stores when a person accepts them. The list is covered by Hash.
	Permissions []PluginPermission `json:"permissions"`
	// HealthEndpoint is the endpoint the daemon asks for the plugin's health ("health").
	HealthEndpoint string `json:"health_endpoint"`
	// Needs are the features that call the plugin, so that what a plugin being down breaks is known.
	Needs     []string `json:"needs"`
	MemoryMiB int      `json:"memory_mib"`
	CPUs      int      `json:"cpus"`
	// Limits is what a third-party plugin's container is held to; absent for a built-in one.
	Limits *PluginLimits `json:"limits,omitempty"`
	// Settings are the typed settings a third-party plugin declares (PluginSetting); the plugin of the daemon has plain ones, listed nowhere.
	Settings []PluginSetting `json:"settings,omitempty"`
	// OTLPSink says that the plugin takes OTLP from the daemon, and which of its endpoints take which signal; absent for a plugin that is no sink.
	OTLPSink *PluginOTLPSink `json:"otlp_sink,omitempty"`
	// OTLPQuery says that the plugin keeps what it takes and answers the daemon's reads (a first-party plugin's alone); absent for a plugin that is not a store.
	OTLPQuery *PluginOTLPQuery `json:"otlp_query,omitempty"`
	// ReadsWhileStopped: a person's read starts the plugin when it is stopped, and keeps it up for 5 minutes after the last read.
	ReadsWhileStopped bool `json:"reads_while_stopped,omitempty"`
	// Skills are the instructions the plugin gives the coding agents of the environment's machines (.agents/docs/design/plugin-skills.md): folders of text
	// that are part of the plugin's package, covered by Hash. Absent for a plugin with none.
	Skills []PluginSkill `json:"skills,omitempty"`
}

// PluginSkill is one skill of a plugin: the name and the description of its SKILL.md, and its files.
type PluginSkill struct {
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Files       []PluginSkillFile `json:"files"`
}

// PluginSkillFile is a file of a skill's folder.
type PluginSkillFile struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
}

// PluginSkillText is a skill with the text of every file, for a person who reads what a plugin would tell the machines' coding agents before
// accepting it (GET /plugins/{plugin}/skills/{skill}).
type PluginSkillText struct {
	Plugin      string                `json:"plugin"`
	Name        string                `json:"name"`
	Description string                `json:"description"`
	Files       []PluginSkillFileText `json:"files"`
}

// PluginSkillFileText is a file of a skill with its text.
type PluginSkillFileText struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
	Content   string `json:"content"`
}

// The names a plugin's skills have in the machines (.agents/docs/design/plugin-skills.md).
const (
	// PluginSkillsVolumePrefix begins the name of the volume that holds one skill of a plugin: `wei-skills-<plugin>-<skill>`.
	PluginSkillsVolumePrefix = "wei-skills-"
	// PluginSkillsDir is the folder of a Unix machine that holds the skills of every plugin: `<dir>/<plugin>/<skill>/SKILL.md`. The projection of
	// a skill's volume is the only one that may be under /usr (CheckVolumePath refuses it for a person's volume).
	PluginSkillsDir = "/usr/share/wei/skills"
	// PluginSkillsWindowsDir is the same for a Windows machine.
	PluginSkillsWindowsDir = `C:\ProgramData\wei\skills`
)

// PluginSkillsVolumeName is the name of the volume that holds a skill of a plugin.
func PluginSkillsVolumeName(plugin, skill string) string {
	return PluginSkillsVolumePrefix + plugin + "-" + skill
}

// PluginSkillPath is where a skill is in a Unix machine.
func PluginSkillPath(plugin, skill string) string {
	return PluginSkillsDir + "/" + plugin + "/" + skill
}

// PluginSkillWindowsPath is where a skill is in a Windows machine.
func PluginSkillWindowsPath(plugin, skill string) string {
	return PluginSkillsWindowsDir + `\` + plugin + `\` + skill
}

// PluginOTLPQuery is the `otlp-query` capability of a manifest: the names of the http endpoints that carry the store protocol and the deletion of a machine's records.
type PluginOTLPQuery struct {
	Store  string `json:"store"`
	Forget string `json:"forget,omitempty"`
}

// PluginOTLPSink is the `otlp-sink` capability of a manifest: the names of the http endpoints (POST /v1/logs, /v1/traces, /v1/metrics, for the
// daemon alone) that take each signal, and the fixed headers the daemon adds to every delivery.
type PluginOTLPSink struct {
	Logs    string `json:"logs,omitempty"`
	Traces  string `json:"traces,omitempty"`
	Metrics string `json:"metrics,omitempty"`
	// Headers are sent with every delivery as the manifest says them (a backend that insists on a token). They are not secret: the manifest is public.
	Headers map[string]string `json:"headers,omitempty"`
}

// Kinds of a plugin's image.
const (
	// PluginImageEmbedded: the image is made in memory from the program the daemon carries (the program is the init and the plugin).
	PluginImageEmbedded = "embedded"
	// PluginImageBox: the image is a box of the built-in catalogue (an entry with plugin_image), and the program is pushed in at every start.
	PluginImageBox = "box"
	// PluginImagePackage: the image is the one in a third-party package, rewritten by the daemon before Incus sees it.
	PluginImagePackage = "package"
)

// PluginImageDecl is where a plugin's container comes from, as its manifest says.
type PluginImageDecl struct {
	Kind string `json:"kind"`
	// Entry and RecipeHash are a box image's: the catalogue entry, and its recipe hash on this computer ("" when it can't be built here).
	Entry         string   `json:"entry,omitempty"`
	RecipeHash    string   `json:"recipe_hash,omitempty"`
	NeedsPrograms []string `json:"needs_programs"`
}

// States of a box image (PluginImageState.State).
const (
	PluginImageReady       = "ready"
	PluginImageBuilding    = "building"
	PluginImageUnavailable = "image_unavailable"
	PluginImageInvalid     = "image_invalid"
	PluginImageReview      = "needs_review"
)

// PluginImageState is how a plugin's box image stands in one environment.
type PluginImageState struct {
	State               string `json:"state"`
	Detail              string `json:"detail,omitempty"`
	Fingerprint         string `json:"fingerprint,omitempty"`
	AcceptedFingerprint string `json:"accepted_fingerprint,omitempty"`
}

// PluginPermission is one thing a plugin requires: an id (kind:name) that the daemon stores and checks, and what it means in plain words.
type PluginPermission struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Summary string `json:"summary"`
	// Class is standard or elevated (PermissionStandard, PermissionElevated).
	Class string `json:"class"`
}

// The classes of a permission.
const (
	PermissionStandard = "standard"
	PermissionElevated = "elevated"
)

// PluginHealthCheck is one thing a plugin checks about itself. The daemon clips and validates every field: the text is the plugin's word.
type PluginHealthCheck struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
	// Since is when the check was last in a state other than the one it is in, as the plugin says it (optional).
	Since *time.Time `json:"since,omitempty"`
	// Value and Unit are a number the check is about (days left, bytes, a count), optional.
	Value *float64 `json:"value,omitempty"`
	Unit  string   `json:"unit,omitempty"`
}

// PluginHealthChange is one change of state that the daemon saw: of the plugin as a whole (Check empty) or of one check.
type PluginHealthChange struct {
	At     time.Time `json:"at"`
	Check  string    `json:"check,omitempty"`
	From   string    `json:"from,omitempty"`
	To     string    `json:"to"`
	Detail string    `json:"detail,omitempty"`
}

// PluginHealth is what the daemon knows of a plugin's health: the last probe's answer and the changes it has seen since the daemon started.
type PluginHealth struct {
	// State is the worst of what the plugin reported and of its checks: ok, degraded or failing. A probe that failed is failing, with a check
	// named probe.
	State      string               `json:"state"`
	CheckedAt  time.Time            `json:"checked_at"`
	DurationMS int64                `json:"duration_ms"`
	Since      time.Time            `json:"since"`
	Stale      bool                 `json:"stale,omitempty"`
	Probes     uint64               `json:"probes"`
	Checks     []PluginHealthCheck  `json:"checks"`
	History    []PluginHealthChange `json:"history"`
}

// PluginProposal is a plugin that a Vagrantfile lists and a person has not turned on.
type PluginProposal struct {
	Environment Name   `json:"environment"`
	Plugin      string `json:"plugin"`
	Title       string `json:"title"`
	// Package is set when the Vagrantfile proposes a third-party package (an object with a digest in config.wei.plugins) and not a plugin the daemon ships.
	Package *PluginProposalPackage `json:"package,omitempty"`
}

// PluginLink is how one machine of the environment stands with a plugin.
type PluginLink struct {
	Machine string `json:"machine"`
	State   string `json:"state"`
	Reason  string `json:"reason,omitempty"`
}

// PluginCounters are the calls a plugin has had since the daemon started.
type PluginCounters struct {
	Calls   uint64 `json:"calls"`
	Refused uint64 `json:"refused"`
	Errors  uint64 `json:"errors"`
}

// Plugin is a plugin that ships with the daemon, as an environment has it: every shipped plugin is listed for every environment, enabled
// or not.
type Plugin struct {
	Name        string `json:"name"`
	Environment Name   `json:"environment"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Enabled     bool   `json:"enabled"`
	// State is off, starting, running, stopped or error; Reason says why when it is not running.
	State    string            `json:"state"`
	Reason   string            `json:"reason,omitempty"`
	Manifest PluginManifest    `json:"manifest"`
	Links    []PluginLink      `json:"links"`
	Counters PluginCounters    `json:"counters"`
	Restarts int               `json:"restarts"`
	Since    *time.Time        `json:"since,omitempty"`
	Config   map[string]string `json:"config,omitempty"`
	// DataVolume is the volume that holds the plugin's data while it exists (also when the plugin is off: disabling keeps it).
	DataVolume string `json:"data_volume,omitempty"`
	// AcceptedHash and AcceptedPermissions are what the person accepted when turning it on (the manifest's hash and the permission ids).
	// NeedsReview is true when the manifest has changed since: the plugin runs with the permissions that were accepted, and with those only;
	// UnacceptedPermissions are the ones the manifest now has that were not accepted.
	AcceptedHash          string   `json:"accepted_hash,omitempty"`
	AcceptedPermissions   []string `json:"accepted_permissions,omitempty"`
	NeedsReview           bool     `json:"needs_review,omitempty"`
	UnacceptedPermissions []string `json:"unaccepted_permissions,omitempty"`
	// Health is what the daemon knows of its health; absent until the first probe since the daemon started.
	Health *PluginHealth `json:"health,omitempty"`
	// Image is how the box image stands; absent for a plugin whose image is embedded.
	Image *PluginImageState `json:"image,omitempty"`
	// Proposal is pending or declined when a Vagrantfile of the environment lists the plugin and it is off.
	Proposal string `json:"proposal,omitempty"`
	// Source says where the plugin comes from: shown in the place of its name by every screen.
	Source PluginSource `json:"source"`
	// Machines is which machines of the environment the person accepted the plugin for (a plugin that serves machines).
	Machines *PluginMachines `json:"machines,omitempty"`
	// Review is what a person reads before enabling a third-party plugin.
	Review *PluginReview `json:"review,omitempty"`
	// DiskLimit says whether the pool enforced the plugin's disk limits when it was turned on (PluginDiskEnforced, PluginDiskNotEnforced).
	DiskLimit string `json:"disk_limit,omitempty"`
	// Disk is how the daemon keeps the disk limit of a third-party plugin that is on a pool that does not enforce one (the limit is soft there): what
	// the last exact count found, how the daemon is watching for changes, and the limit. Absent for a plugin that is built in, or on a pool that
	// enforces the limit (that one is a wall, and Incus keeps it).
	Disk *PluginDisk `json:"disk,omitempty"`
	// Sink is what the daemon's router delivered to the plugin as an OTLP sink since the daemon started, by machine and signal; absent for a plugin that is
	// no sink or has been sent nothing.
	Sink []TelemetrySinkCounters `json:"sink,omitempty"`
	// Update is a package staged beside the one this plugin runs in the environment, with what it changes; the plugin keeps running what was accepted
	// until a person accepts it. Previous is the package it ran before the last update, which `:rollback` goes back to.
	Update   *PluginUpdate   `json:"update,omitempty"`
	Previous *PluginPrevious `json:"previous,omitempty"`
	// ProposalPackage is what a Vagrantfile pins for this plugin (a third-party package by digest), and where it stands; it is also set while the plugin is
	// on from another build (state `other_build`), which the Vagrantfile never switches.
	ProposalPackage *PluginProposalPackage `json:"proposal_package,omitempty"`
}

// The ways the daemon watches a soft disk limit (PluginDisk.Watch).
const (
	// PluginDiskWatching: file-system notifications mark the directories that changed, and an exact count reads only those.
	PluginDiskWatching = "watching"
	// PluginDiskUnwatched: no notifications (the plugin has more directories than its budget of watches, the kernel's queue overflowed, or the host
	// would not give any): every exact count reads everything, which costs more and is made less often. The limit is kept all the same.
	PluginDiskUnwatched = "unwatched"
	// PluginDiskUnavailable: the daemon can't see the pool's folders (Incus is on another computer, or the pool is not a folder), so no limit is kept at all.
	PluginDiskUnavailable = "unavailable"
)

// PluginDisk is the state of a soft disk limit.
type PluginDisk struct {
	// Watch is PluginDiskWatching, PluginDiskUnwatched or PluginDiskUnavailable. Note says why, for the last two (and why the last count could not be made, when it could not).
	Watch string `json:"watch"`
	Note  string `json:"note,omitempty"`
	// LimitBytes is the sum of the limits of the folders (the container's root disk and its volumes; each has its own limit and is stopped on its own).
	LimitBytes int64 `json:"limit_bytes"`
	// UsedBytes is what the last exact count found, and CountedAt when it finished; both are absent before the first count. GuessBytes is the best
	// guess now: that count plus what the pool's file system has grown by since (it can only overstate; it never stops a plugin).
	UsedBytes  int64      `json:"used_bytes,omitempty"`
	GuessBytes int64      `json:"guess_bytes,omitempty"`
	CountedAt  *time.Time `json:"counted_at,omitempty"`
	// CountMS is what the last exact count cost, in milliseconds; Counts how many there were since the plugin started; Entries and Dirs what the
	// last one read; Full whether it read everything (a watched tree reads only what changed).
	CountMS int64 `json:"count_ms,omitempty"`
	Counts  int   `json:"counts,omitempty"`
	Entries int   `json:"entries,omitempty"`
	Dirs    int   `json:"dirs,omitempty"`
	Full    bool  `json:"full,omitempty"`
	// Incomplete says the last count did not reach everything (its time budget, a tree too deep): UsedBytes is at least that much. Why says why.
	Incomplete    bool   `json:"incomplete,omitempty"`
	IncompleteWhy string `json:"incomplete_why,omitempty"`
	// Watches is how many directories are watched.
	Watches int `json:"watches,omitempty"`
	// NextCountAt is the earliest time of the next exact count (the guess brings it forward, within the rule that a count takes at most 5 % of the time).
	NextCountAt *time.Time `json:"next_count_at,omitempty"`
	// Folders are the folders with their use at the last count and their limits.
	Folders []PluginDiskFolder `json:"folders"`
	// Over is set when an exact count found a folder over its limit: the plugin was stopped and its data kept.
	Over *PluginDiskOver `json:"over,omitempty"`
}

// PluginDiskFolder is the use of one folder of a plugin: its container's root ("root") or one of its volumes (the volume's name in the manifest).
type PluginDiskFolder struct {
	Name       string `json:"name"`
	UsedBytes  int64  `json:"used_bytes"`
	LimitBytes int64  `json:"limit_bytes"`
	Incomplete bool   `json:"incomplete,omitempty"`
}

// PluginDiskOver is a folder that held more than its limit at an exact count.
type PluginDiskOver struct {
	Folder     string `json:"folder"`
	UsedBytes  int64  `json:"used_bytes"`
	LimitBytes int64  `json:"limit_bytes"`
	OverBytes  int64  `json:"over_bytes"`
}

// PluginSetRequest is `PUT /environments/{env}/plugins/{name}`.
type PluginSetRequest struct {
	// Enabled is the wish. Accept is the manifest hash the person saw and confirmed; enabling without it, or with another, is refused.
	Enabled bool   `json:"enabled"`
	Accept  string `json:"accept,omitempty"`
	// AcceptImage is the fingerprint of the box image a person saw (Plugin.Image.Fingerprint) and accepts, when its state is needs_review.
	AcceptImage string `json:"accept_image,omitempty"`
	// Config is the plugin's own settings; a key the plugin does not have is refused, naming it. Certs has none.
	Config map[string]string `json:"config,omitempty"`
	// DeleteData, with Enabled false, removes the volume that holds the plugin's data; without it disabling keeps the data.
	DeleteData bool `json:"delete_data,omitempty"`
	// Package is the digest of the third-party package being turned on (needed for one that is not built in, refused for one that is).
	Package string `json:"package,omitempty"`
	// Machines is which machines may reach the plugin (a plugin that serves machines needs it).
	Machines *PluginMachines `json:"machines,omitempty"`
}

// Validate checks the request's shape (not the plugin's own rules).
func (r PluginSetRequest) Validate() FieldErrors {
	var errs FieldErrors
	if r.Enabled && r.DeleteData {
		errs = append(errs, FieldError{Pointer: "/delete_data", Reason: "removes the plugin's data, so the plugin must be disabled with it"})
	}
	if !r.Enabled && r.Accept != "" {
		errs = append(errs, FieldError{Pointer: "/accept", Reason: "only enabling confirms a manifest"})
	}
	if len(r.Accept) > 128 {
		errs = append(errs, FieldError{Pointer: "/accept", Reason: "is not a manifest hash"})
	}
	if r.AcceptImage != "" && (!r.Enabled || len(r.AcceptImage) > 128) {
		errs = append(errs, FieldError{Pointer: "/accept_image", Reason: "is the fingerprint of a box image, and only enabling accepts one"})
	}
	if r.Package != "" && (!r.Enabled || len(r.Package) != 64) {
		errs = append(errs, FieldError{Pointer: "/package", Reason: "is the SHA-256 (64 hexadecimal digits) of the package being turned on, and only enabling names one"})
	}
	if r.Machines != nil {
		if !r.Enabled {
			errs = append(errs, FieldError{Pointer: "/machines", Reason: "only enabling says which machines may reach the plugin"})
		}
		errs = append(errs, r.Machines.Validate("/machines")...)
	}
	if len(r.Config) > 16 {
		errs = append(errs, FieldError{Pointer: "/config", Reason: "has more than 16 settings"})
	}
	for k, v := range r.Config {
		if k == "" || len(k) > 64 || len(v) > 1024 {
			errs = append(errs, FieldError{Pointer: "/config/" + k, Reason: "is not a setting name (1 to 64 characters) with a value of at most 1024"})
		}
	}
	return errs
}

// PluginCallRequest is `POST /environments/{env}/plugins/{name}/:call`: a person (the web UI, the command line) calls an endpoint of the
// plugin. The daemon makes the request itself, as the person: `Wei-*` headers in Headers are refused, not overwritten.
type PluginCallRequest struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	// Headers are sent as they are (a name that begins with Wei- is refused).
	Headers map[string]string `json:"headers,omitempty"`
	// Body or BodyBase64 (not both) is the request's body.
	Body       string `json:"body,omitempty"`
	BodyBase64 string `json:"body_base64,omitempty"`
}

// Validate checks the request's shape.
func (r PluginCallRequest) Validate() FieldErrors {
	var errs FieldErrors
	switch r.Method {
	case "GET", "POST", "PUT", "DELETE", "PATCH", "HEAD":
	default:
		errs = append(errs, FieldError{Pointer: "/method", Reason: "is not GET, POST, PUT, DELETE, PATCH or HEAD"})
	}
	if !strings.HasPrefix(r.Path, "/") || len(r.Path) > 1024 || strings.ContainsAny(r.Path, " \r\n\x00#") {
		errs = append(errs, FieldError{Pointer: "/path", Reason: "is not a path that begins with / (at most 1024 characters, no space or #)"})
	}
	if len(r.Headers) > MaxPluginHeaders {
		errs = append(errs, FieldError{Pointer: "/headers", Reason: fmt.Sprintf("has more than %d headers", MaxPluginHeaders)})
	}
	for k, v := range r.Headers {
		switch {
		case k == "" || len(k)+len(v) > MaxPluginHeaderBytes || strings.ContainsAny(k, " :\r\n\x00") || strings.ContainsAny(v, "\r\n\x00"):
			errs = append(errs, FieldError{Pointer: "/headers/" + k, Reason: "is not a header (a name with no space or colon, a value on one line)"})
		case strings.HasPrefix(strings.ToLower(k), "wei-"):
			errs = append(errs, FieldError{Pointer: "/headers/" + k, Reason: "begins with Wei-, which only the daemon sets"})
		}
	}
	if r.Body != "" && r.BodyBase64 != "" {
		errs = append(errs, FieldError{Pointer: "/body_base64", Reason: "body and body_base64 are two ways to say the same thing: give one"})
	}
	if len(r.Body) > MaxPluginCallBody || len(r.BodyBase64) > MaxPluginCallBody*4/3+4 {
		errs = append(errs, FieldError{Pointer: "/body", Reason: fmt.Sprintf("is larger than %d bytes", MaxPluginCallBody)})
	}
	return errs
}

// PluginCallResult is the plugin's answer to a call.
type PluginCallResult struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	// Body is the body when it is text (valid UTF-8); BodyBase64 otherwise.
	Body       string `json:"body,omitempty"`
	BodyBase64 string `json:"body_base64,omitempty"`
}

// PluginEnvironment is the plugins of one environment that has any enabled.
type PluginEnvironment struct {
	Environment Name     `json:"environment"`
	Plugins     []Plugin `json:"plugins"`
}

// PluginsOverview is the `plugins` event of the state stream: the plugins that are enabled, by environment, and the proposals that wait for a
// person.
type PluginsOverview struct {
	Environments []PluginEnvironment `json:"environments"`
	Proposals    []PluginProposal    `json:"proposals"`
}
