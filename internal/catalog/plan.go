package catalog

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"github.com/moriyoshi/wei/api"
)

var (
	envNameRe  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	templateRe = regexp.MustCompile(`\{\{\s*([A-Za-z_]+)\s*\}\}`)
)

// expand fills {{version}} and {{arch}}. Any other word is refused, so that a typo doesn't reach a script as it is.
func expand(s, version, arch string) (string, error) {
	var bad string
	out := templateRe.ReplaceAllStringFunc(s, func(m string) string {
		switch name := templateRe.FindStringSubmatch(m)[1]; name {
		case "version":
			return version
		case "arch":
			return arch
		default:
			if bad == "" {
				bad = name
			}
			return m
		}
	})
	if bad != "" {
		return "", fmt.Errorf("{{%s}} is not known; the recipe may use {{version}} and {{arch}}", bad)
	}
	if strings.Contains(out, "{{") {
		return "", fmt.Errorf("a {{ that is not {{version}} or {{arch}}")
	}
	return out, nil
}

// coveredByEgress says whether the destination of an https address is one the entry's egress list allows.
func coveredByEgress(raw string, e *Entry) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return false
	}
	port := 443
	if p := u.Port(); p != "" {
		if _, err := fmt.Sscanf(p, "%d", &port); err != nil {
			return false
		}
	}
	host := strings.ToLower(u.Hostname())
	for _, r := range e.Egress {
		if !hostMatches(strings.ToLower(r.Host), host) {
			continue
		}
		for _, p := range r.Ports {
			if p == port {
				return true
			}
		}
	}
	return false
}

// hostMatches is the pattern of an egress rule against a name: exact, `*.name` (one label below) or `**.name` (any depth).
func hostMatches(pat, host string) bool {
	switch {
	case strings.HasPrefix(pat, "**."):
		return strings.HasSuffix(host, pat[2:]) && len(host) > len(pat)-2
	case strings.HasPrefix(pat, "*."):
		rest, ok := strings.CutSuffix(host, pat[1:])
		return ok && rest != "" && !strings.Contains(rest, ".")
	}
	return pat == host
}

// Plan is one build of an entry, worked out: the version, type and architecture chosen, the base image, the destinations the
// build may reach, the downloads with the checksums for this architecture, and the scripts as they will run.
type Plan struct {
	Entry   *Entry
	Version string
	Type    api.MachineType
	Arch    string
	// Base is the image of the build machine: an image server name.
	Base      string
	Egress    []api.EgressRuleSpec
	Downloads []PlanDownload
	Steps     []PlanStep
	// Hooks are the scripts the box ships, as the build puts them in the image (HooksDir/Script): the machine's agent runs them.
	Hooks []PlanHook
	// RecipeHash says what the recipe is, apart from the base image's content: change a script, a destination, a pinned
	// version or checksum, and it changes. A box carries the hash it was built with; `box outdated` compares.
	RecipeHash string
}

// PlanDownload is a file the build fetches.
type PlanDownload struct {
	Name, URL, SHA256 string
}

// PlanHook is a hook script of the box: the file the build copies into the image, and what the declaration says of it.
type PlanHook struct {
	Hook
	Text []byte
}

// PlanStep is a script of the build as it runs.
type PlanStep struct {
	Name   string
	Script []byte
	Env    map[string]string
}

// FetchDir is where the downloads of a build are put in the build machine ($WEI_DOWNLOAD_<NAME> is the path of each). It is
// removed when the build ends.
const FetchDir = "/var/tmp/wei-build"

// Plan chooses what a build is: version "" is the entry's default, typ "" its first type. arch is the host's ("amd64" or
// "arm64"). The refusals name the field of the request ("/catalog/version").
func (e *Entry) Plan(version string, typ api.MachineType, arch string) (*Plan, error) {
	if version == "" {
		version = e.Default().Version
	} else if !e.HasVersion(version) {
		return nil, &FieldError{Pointer: "/catalog/version", Reason: fmt.Sprintf("%s has no version %q (it has: %s)", e.BoxName(), version, versionList(e))}
	}
	if typ == "" {
		typ = e.Types[0]
	} else if !e.HasType(typ) {
		var ts []string
		for _, t := range e.Types {
			ts = append(ts, string(t))
		}
		return nil, &FieldError{Pointer: "/catalog/type", Reason: fmt.Sprintf("%s can't be built as a %s (it can as: %s)", e.BoxName(), typ, strings.Join(ts, ", "))}
	}
	if !e.BuildsFor(arch) {
		return nil, &FieldError{Pointer: "/arch", Reason: fmt.Sprintf("%s isn't built for %s (it is for: %s)", e.BoxName(), arch, strings.Join(e.Arch, ", "))}
	}
	p := &Plan{Entry: e, Version: version, Type: typ, Arch: arch, Egress: e.Egress}
	var err error
	if p.Base, err = expand(e.Base, version, arch); err != nil {
		return nil, err
	}
	for _, d := range e.Downloads {
		raw := d.URL
		if len(d.URLs) > 0 {
			raw = d.URLs[arch]
		}
		u, err := expand(raw, version, arch)
		if err != nil {
			return nil, err
		}
		p.Downloads = append(p.Downloads, PlanDownload{Name: d.Name, URL: u, SHA256: d.SHA256[arch]})
	}
	planSteps := func(in []Step) ([]PlanStep, error) {
		var out []PlanStep
		for _, s := range in {
			text, err := e.Script(s)
			if err != nil {
				return nil, err
			}
			env := map[string]string{}
			for k, v := range s.Env {
				if env[k], err = expand(v, version, arch); err != nil {
					return nil, err
				}
			}
			out = append(out, PlanStep{Name: s.Name, Script: text, Env: env})
		}
		return out, nil
	}
	if p.Steps, err = planSteps(e.Build); err != nil {
		return nil, err
	}
	if e.Lifecycle != nil {
		for _, h := range e.Lifecycle.Hooks {
			text, err := e.HookScript(h)
			if err != nil {
				return nil, err
			}
			p.Hooks = append(p.Hooks, PlanHook{Hook: h, Text: text})
		}
	}
	p.RecipeHash = p.hash()
	return p, nil
}

// FieldError is a refusal that names the field of the request.
type FieldError struct{ Pointer, Reason string }

func (e *FieldError) Error() string { return e.Pointer + ": " + e.Reason }

// hash is the recipe hash: SHA-256 over what decides what the build does, in a fixed form. The title, the description and the
// like are not in it: they change nothing in a box.
func (p *Plan) hash() string {
	type step struct {
		Name   string
		Script string
		Env    [][2]string
	}
	in := struct {
		Schema    int
		Name      string
		Version   string
		Type      string
		Arch      string
		Base      string
		Egress    []api.EgressRuleSpec
		Downloads []PlanDownload
		Steps     []step
		// A service's parts change the hash only when there are any, so that an entry that is not a service keeps its hash. The hooks'
		// scripts are in it, as the first boot's were: a changed script is another box.
		Service    *Service        `json:",omitempty"`
		Lifecycle  *hashLifecycle  `json:",omitempty"`
		Parameters []hashParameter `json:",omitempty"`
		// The plugin an entry is the image of is in the hash only when it is one: the hash of the entries that are not is what it was.
		PluginImage string `json:",omitempty"`
	}{Schema: 1, Name: p.Entry.Name, Version: p.Version, Type: string(p.Type), Arch: p.Arch, Base: p.Base, Egress: p.Egress, Downloads: p.Downloads}
	hashStep := func(s PlanStep) step {
		st := step{Name: s.Name, Script: hexSum(s.Script)}
		keys := make([]string, 0, len(s.Env))
		for k := range s.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			st.Env = append(st.Env, [2]string{k, s.Env[k]})
		}
		return st
	}
	for _, s := range p.Steps {
		in.Steps = append(in.Steps, hashStep(s))
	}
	in.Service = p.Entry.Service
	in.PluginImage = p.Entry.PluginImage
	if l := p.Entry.Lifecycle; l != nil {
		hl := &hashLifecycle{Launcher: l.Launcher, Ready: l.Ready, Data: l.Data}
		for _, h := range p.Hooks {
			hl.Hooks = append(hl.Hooks, hashHook{Name: h.Name, Script: h.Script, SHA256: hexSum(h.Text), Timeout: h.Timeout, From: h.From})
		}
		in.Lifecycle = hl
	}
	for _, q := range p.Entry.Parameters {
		in.Parameters = append(in.Parameters, hashParameter{Name: q.Name, Default: q.Default, Pattern: q.Pattern, Required: q.Required, MaxLength: q.MaxLength, Multiline: q.Multiline})
	}
	b, _ := json.Marshal(in)
	return hexSum(b)
}

// hashLifecycle is the lifecycle in the recipe hash: everything that decides what the box holds (the hooks are put in the image) and
// what the agent does with it.
type hashLifecycle struct {
	Launcher *Launcher
	Ready    Ready
	Data     string
	Hooks    []hashHook `json:",omitempty"`
}

type hashHook struct {
	Name, Script, SHA256 string
	Timeout              int      `json:",omitempty"`
	From                 []string `json:",omitempty"`
}

// hashParameter is what of a parameter's declaration is in the recipe hash: what decides which answers a machine takes. A title and a description
// are for people and do not make a box out of date. (Every parameter is machine-time and refuse in this version, so those are not in it.)
type hashParameter struct {
	Name, Default, Pattern string
	Required, Multiline    bool `json:",omitempty"`
	MaxLength              int  `json:",omitempty"`
}

func hexSum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// BuildHash is what a built box is compared with: the recipe hash and the content of the base image the build began from
// (its fingerprint). A newer base image makes it differ, as a changed recipe does.
func BuildHash(recipeHash, baseFingerprint string) string {
	return hexSum([]byte(recipeHash + "\n" + baseFingerprint))
}

// Short is the form of a hash that people see and type: its first 12 digits.
func Short(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

// Env is the environment every step has, besides its own: what the build is.
func (p *Plan) Env(step PlanStep) map[string]string {
	env := map[string]string{
		"WEI_CATALOG_ENTRY":   p.Entry.Name,
		"WEI_CATALOG_VERSION": p.Version,
		"WEI_CATALOG_TYPE":    string(p.Type),
		"WEI_ARCH":            p.Arch,
		"DEBIAN_FRONTEND":     "noninteractive",
	}
	for _, d := range p.Downloads {
		env["WEI_DOWNLOAD_"+strings.ToUpper(d.Name)] = FetchDir + "/" + d.Name
	}
	for k, v := range step.Env {
		env[k] = v
	}
	return env
}

// DownloadScript is the script that fetches the downloads into FetchDir and checks each against its pinned SHA-256, or ""
// when the entry has none. A file that doesn't match is removed and the script fails naming the file and the address. Nothing in
// it is from a guest; the values are the recipe's, which Parse limited to characters that need no quoting beyond the single
// quotes used here.
func (p *Plan) DownloadScript() string {
	if len(p.Downloads) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(`#!/bin/sh
set -eu
d=` + FetchDir + `
mkdir -p "$d"
# The build machine's only way out is the proxy of its guest agent; curl and wget find it in the settings the agent wrote for the
# login shells (an environment that this script was not started with).
egress_env=${WEI_EGRESS_ENV:-/etc/profile.d/wei-egress.sh}
if [ -r "$egress_env" ]; then . "$egress_env"; fi
fetch() {
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL --retry 3 -o "$d/$1" "$2"
  elif command -v wget >/dev/null 2>&1; then
    wget -q -O "$d/$1" "$2"
  else
    echo "download $1: neither curl nor wget is in the build image" >&2
    exit 1
  fi
  got=$(sha256sum "$d/$1" | cut -d' ' -f1)
  if [ "$got" != "$3" ]; then
    echo "download $1: the file from $2 has SHA-256 $got, but the recipe pins $3; the file is refused" >&2
    rm -f "$d/$1"
    exit 1
  fi
}
`)
	for _, d := range p.Downloads {
		fmt.Fprintf(&b, "fetch '%s' '%s' '%s'\n", d.Name, d.URL, d.SHA256)
	}
	return b.String()
}

// FinishScript runs after the build's steps, whatever they were: it takes away what the build itself left (the downloads).
const FinishScript = `#!/bin/sh
rm -rf ` + FetchDir + `
sync
`
