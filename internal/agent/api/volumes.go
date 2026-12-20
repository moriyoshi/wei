package api

import (
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// The machine's volumes of kind config and secret (docs/volumes.md, .agents/docs/design/volumes.md): files that the daemon holds and
// this agent projects into the machine, read-only, with the swap that Kubernetes uses for a ConfigMap (a directory for each version
// and a symlink `..data` that is renamed over the old one, so that a reader sees the old set or the new set and never a mix).
//
//	PUT    PathVolumeProjection(name)  VolumeProjection -> VolumeProjected   project (again, for new contents: swap)
//	DELETE PathVolumeProjection(name)                                        remove the files (and the tmpfs of a secret)
//	GET    PathVolumes                  -> VolumeProjections                  what the agent holds (names, paths, versions; never contents)
//	GET    PathVolumesControl           Upgrade: wei-volumes/1                the host's end of the control stream
//
// The control stream carries a second session of package mux with the roles reversed: the agent is the client and opens one stream
// (target VolumesTarget) for each request that a program in the machine makes through the agent's local socket (`wei-agent volume
// mount NAME [PATH]`, `unmount`, `list`); the host is the server. A stream starts with one JSON line from the agent (VolumesRequest)
// and ends with one from the host (VolumesReply). What the agent sends is what a program asked for: the daemon knows the machine from
// the session, never from the line, and decides on the machine's membership alone.

const (
	// PathVolumes lists what the agent has projected.
	PathVolumes = "/v1/volumes"
	// PathVolumesControl is the control stream's route.
	PathVolumesControl = "/v1/volumes/control"
	// VolumesUpgrade is the value of the Upgrade header of the control request.
	VolumesUpgrade = "wei-volumes/1"
	// VolumesTarget is the name of the streams the agent opens in the control session.
	VolumesTarget = "volumes"
	// MaxVolumesLine bounds the JSON lines of a request and its reply.
	MaxVolumesLine = 64 << 10
	// VolumesSocketName is the local socket's file name; DefaultVolumesDir the folder it is in unless the agent was started with another.
	VolumesSocketName = "volumes.sock"
	DefaultVolumesDir = "/run/wei-agent-volumes"
	// VolumesSocketEnv names the socket when `wei-agent volume` is not to look in the default place.
	VolumesSocketEnv = "WEI_VOLUMES_SOCKET"
	// MaxVolumesConns bounds the connections to the local socket at once.
	MaxVolumesConns = 8
)

// CapVolumes: the agent projects config and secret volumes and carries a program's mount requests to the host.
const CapVolumes = "volumes/1"

// Limits of a projection. The daemon holds the same ones (api.MaxVolumeFileBytes and the like); the agent checks again.
const (
	MaxVolumeFileBytes = 1 << 20
	MaxVolumeBytes     = 4 << 20
	MaxVolumeFiles     = 128
)

// Kinds a projection has.
const (
	ProjectionConfig = "config"
	ProjectionSecret = "secret"
)

// SkillsDirUnix is the folder of a Linux machine that holds the skills the daemon gives it for its coding agents: <dir>/<plugin>/<skill>. It is the one
// folder under /usr that a projection may be put in (the host's check refuses the others); the agent's `skills link` reads it. Windows: SkillsDirWindows.
const (
	SkillsDirUnix    = "/usr/share/wei/skills"
	SkillsDirWindows = `C:\ProgramData\wei\skills`
)

// PathVolumeProjection is the route of one volume's projection.
func PathVolumeProjection(name string) string { return "/v1/volumes/projections/" + name }

var volumeNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)

// ValidVolumeName says whether name can be a projection's name (it becomes a key of the agent's own state, never a path).
func ValidVolumeName(name string) bool { return volumeNameRE.MatchString(name) }

// ValidVolumeKey says whether key can be a file's name in a projection: one path element that api.CleanVolumeKey would take as it is,
// that is, already in NFC (the host normalises; this agent never does, so that it and the host can't disagree about which file a
// name is). It can never be `..data` or a version directory (no leading dot), has no slash, no control or format character, and none of
// the names that a Windows folder drops or opens as a device. The host sends only such names; this is the check of a guest that does
// not trust what reaches it. There are no sub-directories.
func ValidVolumeKey(key string) bool {
	clean, why := api.CleanVolumeKey(key)
	return why == "" && clean == key
}

// VolumeProjectionFile is one file of a projection.
type VolumeProjectionFile struct {
	Name string `json:"name"`
	// Data is the contents (base64 on the wire).
	Data []byte `json:"data"`
}

// VolumeProjection is the host's PUT.
type VolumeProjection struct {
	// Kind is config or secret: a secret is put on a tmpfs where the system has one, and is never written to the agent's state.
	Kind string `json:"kind"`
	// Path is where the files appear: an absolute path of the machine (a Windows path on Windows).
	Path string `json:"path"`
	// Version is the host's counter of this volume's changes; it is only echoed back.
	Version int64 `json:"version,omitempty"`
	// Owner is a user name or a numeric id, looked up in the machine (the group is the user's primary group); root when empty. Windows takes none.
	Owner string `json:"owner,omitempty"`
	// Mode is the files' mode as an octal string ("0440"); 0444 for config and 0400 for secret when empty. Windows takes none.
	Mode  string                 `json:"mode,omitempty"`
	Files []VolumeProjectionFile `json:"files"`
}

// Validate checks a projection the way the agent does and says which field is wrong. Contents are not looked at.
func (p VolumeProjection) Validate() error {
	if p.Kind != ProjectionConfig && p.Kind != ProjectionSecret {
		return fmt.Errorf("kind: %q is not config or secret", p.Kind)
	}
	if p.Path == "" || len(p.Path) > 255 || strings.ContainsAny(p.Path, "\x00\r\n") {
		return fmt.Errorf("path: %q is not a path", p.Path)
	}
	if len(p.Files) > MaxVolumeFiles {
		return fmt.Errorf("files: at most %d files", MaxVolumeFiles)
	}
	total := 0
	seen := map[string]bool{}
	for i, f := range p.Files {
		if !ValidVolumeKey(f.Name) {
			_, why := api.CleanVolumeKey(f.Name)
			if why == "" {
				why = "is not in normalisation form C"
			}
			return fmt.Errorf("files/%d/name: %q is not a file name of a volume: it %s", i, f.Name, why)
		}
		// A folder of a Windows machine does not tell `A` from `a`, and the files would be one: two names that fold alike are refused everywhere.
		fold := api.FoldVolumeKey(f.Name)
		if seen[fold] {
			return fmt.Errorf("files/%d/name: %q is listed twice or differs from another name in case only", i, f.Name)
		}
		seen[fold] = true
		if len(f.Data) > MaxVolumeFileBytes {
			return fmt.Errorf("files/%d/data: %q is longer than %d bytes", i, f.Name, MaxVolumeFileBytes)
		}
		total += len(f.Data)
	}
	if total > MaxVolumeBytes {
		return fmt.Errorf("files: %d bytes in all, at most %d", total, MaxVolumeBytes)
	}
	if p.Mode != "" && !octalModeRE.MatchString(p.Mode) {
		return fmt.Errorf("mode: %q is not an octal mode such as 0440", p.Mode)
	}
	if len(p.Owner) > 64 || strings.ContainsAny(p.Owner, "\x00\r\n/:") {
		return fmt.Errorf("owner: %q is not a user name or a number", p.Owner)
	}
	return nil
}

var octalModeRE = regexp.MustCompile(`^0?[0-7]{3,4}$`)

// VolumeProjected is the agent's answer to a PUT: what it holds now.
type VolumeProjected struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Path    string `json:"path"`
	Version int64  `json:"version,omitempty"`
	// Digest identifies the files, their modes and owner (a prefix of a SHA-256 in hex); the same contents give the same digest.
	Digest string `json:"digest"`
	// Files and Bytes say how many files and how much.
	Files int `json:"files"`
	Bytes int `json:"bytes"`
	// Changed: the files were written now; false when the agent found the same ones in place.
	Changed bool `json:"changed"`
	// Tmpfs: the files are on a RAM-backed file system (a secret on Linux). A secret on a system that has none says false and
	// says how it is protected in Protection.
	Tmpfs      bool   `json:"tmpfs"`
	Protection string `json:"protection,omitempty"`
}

// VolumeProjections is the answer of GET PathVolumes.
type VolumeProjections struct {
	Volumes []VolumeProjected `json:"volumes"`
}

// Operations of a request that a program makes.
const (
	VolumesOpMount   = "mount"
	VolumesOpUnmount = "unmount"
	VolumesOpList    = "list"
)

// VolumesRequest is the first line of a stream (and the line a program sends to the agent's socket).
type VolumesRequest struct {
	Op     string `json:"op"`
	Volume string `json:"volume,omitempty"`
	// Path is where to mount it; empty: the member's path.
	Path string `json:"path,omitempty"`
	// Program is what the machine says of the one that asked (the agent reads it from the socket); it is shown and never decides.
	Program *EgressProgram `json:"program,omitempty"`
}

// Check says what is wrong with a request, the way the agent and the host both do.
func (r VolumesRequest) Check() error {
	switch r.Op {
	case VolumesOpMount, VolumesOpUnmount:
		if !ValidVolumeName(r.Volume) {
			return fmt.Errorf("volume: %q is not a volume name", r.Volume)
		}
	case VolumesOpList:
		if r.Volume != "" {
			return fmt.Errorf("volume: list takes no volume")
		}
	default:
		return fmt.Errorf("op: %q is not mount, unmount or list", r.Op)
	}
	if len(r.Path) > 255 || strings.ContainsAny(r.Path, "\x00\r\n") {
		return fmt.Errorf("path: %q is not a path", r.Path)
	}
	if r.Op != VolumesOpMount && r.Path != "" {
		return fmt.Errorf("path: only mount takes a path")
	}
	return nil
}

// VolumesStatePendingRestart is the state of a mount that applies when the machine next starts.
const VolumesStatePendingRestart = "pending_restart"

// VolumesEntry is one volume in a reply, as the machine sees it.
type VolumesEntry struct {
	Volume string `json:"volume"`
	Kind   string `json:"kind"`
	Path   string `json:"path"`
	Access string `json:"access"`
	// State is attached, pending_restart, detached, unsupported or error (api.Attach*).
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
}

// VolumesReply is the host's answer: OK, or a code and the sentence that tells a person what to do.
type VolumesReply struct {
	OK bool `json:"ok"`
	// Code is the daemon's code of a refusal (volume_not_member, volume_rate_limited, bad_request, not_found, ...).
	Code   string `json:"code,omitempty"`
	Reason string `json:"reason,omitempty"`
	// Volume is the one a mount or unmount concerns.
	Volume *VolumesEntry `json:"volume,omitempty"`
	// Volumes is the answer to list: the volumes this machine is a member of.
	Volumes []VolumesEntry `json:"volumes,omitempty"`
}

// ReadVolumesLine reads one line (one byte at a time, so that nothing after the newline is consumed).
func ReadVolumesLine(r io.Reader) ([]byte, error) {
	var line []byte
	var b [1]byte
	for {
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return nil, err
		}
		if b[0] == '\n' {
			return line, nil
		}
		if len(line) >= MaxVolumesLine {
			return nil, fmt.Errorf("the line is longer than %d bytes", MaxVolumesLine)
		}
		line = append(line, b[0])
	}
}
