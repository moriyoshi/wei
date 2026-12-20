package catalog

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"reflect"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/box"
)

// Limits on what is read: an entry is text, and small.
const (
	maxEntryBytes  = 256 << 10
	maxScriptBytes = 1 << 20
	maxSteps       = 64
	maxDownloads   = 32
	maxRules       = 64
	maxEnv         = 64
)

// Keys that a recipe may think belong at the top level and don't: they are refused with the place they go, instead of the
// plain "unknown field".
var misplacedKeys = map[string]string{
	"/credentials": "credentials go under `service:` (service.credentials)",
	"/ready":       "the health check goes under `lifecycle:` (lifecycle.ready)",
	"/ports":       "the ports go under `service:` (service.ports)",
	"/options":     "`options` is `parameters`: a list, each with a `name` (parameters: [{name: database, default: app, pattern: \"^...$\"}])",
	// What the box lifecycle moved (nothing is read twice: the old spelling is refused, naming the new place).
	"/first_boot":    "moved to /lifecycle/hooks/first_start: `lifecycle: {hooks: {first_start: {script: first-start.sh}}}`; the script is a file of the entry's folder that the build puts in the image",
	"/service/unit":  "moved to /lifecycle/launcher/unit",
	"/service/ready": "moved to /lifecycle/ready",
	"/service/data":  "moved to /lifecycle/data",
}

type rawEntry struct {
	Name        string          `yaml:"name"`
	Title       string          `yaml:"title"`
	Description string          `yaml:"description"`
	Licence     string          `yaml:"licence"`
	Upstream    string          `yaml:"upstream"`
	Status      string          `yaml:"status"`
	Versions    []rawVersion    `yaml:"versions"`
	Type        typeList        `yaml:"type"`
	Base        string          `yaml:"base"`
	Arch        []string        `yaml:"arch"`
	Egress      []rawRule       `yaml:"egress"`
	Downloads   []rawDownloadIn `yaml:"downloads"`
	Build       []rawStep       `yaml:"build"`
	Service     *rawService     `yaml:"service"`
	Lifecycle   *rawLifecycle   `yaml:"lifecycle"`
	Parameters  []rawParameter  `yaml:"parameters"`
	Grants      []string        `yaml:"grants"`
	PluginImage string          `yaml:"plugin_image"`
	// SuggestedPlugins: the plugins a machine of the entry's box is offered with (a suggestion only).
	SuggestedPlugins []string `yaml:"suggested_plugins"`
}

type rawVersion struct {
	Version string `yaml:"version"`
	Default bool   `yaml:"default"`
}

type rawStep struct {
	Name   string            `yaml:"name"`
	Script string            `yaml:"script"`
	Run    string            `yaml:"run"`
	Env    map[string]string `yaml:"env"`
}

type rawDownloadIn struct {
	Name   string            `yaml:"name"`
	URL    string            `yaml:"url"`
	URLs   map[string]string `yaml:"urls"`
	SHA256 map[string]string `yaml:"sha256"`
}

// rawRule is a destination, as "host:80,443" or as a map.
type rawRule struct {
	Host         string   `yaml:"host"`
	Ports        []int    `yaml:"ports"`
	Protocol     string   `yaml:"protocol"`
	Methods      []string `yaml:"methods"`
	PathPrefixes []string `yaml:"path_prefixes"`
}

func (r *rawRule) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.ScalarNode {
		type plain rawRule
		var p plain
		if err := n.Decode(&p); err != nil {
			return err
		}
		*r = rawRule(p)
		return nil
	}
	host, ports, ok := strings.Cut(n.Value, ":")
	r.Host = strings.TrimSpace(host)
	if !ok {
		return nil
	}
	for _, p := range strings.Split(ports, ",") {
		var v int
		if _, err := fmt.Sscanf(strings.TrimSpace(p), "%d", &v); err != nil {
			return fmt.Errorf("line %d: %q is not a port", n.Line, p)
		}
		r.Ports = append(r.Ports, v)
	}
	return nil
}

// typeList is `type: container` or `type: [container, vm]`.
type typeList []string

func (t *typeList) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		*t = typeList{n.Value}
		return nil
	}
	var l []string
	if err := n.Decode(&l); err != nil {
		return err
	}
	*t = l
	return nil
}

// LoadTeam reads an administrator's directory (/etc/wei/catalogs) the same way Load reads the built-in tree, with the same strict
// checks, and makes its entries team entries: their boxes are catalog/NAME, so that an administrator's entry can never stand in for one
// of ours. A directory that is missing is an empty catalog, not a problem; one that is not a directory, or can't be read, is one.
func LoadTeam(dir string) ([]*Entry, []Problem) {
	st, err := os.Stat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, []Problem{{Origin: dir, Entry: dir, Reason: err.Error()}}
	case !st.IsDir():
		return nil, []Problem{{Origin: dir, Entry: dir, Reason: "is not a directory"}}
	}
	es, ps := Load(os.DirFS(dir), dir)
	kept := es[:0]
	for _, e := range es {
		if e.PluginImage != "" {
			// A plugin's container is made from the built-in catalogue's entry only (plugins are ours: first-party): an administrator's
			// entry that says it is one is left out, and the field is named.
			ps = append(ps, Problem{Origin: dir, Path: e.file, Entry: e.Name, Pointer: "/plugin_image", Reason: fmt.Sprintf("%q: only an entry of the built-in catalogue is the image of a plugin (plugins are the daemon's own); remove the field", e.PluginImage)})
			continue
		}
		e.Team = true
		kept = append(kept, e)
	}
	return kept, ps
}

// Load reads every entry of a directory tree: a file NAME.yaml, or a folder NAME/ with entry.yaml and the scripts it names.
// origin says where the tree is from, for messages. An entry that is refused is left out and a problem says why; the others
// load.
func Load(fsys fs.FS, origin string) ([]*Entry, []Problem) {
	var entries []*Entry
	var problems []Problem
	list, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, []Problem{{Origin: origin, Entry: origin, Reason: err.Error()}}
	}
	for _, d := range list {
		name := d.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		var file, base, dir string
		switch {
		case d.IsDir():
			file, base, dir = name+"/entry.yaml", name, name
		case strings.HasSuffix(name, ".yaml"):
			file, base = name, strings.TrimSuffix(name, ".yaml")
		default:
			problems = append(problems, Problem{Origin: origin, Path: name, Entry: name, Reason: "not an entry: an entry is NAME.yaml, or a folder NAME with entry.yaml in it"})
			continue
		}
		e, ps := loadOne(fsys, file, dir, base, origin)
		for i := range ps {
			ps[i].Origin = origin
			if ps[i].Path == "" {
				ps[i].Path = file
			}
		}
		problems = append(problems, ps...)
		if e != nil {
			entries = append(entries, e)
		}
	}
	return entries, problems
}

func loadOne(fsys fs.FS, file, dir, base, origin string) (*Entry, []Problem) {
	data, err := readRegular(fsys, file, maxEntryBytes)
	if err != nil {
		return nil, []Problem{{Entry: base, Reason: err.Error()}}
	}
	e, ps := Parse(data, base)
	if e == nil {
		return nil, ps
	}
	e.Origin = origin
	e.file = file
	// The scripts the steps name are read from the entry's folder: only a folder has any.
	e.scripts = map[string][]byte{}
	type stepAt struct {
		s    Step
		base string
	}
	var steps []stepAt
	for _, s := range e.Build {
		steps = append(steps, stepAt{s, "/build"})
	}
	idx := map[string]int{}
	for _, sa := range steps {
		s := sa.s
		i := idx[sa.base]
		idx[sa.base]++
		if s.Script == "" {
			continue
		}
		ptr := fmt.Sprintf("%s/%d/script", sa.base, i)
		if dir == "" {
			ps = append(ps, Problem{Entry: base, Pointer: ptr, Reason: "a script needs a folder: make this entry a folder with entry.yaml and " + s.Script + " in it, or write the script in `run`"})
			continue
		}
		if _, done := e.scripts[s.Script]; done {
			continue
		}
		b, err := readRegular(fsys, path.Join(dir, s.Script), maxScriptBytes)
		if err != nil {
			ps = append(ps, Problem{Entry: base, Path: file, Pointer: ptr, Reason: err.Error()})
			continue
		}
		e.scripts[s.Script] = b
	}
	// The hooks are files of the folder too: the build puts them in the image.
	if e.Lifecycle != nil {
		for _, h := range e.Lifecycle.Hooks {
			ptr := "/lifecycle/hooks/" + h.Name + "/script"
			if dir == "" {
				ps = append(ps, Problem{Entry: base, Pointer: ptr, Reason: "a hook is a script of the entry's folder: make this entry a folder with entry.yaml and " + h.Script + " in it"})
				continue
			}
			b, err := readRegular(fsys, path.Join(dir, h.Script), maxScriptBytes)
			if err != nil {
				ps = append(ps, Problem{Entry: base, Path: file, Pointer: ptr, Reason: err.Error()})
				continue
			}
			e.scripts[h.Script] = b
		}
	}
	if len(ps) > 0 {
		return nil, ps
	}
	return e, nil
}

// readRegular reads a regular file of a tree, not following a symbolic link (a tree on disk is the administrator's, and
// a link in it would lead out of it).
func readRegular(fsys fs.FS, name string, limit int64) ([]byte, error) {
	st, err := fs.Lstat(fsys, name)
	if err != nil {
		return nil, fmt.Errorf("can't read %s: %v", name, err)
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	if st.Size() > limit {
		return nil, fmt.Errorf("%s is %d bytes; the limit is %d", name, st.Size(), limit)
	}
	return fs.ReadFile(fsys, name)
}

// Parse reads and checks one entry's YAML. want is the name the file or folder has: the entry's name must be the same. The
// scripts of its steps are not read here (Load does, from the folder). It returns the entry, or why it is refused.
func Parse(data []byte, want string) (*Entry, []Problem) {
	var ps []Problem
	add := func(ptr, format string, args ...any) {
		ps = append(ps, Problem{Entry: want, Pointer: ptr, Reason: fmt.Sprintf(format, args...)})
	}
	var doc yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, []Problem{{Entry: want, Reason: "an entry is a YAML mapping, and this file is empty"}}
		}
		return nil, []Problem{{Entry: want, Reason: "not valid YAML: " + trimYAMLErr(err)}}
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, []Problem{{Entry: want, Reason: "an entry is a YAML mapping"}}
	}
	if err := dec.Decode(&yaml.Node{}); err == nil {
		return nil, []Problem{{Entry: want, Reason: "an entry is one YAML document"}}
	}
	checkKeys(doc.Content[0], reflect.TypeFor[rawEntry](), "", add)
	if len(ps) > 0 {
		return nil, ps
	}
	var raw rawEntry
	if err := doc.Content[0].Decode(&raw); err != nil {
		return nil, []Problem{{Entry: want, Reason: trimYAMLErr(err)}}
	}
	e := &Entry{Name: raw.Name, Title: raw.Title, Description: raw.Description, Licence: raw.Licence, Upstream: raw.Upstream, Base: raw.Base}

	switch {
	case raw.Name == "":
		add("/name", "required")
	case !nameRe.MatchString(raw.Name):
		add("/name", "%q is not a name: lowercase letters and digits, beginning with a letter, single hyphens between them, at most 31", raw.Name)
	case raw.Name != want:
		add("/name", "%q is not the name of the file or folder (%s): they must agree", raw.Name, want)
	}
	for _, f := range []struct{ key, v string }{{"/title", raw.Title}, {"/description", raw.Description}, {"/licence", raw.Licence}} {
		if strings.TrimSpace(f.v) == "" {
			add(f.key, "required")
		} else if len(f.v) > 600 || strings.ContainsAny(f.v, "\x00\r") {
			add(f.key, "too long, or has control characters")
		}
	}
	switch {
	case raw.Upstream == "":
		add("/upstream", "required")
	case !strings.HasPrefix(raw.Upstream, "https://") || strings.ContainsAny(raw.Upstream, " \x00\r\n"):
		add("/upstream", "an https address")
	}
	switch raw.Status {
	case "", "stable":
	case "preview":
		e.Preview = true
	default:
		add("/status", "%q is not stable or preview", raw.Status)
	}

	seen := map[string]bool{}
	defaults := 0
	if len(raw.Versions) == 0 {
		add("/versions", "at least one version")
	}
	for i, v := range raw.Versions {
		ptr := fmt.Sprintf("/versions/%d/version", i)
		switch {
		case !versionRe.MatchString(v.Version):
			add(ptr, "%q is not a version: letters, digits, dots and underscores (no dash or @, which end a box name's version)", v.Version)
		case seen[v.Version]:
			add(ptr, "version %q is listed twice", v.Version)
		}
		seen[v.Version] = true
		if v.Default {
			defaults++
		}
		e.Versions = append(e.Versions, Version(v))
	}
	switch {
	case len(raw.Versions) == 1 && defaults == 0:
		e.Versions[0].Default = true
	case len(raw.Versions) > 1 && defaults != 1:
		add("/versions", "exactly one version is `default: true` (%d are)", defaults)
	}

	if len(raw.Type) == 0 {
		add("/type", "required: container, vm, or a list of both (the first is the default)")
	}
	for i, t := range raw.Type {
		ptr := "/type"
		if len(raw.Type) > 1 {
			ptr = fmt.Sprintf("/type/%d", i)
		}
		switch api.MachineType(t) {
		case api.MachineContainer, api.MachineVM:
			if e.HasType(api.MachineType(t)) {
				add(ptr, "%q is listed twice", t)
			}
			e.Types = append(e.Types, api.MachineType(t))
		default:
			add(ptr, "%q is not container or vm", t)
		}
	}

	switch {
	case raw.Base == "":
		add("/base", "required: an image of an image server, such as images:debian/13/cloud")
	default:
		b, err := expand(raw.Base, "x", "amd64")
		if err != nil {
			add("/base", "%v", err)
		} else if err := box.CheckName(b); err != nil {
			add("/base", "%v", err)
		} else if _, _, _, ok := box.SplitRemote(b); !ok {
			add("/base", "%q is not an image of an image server (images:, ubuntu:...): a recipe builds from an image that anybody can fetch again, not from a box that was added by hand", b)
		}
	}

	if len(raw.Arch) == 0 {
		add("/arch", "required: amd64, arm64 or both")
	}
	for i, a := range raw.Arch {
		switch {
		case !contains(knownArch, a):
			add(fmt.Sprintf("/arch/%d", i), "%q is not amd64 or arm64", a)
		case contains(e.Arch, a):
			add(fmt.Sprintf("/arch/%d", i), "%q is listed twice", a)
		default:
			e.Arch = append(e.Arch, a)
		}
	}

	if len(raw.Egress) > maxRules {
		add("/egress", "at most %d destinations", maxRules)
	}
	for i, r := range raw.Egress {
		spec := api.EgressRuleSpec{Host: r.Host, Ports: r.Ports, Protocol: r.Protocol, Methods: r.Methods, PathPrefixes: r.PathPrefixes}
		ptr := fmt.Sprintf("/egress/%d", i)
		if r.Host == "" {
			add(ptr, "no host")
			continue
		}
		if len(r.Ports) == 0 {
			add(ptr, "name the ports (a build that may use every port reaches too far): %s:443, for instance", r.Host)
			continue
		}
		for _, fe := range api.ValidateEgressRuleSpec(spec, nil) {
			add(ptr+fe.Pointer, "%s", fe.Reason)
		}
		e.Egress = append(e.Egress, spec)
	}

	e.Downloads = parseDownloads(raw.Downloads, e, add)
	e.Build = parseSteps(raw.Build, "/build", add)
	parseService(&raw, e, add)
	parseGrants(raw.Grants, e, add)
	parsePluginImage(raw.PluginImage, &raw, e, add)
	parseSuggestedPlugins(raw.SuggestedPlugins, e, add)
	if len(ps) > 0 {
		return nil, ps
	}
	return e, nil
}

// parsePluginImage reads `plugin_image`: the entry is the image of a plugin of the daemon (.agents/docs/design/gossip.md, "The image"), named by it.
// Such an entry is a container with nothing a machine would need (no service, no grants), since the daemon makes the plugin's container from it
// with no network card and no profile. Only the built-in catalogue may have one (LoadTeam refuses it in an administrator's directory).
func parsePluginImage(name string, raw *rawEntry, e *Entry, add func(ptr, format string, args ...any)) {
	if name == "" {
		return
	}
	if err := api.CheckPluginName(name); err != nil {
		add("/plugin_image", "%q %v", name, err)
		return
	}
	e.PluginImage = name
	if len(e.Types) != 1 || e.Types[0] != api.MachineContainer {
		add("/type", "a plugin's image is a container (a plugin never needs a virtual machine): `type: container`")
	}
	if raw.Service != nil {
		add("/service", "a plugin's image is not a service (/plugin_image): the plugin is what runs in it")
	}
	if raw.Lifecycle != nil {
		add("/lifecycle", "a plugin's image has no lifecycle (/plugin_image): the daemon pushes the plugin's program in and starts it")
	}
	if len(raw.Parameters) > 0 {
		add("/parameters", "a plugin's image has no parameters (/plugin_image)")
	}
	if len(raw.Grants) > 0 {
		add("/grants", "a plugin's image asks the daemon for no setting (/plugin_image): its container is made with none")
	}
}

// parseSuggestedPlugins reads `suggested_plugins`: the plugins the entry suggests for a machine of its box, by name. Only the shape is checked
// here (the catalog doesn't know the daemon's plugins): a name the daemon doesn't ship is shown as unavailable when a person launches.
func parseSuggestedPlugins(in []string, e *Entry, add func(ptr, format string, args ...any)) {
	if len(in) > api.MaxSuggestedPlugins {
		add("/suggested_plugins", "at most %d plugins", api.MaxSuggestedPlugins)
		return
	}
	for i, n := range in {
		ptr := fmt.Sprintf("/suggested_plugins/%d", i)
		switch {
		case e.PluginImage != "":
			add(ptr, "a plugin's image is not a box for machines (/plugin_image): it suggests nothing")
			return
		case api.CheckPluginName(n) != nil:
			add(ptr, "%q %v", n, api.CheckPluginName(n))
		case contains(e.SuggestedPlugins, n):
			add(ptr, "%q is listed twice", n)
		default:
			e.SuggestedPlugins = append(e.SuggestedPlugins, n)
		}
	}
}

// parseGrants reads `grants`: the settings an entry asks the daemon to give its machines, by name. A name the catalog doesn't know is
// refused, and so is a grant that makes no sense for the entry (nesting is a container's setting).
func parseGrants(in []string, e *Entry, add func(ptr, format string, args ...any)) {
	for i, g := range in {
		ptr := fmt.Sprintf("/grants/%d", i)
		switch {
		case !contains(Grants(), g):
			add(ptr, "%q is not a setting that an entry may ask for (the catalog grants: %s)", g, strings.Join(Grants(), ", "))
		case contains(e.Grants, g):
			add(ptr, "%q is listed twice", g)
		case g == GrantNesting && e.HasType(api.MachineVM):
			add(ptr, "nesting is a setting of containers, and this entry can be built as a vm (/type)")
		default:
			e.Grants = append(e.Grants, g)
		}
	}
}

func parseDownloads(in []rawDownloadIn, e *Entry, add func(ptr, format string, args ...any)) []Download {
	if len(in) > maxDownloads {
		add("/downloads", "at most %d", maxDownloads)
	}
	var out []Download
	names := map[string]bool{}
	for i, d := range in {
		ptr := fmt.Sprintf("/downloads/%d", i)
		if !dlNameRe.MatchString(d.Name) {
			add(ptr+"/name", "%q is not a name: letters, digits and underscores", d.Name)
		} else if names[strings.ToUpper(d.Name)] {
			add(ptr+"/name", "%q is used twice", d.Name)
		}
		names[strings.ToUpper(d.Name)] = true
		// One address for every architecture (`url`, which may name {{arch}}), or one for each (`urls`, for a project whose files are
		// named by their own words for the architecture).
		checkURL := func(ptr, raw string) {
			u, err := expand(raw, "1", "amd64")
			switch {
			case err != nil:
				add(ptr, "%v", err)
			case !strings.HasPrefix(u, "https://") || strings.ContainsAny(u, " \x00\r\n'\"`$\\"):
				add(ptr, "an https address with no spaces, quotes or shell characters")
			default:
				if !coveredByEgress(u, e) {
					add(ptr, "its host is not one of the egress destinations (/egress); the build could not reach it")
				}
			}
		}
		switch {
		case d.URL != "" && len(d.URLs) > 0:
			add(ptr+"/urls", "give `url` or `urls`, not both")
		case d.URL == "" && len(d.URLs) == 0:
			add(ptr+"/url", "required: `url`, or `urls` with one address for each architecture")
		case d.URL != "":
			checkURL(ptr+"/url", d.URL)
		default:
			for _, a := range e.Arch {
				if d.URLs[a] == "" {
					add(ptr+"/urls/"+a, "required: an address for every architecture the entry builds for")
				}
			}
			for a, raw := range d.URLs {
				if !contains(e.Arch, a) {
					add(ptr+"/urls/"+a, "the entry doesn't build for %q", a)
					continue
				}
				checkURL(ptr+"/urls/"+a, raw)
			}
		}
		for _, a := range e.Arch {
			sum := d.SHA256[a]
			switch {
			case sum == "":
				add(ptr+"/sha256/"+a, "required: a download is pinned with a SHA-256 for every architecture the entry builds for")
			case !sha256Re.MatchString(sum):
				add(ptr+"/sha256/"+a, "%q is not a SHA-256 (64 lowercase hexadecimal digits)", sum)
			}
		}
		for a := range d.SHA256 {
			if !contains(e.Arch, a) {
				add(ptr+"/sha256/"+a, "the entry doesn't build for %q", a)
			}
		}
		out = append(out, Download(d))
	}
	return out
}

func parseSteps(in []rawStep, base string, add func(ptr, format string, args ...any)) []Step {
	if len(in) == 0 && base == "/build" {
		add(base, "required: at least one step")
	}
	if len(in) > maxSteps {
		add(base, "at most %d steps", maxSteps)
	}
	var out []Step
	for i, s := range in {
		ptr := fmt.Sprintf("%s/%d", base, i)
		switch {
		case s.Script == "" && s.Run == "":
			add(ptr, "give `script` (a file in the entry's folder) or `run` (the text of a script)")
		case s.Script != "" && s.Run != "":
			add(ptr, "give `script` or `run`, not both")
		case s.Script != "":
			if !fs.ValidPath(s.Script) || s.Script == "." || strings.HasPrefix(s.Script, "/") {
				add(ptr+"/script", "%q is not a path inside the entry's folder", s.Script)
			}
		default:
			if len(s.Run) > maxScriptBytes || strings.ContainsRune(s.Run, 0) {
				add(ptr+"/run", "too long, or has a NUL byte")
			}
		}
		if len(s.Env) > maxEnv {
			add(ptr+"/env", "at most %d variables", maxEnv)
		}
		for k, v := range s.Env {
			switch {
			case !envNameRe.MatchString(k) || strings.HasPrefix(k, "WEI_"):
				add(ptr+"/env/"+k, "%q is not a variable name (letters, digits, underscores; WEI_ is ours)", k)
			case strings.ContainsRune(v, 0) || len(v) > 4096:
				add(ptr+"/env/"+k, "a value with a NUL byte, or too long")
			default:
				if _, err := expand(v, "1", "amd64"); err != nil {
					add(ptr+"/env/"+k, "%v", err)
				}
			}
		}
		name := s.Name
		if name == "" {
			name = fmt.Sprintf("%s-%d", strings.TrimPrefix(base, "/"), i+1)
			if s.Script != "" {
				name = strings.TrimSuffix(path.Base(s.Script), path.Ext(s.Script))
			}
		}
		out = append(out, Step{Name: name, Script: s.Script, Run: s.Run, Env: s.Env})
	}
	return out
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// checkKeys refuses the keys that the struct t has no field for, with their path.
func checkKeys(n *yaml.Node, t reflect.Type, ptr string, add func(ptr, format string, args ...any)) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch n.Kind {
	case yaml.MappingNode:
		switch t.Kind() {
		case reflect.Struct:
			fields := map[string]reflect.Type{}
			for i := 0; i < t.NumField(); i++ {
				if tag := t.Field(i).Tag.Get("yaml"); tag != "" {
					fields[strings.Split(tag, ",")[0]] = t.Field(i).Type
				}
			}
			for i := 0; i+1 < len(n.Content); i += 2 {
				k := n.Content[i].Value
				ft, ok := fields[k]
				switch {
				case ok:
					checkKeys(n.Content[i+1], ft, ptr+"/"+k, add)
				case misplacedKeys[ptr+"/"+k] != "":
					add(ptr+"/"+k, "%s", misplacedKeys[ptr+"/"+k])
				default:
					add(ptr+"/"+k, "unknown field (known: %s)", knownList(fields))
				}
			}
		case reflect.Map:
			for i := 0; i+1 < len(n.Content); i += 2 {
				checkKeys(n.Content[i+1], t.Elem(), ptr+"/"+n.Content[i].Value, add)
			}
		}
	case yaml.SequenceNode:
		if t.Kind() == reflect.Slice {
			for i, c := range n.Content {
				checkKeys(c, t.Elem(), fmt.Sprintf("%s/%d", ptr, i), add)
			}
		}
	}
}

func knownList(m map[string]reflect.Type) string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return strings.Join(ks, ", ")
}

// trimYAMLErr drops the library's "yaml: " prefix.
func trimYAMLErr(err error) string { return strings.TrimPrefix(err.Error(), "yaml: ") }
