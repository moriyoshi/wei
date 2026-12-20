package api

import (
	"fmt"
	"regexp"
	"unicode"
	"unicode/utf8"
)

// Parameter is one thing a box asks for when a machine is made from it: a service's database name, a setting, a value that differs from
// one team to the next. A catalog entry (`entry.yaml`) declares them under `parameters:`; the declaration is what the web's launch dialog
// and `wei up` ask for, and what the daemon checks a machine's `parameters` against (MachineSpec.Parameters). The declaration of a box
// that someone else wrote is hostile text: the caps here are hard, and a client shows it as text only.
// See .agents/docs/design/box-parameters.md and docs/catalog.md.
type Parameter struct {
	// Name is the key in MachineSpec.Parameters and the file in the machine's parameters volume.
	Name string `json:"name"`
	// Title and Description are for people, single paragraphs of plain text.
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	// When: "machine" (given for each machine; the only value this version takes). "build" is for a later version.
	When string `json:"when,omitempty"`
	// Required: an answer is needed; there is no default.
	Required bool `json:"required,omitempty"`
	// Default is what the parameter is when no answer is given; empty for a required one (and for the built-in `password`, which is made).
	Default string `json:"default,omitempty"`
	// Pattern is what a value must match: anchored (^...$), Go's RE2.
	Pattern string `json:"pattern,omitempty"`
	// MaxLength is the most characters of a value (default 256).
	MaxLength int `json:"max_length,omitempty"`
	// Secret: the value is hidden and never shown again (the service's `password`).
	Secret bool `json:"secret,omitempty"`
	// Multiline: the value may have several lines (a certificate); the web shows a text area for it. Without it a value is one line.
	Multiline bool `json:"multiline,omitempty"`
	// Apply says what a changed answer needs once the machine exists: "refuse" (the default) refuses it.
	Apply string `json:"apply,omitempty"`
}

// The values of Parameter.When and Parameter.Apply.
const (
	ParameterWhenMachine = "machine"
	ParameterWhenBuild   = "build"

	ParameterApplyRefuse    = "refuse"
	ParameterApplyNone      = "none"
	ParameterApplyConfigure = "configure"
	ParameterApplyRestart   = "restart"
)

// CheckValue says what is wrong with a value for the parameter: "" when it is fine. It never repeats the value. re is the compiled
// Pattern, or nil to compile it here (a client that checks one answer; the daemon keeps the compiled one).
func (p Parameter) CheckValue(v string, re *regexp.Regexp) string {
	max := p.MaxLength
	if max <= 0 {
		max = DefaultParameterLength
	}
	switch {
	case !utf8.ValidString(v):
		return "is not valid UTF-8"
	case utf8.RuneCountInString(v) > max:
		return fmt.Sprintf("is longer than %d characters", max)
	}
	for _, r := range v {
		switch {
		case !unicode.IsControl(r):
		case p.Multiline && (r == '\n' || r == '\t'):
		case r == '\n':
			return "has more than one line (this parameter is a single line)"
		default:
			return "has a control character"
		}
	}
	if re == nil && p.Pattern != "" {
		var err error
		if re, err = regexp.Compile(p.Pattern); err != nil {
			return "has a pattern that is not a regular expression"
		}
	}
	if re != nil && !re.MatchString(v) {
		return "does not match " + p.Pattern
	}
	return ""
}

var parameterName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// ParameterNameValid says whether s is a parameter's name.
func ParameterNameValid(s string) bool { return parameterName.MatchString(s) }
