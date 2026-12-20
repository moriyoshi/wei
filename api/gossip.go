package api

import (
	"fmt"
	pathpkg "path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Gossip: an environment's own Git repository, a plugin (.agents/docs/design/gossip.md). Calls to it go through the generic plugin routes
// (`/environments/{env}/plugins/gossip/:call`); these are the shapes of what its endpoints answer, which `wei gossip` reads. Every field is
// described in openapi.yaml (components GossipStatus, GossipLog, GossipDiff), and api/gossip_contract_test.go compares the two.

// GossipPlugin is the plugin's name, GossipDefaultPort the port machines reach it on (in their loopback), and the repositories' names are what
// a machine's Git remotes say: `/me.git` is the machine's own namespace (the only place it may push), `/all.git` is every machine's refs, fetch only.
const (
	GossipPlugin      = "gossip"
	GossipDefaultPort = 8418
	GossipMeRepo      = "/me.git"
	GossipAllRepo     = "/all.git"
	// GossipNamespacePrefix is put before a machine's name to make its Git namespace (`refs/namespaces/m-<name>/`).
	GossipNamespacePrefix = "m-"
)

// GossipRepoURL is the URL a machine's Git uses for a repository of the plugin: `https://<name>:<port>/me.git` for GossipMeRepo, `/all.git` for GossipAllRepo.
// A port of 0 is the default one.
func GossipRepoURL(name string, port int, repo string) string {
	if port == 0 {
		port = GossipDefaultPort
	}
	return "https://" + name + ":" + strconv.Itoa(port) + repo
}

// Limits of what Gossip answers and accepts.
const (
	// MaxGossipRefs is the most refs a status lists; MaxGossipLog the most commits a log lists; MaxGossipDiffBytes the most a diff says.
	MaxGossipRefs      = 2000
	MaxGossipLog       = 200
	MaxGossipDiffBytes = 256 << 10
	// MaxGossipPushRefs, MaxGossipRefName and MaxGossipPushBytes are the limits of one push (the plugin refuses more).
	MaxGossipPushRefs  = 100
	MaxGossipRefName   = 200
	MaxGossipPushBytes = 256 << 20
)

// GossipRef is one ref of a machine's namespace, as the machine names it (`refs/heads/main`).
type GossipRef struct {
	Ref    string `json:"ref"`
	Commit string `json:"commit"`
	// Author, Time and Subject are the tip commit's, and are text a guest wrote: cut to one line, with control and direction characters removed.
	Author  string    `json:"author,omitempty"`
	Time    time.Time `json:"time"`
	Subject string    `json:"subject,omitempty"`
}

// GossipMachine is what one machine's namespace holds.
type GossipMachine struct {
	Machine string      `json:"machine"`
	Refs    []GossipRef `json:"refs"`
}

// GossipLeaf is the certificate the plugin serves its repositories with.
type GossipLeaf struct {
	// State is ok, pending (not issued yet: the environment's certificate manager is off or down), expiring (renewal is overdue) or expired.
	State     string     `json:"state"`
	Name      string     `json:"name,omitempty"`
	Serial    string     `json:"serial,omitempty"`
	NotBefore *time.Time `json:"not_before,omitempty"`
	NotAfter  *time.Time `json:"not_after,omitempty"`
	// Error is why the last issuance failed, "" when it did not.
	Error string `json:"error,omitempty"`
}

// The states of a GossipLeaf.
const (
	GossipLeafOK       = "ok"
	GossipLeafPending  = "pending"
	GossipLeafExpiring = "expiring"
	GossipLeafExpired  = "expired"
)

// GossipStatus is what the plugin says of its repository: the name machines reach it by, its certificate, and every machine's refs.
type GossipStatus struct {
	// Name is `gossip.<zone>`.
	Name string `json:"name"`
	// MeURL and AllURL are the Git URLs a machine reaches the repository by (https://gossip.<zone>:<port>/me.git and /all.git), and Port is the port in
	// them. A person has no Git URL: these are for the machines.
	MeURL    string          `json:"me_url,omitempty"`
	AllURL   string          `json:"all_url,omitempty"`
	Port     int             `json:"port,omitempty"`
	Leaf     GossipLeaf      `json:"leaf"`
	Machines []GossipMachine `json:"machines"`
	// Refs and Bytes are the repository's size: refs of all the namespaces, and bytes on disk.
	Refs  int   `json:"refs"`
	Bytes int64 `json:"bytes"`
	// Truncated says that there are more refs than MaxGossipRefs and the list stops there.
	Truncated bool `json:"truncated,omitempty"`
	// Mount is how the shared mount stands; nil when no volume of it is attached to the plugin.
	Mount *GossipMountState `json:"mount,omitempty"`
}

// GossipMountState is the shared mount as the plugin sees it.
type GossipMountState struct {
	Export  GossipExport        `json:"export"`
	Inboxes []GossipInboxStatus `json:"inboxes"`
}

// The states of the export repository.
const (
	GossipExportOff     = "off"
	GossipExportOK      = "ok"
	GossipExportFailing = "failing"
)

// GossipExport is the export repository: the copy of every machine's refs that the machines in mount mode read.
type GossipExport struct {
	State     string     `json:"state"`
	Refs      int        `json:"refs,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
	Error     string     `json:"error,omitempty"`
}

// GossipInboxStatus is one machine's inbox.
type GossipInboxStatus struct {
	Machine string     `json:"machine"`
	Bundles int        `json:"bundles"`
	LastAt  *time.Time `json:"last_at,omitempty"`
	// LastError is why the last bundle that was refused was refused: a sentence of the plugin's, cleaned of what the guest wrote.
	LastError string `json:"last_error,omitempty"`
	// Refused lists the files the plugin refused and now skips (MaxGossipRefused at most): a file that is removed or changed leaves the list.
	Refused []GossipRefusedFile `json:"refused,omitempty"`
}

// GossipRefusedFile is a file of an inbox that the plugin refused and remembers, so that it is not read again.
type GossipRefusedFile struct {
	Name   string    `json:"name"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at,omitzero"`
}

// The states of one bundle of an intake.
const (
	GossipBundleAccepted = "accepted"
	GossipBundleSeen     = "seen"
	GossipBundleRejected = "rejected"
	GossipBundleIgnored  = "ignored"
)

// GossipBundleResult is what an intake did with one file of the inbox.
type GossipBundleResult struct {
	Name   string   `json:"name"`
	State  string   `json:"state"`
	Refs   []string `json:"refs,omitempty"`
	Reason string   `json:"reason,omitempty"`
}

// GossipIntake is what `POST /v1/intake` answers.
type GossipIntake struct {
	Machine       string               `json:"machine"`
	Bundles       []GossipBundleResult `json:"bundles"`
	UpdatedExport bool                 `json:"updated_export,omitempty"`
}

// GossipCommit is one commit of a log.
type GossipCommit struct {
	Commit  string    `json:"commit"`
	Author  string    `json:"author,omitempty"`
	Time    time.Time `json:"time"`
	Subject string    `json:"subject,omitempty"`
}

// GossipLog is the commits of one ref of one machine, newest first.
type GossipLog struct {
	Machine   string         `json:"machine"`
	Ref       string         `json:"ref"`
	Commits   []GossipCommit `json:"commits"`
	Truncated bool           `json:"truncated,omitempty"`
}

// GossipDiff is the change one ref brings: the tip's own change, or the difference from another machine's ref. The text is a guest's: control
// and direction characters are removed and it is cut at MaxGossipDiffBytes.
type GossipDiff struct {
	Machine     string `json:"machine"`
	Ref         string `json:"ref"`
	BaseMachine string `json:"base_machine,omitempty"`
	BaseRef     string `json:"base_ref,omitempty"`
	Commit      string `json:"commit"`
	Diff        string `json:"diff"`
	Truncated   bool   `json:"truncated,omitempty"`
}

// GossipSetup is what a machine's agent asks for to make Git work with the repository: the name and the environment's root, which Git is told to
// trust for that name only.
type GossipSetup struct {
	Name    string `json:"name"`
	Machine string `json:"machine"`
	// Root is the environment's root certificate, PEM ("" for a machine that uses the mount, when the environment has none yet).
	Root string `json:"root"`
	// Transport is how this machine reaches the repository, by the daemon's word (the inbox it attached). Export and Inbox are, with the mount, the
	// paths in the machine.
	Transport GossipTransport `json:"transport,omitempty"`
	Export    string          `json:"export,omitempty"`
	Inbox     string          `json:"inbox,omitempty"`
}

// GossipTransport is how a machine reaches the repository: Git over HTTPS (the default), or the shared mount.
type GossipTransport string

// The transports.
const (
	GossipHTTPS GossipTransport = "https"
	GossipMount GossipTransport = "mount"
)

// GossipSpec is what a machine's spec says of how it reaches Gossip (`gossip` of the provider block): the transport, and what its agent gathers (the
// working trees and the notes). The daemon puts it in force when the Gossip plugin is on; it does not make the machine out of date.
type GossipSpec struct {
	Transport GossipTransport `json:"transport,omitempty"`
	// Gather says when the agent gathers: `manual` (the default: when someone runs `wei-agent gossip gather`, an AI agent's end-of-turn hook for one) or
	// `interval` (the agent also does it every IntervalSeconds).
	Gather GossipGather `json:"gather,omitempty"`
	// IntervalSeconds is how often an `interval` gather runs (default GossipDefaultInterval); only with gather: interval.
	IntervalSeconds int `json:"interval_seconds,omitempty" api:"min=60,max=86400"`
	// Paths are the working trees of the machine whose changes are gathered as code, and in which the notes by name are looked for.
	Paths []GossipPath `json:"paths,omitempty"`
	// Notes are notes sources besides the ones found by name in a tree: a folder or a file, kept under the name.
	Notes []GossipNotes `json:"notes,omitempty"`
}

// GossipGather is when a machine's agent gathers.
type GossipGather string

// The ways to gather.
const (
	GossipGatherManual   GossipGather = "manual"
	GossipGatherInterval GossipGather = "interval"
)

// GossipDefaultInterval is the seconds between the gathers of `interval` mode when the spec does not say.
const GossipDefaultInterval = 300

// The notes that are found by name in a working tree (docs/gossip.md): Claude Code's project memory folder and the two instruction files AI agents read.
const (
	GossipNoteMemory    = "memory"
	GossipNoteClaude    = "CLAUDE.md"
	GossipNoteAgents    = "AGENTS.md"
	GossipNotesNone     = "none"
	GossipNotesRefDir   = "refs/wip/notes/"
	GossipPrivateRefDir = "refs/wip/private-notes/"
	GossipCodeRefDir    = "refs/wip/code/"
)

// GossipNoteNames are the names of GossipPath.Notes, in the order they are looked for.
var GossipNoteNames = []string{GossipNoteMemory, GossipNoteClaude, GossipNoteAgents}

// GossipPath is a working tree that a machine's agent snapshots.
type GossipPath struct {
	// Path is the tree's top folder in the machine: an absolute path that is not under a folder synced from the host.
	Path GuestPath `json:"path" api:"required"`
	// Name is what the tree is called in refs and in `wei/notes` (default: the folder's name); unique among the machine's trees and notes sources.
	Name string `json:"name,omitempty" api:"pattern=gossipsource"`
	// Notes are the names found in the tree and gathered as notes, and left out of the tree's code snapshot: memory, CLAUDE.md, AGENTS.md. Absent: all
	// three; `["none"]`: none.
	Notes []string `json:"notes,omitempty"`
	// Private lists the notes (of Notes) that are kept in Gossip but shown to no other machine and left out of `wei/notes`.
	Private []string `json:"private,omitempty"`
}

// GossipNotes is a notes source of its own: a folder or a file of the machine.
type GossipNotes struct {
	Path GuestPath `json:"path" api:"required"`
	// Name is the source's name: unique among the machine's trees and notes sources.
	Name string `json:"name" api:"required,pattern=gossipsource"`
	// Private: kept in Gossip, shown to no other machine, and left out of `wei/notes`.
	Private bool `json:"private,omitempty"`
}

// GossipMachineConfig is what the agent asks the plugin for (`GET /v1/gather-config`), and the plugin asks the daemon for (the callback
// `gossip.machine-config`): the machine's Gossip spec as the daemon holds it, and the folders it shares with the host, which are never gathered.
type GossipMachineConfig struct {
	Machine         string        `json:"machine"`
	Gather          GossipGather  `json:"gather"`
	IntervalSeconds int           `json:"interval_seconds,omitempty"`
	Paths           []GossipPath  `json:"paths"`
	Notes           []GossipNotes `json:"notes"`
	// Skip are the guest paths of the machine's synced folders: a source under one is refused, and a tree that has one inside leaves it out.
	Skip []string `json:"skip"`
}

// GossipConfigFor is what the daemon says to the plugin of how a machine gathers: its spec's settings, never a nil list, and its synced folders' paths.
func GossipConfigFor(m *MachineSpec) GossipMachineConfig {
	c := GossipMachineConfig{Machine: string(m.Name), Gather: GossipGatherManual, Paths: []GossipPath{}, Notes: []GossipNotes{}, Skip: SyncedFolderGuestPaths(m)}
	if c.Skip == nil {
		c.Skip = []string{}
	}
	if g := m.Gossip; g != nil {
		if g.Gather != "" {
			c.Gather = g.Gather
		}
		if c.Gather == GossipGatherInterval {
			c.IntervalSeconds = g.IntervalSeconds
			if c.IntervalSeconds == 0 {
				c.IntervalSeconds = GossipDefaultInterval
			}
		}
		c.Paths = append(c.Paths, g.Paths...)
		c.Notes = append(c.Notes, g.Notes...)
	}
	return c
}

// Limits of what an agent gathers (the agent's defaults; its flags may lower or raise them for one run).
const (
	// GossipMaxFileBytes is the biggest file a snapshot takes; a bigger one is skipped and listed.
	GossipMaxFileBytes = 5 << 20
	// GossipMaxSnapshotBytes and GossipMaxSnapshotFiles are the most a snapshot reads in all (the files that changed since its base).
	GossipMaxSnapshotBytes = 64 << 20
	GossipMaxSnapshotFiles = 20000
	// MaxGossipPaths is how many trees, and how many notes sources, a machine's spec may name.
	MaxGossipPaths = 16
)

// gossipSourceRe is what a tree's and a notes source's name may be: a letter or digit, then letters, digits, `_` and `-`.
var gossipSourceRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,39}$`)

// ValidGossipSource says whether s can be the name of a tree or a notes source.
func ValidGossipSource(s string) bool { return gossipSourceRe.MatchString(s) }

// NotesOf says which notes a path looks for by name: its Notes, all three when it says none, or none for ["none"].
func (p GossipPath) NotesOf() []string {
	if len(p.Notes) == 0 {
		return slices.Clone(GossipNoteNames)
	}
	if len(p.Notes) == 1 && p.Notes[0] == GossipNotesNone {
		return nil
	}
	return p.Notes
}

// TreeName is the name of the tree: its Name, or the folder's name.
func (p GossipPath) TreeName() string {
	if p.Name != "" {
		return p.Name
	}
	return pathpkg.Base(pathpkg.Clean(string(p.Path)))
}

// IsPrivate says whether the note of that name is a private one of the tree.
func (p GossipPath) IsPrivate(note string) bool { return slices.Contains(p.Private, note) }

// GossipSpecErrors says what is wrong with a machine's gather settings, as field errors naming the spec's pointers; none when they are fine. The
// folders the machine shares with the host are in the spec too, so a path under one is refused here (the owner's answer 7: skipped, no use case).
func GossipSpecErrors(m *MachineSpec, mp string) FieldErrors {
	g := m.Gossip
	if g == nil {
		return nil
	}
	var errs FieldErrors
	if len(g.Paths) > MaxGossipPaths || len(g.Notes) > MaxGossipPaths {
		errs = append(errs, FieldError{Pointer: mp + "/gossip", Reason: fmt.Sprintf("at most %d paths and %d notes sources", MaxGossipPaths, MaxGossipPaths)})
		return errs
	}
	add := func(p, format string, a ...any) {
		errs = append(errs, FieldError{Pointer: mp + "/gossip" + p, Reason: fmt.Sprintf(format, a...)})
	}
	switch g.Gather {
	case "", GossipGatherManual:
		if g.IntervalSeconds != 0 {
			add("/interval_seconds", "is only for gather: interval")
		}
	case GossipGatherInterval:
		if len(g.Paths)+len(g.Notes) == 0 {
			add("/gather", "interval has nothing to gather: name a tree in paths or a source in notes")
		}
	default:
		add("/gather", "is %q: manual or interval (provision is not built yet)", g.Gather)
	}
	names := map[string]string{}
	use := func(p, name string) {
		if prev, ok := names[name]; ok {
			add(p, "the name %q is already used by %s", name, prev)
			return
		}
		names[name] = p
	}
	synced := SyncedFolderGuestPaths(m)
	check := func(p string, gp GuestPath) {
		s := string(gp)
		switch {
		case !strings.HasPrefix(s, "/"):
			add(p+"/path", "%q is not an absolute path of a Linux machine (a Windows machine can't gather yet)", s)
			return
		case strings.ContainsAny(s, "\\\x00") || pathpkg.Clean(s) != s:
			add(p+"/path", "%q is not a clean path (no .., //, \\ or trailing /)", s)
			return
		case s == "/":
			add(p+"/path", "the root folder is not a source")
			return
		}
		if sf, ok := UnderGuestPath(s, synced); ok {
			add(p+"/path", "%q is under the folder %s, which is synced from the host: it is the host's own files, and Gossip skips it", s, sf)
		}
	}
	for i, tp := range g.Paths {
		p := fmt.Sprintf("/paths/%d", i)
		check(p, tp.Path)
		if tp.Name != "" && !ValidGossipSource(tp.Name) {
			add(p+"/name", "%q is not a name: letters, digits, _ and -, up to 40, starting with a letter or digit", tp.Name)
		}
		use(p+"/name", tp.TreeName())
		seen := map[string]bool{}
		for j, n := range tp.Notes {
			if !slices.Contains(GossipNoteNames, n) && !(n == GossipNotesNone && len(tp.Notes) == 1) {
				add(fmt.Sprintf("%s/notes/%d", p, j), "%q is not a note of a tree: memory, CLAUDE.md, AGENTS.md (or only none)", n)
			}
			if seen[n] {
				add(fmt.Sprintf("%s/notes/%d", p, j), "%q is listed twice", n)
			}
			seen[n] = true
		}
		for j, n := range tp.Private {
			if !slices.Contains(tp.NotesOf(), n) {
				add(fmt.Sprintf("%s/private/%d", p, j), "%q is not one of this tree's notes", n)
			}
		}
	}
	for i, n := range g.Notes {
		p := fmt.Sprintf("/notes/%d", i)
		check(p, n.Path)
		if n.Name != "" && !ValidGossipSource(n.Name) {
			add(p+"/name", "%q is not a name: letters, digits, _ and -, up to 40, starting with a letter or digit", n.Name)
		}
		if n.Name != "" {
			use(p+"/name", n.Name)
		}
	}
	return errs
}

// SyncedFolderGuestPaths are the cleaned guest paths of the machine's synced folders.
func SyncedFolderGuestPaths(m *MachineSpec) []string {
	var out []string
	for _, f := range m.SyncedFolders {
		if f.Guest != "" {
			out = append(out, pathpkg.Clean(string(f.Guest)))
		}
	}
	return out
}

// UnderGuestPath says whether p is one of the folders or below one, and which.
func UnderGuestPath(p string, folders []string) (string, bool) {
	p = pathpkg.Clean(p)
	for _, f := range folders {
		if p == f || strings.HasPrefix(p, strings.TrimRight(f, "/")+"/") {
			return f, true
		}
	}
	return "", false
}

// The shared mount (docs/gossip.md, "The shared mount"). The machine has the export repository read-only at GossipExportPath and a folder of its own
// at GossipInboxPath; the plugin has them at GossipPluginExportPath and GossipPluginInboxPath/<machine>.
const (
	GossipExportPath       = "/mnt/gossip"
	GossipInboxPath        = "/mnt/gossip-inbox"
	GossipPluginExportPath = "/srv/gossip/export"
	GossipPluginInboxPath  = "/srv/gossip/inbox"
	// GossipExportRepo is the bare repository in the export folder, and GossipExportRefspec what a machine fetches from it (the same refs as the
	// `+refs/namespaces/*:refs/gossip/*` of the HTTPS repository: the export has them already mapped).
	GossipExportRepo    = "repo.git"
	GossipExportRefspec = "+refs/gossip/*:refs/gossip/*"
	// GossipBundleSuffix ends the name of a file in an inbox that is a bundle to take; GossipPushRefPrefix is where the agent's bundles name the
	// refs (a bundle that names refs/heads/x is taken too).
	GossipBundleSuffix  = ".bundle"
	GossipPushRefPrefix = "refs/wei-push/"
	// MaxGossipMountMachineName is the longest machine name that can have an inbox: the volume is `wei-plugin-gossip-inbox-<machine>`, a name of 63
	// characters at most.
	MaxGossipMountMachineName = 63 - len(PluginVolumePrefix+GossipPlugin+"-inbox-")
	// The limits of a bundle: size, refs, prerequisites, objects in its pack; files an intake takes in one call.
	MaxGossipBundleBytes   = MaxGossipPushBytes
	MaxGossipBundleRefs    = MaxGossipPushRefs
	MaxGossipBundlePrereqs = 1000
	MaxGossipBundleObjects = 2_000_000
	MaxGossipBundleFiles   = 16
	// MaxGossipRefused is how many refused files of one inbox the plugin remembers.
	MaxGossipRefused = 256
)

// GossipMountMachineErrors says why a machine can't use the shared mount, as field errors naming the spec's pointer; none when it can.
func GossipMountMachineErrors(m *MachineSpec, mp string) FieldErrors {
	if m.Gossip == nil || m.Gossip.Transport != GossipMount {
		return nil
	}
	p := mp + "/gossip/transport"
	var errs FieldErrors
	if m.Type == MachineVM {
		errs = append(errs, FieldError{Pointer: p, Reason: "mount is for containers: a virtual machine takes a disk only at its next start, and a Windows machine is one; it uses https"})
	}
	if len(m.Name) > MaxGossipMountMachineName {
		errs = append(errs, FieldError{Pointer: p, Reason: fmt.Sprintf("the machine's name is longer than %d characters, the most that the name of its inbox volume allows", MaxGossipMountMachineName)})
	}
	return errs
}

// The refs of what a machine gathers, in its own namespace (`refs/namespaces/m-<machine>/` in the plugin). Code snapshots are
// `refs/wip/code/<tree>/<branch>`, a notes source `refs/wip/notes/<tree>/<note>` (or `refs/wip/notes/<source>`), and a private one the same under
// `refs/wip/private-notes/`: the plugin keeps a private source out of `/all.git`, the export and `wei/notes` by that prefix alone.
//
// The composed notes branch is the namespace `wei` (no machine can be called that: GossipPseudoMachines), at `refs/heads/notes` of it: a machine that
// fetches `+refs/namespaces/*:refs/gossip/*` has it as `refs/gossip/wei/refs/heads/notes`.
const (
	GossipNotesNamespace = "wei"
	GossipNotesBranch    = "refs/heads/notes"
)

// GossipPseudoMachines are the names of the namespaces that are not a machine's: no machine of an environment may be called one of them.
var GossipPseudoMachines = []string{"upstream", GossipNotesNamespace}

// IsGossipPseudoMachine says whether a (case-folded) machine name is one of them.
func IsGossipPseudoMachine(n string) bool { return slices.Contains(GossipPseudoMachines, n) }

// GossipNotesSource is one source that `wei/notes` was composed from: the machine's ref, and the commit it was at.
type GossipNotesSource struct {
	Machine string `json:"machine"`
	// Source is the source's name: `<tree>/<note>` for a note found in a tree, or the name of a notes source of the spec.
	Source string `json:"source"`
	Commit string `json:"commit"`
}

// GossipNotesResult is what `POST /v1/notes` answers: the composition of `wei/notes` from the machines' notes sources, made now.
type GossipNotesResult struct {
	// Commit is the tip of `wei/notes` ("" when no machine has gathered notes), and Changed says that this call made a new one.
	Commit  string              `json:"commit,omitempty"`
	Changed bool                `json:"changed,omitempty"`
	Sources []GossipNotesSource `json:"sources"`
	// Skipped says what was left out and why (a source that is private is not skipped: it is not a source of `wei/notes`).
	Skipped []string `json:"skipped,omitempty"`
}

// FirstPartyPluginNames are the names of the plugins the daemon ships. A machine can't be called one of them: `<plugin>.<zone>` is the plugin's
// name in the environment's zone, and a machine of that name would own it.
var FirstPartyPluginNames = []string{"certs", "gossip", "imbh", "jobs"}

// IsFirstPartyPluginName says whether a (case-folded) machine name is one of them.
func IsFirstPartyPluginName(n string) bool {
	for _, p := range FirstPartyPluginNames {
		if n == p {
			return true
		}
	}
	return false
}
