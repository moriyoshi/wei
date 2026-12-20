package catalog

import "github.com/moriyoshi/wei/api"

// WithTeam is the catalog that a daemon starts with: the built-in entries and the ones in an administrator's directory
// (/etc/wei/catalogs, product.CatalogDir). An entry of the directory that doesn't load is left out, and a problem names its file and
// the field; the others, and the built-in ones, are not affected. An empty dir is the built-in catalog alone. The directory is read
// once, here: a change to it is read when the daemon starts again.
func WithTeam(dir string) *Set {
	b := Builtin()
	if dir == "" {
		return b
	}
	team, tps := LoadTeam(dir)
	if len(team) == 0 && len(tps) == 0 {
		return b
	}
	s := NewSet(append(b.Entries(), team...)...)
	s.problem = append(append([]Problem(nil), b.problem...), append(tps, s.problem...)...)
	return s
}

// APIProblems are the refusals of the entries of an administrator's directory, as the API gives them. The built-in entries' own
// problems are bugs of the program and are tested for; they aren't in the list.
func (s *Set) APIProblems() []api.CatalogProblem {
	out := []api.CatalogProblem{}
	for _, p := range s.problem {
		if p.Origin == BuiltinOrigin {
			continue
		}
		out = append(out, api.CatalogProblem{Origin: p.Origin, Path: p.Path, Entry: p.Entry, Pointer: p.Pointer, Reason: p.Reason})
	}
	return out
}
