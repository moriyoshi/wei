package manifest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/plugin/pkgfile"
	"gopkg.in/yaml.v3"
)

// Third-party plugins (.agents/docs/design/third-party-plugins.md): the manifest of a package is data from a stranger, read every time it is
// used, checked by the rules of every manifest (Manifest.Validate) and then by a second table, what a third party may ask for at all.
// Anything the table does not name is refused, naming the field.

// ThirdParty is the daemon's policy for third-party plugins (config.yaml `plugins.third_party`). The zero value is the defaults.
type ThirdParty struct {
	// Mode is "any" (a person's install, a digest and an acceptance are the gate), "allowlist" (only a package Allow lists, or one a trusted key signed) or
	// "off".
	Mode string
	// Sources are the install routes that work (file, url; empty is both), URLAllow the patterns of the addresses the daemon may fetch from, RequireSignature
	// refuses a package that is not signed by a trusted key, and Allow is what allowlist lets in: `sha256:HEX` and `key:SHA256:...`.
	Sources          []string
	URLAllow         []string
	RequireSignature bool
	Allow            []string
	// MaxPerEnvironment, MaxMemoryMiB, MaxCPUs, MaxVolumeMiB and MaxPackageMiB bound what a package may ask for and a person may turn on.
	MaxPerEnvironment, MaxMemoryMiB, MaxCPUs, MaxVolumeMiB, MaxPackageMiB int
	// MaxImageMiB and MaxImageEntries bound what an image may unpack to.
	MaxImageMiB, MaxImageEntries int
	// RequireDiskQuota refuses a plugin on a pool that can't enforce a disk limit.
	RequireDiskQuota bool
	// Forbid narrows the table of callbacks: callbacks named here are refused to a third party.
	Forbid []string
	// MaxWatches is the budget of inotify watches of one plugin on a pool that can't enforce a disk limit (0: the default; negative: none, every
	// count walks everything), and DiskWalkSeconds how long one exact count may take before it stops and says it is incomplete.
	MaxWatches, DiskWalkSeconds int
}

// Defaults of the policy.
const (
	DefaultMaxPerEnvironment = 4
	DefaultMaxMemoryMiB      = 1024
	DefaultMaxCPUs           = 2
	DefaultMaxVolumeMiB      = 1024
	DefaultMaxPackageMiB     = 1024
	DefaultMaxImageMiB       = 2048
	DefaultMaxWatches        = 4096
	DefaultDiskWalkSeconds   = 30
	// DefaultPluginMemoryMiB and the others are what a manifest that says nothing gets.
	DefaultPluginMemoryMiB  = 256
	DefaultPluginProcesses  = 128
	RootDiskMiB             = 512
	ProcessesForTheDaemon   = 64
	MaxThirdPartyVolumes    = 2
	MaxThirdPartyMachineEPs = 8
	IDMapSize               = pkgfile.DefaultIDMapSize
	PluginUID               = pkgfile.DefaultUID
)

// ThirdPartyOff and ThirdPartyAny are the modes.
const (
	ThirdPartyOff       = "off"
	ThirdPartyAny       = "any"
	ThirdPartyAllowlist = "allowlist"
)

// Defaults fills what is zero.
func (p ThirdParty) Defaults() ThirdParty {
	if p.Mode == "" {
		p.Mode = ThirdPartyAny
	}
	for _, f := range []struct {
		v   *int
		def int
	}{{&p.MaxPerEnvironment, DefaultMaxPerEnvironment}, {&p.MaxMemoryMiB, DefaultMaxMemoryMiB}, {&p.MaxCPUs, DefaultMaxCPUs}, {&p.MaxVolumeMiB, DefaultMaxVolumeMiB},
		{&p.MaxPackageMiB, DefaultMaxPackageMiB}, {&p.MaxImageMiB, DefaultMaxImageMiB}, {&p.MaxImageEntries, pkgfile.DefaultImageEntries},
		{&p.MaxWatches, DefaultMaxWatches}, {&p.DiskWalkSeconds, DefaultDiskWalkSeconds}} {
		if *f.v == 0 {
			*f.v = f.def
		}
	}
	return p
}

// ManifestError is a package or manifest that is refused: the field (a JSON pointer into the manifest, or into the package), and the code the API
// answers with.
type ManifestError struct {
	Pointer, Reason, Code string
}

func (e *ManifestError) Error() string { return e.Pointer + ": " + e.Reason }

func merr(code, pointer, format string, a ...any) *ManifestError {
	if pointer == "" {
		pointer = "/"
	}
	return &ManifestError{Pointer: pointer, Reason: fmt.Sprintf(format, a...), Code: code}
}

// ---- the manifest as data ----

// Doc is the manifest of a package as it is written (plugin.yaml; JSON is YAML). It is `Manifest` minus what a third party may not say, plus the
// package's own fields.
type Doc struct {
	Schema      int                 `json:"schema"`
	Name        string              `json:"name"`
	Version     string              `json:"version"`
	Publisher   DocPublisher        `json:"publisher"`
	Title       string              `json:"title"`
	Description string              `json:"description"`
	Images      map[string]DocImage `json:"images"`
	Command     []string            `json:"command"`
	Port        int                 `json:"port"`
	Resources   DocResources        `json:"resources"`
	Volumes     []Volume            `json:"volumes"`
	Endpoints   []Endpoint          `json:"endpoints"`
	Callbacks   []string            `json:"callbacks"`
	Permissions []string            `json:"permissions"`
	Health      string              `json:"health"`
	Settings    []DocSetting        `json:"settings"`
	// OTLPSink makes the package a sink for the OpenTelemetry of the machines it serves (sink.go); its endpoints are for the daemon alone.
	OTLPSink *OTLPSink `json:"otlp_sink"`
	// Skills lists the folders of the package's skills/ that are skills for the machines' coding agents (skills.go); the package has exactly these folders.
	Skills []string `json:"skills"`
}

// DocPublisher is the publisher's claim.
type DocPublisher struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// DocImage is one image of a package: where it is in the file and the SHA-256 of its bytes.
type DocImage struct {
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
}

// DocResources are what the container is held to (zero is the default).
type DocResources struct {
	MemoryMiB int `json:"memory_mib"`
	CPUs      int `json:"cpus"`
	Processes int `json:"processes"`
}

// forbiddenFields are fields of Manifest (or of what a first-party manifest says) that a third party may not say, with the reason: they are refused
// naming the field, and not as an unknown one.
var forbiddenFields = map[reflect.Type]map[string]string{
	reflect.TypeOf(Doc{}): {
		"image":            "the image of a package is the one in images/: a third party can't name a box of the catalogue",
		"needs":            "a third party may not be a feature of the daemon (feature:*)",
		"egress":           "a third party has no network card: a way out is a power of its own, not offered yet",
		"volume_templates": "shared mounts with machines are a first-party feature",
		"memory_mib":       "say it under resources",
		"cpus":             "say it under resources",
		"needs_programs":   "a package carries its own programs",
	},
	reflect.TypeOf(Endpoint{}): {
		"zone_name":    "a name in the environment's zone is a first-party feature",
		"port_setting": "a setting that moves a loopback port is a first-party feature",
	},
}

// checkFields walks the manifest as YAML decoded into plain values, against the type that will read it, and refuses a field the type does not
// have (naming it), and one a third party may not say. This is what makes an unknown field an error and not a silent miss.
func checkFields(v any, t reflect.Type, ptr string) *ManifestError {
	switch t.Kind() {
	case reflect.Struct:
		m, ok := v.(map[string]any)
		if !ok {
			if v == nil {
				return nil
			}
			return merr(api.CodeBundleInvalid, ptr, "is not an object")
		}
		fields := map[string]reflect.Type{}
		var names []string
		for i := 0; i < t.NumField(); i++ {
			tag := strings.Split(t.Field(i).Tag.Get("json"), ",")[0]
			if tag != "" && tag != "-" {
				fields[tag] = t.Field(i).Type
				names = append(names, tag)
			}
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			at := ptr + "/" + escapePointer(k)
			if why, no := forbiddenFields[t][k]; no {
				return merr(api.CodePermissionRefused, at, "%s", why)
			}
			ft, ok := fields[k]
			if !ok {
				sort.Strings(names)
				return merr(api.CodeBundleInvalid, at, "is not a field of a manifest (it has %s)", strings.Join(names, ", "))
			}
			if err := checkFields(m[k], ft, at); err != nil {
				return err
			}
		}
	case reflect.Slice:
		if t.Elem().Kind() == reflect.String {
			return nil
		}
		l, ok := v.([]any)
		if !ok {
			if v == nil {
				return nil
			}
			return merr(api.CodeBundleInvalid, ptr, "is not a list")
		}
		for i, e := range l {
			if err := checkFields(e, t.Elem(), fmt.Sprintf("%s/%d", ptr, i)); err != nil {
				return err
			}
		}
	case reflect.Map:
		m, ok := v.(map[string]any)
		if !ok {
			if v == nil {
				return nil
			}
			return merr(api.CodeBundleInvalid, ptr, "is not an object")
		}
		for k, e := range m {
			if err := checkFields(e, t.Elem(), ptr+"/"+escapePointer(k)); err != nil {
				return err
			}
		}
	}
	return nil
}

func escapePointer(s string) string {
	if len(s) > 40 {
		s = s[:40] + "..."
	}
	s = strings.ToValidUTF8(s, "?")
	return strings.NewReplacer("~", "~0", "/", "~1").Replace(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '?'
		}
		return r
	}, s))
}

// DecodeDoc reads the manifest's bytes strictly: YAML (or JSON) decoded into plain values (a key that is not a string, a key twice, an alias
// that blows up are errors), every field checked against Doc, then typed.
func DecodeDoc(data []byte) (*Doc, *ManifestError) {
	if len(data) > pkgfile.MaxManifestBytes {
		return nil, merr(api.CodeBundleInvalid, "/plugin.yaml", "is larger than %d bytes", pkgfile.MaxManifestBytes)
	}
	var generic any
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&generic); err != nil {
		return nil, merr(api.CodeBundleInvalid, "/plugin.yaml", "is not YAML or JSON: %s", OneLine(err.Error(), 200))
	}
	var extra any
	if err := dec.Decode(&extra); err == nil {
		return nil, merr(api.CodeBundleInvalid, "/plugin.yaml", "has more than one document")
	}
	generic, bad := plainKeys(generic, "")
	if bad != nil {
		return nil, bad
	}
	if err := checkFields(generic, reflect.TypeOf(Doc{}), ""); err != nil {
		return nil, err
	}
	b, err := json.Marshal(generic)
	if err != nil {
		return nil, merr(api.CodeBundleInvalid, "/plugin.yaml", "can't be read: %v", err)
	}
	var d Doc
	jd := json.NewDecoder(bytes.NewReader(b))
	if err := jd.Decode(&d); err != nil {
		ptr := "/plugin.yaml"
		if te, ok := err.(*json.UnmarshalTypeError); ok {
			ptr = "/" + strings.ReplaceAll(te.Field, ".", "/")
			return nil, merr(api.CodeBundleInvalid, ptr, "is a %s, and a %s is wanted", te.Value, te.Type)
		}
		return nil, merr(api.CodeBundleInvalid, ptr, "can't be read: %s", OneLine(err.Error(), 200))
	}
	return &d, nil
}

// plainKeys makes YAML's generic values into JSON's: maps with string keys only.
func plainKeys(v any, ptr string) (any, *ManifestError) {
	switch t := v.(type) {
	case map[string]any:
		for k, e := range t {
			n, err := plainKeys(e, ptr+"/"+escapePointer(k))
			if err != nil {
				return nil, err
			}
			t[k] = n
		}
		return t, nil
	case map[any]any:
		return nil, merr(api.CodeBundleInvalid, ptr, "has a key that is not a string")
	case []any:
		for i, e := range t {
			n, err := plainKeys(e, ptr+"/"+strconv.Itoa(i))
			if err != nil {
				return nil, err
			}
			t[i] = n
		}
		return t, nil
	}
	return v, nil
}

var semverRe = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]{1,30})?(\+[0-9A-Za-z.-]{1,30})?$`)

// CheckSemver says whether s is a semantic version (at most 40 characters).
func CheckSemver(s string) bool { return len(s) <= 40 && semverRe.MatchString(s) }

// cleanClaimField refuses text that is not clean (control, format and bidirectional characters, a private use character): it would be shown to a
// person, and what is shown is what was reviewed.
func cleanClaimField(s, pointer string, max int, multiline bool) *ManifestError {
	if len(s) > max*4 {
		return merr(api.CodeBundleInvalid, pointer, "is longer than %d characters", max)
	}
	if !utf8.ValidString(s) {
		return merr(api.CodeBundleInvalid, pointer, "is not valid UTF-8")
	}
	for _, r := range s {
		switch {
		case r == '\n' && multiline:
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), unicode.Is(unicode.Co, r), unicode.Is(unicode.Cs, r), r == 0xFFFE || r == 0xFFFF, r == 0x2028 || r == 0x2029:
			return merr(api.CodeBundleInvalid, pointer, "has a control, format or bidirectional character (U+%04X), or does not stand on one line", r)
		}
	}
	if n := utf8.RuneCountInString(s); n > max {
		return merr(api.CodeBundleInvalid, pointer, "is %d characters long, and the limit is %d", n, max)
	}
	return nil
}

// ParseOptions say how a package's manifest is read.
type ParseOptions struct {
	// Local is the name the person wants ("" is the manifest's own).
	Local string
	// Arch is this computer's architecture; the package must have an image for it.
	Arch string
	// Policy bounds what the manifest may ask for.
	Policy ThirdParty
	// Reserved are the names a third party may not take or look like (Reserved).
	Reserved []string
	// Skills are the files the package has under skills/ (pkgfile.Contents.Skills); the manifest's `skills` list must name exactly the folders.
	Skills SkillTree
}

// Parsed is a manifest that was read and passed every rule.
type Parsed struct {
	Manifest Manifest
	Doc      *Doc
	// Suggested is the name the manifest asked for.
	Suggested string
	// Images are the digests the manifest says its images have, by architecture.
	Images map[string]string
}

// ParseManifest reads a package's manifest and applies every rule: the shape, the fields a third party may not say, the rules every manifest
// answers to (Validate), and the table of what a third party may ask for. The error is a *ManifestError.
func ParseManifest(data []byte, o ParseOptions) (*Parsed, error) {
	pol := o.Policy.Defaults()
	d, err := DecodeDoc(data)
	if err != nil {
		return nil, err
	}
	if d.Schema != 1 {
		return nil, merr(api.CodeBundleInvalid, "/schema", "is %d: the daemon reads schema 1", d.Schema)
	}
	if err := api.CheckPluginName(d.Name); err != nil {
		return nil, merr(api.CodeBundleInvalid, "/name", "%v", err)
	}
	if !CheckSemver(d.Version) {
		return nil, merr(api.CodeBundleInvalid, "/version", "%q is not a semantic version (1.2.3, with an optional -pre and +build)", ClipText(d.Version))
	}
	if e := cleanClaimField(d.Publisher.Name, "/publisher/name", api.ThirdPartyPublisherMax, false); e != nil {
		return nil, e
	}
	if d.Publisher.Name == "" {
		return nil, merr(api.CodeBundleInvalid, "/publisher/name", "is empty: a package says who made it (a claim, which is shown as one)")
	}
	if d.Publisher.URL != "" {
		u, perr := url.Parse(d.Publisher.URL)
		if perr != nil || u.Scheme != "https" || u.Host == "" || len(d.Publisher.URL) > 200 || api.CleanClaim(d.Publisher.URL, 400) != d.Publisher.URL {
			return nil, merr(api.CodeBundleInvalid, "/publisher/url", "is not an https address of at most 200 characters")
		}
	}
	if e := cleanClaimField(d.Title, "/title", 80, false); e != nil {
		return nil, e
	}
	if e := cleanClaimField(d.Description, "/description", 1000, true); e != nil {
		return nil, e
	}
	imgs := map[string]string{}
	for arch, im := range d.Images {
		at := "/images/" + escapePointer(arch)
		if !slices.Contains(pkgfile.Architectures, arch) {
			return nil, merr(api.CodeBundleInvalid, at, "is not an architecture a package may have an image for (%s)", strings.Join(pkgfile.Architectures, ", "))
		}
		if im.File != pkgfile.ImagePath(arch) {
			return nil, merr(api.CodeBundleInvalid, at+"/file", "is %q, and the image of %s is at %s", ClipText(im.File), arch, pkgfile.ImagePath(arch))
		}
		if !pkgfile.Hex(im.SHA256) {
			return nil, merr(api.CodeBundleInvalid, at+"/sha256", "is not a SHA-256 in lower-case hexadecimal")
		}
		imgs[arch] = im.SHA256
	}
	if o.Arch != "" && imgs[o.Arch] == "" {
		return nil, merr(api.CodeBundleInvalid, "/images", "the package has no image for this computer's architecture (%s)", o.Arch)
	}
	r := d.Resources
	if r.MemoryMiB == 0 {
		r.MemoryMiB = DefaultPluginMemoryMiB
	}
	if r.CPUs == 0 {
		r.CPUs = 1
	}
	if r.Processes == 0 {
		r.Processes = DefaultPluginProcesses
	}
	switch {
	case r.MemoryMiB < 16 || r.MemoryMiB > pol.MaxMemoryMiB:
		return nil, merr(api.CodePermissionRefused, "/resources/memory_mib", "%d is not between 16 and %d (plugins.third_party.max_memory_mib)", r.MemoryMiB, pol.MaxMemoryMiB)
	case r.CPUs < 1 || r.CPUs > pol.MaxCPUs:
		return nil, merr(api.CodePermissionRefused, "/resources/cpus", "%d is not between 1 and %d (plugins.third_party.max_cpus)", r.CPUs, pol.MaxCPUs)
	case r.Processes < 8 || r.Processes > MaxProcesses:
		return nil, merr(api.CodePermissionRefused, "/resources/processes", "%d is not between 8 and %d", r.Processes, MaxProcesses)
	}
	local := o.Local
	if local == "" {
		local = d.Name
	}
	if err := CheckThirdPartyName(local, o.Reserved); err != nil {
		return nil, err
	}
	m := Manifest{Name: local, Title: d.Title, Description: d.Description, Command: d.Command, Image: Image{Kind: api.PluginImagePackage}, Port: d.Port,
		Volumes: d.Volumes, Endpoints: d.Endpoints, Callbacks: d.Callbacks, MemoryMiB: r.MemoryMiB, CPUs: r.CPUs, Processes: r.Processes,
		Permissions: d.Permissions, Health: d.Health, SettingDefs: toSettings(d.Settings), OTLPSink: d.OTLPSink}
	m.Settings = m.SettingNames()
	if len(d.Skills) > 0 || len(o.Skills) > 0 {
		sk, err := BuildSkills(d.Skills, o.Skills)
		if err != nil {
			return nil, validateError(err)
		}
		m.Skills = sk
	}
	if e := checkSettingText(d.Settings); e != nil {
		return nil, e
	}
	if m.Volumes == nil {
		m.Volumes = []Volume{}
	}
	if m.Endpoints == nil {
		m.Endpoints = []Endpoint{}
	}
	if m.Permissions == nil {
		m.Permissions = []string{}
	}
	if verr := checkTable(m, pol); verr != nil {
		return nil, verr
	}
	if verr := m.Validate(); verr != nil {
		return nil, validateError(verr)
	}
	return &Parsed{Manifest: m, Doc: d, Suggested: d.Name, Images: imgs}, nil
}

func ClipText(s string) string { return api.CleanClaim(s, 60) }

// validateError turns Validate's "field/path: reason" into an error naming the field.
func validateError(err error) *ManifestError {
	msg := err.Error()
	field, reason, ok := strings.Cut(msg, ": ")
	if !ok {
		return merr(api.CodeBundleInvalid, "/", "%s", msg)
	}
	code := api.CodeBundleInvalid
	if strings.HasPrefix(field, "permissions") {
		code = api.CodePermissionRefused
	}
	return merr(code, "/"+field, "%s", reason)
}

// checkTable is the table of what a third party may ask for (design: "Permissions: what a third party may ask for"). Default deny: what it does not
// name is refused, naming the field.
func checkTable(m Manifest, pol ThirdParty) *ManifestError {
	if len(m.Volumes) > MaxThirdPartyVolumes {
		return merr(api.CodePermissionRefused, "/volumes", "has %d volumes, and a third party may have %d", len(m.Volumes), MaxThirdPartyVolumes)
	}
	for i, v := range m.Volumes {
		for _, sys := range []string{agentapi.StateDir, "/usr/local", "/tmp", "/root", "/var/tmp"} {
			if v.Path == sys || strings.HasPrefix(v.Path, sys+"/") {
				return merr(api.CodePermissionRefused, fmt.Sprintf("/volumes/%d/path", i), "%q is under %s, which belongs to the container's system", ClipText(v.Path), sys)
			}
		}
		if v.QuotaBytes > int64(pol.MaxVolumeMiB)<<20 {
			return merr(api.CodePermissionRefused, fmt.Sprintf("/volumes/%d/quota_bytes", i), "%d is more than %d MiB (plugins.third_party.max_volume_mib)", v.QuotaBytes, pol.MaxVolumeMiB)
		}
	}
	serving := 0
	for i, e := range m.Endpoints {
		at := fmt.Sprintf("/endpoints/%d", i)
		if e.MCP != nil {
			return merr(api.CodePermissionRefused, at+"/mcp", "a third party's endpoint can't be an MCP tool (its answer would go into the AI agent's context)")
		}
		if slices.Contains(e.Callers, api.PluginCallerMCP) {
			return merr(api.CodePermissionRefused, at+"/callers", "mcp: an AI agent can't call a third party's endpoint (its answer would go into the agent's context)")
		}
		if e.Listener.Kind == ListenLoopback {
			return merr(api.CodePermissionRefused, at+"/listener/kind", "loopback: a port of a machine's loopback is reachable by any user there; a third party has a socket of the machine's user")
		}
		if slices.Contains(e.Callers, api.PluginCallerMachine) {
			serving++
		}
	}
	if serving > MaxThirdPartyMachineEPs {
		return merr(api.CodePermissionRefused, "/endpoints", "%d endpoints are open to machines, and a third party may have %d", serving, MaxThirdPartyMachineEPs)
	}
	for i, c := range m.Callbacks {
		if c != CallbackMachinesList || slices.Contains(pol.Forbid, c) {
			why := "a third party may ask the daemon for machines.list and nothing else"
			if c == CallbackMachinesList {
				why = "plugins.third_party.forbid says no"
			}
			return merr(api.CodePermissionRefused, fmt.Sprintf("/callbacks/%d", i), "%q: %s", ClipText(c), why)
		}
	}
	if m.Health == "" {
		return merr(api.CodeBundleInvalid, "/health", "is empty: a package names the endpoint that answers its health")
	}
	return nil
}

// ---- names ----

// ReservedWords are names that look official or that the daemon may use for itself.
var ReservedWords = []string{"registry", "egress", "introspect", "tailnet", "wei", "weid", "daemon", "plugin", "plugins", "system", "admin", "mcp", "callback", "builtin", "core", "official"}

// Reserved is every name a third party may not take, or begin with and a hyphen, or look like: the first-party names, those of the plugins the
// registry ships (so that a name that ships later is protected without anyone remembering), the agent's relay names and the reserved words.
func Reserved(registryNames []string) []string {
	var out []string
	out = append(out, api.FirstPartyPluginNames...)
	out = append(out, registryNames...)
	out = append(out, agentapi.ReservedRelayNames...)
	out = append(out, ReservedWords...)
	out = append(out, MCPAndCallback()...)
	slices.Sort(out)
	return slices.Compact(out)
}

// MCPAndCallback are the relay names of the daemon's own.
func MCPAndCallback() []string { return []string{agentapi.MCPRelay, CallbackRelay} }

// skeleton is the name as a hurried eye reads it: lower case, no hyphens, i l and 1 one letter, 0 an o, rn an m, vv a w.
func skeleton(s string) string {
	s = strings.ToLower(strings.ReplaceAll(s, "-", ""))
	s = strings.NewReplacer("rn", "m", "vv", "w").Replace(s)
	return strings.Map(func(r rune) rune {
		switch r {
		case 'l', '1':
			return 'i'
		case '0':
			return 'o'
		}
		return r
	}, s)
}

// CheckThirdPartyName says whether a third party may have the name locally: the shape every plugin's name has, not a reserved name, not one that
// begins with a reserved name and a hyphen (`gossip-git` would be the relay of Gossip's own stream endpoint), and not one whose skeleton is a
// reserved name's. The skeleton is a speed bump against a hurried eye, and does not claim more.
func CheckThirdPartyName(name string, reserved []string) *ManifestError {
	if err := api.CheckPluginName(name); err != nil {
		return merr(api.CodeBundleInvalid, "/name", "%v", err)
	}
	if err := agentapi.CheckRelayName(name); err != nil {
		return merr(api.CodeBundleInvalid, "/name", "%v", err)
	}
	for _, r := range reserved {
		switch {
		case name == r:
			return merr(api.CodeNameReserved, "/name", "%q is the name of a plugin the daemon ships or keeps for itself", name)
		case strings.HasPrefix(name, r+"-"):
			return merr(api.CodeNameReserved, "/name", "%q begins with %q and a hyphen: it could be taken for something of the daemon's, and a stream endpoint of %s would make a relay of that name", name, r, r)
		case skeleton(name) == skeleton(r):
			return merr(api.CodeNameReserved, "/name", "%q looks like %q", name, r)
		}
	}
	return nil
}

// ---- the review ----

// Limits are what the container is held to.
func (m Manifest) Limits() api.PluginLimits {
	var vol int64
	for _, v := range m.Volumes {
		vol += v.QuotaBytes
	}
	n := m.Normalize()
	proc := n.Processes
	if proc == 0 {
		proc = DefaultPluginProcesses
	}
	return api.PluginLimits{MemoryMiB: n.MemoryMiB, CPUs: n.CPUs, Processes: proc, VolumeBytes: vol, RootDiskMiB: RootDiskMiB}
}

// ServesMachines says whether any endpoint is open to machines.
// A sink is for machines too: the person says whose telemetry it receives, though no machine calls it.
func (m Manifest) ServesMachines() bool {
	return m.OTLPSink != nil || slices.ContainsFunc(m.Endpoints, func(e Endpoint) bool { return slices.Contains(e.Callers, api.PluginCallerMachine) })
}

// Review is what a person reads before turning the package on: the daemon's own sentences (never the publisher's), the limits, and whether the
// pool enforces the disk limits.
func (m Manifest) Review(diskEnforced bool, dataNote string) api.PluginReview {
	rv := api.PluginReview{
		Statements:    []string{api.ReviewKernel, api.ReviewNoNetwork, api.ReviewStateNotice},
		NotAllowed:    api.ReviewNotAllowed,
		DiskLimit:     api.PluginDiskEnforced,
		Limits:        m.Limits(),
		ServesMachine: m.ServesMachines(),
		DataNote:      dataNote,
	}
	for _, p := range m.PermissionViews() {
		if p.Class == api.PermissionElevated {
			rv.Elevated = true
		}
	}
	if !diskEnforced {
		rv.DiskLimit, rv.DiskNote, rv.Elevated = api.PluginDiskNotEnforced, api.ReviewDiskSoft, true
	}
	return rv
}

// SandboxArgv is the command the agent runs for a third-party plugin: the shim, which sets the limits and drops to the plugin's user, then the
// publisher's command.
//
// settings are the values the person set; each declared setting is passed to the shim as `--setting NAME=VALUE` (the value that was set, or its
// default), which puts it in the plugin's environment as WEI_SETTING_<NAME>.
func SandboxArgv(m Manifest, settings map[string]string) []string {
	n := m.Normalize()
	argv := []string{pkgfile.ShimPath, "run", "--uid", strconv.Itoa(PluginUID), "--gid", strconv.Itoa(PluginUID),
		"--nproc", strconv.Itoa(n.Processes)}
	var fsize int64
	for _, v := range n.Volumes {
		fsize = max(fsize, v.QuotaBytes)
	}
	if fsize > 0 {
		argv = append(argv, "--fsize", strconv.FormatInt(fsize, 10))
	}
	for _, v := range n.Volumes {
		argv = append(argv, "--chown", v.Path)
	}
	eff := n.EffectiveSettings(settings)
	for _, k := range slices.Sorted(mapKeys(eff)) {
		argv = append(argv, "--setting", k+"="+eff[k])
	}
	return append(append(argv, "--"), n.Command...)
}
