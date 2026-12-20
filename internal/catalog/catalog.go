// Package catalog is the catalog of ready-made boxes: recipes that the daemon builds on the user's own host, from a base
// image and upstream packages, and keeps as ordinary boxes (docs/catalog.md, .agents/docs/design/catalogue-boxes.md).
//
// An entry is text: a YAML file, or a folder with entry.yaml and the scripts it names. The built-in entries are embedded in
// the daemon (entries/). Loading is strict: a key the format doesn't have, a version that is listed twice, a download without
// a checksum for an architecture the entry builds for, all refuse the entry, naming where. The package reads files and does
// nothing else: building is the engine's.
//
// Everything a recipe says is trusted as much as the file it is in: the built-in entries are ours; a directory of an
// administrator's (a later phase) is theirs. What the build machine does (its guest is not trusted) is the engine's business.
package catalog

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// Prefix is what every box name of the built-in catalog begins with, and TeamPrefix what the boxes of the entries that an
// administrator keeps in a directory begin with (see LoadTeam). Both are reserved: `box add` refuses them.
const (
	Prefix     = api.CatalogPrefix
	TeamPrefix = api.CatalogTeamPrefix
)

// The settings that an entry may ask the daemon to give the machines made from it, by name (the entry's `grants`). Each is one
// well-known setting of the machine, checked and applied by the daemon; there is no way to ask for any other. A name that isn't
// here is refused when the entry is loaded.
const (
	// GrantNesting is security.nesting=true on the machine's container, so that it can run containers of its own (k3s's containerd and
	// runc). The container stays unprivileged; a catalog entry can't make one privileged.
	GrantNesting = "nesting"
)

// Grants lists the names an entry may ask for.
func Grants() []string { return []string{GrantNesting} }

// Entry is one recipe, loaded and checked.
type Entry struct {
	Name        string
	Title       string
	Description string
	Licence     string
	Upstream    string
	// Preview marks a young project: the catalog says so.
	Preview  bool
	Versions []Version
	// Types are the machine types the entry can be built as; the first is the default.
	Types []api.MachineType
	// Base is the image the build machine is made from (an image server name such as images:debian/13/cloud); it may name
	// {{version}}.
	Base string
	Arch []string
	// Egress is what the build machine may reach, and nothing else.
	Egress    []api.EgressRuleSpec
	Downloads []Download
	Build     []Step
	// Service is what the machine runs (ports, credentials, connection); nil for an entry that is not a service.
	Service *Service
	// Lifecycle is what the box knows of its application: the launcher, the health check, the data and the hooks (the first start among
	// them, which runs once in each machine made from the box, as root); nil for an entry that is not a service.
	Lifecycle *Lifecycle
	// Parameters are what a Vagrantfile may set for the service, in the author's order (the `password` parameter, which every service has,
	// is not in the list).
	Parameters []Param

	// Grants are the settings the entry asks the daemon to give the machines made from it (the names of Grants()).
	Grants []string

	// PluginImage is the name of the plugin the entry is the image of (`plugin_image`); "" for an entry that is a box for machines. It is
	// the built-in catalogue's only: the entry is not offered for a machine.
	PluginImage string

	// SuggestedPlugins are the built-in plugins the entry suggests turning on in a machine made from its box (`suggested_plugins`), in the
	// author's order. A suggestion turns nothing on: the launch dialog offers them ticked, and the person accepts each manifest.
	SuggestedPlugins []string

	// Team says that the entry is an administrator's own, read from a directory (LoadTeam): its box is catalog/NAME, not wei/NAME.
	Team bool
	// Origin says where the entry came from ("built-in", or a directory).
	Origin string
	// scripts are the files the build steps name, by path in the entry's folder.
	scripts map[string][]byte
	// file is the entry's file in the tree it was read from ("k3s/entry.yaml").
	file string
}

// Version is one version an entry builds.
type Version struct {
	Version string
	Default bool
}

// Step is one script of the build. It runs once, in the build machine, as root.
type Step struct {
	// Name is how the output of the step is labelled.
	Name string
	// Script is the path of the script in the entry's folder; "" for an inline one (Run).
	Script string
	// Run is the text of an inline script.
	Run string
	// Env is the environment of the script, before the expansion of {{version}} and {{arch}}.
	Env map[string]string
}

// Download is a file fetched in the build machine, checked against a SHA-256 that the recipe pins for each architecture.
type Download struct {
	// Name is the word the scripts find the file by: $WEI_DOWNLOAD_<NAME> is its path.
	Name string
	// URL may name {{version}} and {{arch}}; it is https, and its host is one of the entry's egress rules. URLs, instead, give the address
	// for each architecture (for files that the project names by its own word for it).
	URL    string
	URLs   map[string]string
	SHA256 map[string]string
}

// Default returns the version to use when none is asked for.
func (e *Entry) Default() Version {
	for _, v := range e.Versions {
		if v.Default {
			return v
		}
	}
	return e.Versions[0]
}

// HasVersion reports whether the entry builds this version.
func (e *Entry) HasVersion(v string) bool {
	for _, x := range e.Versions {
		if x.Version == v {
			return true
		}
	}
	return false
}

// HasType reports whether the entry builds this type.
func (e *Entry) HasType(t api.MachineType) bool {
	for _, x := range e.Types {
		if x == t {
			return true
		}
	}
	return false
}

// BuildsFor reports whether the entry builds for an architecture ("amd64", "arm64").
func (e *Entry) BuildsFor(arch string) bool {
	for _, a := range e.Arch {
		if a == arch {
			return true
		}
	}
	return false
}

// BoxName is the name of the entry's boxes: wei/<name>, or catalog/<name> for an administrator's own entry.
func (e *Entry) BoxName() string {
	if e.Team {
		return TeamPrefix + e.Name
	}
	return Prefix + e.Name
}

// Key is what names the entry in the catalog: its name for a built-in entry, catalog/<name> for a team entry. It is what
// `box catalog build`, the API's `catalog.name` and the box's `provision.catalog` property carry.
func (e *Entry) Key() string {
	if e.Team {
		return TeamPrefix + e.Name
	}
	return e.Name
}

// HasGrant reports whether the entry asks for a setting.
func (e *Entry) HasGrant(g string) bool { return contains(e.Grants, g) }

// Script returns the text of a step's script.
func (e *Entry) Script(s Step) ([]byte, error) {
	if s.Script == "" {
		return []byte(s.Run), nil
	}
	b, ok := e.scripts[s.Script]
	if !ok {
		return nil, fmt.Errorf("the entry %s has no script %q", e.Name, s.Script)
	}
	return b, nil
}

// Set is the catalog: the entries of every source, by name.
type Set struct {
	byName  map[string]*Entry
	problem []Problem
}

// Problem is a refusal of an entry, or of the catalog as a whole.
type Problem struct {
	// Origin is where the entry was read from ("built-in", or a directory), and Path the file in it that has the problem
	// ("postgres.yaml", "k3s/entry.yaml", "k3s/first-boot.sh"); both are empty for what the loader couldn't place.
	Origin, Path string
	// Entry is the entry's name, or the file or folder it was read from when it has none.
	Entry string
	// Pointer says where in the entry, as JSON pointer into its YAML ("/versions/0/version"); empty for the entry as a whole.
	Pointer string
	Reason  string
}

func (p Problem) Error() string {
	s := p.Entry
	if p.Path != "" {
		s = p.Path
		if p.Origin != "" && p.Origin != BuiltinOrigin {
			s = strings.TrimRight(p.Origin, "/") + "/" + p.Path
		}
	}
	if p.Pointer != "" && p.Path != "" {
		s += " " + p.Pointer
	} else {
		s += p.Pointer
	}
	return s + ": " + p.Reason
}

// NewSet puts entries together. Two entries of one name, and a name that could also be read as another entry's name and
// version ("pg-17" for "pg" at 17), are refused: the later entry is left out and a problem says so. Built-in and team entries
// are in separate name spaces (wei/NAME and catalog/NAME).
func NewSet(entries ...*Entry) *Set {
	s := &Set{byName: map[string]*Entry{}}
	for _, e := range entries {
		if old, dup := s.byName[e.Key()]; dup {
			s.problem = append(s.problem, Problem{Entry: e.Name, Origin: e.Origin, Reason: fmt.Sprintf("another entry (from %s) has the name %s; this one (from %s) is left out", old.Origin, e.BoxName(), e.Origin)})
			continue
		}
		s.byName[e.Key()] = e
	}
	for _, e := range s.Entries() {
		for _, v := range e.Versions {
			if other, clash := s.byName[e.Key()+"-"+v.Version]; clash && other.Team == e.Team {
				s.problem = append(s.problem, Problem{Entry: other.Name, Origin: other.Origin, Reason: fmt.Sprintf("the name is also entry %s at version %s (%s-%s); rename one of them", e.Name, v.Version, e.BoxName(), v.Version)})
				delete(s.byName, other.Key())
			}
		}
	}
	return s
}

// Problems are the refusals of the entries that were left out.
func (s *Set) Problems() []Problem { return s.problem }

// Entries lists the entries by name.
func (s *Set) Entries() []*Entry {
	out := make([]*Entry, 0, len(s.byName))
	for _, e := range s.byName {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].BoxName() < out[j].BoxName() })
	return out
}

// Get returns an entry by its key: the name of a built-in entry (without the prefix), or catalog/NAME for a team entry.
func (s *Set) Get(name string) (*Entry, bool) {
	e, ok := s.byName[name]
	return e, ok
}

// Names lists the box names of the catalog, "wei/base" and so on.
func (s *Set) Names() []string {
	var out []string
	for _, e := range s.Entries() {
		out = append(out, e.BoxName())
	}
	return out
}

// IsCatalogName reports whether a box name is in the reserved space: it begins with "wei/" or "catalog/".
func IsCatalogName(box string) bool {
	return strings.HasPrefix(box, Prefix) || strings.HasPrefix(box, TeamPrefix)
}

// BoxNameOf is the box name of what a person typed for an entry: wei/NAME for "NAME" or "wei/NAME", catalog/NAME as it is.
func BoxNameOf(arg string) string {
	if strings.HasPrefix(arg, TeamPrefix) {
		return arg
	}
	return Prefix + KeyOf(arg)
}

// KeyOf turns what a person typed for an entry into its key: "wei/postgres" and "postgres" are the built-in entry, "catalog/x" the
// team entry.
func KeyOf(arg string) string { return strings.TrimPrefix(arg, Prefix) }

// Ref is what a box name resolves to.
type Ref struct {
	Entry   *Entry
	Version string
	// VersionGiven says the name or the request carried the version, and not the entry's default.
	VersionGiven bool
}

// UnknownError is a name in the reserved space that no entry has.
type UnknownError struct {
	Name  string
	Known []string
}

func (e *UnknownError) Error() string {
	if len(e.Known) == 0 {
		return fmt.Sprintf("%q is not in the catalog (the catalog is empty)", e.Name)
	}
	return fmt.Sprintf("%q is not in the catalog; the catalog has: %s", e.Name, strings.Join(e.Known, ", "))
}

// Resolve reads a box name of the reserved space: "wei/postgres" (the default version) or "wei/postgres-16". An entry's own
// name wins over a reading as name and version (NewSet keeps the two apart). version, when it is not empty, is the
// explicit version of a `config.vm.box_version`; it must agree with one in the name.
func (s *Set) Resolve(box, version string) (Ref, error) {
	rest, ok := strings.CutPrefix(box, Prefix)
	if !ok {
		if !strings.HasPrefix(box, TeamPrefix) {
			return Ref{}, fmt.Errorf("%q is not a catalog name (they begin with %s or %s)", box, Prefix, TeamPrefix)
		}
		rest = box // a team entry's key keeps its prefix
	}
	if e, ok := s.byName[rest]; ok {
		return finish(e, version, box)
	}
	if i := strings.LastIndex(rest, "-"); i > 0 {
		if e, ok := s.byName[rest[:i]]; ok && e.HasVersion(rest[i+1:]) {
			if version != "" && version != rest[i+1:] {
				return Ref{}, fmt.Errorf("%q names version %s and the version asked for is %s", box, rest[i+1:], version)
			}
			return Ref{Entry: e, Version: rest[i+1:], VersionGiven: true}, nil
		}
		if e, ok := s.byName[rest[:i]]; ok {
			return Ref{}, fmt.Errorf("%s has no version %q (it has: %s)", e.BoxName(), rest[i+1:], versionList(e))
		}
	}
	// The names a person may use for a machine: the image of a plugin is not one of them.
	var known []string
	for _, e := range s.Entries() {
		if e.PluginImage == "" {
			known = append(known, e.BoxName())
		}
	}
	return Ref{}, &UnknownError{Name: box, Known: known}
}

func finish(e *Entry, version, box string) (Ref, error) {
	if version == "" {
		return Ref{Entry: e, Version: e.Default().Version}, nil
	}
	if !e.HasVersion(version) {
		return Ref{}, fmt.Errorf("%s has no version %q (it has: %s)", box, version, versionList(e))
	}
	return Ref{Entry: e, Version: version, VersionGiven: true}, nil
}

func versionList(e *Entry) string {
	var vs []string
	for _, v := range e.Versions {
		vs = append(vs, v.Version)
	}
	return strings.Join(vs, ", ")
}

// Valid patterns of the fields.
var (
	nameRe    = regexp.MustCompile(`^[a-z](-?[a-z0-9]){0,30}$`)
	versionRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._]{0,31}$`)
	dlNameRe  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,31}$`)
	sha256Re  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Architectures the catalog knows, as Go and Debian name them.
var knownArch = []string{"amd64", "arm64"}
