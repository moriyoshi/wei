package api

import (
	"encoding/base64"
	"fmt"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// The objects of the volumes feature (files shared between the machines of an environment, and config and secrets for them:
// docs/volumes.md). Every field is described in openapi.yaml, and api/volume_contract_test.go compares the two.

// VolumeKind is how a volume's files reach the machines.
type VolumeKind string

const (
	// VolumeShared is an Incus custom storage volume attached to each member: a real shared file system.
	VolumeShared VolumeKind = "shared"
	// VolumeConfig is files the daemon holds and the guest agent projects, read-only in the machines (like a Kubernetes ConfigMap).
	VolumeConfig VolumeKind = "config"
	// VolumeSecret is like config, on tmpfs in the guest and write-only from the host (like a Kubernetes Secret).
	VolumeSecret VolumeKind = "secret"
)

// VolumeAccess is what a member may do with the files.
type VolumeAccess string

const (
	VolumeRW VolumeAccess = "rw"
	VolumeRO VolumeAccess = "ro"
)

// VolumeMountMode says when a member has the volume mounted.
type VolumeMountMode string

const (
	// MountAuto: attached when the machine starts, and at once while it runs (the default).
	MountAuto VolumeMountMode = "auto"
	// MountOnDemand: attached when the machine's agent or a person asks for it, and kept until unmounted.
	MountOnDemand VolumeMountMode = "on_demand"
)

// Limits of the volumes feature.
const (
	MinVolumeSize = 1 << 20
	MaxVolumeSize = 1 << 40
	// DefaultVolumeSize is the quota of a shared volume that says none.
	DefaultVolumeSize = 1 << 30
	// MaxVolumesPerEnvironment and MaxVolumeMembers bound what a request may list.
	MaxVolumesPerEnvironment = 32
	MaxVolumeMembers         = 64
	// MaxMountsPerMachine is the most volumes one machine has mounted, members and dynamic mounts together.
	MaxMountsPerMachine = 16
	// MaxVolumeFileBytes, MaxVolumeBytes and MaxVolumeFiles bound the files of a config or secret volume: a file, all of them, and how many.
	MaxVolumeFileBytes = 1 << 20
	MaxVolumeBytes     = 4 << 20
	MaxVolumeFiles     = 128
	// MaxVolumeSnapshots is the most snapshots one volume has. MaxConfigSnapshotBytes is the most that the snapshots of one config volume
	// hold together (the daemon keeps their files).
	MaxVolumeSnapshots     = 16
	MaxConfigSnapshotBytes = 2 * MaxVolumeBytes
)

// Codes of the volumes feature.
const (
	// CodeVolumesUnavailable: the daemon has no volumes feature (409).
	CodeVolumesUnavailable = "volumes_unavailable"
	// CodeVolumeNotMember: a machine asked for a volume it is not a member of (403).
	CodeVolumeNotMember = "volume_not_member"
	// CodeVolumeRateLimited: too many requests for volumes from one machine (429).
	CodeVolumeRateLimited = "volume_rate_limited"
	// CodeVolumeForeign: an Incus volume of the name exists and this daemon did not make it (409).
	CodeVolumeForeign = "volume_foreign"
	// CodeVolumeInUse: Incus refuses to remove the volume, an instance that is not ours uses it (409).
	CodeVolumeInUse = "volume_in_use"
	// CodeVolumeFromVagrantfile: a member of the Vagrantfile can't be changed here; change the Vagrantfile (409).
	CodeVolumeFromVagrantfile = "member_from_vagrantfile"
	// CodeVolumeNotFiles: the volume is shared, and has no files to set or read through the daemon (409).
	CodeVolumeNotFiles = "volume_not_files"
	// CodeVolumeDenied: a person refused a machine's request for a volume it is not a member of (403).
	CodeVolumeDenied = "volume_denied"
	// CodeVolumeAskExpired: a request for a volume was not answered in time, or its program stopped waiting (409 when a person answers late).
	CodeVolumeAskExpired = "volume_request_expired"
	// CodeVolumeRunning: a snapshot can't be restored while machines that have the volume run; the message names them (409).
	CodeVolumeRunning = "volume_machines_running"
	// CodeVolumeNoSnapshots: the volume is a secret volume, which has no snapshots (409).
	CodeVolumeNoSnapshots = "volume_no_snapshots"
	// CodeVolumeNoExport: the volume is a secret volume, which is not exported: its values are write-only (409).
	CodeVolumeNoExport = "volume_no_export"
	// CodeVolumeCapReached: a snapshot or an import would bring the shared volumes (their quotas and snapshots) over volumes.max_total_bytes (409).
	CodeVolumeCapReached = "volume_cap_reached"
	// CodeExportTokenInvalid: the export token of a download is missing, was used already, has expired, or is for another volume (401, the
	// web UI listener). The token is the `token` query parameter of the export.
	CodeExportTokenInvalid = "export_token_invalid"
)

// Sources of a member (VolumeMember.Source) besides person, vagrantfile and plugin:<name>.
const (
	// MemberSourceRequest is a machine that a person allowed once, when a program in it asked for a volume it is not a member of
	// (volumes.ask_nonmembers). It lasts until the machine is seen stopped, or a person removes it.
	MemberSourceRequest = "request"
)

// Limits of the requests that machines make for volumes they are not members of.
const (
	// VolumeAskHoldSeconds is how long a request waits for a person.
	VolumeAskHoldSeconds = 120
	// MaxVolumeAsksPerMachine and MaxVolumeAsksPerEnvironment bound the cards that wait at once.
	MaxVolumeAsksPerMachine     = 4
	MaxVolumeAsksPerEnvironment = 32
)

// VolumeMemberSpec says who has a volume and how.
type VolumeMemberSpec struct {
	// Machine is a machine name, or a pattern with `*` (any run of characters) and `?` (one character).
	Machine string `json:"machine" api:"required,pattern=machinepattern"`
	// Path is where the volume appears in the machine; absent: /mnt/volumes/<volume>.
	// A config or secret volume may name a Windows path (C:\ProgramData\app) for a Windows machine.
	Path string `json:"path,omitempty" api:"maxlen=255,pattern=guestpath"`
	// Access is rw (the default of a shared volume) or ro; config and secret members are always ro.
	Access VolumeAccess `json:"access,omitempty" api:"enum=ro|rw"`
	// Mount is auto (the default) or on_demand.
	Mount VolumeMountMode `json:"mount,omitempty" api:"enum=auto|on_demand"`
	// Owner is who owns the files of a config or secret volume in the machine: a user name or a number, looked up in the machine (the
	// group is the user's primary group); root when absent. Linux machines only.
	Owner string `json:"owner,omitempty" api:"maxlen=64,pattern=username"`
	// Mode is the mode of those files, as an octal string ("0440"); 0444 for config and 0400 for secret when absent. Linux machines only.
	Mode string `json:"mode,omitempty" api:"pattern=octalmode"`
}

// VolumeFileRequest is a file of a config or secret volume in a request. Exactly one of Content, ContentBase64 and Remove says what to do
// with the key: set it to the text, set it to the bytes, or remove it. In a secret volume the value is write-only: nothing returns it.
type VolumeFileRequest struct {
	// Key is the file's name in the machine: any ordinary name (CleanVolumeKey), stored in NFC, at most 255 bytes of UTF-8.
	Key string `json:"key" api:"required,pattern=volumekey"`
	// Content is the file's text; it can be empty.
	Content *string `json:"content,omitempty" api:"maxlen=1048576"`
	// ContentBase64 is the file's bytes, for what is not text.
	ContentBase64 *string `json:"content_base64,omitempty" api:"maxlen=1398104"`
	// Remove takes the key away (PATCH; a key that is not there is not an error).
	Remove bool `json:"remove,omitempty"`
}

// VolumeFileBody is the body of PUT .../volumes/{volume}/files/{key}.
type VolumeFileBody struct {
	Content       *string `json:"content,omitempty" api:"maxlen=1048576"`
	ContentBase64 *string `json:"content_base64,omitempty" api:"maxlen=1398104"`
}

// VolumeSpec is a volume of a spec: what a Vagrantfile declares.
type VolumeSpec struct {
	Name Name `json:"name" api:"required"`
	// Kind is shared (the default), config or secret.
	Kind VolumeKind `json:"kind,omitempty" api:"enum=shared|config|secret"`
	// SizeBytes is the quota of a shared volume: 1 MiB to 1 TiB, default 1 GiB.
	SizeBytes int64              `json:"size_bytes,omitempty" api:"min=1048576,max=1099511627776"`
	Members   []VolumeMemberSpec `json:"members,omitempty"`
	// Files are the files of a config volume, read from the project by the command line. A secret volume has none: a person fills it.
	Files []VolumeFileRequest `json:"files,omitempty"`
}

// VolumeRequest is the body of POST .../volumes: a volume of a person's making.
type VolumeRequest struct {
	Name      Name               `json:"name" api:"required"`
	Kind      VolumeKind         `json:"kind,omitempty" api:"enum=shared|config|secret"`
	SizeBytes int64              `json:"size_bytes,omitempty" api:"min=1048576,max=1099511627776"`
	Members   []VolumeMemberSpec `json:"members,omitempty"`
	// Files are the volume's first files (config and secret only).
	Files []VolumeFileRequest `json:"files,omitempty"`
}

// VolumePatch is the body of PATCH .../volumes/{volume}. An absent field keeps what the volume has; `members` replaces the person's
// members (the Vagrantfile's stay), and `[]` removes them. `files` changes the listed keys only: a key with content is set (added or
// replaced), a key with `remove` is removed, a key that is not listed stays (the way an egress credential is changed).
type VolumePatch struct {
	SizeBytes int64               `json:"size_bytes,omitempty" api:"min=1048576,max=1099511627776"`
	Members   []VolumeMemberSpec  `json:"members,omitzero"`
	Files     []VolumeFileRequest `json:"files,omitzero"`
}

// VolumeMountRequest is the body of PUT .../machines/{machine}/volumes/{volume}/mount.
type VolumeMountRequest struct {
	// Path is where to mount it; absent: the member's path.
	Path string `json:"path,omitempty" api:"maxlen=255,pattern=guestpath"`
}

// VolumeMember is a member as the daemon holds it.
type VolumeMember struct {
	Machine string          `json:"machine"`
	Path    string          `json:"path"`
	Access  VolumeAccess    `json:"access"`
	Mount   VolumeMountMode `json:"mount"`
	// Owner and Mode are those of a config or secret volume's files, when the member says so.
	Owner string `json:"owner,omitempty"`
	Mode  string `json:"mode,omitempty"`
	// Source is who made the member: person, vagrantfile or plugin:<name>.
	Source string `json:"source"`
}

// Attachment states of a volume on a machine.
const (
	AttachAttached       = "attached"
	AttachPendingRestart = "pending_restart"
	AttachDetached       = "detached"
	AttachUnsupported    = "unsupported"
	AttachError          = "error"
)

// VolumeAttachment is how a volume stands on one machine that exists.
type VolumeAttachment struct {
	Machine Name         `json:"machine"`
	Path    string       `json:"path"`
	Access  VolumeAccess `json:"access"`
	// State is attached, pending_restart (it applies at the next start), detached (a member that mounts on demand and has not),
	// unsupported or error.
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	// Dynamic: the mount was asked for, not set up by the member entry.
	Dynamic bool `json:"dynamic,omitempty"`
	// Generation is the version of the files that the machine holds (config and secret); it is Volume.Generation when the machine is up
	// to date. Absent for a shared volume and for a machine that holds none yet.
	Generation int64 `json:"generation,omitempty"`
}

// VolumeFile says what the daemon holds under a key of a config or secret volume. Of a secret it never has the value.
type VolumeFile struct {
	Key       string `json:"key"`
	SizeBytes int64  `json:"size_bytes"`
	// Set is always true: the key has a value. (A secret's value is not returned; this is how a page knows that it is there.)
	Set bool `json:"set"`
	// SHA256 identifies a config file's bytes (a secret has none: a hash of a short secret would let anybody who reads the answer test guesses).
	SHA256 string `json:"sha256,omitempty"`
	// Content and ContentBase64 are a config file's text, or its bytes when they are not text. Only GET .../files has them, and only
	// for a config volume.
	Content       *string `json:"content,omitempty"`
	ContentBase64 *string `json:"content_base64,omitempty"`
}

// VolumeFiles is the answer of GET .../volumes/{volume}/files.
type VolumeFiles struct {
	Volume     Name         `json:"volume"`
	Kind       VolumeKind   `json:"kind"`
	Generation int64        `json:"generation"`
	TotalBytes int64        `json:"total_bytes"`
	Files      []VolumeFile `json:"files"`
}

// Volume is a volume of an environment.
type Volume struct {
	Name        Name       `json:"name"`
	Environment Name       `json:"environment"`
	Kind        VolumeKind `json:"kind"`
	SizeBytes   int64      `json:"size_bytes"`
	// UsedBytes is what the pool says the volume holds (0 when it can't say).
	UsedBytes int64 `json:"used_bytes,omitempty"`
	// SizeEnforced: the pool holds the volume to SizeBytes (a dir pool on a file system without project quotas can't).
	SizeEnforced bool `json:"size_enforced"`
	// Source is who made the volume: person, vagrantfile or plugin:<name>.
	Source string `json:"source"`
	// State is ready, or pending with the reason in Reason (Incus can't be used right now).
	State       string             `json:"state"`
	Reason      string             `json:"reason,omitempty"`
	CreatedAt   time.Time          `json:"created_at"`
	Members     []VolumeMember     `json:"members"`
	Attachments []VolumeAttachment `json:"attachments"`
	// Files are the keys of a config or secret volume (never a secret's values), and Generation counts the changes of its files.
	Files      []VolumeFile `json:"files,omitempty"`
	Generation int64        `json:"generation,omitempty"`
	// Kept: the environment was removed and its volumes were kept: they stay under its name, with no machines, until a person deletes
	// them or an environment of that name is made again.
	Kept bool `json:"kept,omitempty"`
	// SnapshotCount is how many snapshots the volume has (a shared volume's in the pool, a config volume's the daemon's copies).
	// SnapshotBytes is what a shared volume's snapshots count for in volumes.max_total_bytes: each at the volume's size.
	SnapshotCount int   `json:"snapshot_count,omitempty"`
	SnapshotBytes int64 `json:"snapshot_bytes,omitempty"`
}

// VolumeSnapshotRequest is the body of POST .../volumes/{volume}/snapshots.
type VolumeSnapshotRequest struct {
	// Name is the snapshot's name, as a volume's: letters, digits, `-` and `_`, at most 63 characters.
	Name Name `json:"name" api:"required"`
}

// VolumeSnapshot is a snapshot of a shared or config volume: the volume's files as they were when it was taken.
type VolumeSnapshot struct {
	Name        Name       `json:"name"`
	Volume      Name       `json:"volume"`
	Environment Name       `json:"environment"`
	Kind        VolumeKind `json:"kind"`
	CreatedAt   time.Time  `json:"created_at"`
	// Files and SizeBytes say what a config volume's snapshot holds (a shared volume's snapshot is Incus's, which can't say cheaply).
	Files     int   `json:"files,omitempty"`
	SizeBytes int64 `json:"size_bytes,omitempty"`
}

// VolumeSettings is what the daemon's configuration says about volumes, with how much of the cap is used.
type VolumeSettings struct {
	// AskNonMembers: a program in a machine that asks for a volume the machine is not a member of makes a card that a person answers
	// (volumes.ask_nonmembers); when false such a request is refused.
	AskNonMembers bool `json:"ask_nonmembers"`
	// MaxTotalBytes is the most that the sizes of all shared volumes of all environments may add up to (volumes.max_total_bytes); 0 is no limit.
	MaxTotalBytes int64 `json:"max_total_bytes"`
	// TotalBytes is what the sizes of the shared volumes of all environments, and their snapshots (each at its volume's size), add up to now.
	// SnapshotBytes is the part of it that the snapshots are, and SnapshotCount how many snapshots of shared volumes there are.
	TotalBytes    int64 `json:"total_bytes"`
	SnapshotBytes int64 `json:"snapshot_bytes"`
	SnapshotCount int   `json:"snapshot_count"`
}

// Decisions on a request for a volume (VolumeAskDecision.Decision) and what a decision grants (Scope).
const (
	VolumeAskAllow = "allow"
	VolumeAskDeny  = "deny"
	// VolumeAskScopeOnce lets the machine have the volume until it stops; VolumeAskScopeMember makes the machine a member (as a person
	// adds one), which it stays.
	VolumeAskScopeOnce   = "once"
	VolumeAskScopeMember = "member"
)

// States of a request for a volume.
const (
	VolumeAskWaiting = "waiting"
	VolumeAskAllowed = "allowed"
	VolumeAskDenied  = "denied"
	VolumeAskExpired = "expired"
)

// VolumeAskProgram is the program in the machine that asked: the machine's word, shown to a person and never decided on.
type VolumeAskProgram struct {
	Name string `json:"name,omitempty"`
	PID  int    `json:"pid,omitempty"`
	User string `json:"user,omitempty"`
}

// VolumeAsk is a machine's request for a volume it is not a member of, which waits for a person (or did).
type VolumeAsk struct {
	ID          string     `json:"id"`
	Environment Name       `json:"environment"`
	Machine     Name       `json:"machine"`
	Volume      Name       `json:"volume"`
	Kind        VolumeKind `json:"kind"`
	// Path is where the program asked for it; absent: the default path.
	Path string `json:"path,omitempty"`
	// State is waiting, allowed, denied or expired.
	State     string            `json:"state" api:"enum=waiting|allowed|denied|expired"`
	Program   *VolumeAskProgram `json:"program,omitempty"`
	Attempts  int               `json:"attempts"`
	CreatedAt time.Time         `json:"created_at"`
	LastAt    time.Time         `json:"last_at"`
	ExpiresAt time.Time         `json:"expires_at"`
	// DecidedBy, Scope and Access say how it ended: "socket" or "web:<label>", once or member, ro or rw.
	DecidedBy string       `json:"decided_by,omitempty"`
	Scope     string       `json:"scope,omitempty" api:"enum=once|member"`
	Access    VolumeAccess `json:"access,omitempty" api:"enum=ro|rw"`
}

// VolumeAskDecision is the body of POST .../volume-requests/{id}.
type VolumeAskDecision struct {
	Decision string `json:"decision" api:"required,enum=allow|deny"`
	// Scope is once (until the machine stops) or member (the machine becomes a member, as `wei volume member add` makes one); only allow has one.
	Scope string `json:"scope,omitempty" api:"enum=once|member"`
	// Access is ro (the default) or rw; a config or secret volume is read-only whatever this says (rw is refused).
	Access VolumeAccess `json:"access,omitempty" api:"enum=ro|rw"`
}

// VolumesOverview is the `volumes` event of the state stream: the volumes of every environment that has any, the requests that wait,
// and the daemon's settings.
type VolumesOverview struct {
	Volumes  []Volume       `json:"volumes"`
	Requests []VolumeAsk    `json:"requests"`
	Settings VolumeSettings `json:"settings"`
}

// MachineVolume is a volume as one machine sees it.
type MachineVolume struct {
	Volume  Name         `json:"volume"`
	Kind    VolumeKind   `json:"kind"`
	Path    string       `json:"path"`
	Access  VolumeAccess `json:"access"`
	State   string       `json:"state"`
	Reason  string       `json:"reason,omitempty"`
	Dynamic bool         `json:"dynamic,omitempty"`
	// Generation is the version of a config or secret volume's files that the machine holds.
	Generation int64 `json:"generation,omitempty"`
}

// MachineVolumes is what a machine has.
type MachineVolumes struct {
	Environment Name            `json:"environment"`
	Machine     Name            `json:"machine"`
	Volumes     []MachineVolume `json:"volumes"`
}

// systemDirs are the directories a volume is never mounted on or under: the guest could be tricked into hiding its own system.
var volumeSystemDirs = []string{"/", "/bin", "/boot", "/dev", "/etc", "/lib", "/lib32", "/lib64", "/libx32", "/proc", "/root", "/run", "/sbin", "/sys", "/usr", "/var/lib", "/var/run"}

// DefaultVolumePath is where a member has its volume when it names no path.
func DefaultVolumePath(volume string) string { return "/mnt/volumes/" + volume }

// CheckVolumePath says why p can't be a mount point in a machine ("" when it can). It is the one list for a person, a Vagrantfile
// and a request from a guest: the text is untrusted either way.
func CheckVolumePath(p string) string {
	switch {
	case p == "":
		return "is empty"
	case !strings.HasPrefix(p, "/"):
		return "must be absolute (it starts with /)"
	case len(p) > 255:
		return "is longer than 255 bytes"
	case strings.ContainsAny(p, "\x00\n\r") || strings.IndexFunc(p, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) >= 0:
		return "has a control or invisible formatting character"
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." || seg == "." {
			return "has a . or .. segment"
		}
	}
	if q := path.Clean(p); q != p {
		return "isn't in its plain form (no //, no trailing /): " + q
	}
	for _, d := range volumeSystemDirs {
		if p == d || d != "/" && strings.HasPrefix(p, d+"/") {
			return "is a system directory or under one (" + d + ")"
		}
	}
	return ""
}

// IsWindowsVolumePath says whether p is written as a path of a Windows machine (a drive letter, then a backslash).
func IsWindowsVolumePath(p string) bool {
	return len(p) >= 3 && p[1] == ':' && p[2] == '\\' && (p[0] >= 'A' && p[0] <= 'Z' || p[0] >= 'a' && p[0] <= 'z')
}

// DefaultWindowsVolumePath is where a config or secret volume appears in a Windows machine when its member names no path.
func DefaultWindowsVolumePath(volume string) string { return `C:\ProgramData\wei\volumes\` + volume }

var windowsSystemDirs = []string{"windows", "program files", "program files (x86)", `programdata\wei-agent`, "users\\default"}

// CheckWindowsVolumePath says why p can't be a mount point on a Windows machine ("" when it can): a drive and folders, no `..`, no
// folder of the system.
func CheckWindowsVolumePath(p string) string {
	switch {
	case !IsWindowsVolumePath(p):
		return `must be a Windows path such as C:\ProgramData\app`
	case len(p) > 255:
		return "is longer than 255 bytes"
	case len(p) == 3:
		return "is a drive's root"
	}
	for _, seg := range strings.Split(p[3:], `\`) {
		if seg == "" || seg == "." || seg == ".." || strings.ContainsAny(seg, "<>:\"/|?*\x00\r\n") {
			return `has a folder name that is not one (empty, . or .., or one of < > : " / | ? *)`
		}
	}
	l := strings.ToLower(p[3:])
	for _, bad := range windowsSystemDirs {
		if l == bad || strings.HasPrefix(l, bad+`\`) {
			return `is a system folder or under one (` + bad + `)`
		}
	}
	return ""
}

// CheckVolumePathFor judges a member's path for a volume of kind k: a Unix path, or a Windows path for the Windows machines among
// its members (every kind: our agent mounts a shared volume at a Windows path as it mounts a synced folder, and projects the files
// of a config or secret volume there).
func CheckVolumePathFor(k VolumeKind, p string) string {
	if IsWindowsVolumePath(p) {
		return CheckWindowsVolumePath(p)
	}
	return CheckVolumePath(p)
}

// MachinePatternMatch reports whether name matches pattern (`*` any run of characters, `?` one character; a pattern without them is a name).
func MachinePatternMatch(pattern, name string) bool {
	return globMatch(strings.ToLower(pattern), strings.ToLower(name))
}

// IsMachinePattern says whether s has a wildcard.
func IsMachinePattern(s string) bool { return strings.ContainsAny(s, "*?") }

func globMatch(p, s string) bool {
	for len(p) > 0 {
		switch p[0] {
		case '*':
			for len(p) > 0 && p[0] == '*' {
				p = p[1:]
			}
			if p == "" {
				return true
			}
			for i := 0; i <= len(s); i++ {
				if globMatch(p, s[i:]) {
					return true
				}
			}
			return false
		case '?':
			if s == "" {
				return false
			}
		default:
			if s == "" || s[0] != p[0] {
				return false
			}
		}
		p, s = p[1:], s[1:]
	}
	return s == ""
}

// EffectiveAccess is the member's access with the default of the kind.
func (m VolumeMemberSpec) EffectiveAccess(k VolumeKind) VolumeAccess {
	if k == VolumeConfig || k == VolumeSecret {
		return VolumeRO
	}
	if m.Access == "" {
		return VolumeRW
	}
	return m.Access
}

// EffectivePath is the member's path or the default.
func (m VolumeMemberSpec) EffectivePath(volume string) string {
	if m.Path == "" {
		return DefaultVolumePath(volume)
	}
	return m.Path
}

// checkVolumeMembers validates a list of members under base (a JSON pointer), for a volume of kind k. exists, when not nil, says
// whether an exact machine name is a machine of the spec.
func checkVolumeMembers(c *collector, base string, k VolumeKind, ms []VolumeMemberSpec, exists func(string) bool) {
	if len(ms) > MaxVolumeMembers {
		c.add(base, "at most %d members", MaxVolumeMembers)
	}
	seen := map[string]int{}
	for i, m := range ms {
		p := fmt.Sprintf("%s/%d", base, i)
		key := strings.ToLower(m.Machine)
		if j, dup := seen[key]; dup {
			c.add(p+"/machine", "%q is already a member (/%s/%d)", m.Machine, strings.TrimPrefix(base, "/"), j)
		} else {
			seen[key] = i
		}
		if m.Path != "" {
			if why := CheckVolumePathFor(k, m.Path); why != "" {
				c.add(p+"/path", "%q %s", m.Path, why)
			}
		}
		if k != VolumeConfig && k != VolumeSecret {
			if m.Owner != "" {
				c.add(p+"/owner", "only the files of a config or secret volume have an owner; a shared volume has the ids it was written with")
			}
			if m.Mode != "" {
				c.add(p+"/mode", "only the files of a config or secret volume have a mode set here")
			}
		}
		if (k == VolumeConfig || k == VolumeSecret) && m.Access == VolumeRW {
			c.add(p+"/access", "a %s volume is read-only in the machines", k)
		}
		if exists != nil && m.Machine != "" && !IsMachinePattern(m.Machine) && !exists(m.Machine) {
			c.add(p+"/machine", "no machine named %q in this spec", m.Machine)
		}
	}
}

// DecodeVolumeFile returns the bytes of a file of a request, and says what is wrong with it ("" when nothing is). remove says the
// request only removes the key. Which of the three the request chose is exactly one.
func DecodeVolumeFile(f VolumeFileRequest) (data []byte, remove bool, why string) {
	n := 0
	if f.Content != nil {
		n++
	}
	if f.ContentBase64 != nil {
		n++
	}
	if f.Remove {
		n++
	}
	if n != 1 {
		return nil, false, "exactly one of content, content_base64 and remove is needed"
	}
	switch {
	case f.Remove:
		return nil, true, ""
	case f.Content != nil:
		data = []byte(*f.Content)
	default:
		b, err := base64.StdEncoding.DecodeString(*f.ContentBase64)
		if err != nil {
			return nil, false, "content_base64 is not base64"
		}
		data = b
	}
	if len(data) > MaxVolumeFileBytes {
		return nil, false, fmt.Sprintf("is %d bytes; a file of a volume has at most %d", len(data), MaxVolumeFileBytes)
	}
	return data, false, ""
}

// IsText says whether bytes can be sent as text in a JSON answer: valid UTF-8 without a NUL.
func IsText(b []byte) bool { return utf8.Valid(b) && !strings.ContainsRune(string(b), 0) }

// checkVolumeFiles validates the files of a request under base: keys once, one action each, sizes, how many and how much in all.
// allowRemove says whether a file may be a removal (a PATCH).
func checkVolumeFiles(c *collector, base string, files []VolumeFileRequest, allowRemove bool) {
	if len(files) > MaxVolumeFiles {
		c.add(base, "at most %d files", MaxVolumeFiles)
	}
	seen := map[string]int{}
	total := 0
	for i, f := range files {
		p := fmt.Sprintf("%s/%d", base, i)
		// Two names of one file are one (NFD and NFC), and two that differ in case only collide (a Windows machine's folder has one).
		if key, why := CleanVolumeKey(f.Key); why == "" {
			fold := FoldVolumeKey(key)
			if j, dup := seen[fold]; dup {
				if files[j].Key == f.Key {
					c.add(p+"/key", "%q is listed twice (%s/%d)", f.Key, base, j)
				} else if files[j].Remove == f.Remove { // a removal beside a new name in another case is a rename: removals go first
					c.add(p+"/key", "%q is the same name as %q (%s/%d) apart from case or form: a Windows machine's folder can't hold both", f.Key, files[j].Key, base, j)
				}
			}
			seen[fold] = i
		}
		data, remove, why := DecodeVolumeFile(f)
		switch {
		case why != "":
			c.add(p, "%s: %s", f.Key, why)
		case remove && !allowRemove:
			c.add(p+"/remove", "a file is removed by leaving it out here; remove is for a change of a volume")
		}
		total += len(data)
	}
	if total > MaxVolumeBytes {
		c.add(base, "%d bytes in all; the files of a volume have at most %d", total, MaxVolumeBytes)
	}
}

func (r *VolumeRequest) validate(c *collector) {
	checkVolumeMembers(c, "/members", r.Kind, r.Members, nil)
	if r.Kind != VolumeConfig && r.Kind != VolumeSecret && len(r.Files) > 0 {
		c.add("/files", "only a config or secret volume has files; a shared volume's files are written by its members")
	}
	checkVolumeFiles(c, "/files", r.Files, false)
}

func (r *VolumePatch) validate(c *collector) {
	// The kind is the volume's, which a body does not say: the service refuses what a shared volume can't take.
	checkVolumeMembers(c, "/members", VolumeConfig, r.Members, nil)
	checkVolumeFiles(c, "/files", r.Files, true)
}

// Check says what is wrong with a file body.
func (b VolumeFileBody) Check() string {
	_, _, why := DecodeVolumeFile(VolumeFileRequest{Content: b.Content, ContentBase64: b.ContentBase64})
	return why
}

func (b *VolumeFileBody) validate(c *collector) {
	if why := b.Check(); why != "" {
		c.add("", "%s", why)
	}
}

var secretLikeKey = []string{"password", "passwd", "secret", "token", "credential", "api_key", "api-key", "apikey", "private_key", "private-key", "privatekey",
	// The same words in Japanese, Chinese and Korean (a name is any Unicode now, and "パスワード.txt" is as much a password as "password.txt").
	"パスワード", "暗証", "秘密", "シークレット", "トークン", "認証情報", "資格情報", "クレデンシャル", "密码", "密碼", "密钥", "密鑰", "비밀", "토큰"}

// SecretLikeVolumeKey says whether a file name of a config volume looks like the name of a secret ("db_password", "api-token", "tls.key",
// "パスワード.txt"): a config volume is read by everyone who sees the project, a secret volume is not. "" when it does not. The name is
// looked at in its compatibility form (so "ｐａｓｓｗｏｒｄ" in full-width letters is a password too); this is a nudge, not a guard.
func SecretLikeVolumeKey(key string) string {
	l := strings.ToLower(norm.NFKC.String(key))
	for _, w := range secretLikeKey {
		if strings.Contains(l, w) {
			return w
		}
	}
	for _, ext := range []string{".key", ".p12", ".pfx", ".jks"} {
		if strings.HasSuffix(l, ext) {
			return ext
		}
	}
	return ""
}

// validateVolumes checks the volumes of a spec.
// validatePlugins checks the plugins a Vagrantfile lists: a name (a plugin the daemon ships) or {name, sha256, url} (a third-party package, proposed by its
// digest), no duplicate name, not many. Whether this daemon ships a plugin of that name, and whether a package's name is one a third party may have,
// is checked where the registry is (the handler), naming the same field.
func (s *EnvironmentSpec) validatePlugins(c *collector) {
	if len(s.Plugins) > MaxPluginsInSpec {
		c.add("/plugins", "at most %d plugins", MaxPluginsInSpec)
	}
	seen := map[string]int{}
	for i, ref := range s.Plugins {
		p := fmt.Sprintf("/plugins/%d", i)
		if errs := ref.Validate(p); len(errs) > 0 {
			for _, e := range errs {
				c.add(e.Pointer, "%s", e.Reason)
			}
			continue
		}
		if j, dup := seen[ref.Name]; dup {
			c.add(p, "plugin %q is listed twice (already /plugins/%d)", ref.Name, j)
		}
		seen[ref.Name] = i
	}
}

func (s *EnvironmentSpec) validateVolumes(c *collector) {
	if len(s.Volumes) > MaxVolumesPerEnvironment {
		c.add("/volumes", "at most %d volumes", MaxVolumesPerEnvironment)
	}
	names := map[string]bool{}
	for _, m := range s.Machines {
		names[strings.ToLower(string(m.Name))] = true
	}
	seen := map[string]int{}
	pathOf := map[string]string{} // machine|path -> volume
	for i, v := range s.Volumes {
		p := fmt.Sprintf("/volumes/%d", i)
		if j, dup := seen[strings.ToLower(string(v.Name))]; dup {
			c.add(p+"/name", "duplicate volume name %q (already used by /volumes/%d)", v.Name, j)
		}
		seen[strings.ToLower(string(v.Name))] = i
		checkVolumeMembers(c, p+"/members", v.Kind, v.Members, func(n string) bool { return names[strings.ToLower(n)] })
		switch {
		case v.Kind == VolumeSecret && len(v.Files) > 0:
			c.add(p+"/files", "a Vagrantfile does not carry what is in a secret volume: it is kept in version control; a person fills it (wei volume secret set)")
		case v.Kind != VolumeConfig && len(v.Files) > 0:
			c.add(p+"/files", "only a config volume has files in a Vagrantfile")
		}
		checkVolumeFiles(c, p+"/files", v.Files, false)
		for j, f := range v.Files {
			if w := SecretLikeVolumeKey(f.Key); w != "" && v.Kind == VolumeConfig {
				c.add(fmt.Sprintf("%s/files/%d/key", p, j), "%q looks like the name of a secret (%q): a config volume is read by everyone who sees the project; use kind secret and fill it with wei volume file set", f.Key, w)
			}
		}
		for j, m := range v.Members {
			if IsMachinePattern(m.Machine) || m.Machine == "" {
				continue
			}
			key := strings.ToLower(m.Machine) + "|" + m.EffectivePath(string(v.Name))
			if other, dup := pathOf[key]; dup {
				c.add(fmt.Sprintf("%s/members/%d/path", p, j), "machine %s has volume %s at %s already", m.Machine, other, m.EffectivePath(string(v.Name)))
			}
			pathOf[key] = string(v.Name)
		}
	}
}

// ValidateVolumeMembers checks members under the JSON pointer base, as a request does; the volume service checks again what it was given
// (a plugin or a Vagrantfile reaches it by other ways than a request body).
func ValidateVolumeMembers(base string, k VolumeKind, ms []VolumeMemberSpec) FieldErrors {
	c := &collector{}
	checkVolumeMembers(c, base, k, ms, nil)
	return c.errs
}

func (m *VolumeMemberSpec) validate(c *collector) {
	checkVolumeMembers(c, "", VolumeShared, []VolumeMemberSpec{*m}, nil)
}
