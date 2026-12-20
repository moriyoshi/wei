package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Updates, settings and proposals of third-party plugins (.agents/docs/design/third-party-plugins.md, "As built: T2"; docs/plugins.md). Every field is
// described in openapi.yaml and api/plugin_contract_test.go compares the two. A publisher's text (a title, a setting's description, the publisher)
// is a claim: shown as text, never as markup, never as a link.

// Codes of updates.
const (
	// CodeVersionLower: the package's version is lower than the one that is on (409); `allow_downgrade` says it is meant.
	CodeVersionLower = "version_lower"
	// CodePublisherChanged: the package claims another publisher than the one that is on (409); `allow_publisher_change` says it is meant.
	CodePublisherChanged = "publisher_changed"
	// CodeNoUpdate: no update is staged for the plugin in the environment (409).
	CodeNoUpdate = "no_update"
	// CodeNoPrevious: the plugin has no earlier accepted package to go back to (409).
	CodeNoPrevious = "no_previous"
)

// The types of a setting a third-party plugin's manifest declares.
const (
	PluginSettingString = "string"
	PluginSettingInt    = "int"
	PluginSettingBool   = "bool"
	PluginSettingEnum   = "enum"
)

// Limits of a plugin's settings.
const (
	MaxPluginSettings        = 16
	MaxPluginSettingString   = 1024
	MaxPluginSettingEnum     = 32
	MaxPluginSettingEnumText = 64
	// MaxPluginSettingInt bounds an `int` setting: whole numbers a script can hold exactly.
	MaxPluginSettingInt = 1 << 53
)

// PluginSetting is one setting a third-party plugin declares, with its type and bounds: what a person may set, checked by the daemon when it is set
// (`PUT .../settings`, `config` of the enable request) and shown as a form. Values are strings on the wire (as `config` is): an `int` is decimal,
// a `bool` is `true` or `false`. The plugin reads them as `WEI_SETTING_<NAME>` (upper case, `-` as `_`) in its environment; a change restarts it.
type PluginSetting struct {
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	// Type is string, int, bool or enum.
	Type string `json:"type"`
	// Default is what the plugin gets when nothing is set (a string, in the type's text).
	Default string `json:"default"`
	// Min and Max bound an int (both are required for one); MaxLength bounds a string (required for one); Values are an enum's choices.
	Min       *int64   `json:"min,omitempty"`
	Max       *int64   `json:"max,omitempty"`
	MaxLength int      `json:"max_length,omitempty"`
	Values    []string `json:"values,omitempty"`
}

// CheckValue says why v is not a value of the setting, or "" when it is.
func (s PluginSetting) CheckValue(v string) string {
	switch s.Type {
	case PluginSettingBool:
		if v != "true" && v != "false" {
			return "is a bool: true or false"
		}
	case PluginSettingInt:
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || strconv.FormatInt(n, 10) != v {
			return "is an int: a whole number in decimal"
		}
		if s.Min != nil && n < *s.Min || s.Max != nil && n > *s.Max {
			return fmt.Sprintf("is %d, and the setting takes %d to %d", n, ptrInt(s.Min), ptrInt(s.Max))
		}
	case PluginSettingEnum:
		if !slices.Contains(s.Values, v) {
			return "is not one of " + strings.Join(s.Values, ", ")
		}
	case PluginSettingString:
		if n := len([]rune(v)); n > s.MaxLength {
			return fmt.Sprintf("is %d characters long, and the setting takes at most %d", n, s.MaxLength)
		}
		for _, r := range v {
			if r < 0x20 && r != '\t' || r == 0x7f || r == 0xfffd {
				return "has a control character or is not text"
			}
		}
	default:
		return "has a type this daemon does not know"
	}
	return ""
}

func ptrInt(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

// The ways a diff line changes what the plugin may do.
const (
	PluginDiffAdded   = "added"
	PluginDiffRemoved = "removed"
	PluginDiffChanged = "changed"
	// PluginDiffSame is the one line that says nothing it may do has changed.
	PluginDiffSame = "same"
)

// PluginDiffLine is one thing that differs between the package a plugin runs and the one staged beside it. Summary is the daemon's own sentence; text a
// publisher wrote in it is cleaned and quoted. Widens marks what gives the plugin more (a permission, a limit, an endpoint a machine may call, another
// publisher): the lines a person reads first.
type PluginDiffLine struct {
	// Field is where in the manifest, as a path (`/permissions/callback:machines.list`, `/limits/memory_mib`, `/publisher/name`, `/version`).
	Field   string `json:"field"`
	Change  string `json:"change"`
	Summary string `json:"summary"`
	Old     string `json:"old,omitempty"`
	New     string `json:"new,omitempty"`
	Widens  bool   `json:"widens"`
	// Elevated marks a widening line that is an elevated permission: the review asks for the plugin's name to be typed.
	Elevated bool `json:"elevated,omitempty"`
}

// PluginUpdateBlock is a reason the update is not applied unless a person says it is meant.
type PluginUpdateBlock struct {
	// Code is version_lower or publisher_changed; Pointer the field (`/version`, `/publisher/name`); Reason says it; Override is the field of the
	// update request that says it is meant (`allow_downgrade`, `allow_publisher_change`).
	Code     string `json:"code"`
	Pointer  string `json:"pointer"`
	Reason   string `json:"reason"`
	Override string `json:"override"`
}

// PluginUpdate is a package staged beside the one a plugin runs in an environment. The plugin keeps running what was accepted until a person accepts
// the update (`POST .../:update` with `accept`); an update that widens what the plugin may do makes `needs_review` true.
type PluginUpdate struct {
	Digest    string    `json:"digest"`
	Version   string    `json:"version"`
	Publisher string    `json:"publisher"`
	StagedAt  time.Time `json:"staged_at"`
	// Hash is the manifest hash of the update, which `accept` says back.
	Hash string `json:"hash"`
	// Widens: some line of the diff gives the plugin more. Elevated: one of them is an elevated permission.
	Widens   bool `json:"widens"`
	Elevated bool `json:"elevated"`
	// Diff is what changes, the lines that widen first; Blocked is what is refused unless it is said to be meant.
	Diff    []PluginDiffLine    `json:"diff"`
	Blocked []PluginUpdateBlock `json:"blocked"`
	// Review is the review of the update's package as it would be on, the data note included.
	Review PluginReview `json:"review"`
	// Settings are the update's settings, which a person sees before accepting.
	Settings []PluginSetting `json:"settings"`
	// DroppedSettings are the names of the settings a person set that the update would drop when it is accepted: it no longer declares them, or the
	// value no longer fits its schema (the default applies then). Names only, never the values: a string setting may hold anything a person typed.
	// Always a list, empty when nothing is dropped.
	DroppedSettings []string `json:"dropped_settings"`
	// Signature is who signed the update's package.
	Signature PluginSignature `json:"signature"`
}

// PluginPrevious is the package a plugin ran before the last update, kept so that `POST .../:rollback` goes back to it without a new acceptance.
type PluginPrevious struct {
	Digest    string `json:"digest"`
	Version   string `json:"version"`
	Publisher string `json:"publisher"`
}

// PluginUpdateRequest is `POST /environments/{env}/plugins/{plugin}/:update`. Without accept it stages the package beside the one that runs (and
// answers with `update`); with the update's `hash` as accept it makes it the one that runs.
type PluginUpdateRequest struct {
	// Package is the digest of a package the daemon has stored (`POST /plugin-packages`) with the plugin's name.
	Package string `json:"package"`
	Accept  string `json:"accept,omitempty"`
	// AllowDowngrade and AllowPublisherChange say that what `update.blocked` names is meant.
	AllowDowngrade       bool `json:"allow_downgrade,omitempty"`
	AllowPublisherChange bool `json:"allow_publisher_change,omitempty"`
	// Machines is which machines may reach the update, when the update serves machines and the plugin it replaces did not (or the person changes the
	// scope). Absent: what was accepted stays.
	Machines *PluginMachines `json:"machines,omitempty"`
}

// Validate checks the request's shape.
func (r PluginUpdateRequest) Validate() FieldErrors {
	var errs FieldErrors
	if len(r.Package) != 64 {
		errs = append(errs, FieldError{Pointer: "/package", Reason: "is the SHA-256 (64 hexadecimal digits) of a package the daemon has stored"})
	}
	if len(r.Accept) > 128 {
		errs = append(errs, FieldError{Pointer: "/accept", Reason: "is not a manifest hash"})
	}
	if r.Accept == "" && (r.AllowDowngrade || r.AllowPublisherChange || r.Machines != nil) {
		f := "/allow_downgrade"
		switch {
		case r.AllowPublisherChange:
			f = "/allow_publisher_change"
		case r.Machines != nil:
			f = "/machines"
		}
		errs = append(errs, FieldError{Pointer: f, Reason: "only an update that is accepted (accept) takes this: staging only shows the diff"})
	}
	if r.Machines != nil {
		errs = append(errs, r.Machines.Validate("/machines")...)
	}
	return errs
}

// PluginSettingsRequest is `PUT /environments/{env}/plugins/{plugin}/settings`: the values of the plugin's settings (the plugin has to be on). A name
// the plugin does not declare, or a value its type and bounds refuse, is `400` naming `/config/<name>`. The values replace what was set: a setting
// that is not in `config` goes back to its default. The plugin is restarted.
type PluginSettingsRequest struct {
	Config map[string]string `json:"config"`
}

// Validate checks the request's shape.
func (r PluginSettingsRequest) Validate() FieldErrors {
	var errs FieldErrors
	if r.Config == nil {
		errs = append(errs, FieldError{Pointer: "/config", Reason: "is required (an empty object sets every setting to its default)"})
	}
	if len(r.Config) > MaxPluginSettings {
		errs = append(errs, FieldError{Pointer: "/config", Reason: fmt.Sprintf("has more than %d settings", MaxPluginSettings)})
	}
	for k, v := range r.Config {
		if k == "" || len(k) > 64 || len(v) > MaxPluginSettingString*4 {
			errs = append(errs, FieldError{Pointer: "/config/" + k, Reason: "is not a setting name (1 to 64 characters) with a value that fits"})
		}
	}
	return errs
}

// How a Vagrantfile's proposal of a package stands (PluginProposalPackage.State).
const (
	// PluginPackageMissing: the daemon has no package with that digest: a person gives it the file (`wei plugin install`, the web UI).
	PluginPackageMissing = "missing"
	// PluginPackageReady: the package is stored: a person reads its review and turns the plugin on.
	PluginPackageReady = "ready"
	// PluginPackageOtherBuild: the plugin is on from another build than the one the Vagrantfile asks for. Nothing switches by itself.
	PluginPackageOtherBuild = "other_build"
)

// PluginProposalPackage is what a Vagrantfile says of a third-party plugin: the package it pins by digest and, as a claim of the project that is never
// fetched, where it can be had.
type PluginProposalPackage struct {
	SHA256 string `json:"sha256"`
	URL    string `json:"url,omitempty"`
	State  string `json:"state"`
}

// PluginRef is an entry of `config.wei.plugins`: a name (the plugins the daemon ships), or an object that proposes a third-party package. In JSON it is a
// string or `{name, sha256, url}`; nothing else, and a field that is not one of these is refused naming `/plugins/N/<field>`.
type PluginRef struct {
	Name string
	// SHA256 is the digest of the package the project means; required for a third-party plugin, absent for the ones the daemon ships.
	SHA256 string
	// URL is where the project says the package is. A claim: it is never fetched when the spec is accepted or on `up`.
	URL string

	unknown []string
}

// MaxPluginRefURL bounds the URL of a proposal.
const MaxPluginRefURL = 200

// UnmarshalJSON reads a name or an object.
func (p *PluginRef) UnmarshalJSON(b []byte) error {
	*p = PluginRef{}
	b = bytes.TrimSpace(b)
	if len(b) > 0 && b[0] == '"' {
		return json.Unmarshal(b, &p.Name)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return fmt.Errorf("a plugin is a name or an object {name, sha256, url}")
	}
	for k, v := range m {
		var dst *string
		switch k {
		case "name":
			dst = &p.Name
		case "sha256":
			dst = &p.SHA256
		case "url":
			dst = &p.URL
		default:
			p.unknown = append(p.unknown, k)
			continue
		}
		if err := json.Unmarshal(v, dst); err != nil {
			return fmt.Errorf("%s is text", k)
		}
	}
	slices.Sort(p.unknown)
	return nil
}

// MarshalJSON writes a name alone as a string, as the field always was, and an object otherwise.
func (p PluginRef) MarshalJSON() ([]byte, error) {
	if p.SHA256 == "" && p.URL == "" {
		return json.Marshal(p.Name)
	}
	type obj struct {
		Name   string `json:"name"`
		SHA256 string `json:"sha256,omitempty"`
		URL    string `json:"url,omitempty"`
	}
	return json.Marshal(obj{p.Name, p.SHA256, p.URL})
}

// PluginRefs makes the entries of names alone (what a spec said before it could say more).
func PluginRefs(names ...string) []PluginRef {
	out := make([]PluginRef, len(names))
	for i, n := range names {
		out[i] = PluginRef{Name: n}
	}
	return out
}

// Validate checks the shape of one entry, naming the field under at (`/plugins/2`): a name, and for a package a digest and a URL that is only text.
func (p PluginRef) Validate(at string) FieldErrors {
	var errs FieldErrors
	for _, u := range p.unknown {
		errs = append(errs, FieldError{Pointer: at + "/" + EscapePointer(u), Reason: "is not a field of a plugin in config.wei.plugins (name, sha256, url): a Vagrantfile proposes a package by its digest and chooses nothing else"})
	}
	if err := CheckPluginName(p.Name); err != nil {
		ptr := at
		if p.SHA256 != "" || p.URL != "" || len(p.unknown) > 0 {
			ptr += "/name"
		}
		errs = append(errs, FieldError{Pointer: ptr, Reason: fmt.Sprintf("%q %v", CleanClaim(p.Name, 40), err)})
	}
	if p.SHA256 != "" && !validHex64(p.SHA256) {
		errs = append(errs, FieldError{Pointer: at + "/sha256", Reason: "is not a SHA-256: 64 lower-case hexadecimal digits"})
	}
	if p.URL != "" {
		if p.SHA256 == "" {
			errs = append(errs, FieldError{Pointer: at + "/url", Reason: "goes with a sha256: the digest is what a person is asked about, the URL only says where the file may be"})
		}
		u, err := url.Parse(p.URL)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || len(p.URL) > MaxPluginRefURL || CleanClaim(p.URL, MaxPluginRefURL+1) != p.URL {
			errs = append(errs, FieldError{Pointer: at + "/url", Reason: fmt.Sprintf("is not an https address of at most %d characters (it is shown as text and never fetched)", MaxPluginRefURL)})
		}
	}
	return errs
}

func validHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// EscapePointer makes a key fit in a JSON pointer, cut and with nothing that would be a control character in a message.
func EscapePointer(s string) string {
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
