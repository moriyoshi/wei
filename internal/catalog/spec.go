package catalog

import (
	"fmt"
	"sort"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// ParameterErrors is what a machine spec's parameters say wrong, as field errors under mp ("/machines/0"): answers on a machine whose box
// is not a service of the catalog, a name the entry does not have, a value that does not fit. A refusal names the parameter and never
// repeats a value. What is missing is MissingParameterErrors's, which only a machine that is to be made has.
func (s *Set) ParameterErrors(mp string, m api.MachineSpec) api.FieldErrors {
	var out api.FieldErrors
	base := mp + "/parameters"
	if !IsCatalogName(string(m.Box)) {
		if len(m.Parameters) == 0 {
			return nil
		}
		return api.FieldErrors{{Pointer: base, Reason: fmt.Sprintf("these are the parameters of a box of the catalog, and the box %s is not one (wei/postgres, wei/valkey, wei/nats); no other box declares any in this version", m.Box)}}
	}
	ref, err := s.Resolve(string(m.Box), m.BoxVersion)
	if err != nil {
		return nil // catalogSpecErrors says it
	}
	if ref.Entry.Service != nil && len(ref.Entry.Parameters) > 0 && !api.ValidName(ParametersVolumeName(string(m.Name))) {
		out = append(out, api.FieldError{Pointer: mp + "/name", Reason: fmt.Sprintf("the machine's parameters volume %s is longer than a volume's name (63 characters): a machine of %s has a name of at most 52", ParametersVolumeName(string(m.Name)), ref.Entry.BoxName())})
	}
	if len(m.Parameters) == 0 {
		return out
	}
	if ref.Entry.Service == nil {
		return append(out, api.FieldError{Pointer: base, Reason: fmt.Sprintf("%s is not a service: it has no parameters", ref.Entry.BoxName())})
	}
	_, errs := ref.Entry.ResolveParameters(m.Parameters)
	sort.Slice(errs, func(i, j int) bool { return errs[i].Key < errs[j].Key })
	for _, e := range errs {
		out = append(out, api.FieldError{Pointer: base + "/" + e.Key, Reason: e.Reason})
	}
	return out
}

// MissingParameterErrors says which required parameters of the machine's box have no answer, one field error each, in the author's
// order. Only a machine that is about to be made is asked: one that exists keeps the answers it was set up with. The pointer is
// base + "/parameters/NAME" for base the machine's pointer (mp, "/machines/0", or "" for a launch).
func (s *Set) MissingParameterErrors(mp string, m api.MachineSpec) api.FieldErrors {
	if !IsCatalogName(string(m.Box)) {
		return nil
	}
	ref, err := s.Resolve(string(m.Box), m.BoxVersion)
	if err != nil || ref.Entry.Service == nil {
		return nil
	}
	var out api.FieldErrors
	for _, p := range ref.Entry.MissingParameters(m.Parameters) {
		out = append(out, api.FieldError{Pointer: mp + "/parameters/" + p.Name, Reason: "required: no answer is given, and this parameter has no default"})
	}
	return out
}

// MissingForUp says which required parameters have no answer for the machines that `up` is about to make: the machines of spec named in
// targets for which exists says false. One that exists keeps the answers it was set up with. The pointers are /machines/N/parameters/NAME.
func (s *Set) MissingForUp(spec api.EnvironmentSpec, targets []string, exists func(machine string) bool) api.FieldErrors {
	var out api.FieldErrors
	for i, m := range spec.Machines {
		if !slicesContains(targets, string(m.Name)) || exists(string(m.Name)) {
			continue
		}
		out = append(out, s.MissingParameterErrors(fmt.Sprintf("/machines/%d", i), m)...)
	}
	return out
}

// GrantErrors is what a machine's spec says that goes against the settings its entry asks for: an `incus_config` that turns off a
// setting the entry's machines need (the recipe is built for it, and the machine would start and not work). The field is named.
func (s *Set) GrantErrors(mp string, m api.MachineSpec) api.FieldErrors {
	if !IsCatalogName(string(m.Box)) {
		return nil
	}
	ref, err := s.Resolve(string(m.Box), m.BoxVersion)
	if err != nil {
		return nil // catalogSpecErrors says it
	}
	var out api.FieldErrors
	if len(ref.Entry.Grants) > 0 {
		// An entry that asks for a setting asks for it so that its machine can stay unprivileged: the machine can't be made privileged as
		// well (the grant is the reason the container doesn't need to be).
		if v := strings.ToLower(strings.TrimSpace(m.IncusConfig["security.privileged"])); v == "true" || v == "1" || v == "yes" || v == "on" {
			out = append(out, api.FieldError{Pointer: mp + "/incus_config/security.privileged", Reason: fmt.Sprintf("%s runs in an unprivileged container (it asks for %s instead): remove the key", ref.Entry.BoxName(), strings.Join(ref.Entry.Grants, ", "))})
		}
	}
	if ref.Entry.HasGrant(GrantNesting) {
		if v, ok := m.IncusConfig["security.nesting"]; ok && v != "true" {
			out = append(out, api.FieldError{Pointer: mp + "/incus_config/security.nesting", Reason: fmt.Sprintf("%s asks for nesting (its machines run containers of their own), and this turns it off: remove the key", ref.Entry.BoxName())})
		}
	}
	return out
}

// Settings are the Incus settings that an entry's grants make for its machines: one key and value for each, and no other. Nothing
// here is privileged: a grant is a named, checked setting of an unprivileged container.
func (e *Entry) Settings() map[string]string {
	out := map[string]string{}
	if e.HasGrant(GrantNesting) {
		out["security.nesting"] = "true"
	}
	return out
}

// PluginImageRefusal is empty for an entry that is a box for machines, and for the image of a plugin what a machine is told when its box is the image of a plugin of the daemon: the box is for that plugin's container and for
// nothing else, and a machine made from it would have no way to be reached and nothing of a machine's.
func PluginImageRefusal(e *Entry) string {
	if e.PluginImage == "" {
		return ""
	}
	return fmt.Sprintf("%s is the image of the plugin %s of the daemon, not a box for machines (it is not offered to Launch); pick another box", e.BoxName(), e.PluginImage)
}
