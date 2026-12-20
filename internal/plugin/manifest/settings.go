package manifest

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/moriyoshi/wei/api"
)

// The typed settings of a third-party plugin (.agents/docs/design/third-party-plugins.md, "As built: T2"): the manifest declares each one's name, type
// and bounds, the daemon refuses a value that does not fit (naming the field) when it is set, shows them in the review and as a form, and gives the
// plugin the values it holds, as `WEI_SETTING_<NAME>` in its environment. They are plain text that a person sees: nothing secret.

// DocSetting is a setting as the manifest writes it. `default` may be written as a YAML number or bool (`default: 3`); it is the type's text after.
type DocSetting struct {
	Name        string     `json:"name"`
	Title       string     `json:"title"`
	Description string     `json:"description"`
	Type        string     `json:"type"`
	Default     flexString `json:"default"`
	Min         *int64     `json:"min"`
	Max         *int64     `json:"max"`
	MaxLength   int        `json:"max_length"`
	Values      []string   `json:"values"`
}

// flexString reads a JSON string, number or bool as the text of it.
type flexString string

func (f *flexString) UnmarshalJSON(b []byte) error {
	var v any
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return err
	}
	switch t := v.(type) {
	case string:
		*f = flexString(t)
	case json.Number:
		*f = flexString(t.String())
	case bool:
		*f = flexString(strconv.FormatBool(t))
	case nil:
		*f = ""
	default:
		return fmt.Errorf("is a string, a number or a bool")
	}
	return nil
}

// SettingEnv is the name of the environment variable a plugin reads a setting in.
func SettingEnv(name string) string {
	return "WEI_SETTING_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
}

// toSettings makes the daemon's settings of the manifest's.
func toSettings(ds []DocSetting) []api.PluginSetting {
	var out []api.PluginSetting
	for _, d := range ds {
		out = append(out, api.PluginSetting{Name: d.Name, Title: d.Title, Description: d.Description, Type: d.Type, Default: string(d.Default),
			Min: d.Min, Max: d.Max, MaxLength: d.MaxLength, Values: d.Values})
	}
	return out
}

// SettingNames are the names of the manifest's typed settings.
func (m Manifest) SettingNames() []string {
	var out []string
	for _, s := range m.SettingDefs {
		out = append(out, s.Name)
	}
	return out
}

// checkSettingDefs checks the declarations: shape, bounds the type needs and a default the setting itself takes. The text is checked for being clean where
// a package is read (checkSettingText).
func (m Manifest) checkSettingDefs() error {
	if len(m.SettingDefs) > api.MaxPluginSettings {
		return fmt.Errorf("setting_defs: more than %d", api.MaxPluginSettings)
	}
	seen := map[string]bool{}
	for i, s := range m.SettingDefs {
		at := fmt.Sprintf("settings/%d", i)
		if err := checkLabel(s.Name); err != nil {
			return fmt.Errorf("%s/name: %w", at, err)
		}
		if seen[s.Name] {
			return fmt.Errorf("%s/name: %q is used twice", at, s.Name)
		}
		seen[s.Name] = true
		no := func(field string, has bool) error {
			if has {
				return fmt.Errorf("%s/%s: is not a field of a setting of type %s", at, field, s.Type)
			}
			return nil
		}
		switch s.Type {
		case api.PluginSettingInt:
			if s.Min == nil || s.Max == nil {
				return fmt.Errorf("%s: an int setting says its bounds: min and max", at)
			}
			if *s.Min < -api.MaxPluginSettingInt || *s.Max > api.MaxPluginSettingInt || *s.Min > *s.Max {
				return fmt.Errorf("%s/min: %d to %d is not a range inside +-2^53", at, *s.Min, *s.Max)
			}
			for _, e := range []error{no("max_length", s.MaxLength != 0), no("values", len(s.Values) > 0)} {
				if e != nil {
					return e
				}
			}
		case api.PluginSettingString:
			if s.MaxLength < 1 || s.MaxLength > api.MaxPluginSettingString {
				return fmt.Errorf("%s/max_length: a string setting says its longest value, 1 to %d", at, api.MaxPluginSettingString)
			}
			for _, e := range []error{no("min", s.Min != nil), no("max", s.Max != nil), no("values", len(s.Values) > 0)} {
				if e != nil {
					return e
				}
			}
		case api.PluginSettingBool:
			for _, e := range []error{no("min", s.Min != nil), no("max", s.Max != nil), no("max_length", s.MaxLength != 0), no("values", len(s.Values) > 0)} {
				if e != nil {
					return e
				}
			}
		case api.PluginSettingEnum:
			if len(s.Values) < 2 || len(s.Values) > api.MaxPluginSettingEnum {
				return fmt.Errorf("%s/values: an enum setting has 2 to %d choices", at, api.MaxPluginSettingEnum)
			}
			vs := map[string]bool{}
			for j, v := range s.Values {
				switch {
				case v == "" || utf8.RuneCountInString(v) > api.MaxPluginSettingEnumText || strings.ContainsFunc(v, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }):
					return fmt.Errorf("%s/values/%d: is not a word of 1 to %d characters with no space or control character", at, j, api.MaxPluginSettingEnumText)
				case vs[v]:
					return fmt.Errorf("%s/values/%d: %q is listed twice", at, j, ClipText(v))
				}
				vs[v] = true
			}
			for _, e := range []error{no("min", s.Min != nil), no("max", s.Max != nil), no("max_length", s.MaxLength != 0)} {
				if e != nil {
					return e
				}
			}
		default:
			return fmt.Errorf("%s/type: %q is not string, int, bool or enum", at, ClipText(s.Type))
		}
		if why := s.CheckValue(s.Default); why != "" {
			return fmt.Errorf("%s/default: %q %s", at, ClipText(s.Default), why)
		}
	}
	return nil
}

// checkSettingText refuses a title or a description that is not clean text: it is shown to a person.
func checkSettingText(ds []DocSetting) *ManifestError {
	for i, d := range ds {
		at := fmt.Sprintf("/settings/%d", i)
		if e := cleanClaimField(d.Title, at+"/title", 60, false); e != nil {
			return e
		}
		if e := cleanClaimField(d.Description, at+"/description", 200, false); e != nil {
			return e
		}
		if e := cleanClaimField(string(d.Default), at+"/default", api.MaxPluginSettingString, false); e != nil {
			return e
		}
		for j, v := range d.Values {
			if e := cleanClaimField(v, fmt.Sprintf("%s/values/%d", at, j), api.MaxPluginSettingEnumText, false); e != nil {
				return e
			}
		}
	}
	return nil
}

// CheckConfig says what is wrong with the values a person set, naming the field (`/config/<name>`): a name the manifest does not declare, a value that its
// type or bounds refuse. The first problem in the order of the names. A manifest with no typed settings takes none.
func (m Manifest) CheckConfig(cfg map[string]string) *api.FieldError {
	for _, k := range slices.Sorted(mapKeys(cfg)) {
		var def *api.PluginSetting
		for i := range m.SettingDefs {
			if m.SettingDefs[i].Name == k {
				def = &m.SettingDefs[i]
			}
		}
		at := "/config/" + escapePointer(k)
		if def == nil {
			have := "it has none"
			if n := m.SettingNames(); len(n) > 0 {
				have = "it has " + strings.Join(n, ", ")
			}
			return &api.FieldError{Pointer: at, Reason: fmt.Sprintf("the plugin %s has no setting of that name (%s)", m.Name, have)}
		}
		if why := def.CheckValue(cfg[k]); why != "" {
			return &api.FieldError{Pointer: at, Reason: why}
		}
	}
	return nil
}

// EffectiveSettings are the values the plugin is given: every declared setting, the value that was set or else its default.
func (m Manifest) EffectiveSettings(cfg map[string]string) map[string]string {
	out := map[string]string{}
	for _, s := range m.SettingDefs {
		v, ok := cfg[s.Name]
		if !ok {
			v = s.Default
		}
		out[s.Name] = v
	}
	return out
}

// MemoryFor is the memory of the plugin's container, in MiB, with the settings cfg: the value of the setting MemorySetting names (its default when cfg has none),
// else MemoryMiB.
func (m Manifest) MemoryFor(cfg map[string]string) int {
	if m.MemorySetting == "" {
		return m.MemoryMiB
	}
	if n, err := strconv.Atoi(m.EffectiveSettings(cfg)[m.MemorySetting]); err == nil && n >= 16 && n <= MaxMemoryMiB {
		return n
	}
	return m.MemoryMiB
}

// checkMemorySetting checks that MemorySetting names an int setting that stays inside what a container may have and whose default is MemoryMiB, so that what the
// review says the plugin requires is what it gets until a person says otherwise.
func (m Manifest) checkMemorySetting() error {
	if m.MemorySetting == "" {
		return nil
	}
	for _, s := range m.SettingDefs {
		if s.Name != m.MemorySetting {
			continue
		}
		if s.Type != api.PluginSettingInt || s.Min == nil || s.Max == nil || *s.Min < 16 || *s.Max > MaxMemoryMiB {
			return fmt.Errorf("memory_setting: %q is not an int setting between 16 and %d MiB", s.Name, MaxMemoryMiB)
		}
		if s.Default != strconv.Itoa(m.MemoryMiB) {
			return fmt.Errorf("memory_setting: the default of %q is %q, not memory_mib (%d)", s.Name, s.Default, m.MemoryMiB)
		}
		return nil
	}
	return fmt.Errorf("memory_setting: %q is not a setting of the plugin", m.MemorySetting)
}

// KeepSettings returns what of cfg this manifest still takes: a name it does not declare, or a value its bounds now refuse, is dropped (and named in
// the second result, so that the change log says so).
func (m Manifest) KeepSettings(cfg map[string]string) (kept map[string]string, dropped []string) {
	for _, k := range slices.Sorted(mapKeys(cfg)) {
		if m.CheckConfig(map[string]string{k: cfg[k]}) != nil {
			dropped = append(dropped, k)
			continue
		}
		if kept == nil {
			kept = map[string]string{}
		}
		kept[k] = cfg[k]
	}
	return kept, dropped
}

func mapKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}
