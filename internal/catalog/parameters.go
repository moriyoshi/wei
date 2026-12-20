package catalog

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
)

// The parameters of an entry (docs/catalog.md; .agents/docs/design/box-parameters.md, phase 1): what a machine made from the entry's box
// is asked for. They replace the `options` of the service entries: every one is given for a machine (`when: machine`), is not a secret
// (the service's own `password` is the daemon's), and is fixed when the machine is set up (`apply: refuse`). What a later phase adds
// (`when: build`, `secret`) is refused here, naming the field, as not supported yet. `apply` says what a changed answer of a machine that
// exists needs (box-lifecycle.md, phase 2): refused, a file only, the box's configure hook, or a restart of the application as well.

// Limits of a declaration. They are hard: the declaration of a box that someone else wrote is hostile text.
const (
	maxTitle       = 60
	maxDescription = 300
	maxPattern     = 200
)

var paramNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// reservedParameters are names a box can't ask for: the words a recipe uses for something else, and the daemon's own `password`.
var reservedParameters = []string{"machine", "environment", "host", "port", "version", "arch"}

// Param is a parameter of an entry, checked, with its pattern compiled.
type Param struct {
	api.Parameter
	re *regexp.Regexp
	// idx is the parameter's place in the declaration, for the pointer of a refusal that is found after the others (apply).
	idx int
}

type rawParameter struct {
	Name        string  `yaml:"name"`
	Title       string  `yaml:"title"`
	Description string  `yaml:"description"`
	When        string  `yaml:"when"`
	Required    bool    `yaml:"required"`
	Default     *string `yaml:"default"`
	Pattern     string  `yaml:"pattern"`
	MaxLength   int     `yaml:"max_length"`
	Secret      bool    `yaml:"secret"`
	Multiline   bool    `yaml:"multiline"`
	Apply       string  `yaml:"apply"`
}

// plainText reports why a title or a description is not one paragraph of plain text: valid UTF-8 with no control character.
func plainText(s string) string {
	switch {
	case !utf8.ValidString(s):
		return "is not valid UTF-8"
	case strings.IndexFunc(s, unicode.IsControl) >= 0:
		return "has a control character (a title and a description are one paragraph of plain text)"
	}
	return ""
}

// parseParameters checks the `parameters:` of an entry: each refusal names its pointer (`/parameters/N/field`). A service says
// whether the entry has one: a parameter belongs to a service in this version.
func parseParameters(in []rawParameter, isService bool, add func(ptr, format string, args ...any)) []Param {
	if len(in) > api.MaxDeclaredParameters {
		add("/parameters", "at most %d parameters", api.MaxDeclaredParameters)
		return nil
	}
	if len(in) > 0 && !isService {
		add("/parameters", "parameters belong to a service in this version: add `service:` (or take `parameters` out)")
		return nil
	}
	var out []Param
	seen := map[string]bool{}
	for i, r := range in {
		ptr := fmt.Sprintf("/parameters/%d", i)
		ok := true
		bad := func(field, format string, args ...any) {
			add(ptr+"/"+field, format, args...)
			ok = false
		}
		switch {
		case !paramNameRe.MatchString(r.Name):
			bad("name", "%q is not a parameter name: lowercase letters, digits and underscores, beginning with a letter, at most 32", r.Name)
		case r.Name == api.ParameterPassword:
			bad("name", "`password` is a parameter of every service already (a fixed password for development); an entry does not declare it")
		case slicesContains(reservedParameters, r.Name) || strings.HasPrefix(r.Name, "wei_"):
			bad("name", "%q is a name the daemon or the recipe uses for something else (%s, and every name that begins wei_)", r.Name, strings.Join(reservedParameters, ", "))
		case seen[r.Name]:
			bad("name", "%q is declared twice", r.Name)
		case api.SecretLikeVolumeKey(r.Name) != "":
			bad("name", "%q looks like the name of a secret (%q), and a parameter that is secret is not supported yet: a service's own `password` is made by the daemon", r.Name, api.SecretLikeVolumeKey(r.Name))
		}
		seen[r.Name] = true
		title, desc := strings.TrimSpace(r.Title), strings.TrimSpace(r.Description)
		if len(title) > maxTitle || utf8.RuneCountInString(title) > maxTitle {
			bad("title", "at most %d characters", maxTitle)
		} else if why := plainText(title); why != "" {
			bad("title", "%s", why)
		}
		if utf8.RuneCountInString(desc) > maxDescription {
			bad("description", "at most %d characters", maxDescription)
		} else if why := plainText(desc); why != "" {
			bad("description", "%s", why)
		}
		switch r.When {
		case "", api.ParameterWhenMachine:
		case api.ParameterWhenBuild:
			bad("when", "`build` is not supported yet: a parameter is given for each machine (`machine`)")
		default:
			bad("when", "%q is not machine or build", r.When)
		}
		if r.Secret {
			bad("secret", "not supported yet: a parameter that is secret comes in a later version (a service's own `password` is secret, and is made by the daemon)")
		}
		apply := api.ParameterApplyRefuse
		switch r.Apply {
		case "", api.ParameterApplyRefuse:
		case api.ParameterApplyNone, api.ParameterApplyConfigure, api.ParameterApplyRestart:
			apply = r.Apply
		default:
			bad("apply", "%q is not refuse, none, configure or restart", r.Apply)
		}
		maxLen := r.MaxLength
		switch {
		case maxLen == 0:
			maxLen = api.DefaultParameterLength
		case maxLen < 1 || maxLen > api.MaxParameterValue:
			bad("max_length", "%d is not from 1 to %d", r.MaxLength, api.MaxParameterValue)
			maxLen = api.DefaultParameterLength
		}
		var re *regexp.Regexp
		switch {
		case r.Pattern == "" || !strings.HasPrefix(r.Pattern, "^") || !strings.HasSuffix(r.Pattern, "$"):
			bad("pattern", "required, a regular expression that starts with ^ and ends with $, so that it matches the whole value")
		case len(r.Pattern) > maxPattern:
			bad("pattern", "at most %d characters", maxPattern)
		default:
			var err error
			if re, err = regexp.Compile(r.Pattern); err != nil {
				bad("pattern", "not a regular expression (Go's RE2): %v", err)
			}
		}
		def := ""
		switch {
		case r.Required && r.Default != nil:
			bad("required", "a required parameter has no default (take one of `required` and `default` out)")
		case !r.Required && r.Default == nil:
			bad("default", "required: a parameter that is not `required: true` has a default, so that a machine starts with no answer")
		case r.Default != nil:
			def = *r.Default
		}
		p := Param{Parameter: api.Parameter{Name: r.Name, Title: title, Description: desc, When: api.ParameterWhenMachine, Required: r.Required, Default: def,
			Pattern: r.Pattern, MaxLength: maxLen, Multiline: r.Multiline, Apply: apply}, re: re, idx: i}
		if ok && !r.Required {
			if why := p.check(def); why != "" {
				bad("default", "%s", why)
			}
		}
		if ok {
			out = append(out, p)
		}
	}
	return out
}

// checkApply says what a parameter's `apply` needs that the entry's lifecycle does not have: `configure` runs the box's configure hook, so
// the box must ship one; `restart` restarts the application, so the box must say how it is launched (a unit). Each refusal names
// `/parameters/N/apply`.
func checkApply(ps []Param, l *Lifecycle, add func(ptr, format string, args ...any)) {
	for _, p := range ps {
		switch p.Apply {
		case api.ParameterApplyConfigure:
			if _, ok := l.Hook(agentapi.HookConfigure); !ok {
				add(fmt.Sprintf("/parameters/%d/apply", p.idx), "`configure` runs the box's configure hook, and this box has none: add `lifecycle.hooks.configure`")
			}
		case api.ParameterApplyRestart:
			if l == nil || l.Launcher == nil {
				add(fmt.Sprintf("/parameters/%d/apply", p.idx), "`restart` restarts the application, and this box does not say how it is launched: add `lifecycle.launcher.unit`")
			}
		}
	}
}

// RestartParameters are the names of the parameters whose answer needs a restart of the application, in the author's order.
func (e *Entry) RestartParameters() []string {
	var out []string
	for _, p := range e.Parameters {
		if p.Apply == api.ParameterApplyRestart {
			out = append(out, p.Name)
		}
	}
	return out
}

// NeedsConfigure says whether a change of the parameter makes the box's configure hook run (`configure`, and `restart`, which runs it
// first when the box has it).
func NeedsConfigure(apply string) bool {
	return apply == api.ParameterApplyConfigure || apply == api.ParameterApplyRestart
}

// check says what is wrong with a value for the parameter: "" when it is fine. It never repeats the value.
func (p *Param) check(v string) string { return p.CheckValue(v, p.re) }

// ParameterError names a parameter of a request that is refused.
type ParameterError struct{ Key, Reason string }

func (e *ParameterError) Error() string { return e.Key + ": " + e.Reason }

// Resolved is the parameters of one machine: every parameter of the entry with its value (the default when none was given), and the
// password the person gave, if any.
type Resolved struct {
	Values map[string]string
	// Password is the fixed password the person gave; "" when the daemon is to make one.
	Password string
}

// Param returns the entry's parameter of that name.
func (e *Entry) Param(name string) *Param {
	for i := range e.Parameters {
		if e.Parameters[i].Name == name {
			return &e.Parameters[i]
		}
	}
	return nil
}

// ResolveParameters checks the answers a machine's spec gives against the entry: a name the entry does not have, and a value that does
// not fit, are refused naming the parameter, and the value is never repeated. A required parameter with no answer has no value in the
// result (MissingParameters says which).
func (e *Entry) ResolveParameters(given map[string]string) (Resolved, []ParameterError) {
	r := Resolved{Values: map[string]string{}}
	var errs []ParameterError
	for _, p := range e.Parameters {
		if !p.Required {
			r.Values[p.Name] = p.Default
		}
	}
	keys := make([]string, 0, len(given))
	for k := range given {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := given[k]
		if k == api.ParameterPassword {
			if e.Service == nil {
				errs = append(errs, ParameterError{k, fmt.Sprintf("%s is not a service: it has no password", e.BoxName())})
			} else if !PasswordPattern.MatchString(v) {
				errs = append(errs, ParameterError{k, "a fixed password is 8 to 128 characters of letters, digits, '.', '_', '~' and '-' (it goes in URLs and configuration files as it is)"})
			} else {
				r.Password = v
			}
			continue
		}
		p := e.Param(k)
		if p == nil {
			errs = append(errs, ParameterError{k, fmt.Sprintf("%s has no parameter %q (it has: %s)", e.BoxName(), k, e.parameterNames())})
			continue
		}
		if why := p.check(v); why != "" {
			errs = append(errs, ParameterError{k, "the value " + why})
			continue
		}
		r.Values[k] = v
	}
	return r, errs
}

// MissingParameters lists the required parameters that an answer is not given for, in the author's order.
func (e *Entry) MissingParameters(given map[string]string) []Param {
	var out []Param
	for _, p := range e.Parameters {
		if _, ok := given[p.Name]; p.Required && !ok {
			out = append(out, p)
		}
	}
	return out
}

// ParameterChange is a parameter whose answer is not the one the machine was set up with.
type ParameterChange struct {
	Name, Before, After string
	// Apply is what the declaration says a change needs (api.ParameterApply*).
	Apply string
}

// ParametersChanged lists the parameters of the entry that the machine's answers (now) give a value other than the one the machine was
// set up with (was: the machine's record), in alphabetical order. A parameter that the record lacks (the machine is older than the
// parameter) was set up with the entry's default; a required one with none is not compared. The password is not one of them.
func (e *Entry) ParametersChanged(was map[string]string, now Resolved) []ParameterChange {
	ps := append([]Param(nil), e.Parameters...)
	sort.Slice(ps, func(i, j int) bool { return ps[i].Name < ps[j].Name })
	var out []ParameterChange
	for _, p := range ps {
		old, have := was[p.Name]
		if !have {
			if p.Required {
				continue
			}
			old = p.Default
		}
		cur, given := now.Values[p.Name]
		if !given {
			continue
		}
		if cur != old {
			out = append(out, ParameterChange{Name: p.Name, Before: old, After: cur, Apply: p.Apply})
		}
	}
	return out
}

// ParameterChangeReason is the sentence of the refusal of a change whose `apply` is refuse. It names both values: they are not secrets
// (a secret parameter does not exist in this version), and the person needs to see which one the machine has.
func ParameterChangeReason(before, after string) string {
	return fmt.Sprintf("the machine was set up with %q and the Vagrantfile now says %q; this parameter is fixed when the machine is set up, "+
		"so destroy the machine and make it again (or put the old value back)", before, after)
}

// Answers is what a machine was set up with, for the files it reads: the entry's defaults, with the machine's own record over them (a
// record from before a parameter existed has the default for it).
func (e *Entry) Answers(record map[string]string) map[string]string {
	out := map[string]string{}
	for _, p := range e.Parameters {
		if !p.Required {
			out[p.Name] = p.Default
		}
	}
	for k, v := range record {
		out[k] = v
	}
	return out
}

// ParametersVolumeName is the name of a machine's parameters volume.
func ParametersVolumeName(machine string) string { return machine + "-parameters" }

func (e *Entry) parameterNames() string {
	names := []string{api.ParameterPassword}
	for _, p := range e.Parameters {
		names = append(names, p.Name)
	}
	return strings.Join(names, ", ")
}

// DescribeParameters is the entry's declaration as the API gives it: the service's own `password` first (secret, no default), then the
// entry's parameters in the author's order. An entry that is not a service has none.
func (e *Entry) DescribeParameters() []api.Parameter {
	if e.Service == nil {
		return nil
	}
	out := []api.Parameter{{Name: api.ParameterPassword, Title: "Password",
		Description: "A fixed password, for development. Without it a password is made.", Pattern: PasswordPattern.String(), MaxLength: 128, Secret: true,
		When: api.ParameterWhenMachine, Apply: api.ParameterApplyRefuse}}
	for _, p := range e.Parameters {
		out = append(out, p.Parameter)
	}
	return out
}
