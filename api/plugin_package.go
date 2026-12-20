package api

import (
	"fmt"
	"strings"
	"time"
)

// The objects of third-party plugins (.agents/docs/design/third-party-plugins.md, docs/plugins.md). Every field is described in openapi.yaml and
// api/plugin_contract_test.go compares the two. Everything a publisher wrote (title, description, publisher, README) is a claim: shown as text,
// never as markup, never as a link.

// Sources of a plugin.
const (
	PluginSourceBuiltin = "builtin"
	PluginSourcePackage = "package"
)

// PluginSource says where a plugin comes from.
type PluginSource struct {
	Kind      string `json:"kind"`
	Digest    string `json:"digest,omitempty"`
	Version   string `json:"version,omitempty"`
	Publisher string `json:"publisher,omitempty"`
	// SignedBy is the fingerprint of the key that signed the package, when that key is on the daemon's trust list; Signature says more (also for a
	// signature by a key that is not listed).
	SignedBy  string           `json:"signed_by,omitempty"`
	Signature *PluginSignature `json:"signature,omitempty"`
}

// PluginLimits is what a third-party plugin's container is held to.
type PluginLimits struct {
	MemoryMiB   int   `json:"memory_mib"`
	CPUs        int   `json:"cpus"`
	Processes   int   `json:"processes"`
	VolumeBytes int64 `json:"volume_bytes"`
	RootDiskMiB int   `json:"root_disk_mib"`
}

// PluginMachines is which machines of an environment may reach a plugin.
type PluginMachines struct {
	All   bool     `json:"all"`
	Names []string `json:"names"`
}

// MaxPluginMachines bounds the list of machines a plugin is accepted for.
const MaxPluginMachines = 64

// Validate checks the shape: either all or a list of valid machine names, not both.
func (m PluginMachines) Validate(at string) FieldErrors {
	var errs FieldErrors
	switch {
	case m.All && len(m.Names) > 0:
		errs = append(errs, FieldError{Pointer: at + "/names", Reason: "is a list of machines, and all says every machine: give one"})
	case !m.All && len(m.Names) == 0:
		errs = append(errs, FieldError{Pointer: at, Reason: "says no machine: use all, or name the machines that may reach the plugin"})
	case len(m.Names) > MaxPluginMachines:
		errs = append(errs, FieldError{Pointer: at + "/names", Reason: fmt.Sprintf("has more than %d machines", MaxPluginMachines)})
	}
	seen := map[string]bool{}
	for i, n := range m.Names {
		switch {
		case !ValidName(n):
			errs = append(errs, FieldError{Pointer: fmt.Sprintf("%s/names/%d", at, i), Reason: "is not a machine's name"})
		case seen[n]:
			errs = append(errs, FieldError{Pointer: fmt.Sprintf("%s/names/%d", at, i), Reason: "is listed twice"})
		}
		seen[n] = true
	}
	return errs
}

// Has says whether the machine is in the scope.
func (m PluginMachines) Has(machine string) bool {
	if m.All {
		return true
	}
	for _, n := range m.Names {
		if n == machine {
			return true
		}
	}
	return false
}

// How a pool stands with disk limits.
const (
	PluginDiskEnforced    = "enforced"
	PluginDiskNotEnforced = "not_enforced"
)

// PluginReview is what a person reads before turning a third-party plugin on.
type PluginReview struct {
	Statements    []string     `json:"statements"`
	NotAllowed    string       `json:"not_allowed"`
	DiskLimit     string       `json:"disk_limit"`
	DiskNote      string       `json:"disk_note,omitempty"`
	Elevated      bool         `json:"elevated"`
	Limits        PluginLimits `json:"limits"`
	ServesMachine bool         `json:"serves_machines,omitempty"`
	DataNote      string       `json:"data_note,omitempty"`
}

// PluginPackage is a stored third-party package.
type PluginPackage struct {
	Digest       string         `json:"digest"`
	Size         int64          `json:"size"`
	LocalName    string         `json:"local_name"`
	Name         string         `json:"name"`
	Version      string         `json:"version"`
	Publisher    string         `json:"publisher"`
	Title        string         `json:"title"`
	Description  string         `json:"description"`
	Readme       string         `json:"readme,omitempty"`
	Architecture string         `json:"architecture"`
	StagedAt     time.Time      `json:"staged_at"`
	Manifest     PluginManifest `json:"manifest"`
	Review       PluginReview   `json:"review"`
	EnabledIn    []string       `json:"enabled_in"`
	// Signature says whether the package is signed and by whom: the key's fingerprint, and the name and comment the trust list has for it.
	Signature PluginSignature `json:"signature"`
}

// PluginPolicy is plugins.third_party as it is in force.
type PluginPolicy struct {
	Mode              string   `json:"mode"`
	Sources           []string `json:"sources"`
	MaxPerEnvironment int      `json:"max_per_environment"`
	MaxMemoryMiB      int      `json:"max_memory_mib"`
	MaxCPUs           int      `json:"max_cpus"`
	MaxVolumeMiB      int      `json:"max_volume_mib"`
	MaxPackageMiB     int      `json:"max_package_mib"`
	MaxImageMiB       int      `json:"max_image_mib"`
	MaxImageEntries   int      `json:"max_image_entries"`
	RequireDiskQuota  bool     `json:"require_disk_quota"`
	DiskLimit         string   `json:"disk_limit"`
	Forbid            []string `json:"forbid"`
	// RequireSignature: only packages signed by a key on the trust list are staged. URLAllow are the patterns of the addresses the daemon may fetch a
	// package from (empty: it fetches none). Allow is what mode allowlist lets in: `sha256:HEX` digests and `key:SHA256:...` fingerprints.
	RequireSignature bool     `json:"require_signature"`
	URLAllow         []string `json:"url_allow"`
	Allow            []string `json:"allow"`
}

// The words of the review that the daemon says and no publisher can change.
const (
	ReviewNoNetwork   = "It runs in a container with no network card. It can't reach other plugins, other environments or the host."
	ReviewDiskSoft    = "This computer's storage pool does not enforce disk limits, so the limit is soft: the daemon counts what the plugin holds now and then and stops it when a count is over, and until then the plugin can use more than its limit, up to all the free space the pool has."
	ReviewNotAllowed  = "A third-party plugin may not listen on a machine's loopback, be called by AI agents, reach the network, ask for certificates or be a feature of the daemon."
	ReviewKernel      = "It runs in a container on this computer's kernel, as an unprivileged user with no way to gain privileges."
	ReviewStateNotice = "The plugin's data is kept when it is turned off and deleted with the environment."
)

// ThirdPartyPublisherMax bounds the publisher's claim.
const ThirdPartyPublisherMax = 60

// CleanClaim cleans a publisher's text for showing: one line, no control, format or private-use character, at most max characters.
func CleanClaim(s string, max int) string {
	var b strings.Builder
	n := 0
	space := false
	for _, r := range strings.ToValidUTF8(s, "�") {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			space = b.Len() > 0
			continue
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || (r >= 0x200b && r <= 0x200f) || (r >= 0x202a && r <= 0x202e) || (r >= 0x2060 && r <= 0x206f) || r == 0xfeff || (r >= 0xe000 && r <= 0xf8ff) || r == 0xfffe || r == 0xffff {
			continue
		}
		if space {
			b.WriteByte(' ')
			n++
			space = false
		}
		if n >= max {
			return strings.TrimRight(b.String(), " ") + "..."
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// ShippedPlugin is a plugin that ships with the daemon, with the manifest a person reads before turning it on in an environment that does not
// exist yet (GET /plugins/shipped). The manifest is the same in every environment.
type ShippedPlugin struct {
	Name        string         `json:"name"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	Manifest    PluginManifest `json:"manifest"`
	Source      PluginSource   `json:"source"`
}
