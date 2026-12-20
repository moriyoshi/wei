package vagrantfile

import (
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Dir.glob as Ruby does it: * ? [set] {a,b} and **/ ; names that start with a
// dot match only a dot in the pattern, unless dotmatch; the result is sorted.
// base is the directory that relative patterns start from.

const (
	globDotMatch = 4 // File::FNM_DOTMATCH
)

func expandBraces(p string) []string {
	// Find the first top-level {...}.
	depth := 0
	start := -1
	for i := 0; i < len(p); i++ {
		switch p[i] {
		case '\\':
			i++
		case '{':
			if depth == 0 {
				start = i
			}
			depth++
		case '}':
			if depth > 0 {
				depth--
				if depth == 0 {
					inner := p[start+1 : i]
					var alts []string
					d := 0
					last := 0
					for j := 0; j < len(inner); j++ {
						switch inner[j] {
						case '\\':
							j++
						case '{':
							d++
						case '}':
							d--
						case ',':
							if d == 0 {
								alts = append(alts, inner[last:j])
								last = j + 1
							}
						}
					}
					alts = append(alts, inner[last:])
					var out []string
					for _, a := range alts {
						out = append(out, expandBraces(p[:start]+a+p[i+1:])...)
					}
					return out
				}
			}
		}
	}
	return []string{p}
}

func hasMeta(s string) bool { return strings.ContainsAny(s, "*?[\\") }

// matchSeg matches one path element against one pattern element.
func matchSeg(pat, name string, dotmatch bool) bool {
	if strings.HasPrefix(name, ".") && !dotmatch && !strings.HasPrefix(pat, ".") {
		return false
	}
	ok, err := path.Match(pat, name)
	return err == nil && ok
}

func globOne(base, pattern string, flags int) []string {
	dotmatch := flags&globDotMatch != 0
	abs := strings.HasPrefix(pattern, "/")
	segs := strings.Split(pattern, "/")
	root, shown := base, ""
	if abs {
		root, shown = "/", "/"
		segs = segs[1:]
	}
	var clean []string
	for i, s := range segs {
		if s == "" && i != len(segs)-1 {
			continue
		}
		clean = append(clean, s)
	}
	segs = clean
	var results []string
	join := func(shown, name string) string {
		if shown == "" {
			return name
		}
		if strings.HasSuffix(shown, "/") {
			return shown + name
		}
		return shown + "/" + name
	}
	closure := func(states [][]string) [][]string {
		var out [][]string
		seen := map[string]bool{}
		var add func(s []string)
		add = func(s []string) {
			k := strings.Join(s, "/") + "\x00"
			if seen[k] {
				return
			}
			seen[k] = true
			out = append(out, s)
			if len(s) > 1 && s[0] == "**" {
				add(s[1:])
			}
		}
		for _, s := range states {
			add(s)
		}
		return out
	}
	var visit func(dir, shown string, states [][]string, top bool)
	visit = func(dir, shown string, states [][]string, top bool) {
		states = closure(states)
		allLiteral := true
		for _, s := range states {
			if s[0] == "**" || hasMeta(s[0]) {
				allLiteral = false
			}
		}
		emitKid := func(n string, isDir bool, st [][]string, emit string) {
			if emit != "" {
				results = append(results, emit)
			}
			if len(st) > 0 && isDir {
				visit(filepath.Join(dir, n), join(shown, n), st, false)
			}
		}
		if allLiteral {
			done := map[string]bool{}
			for _, s := range states {
				name := strings.ReplaceAll(s[0], "\\", "")
				if name == "" {
					continue
				}
				if done[name] {
					continue
				}
				done[name] = true
				p := filepath.Join(dir, name)
				lst, err := os.Lstat(p)
				if err != nil {
					continue
				}
				isDir := lst.IsDir()
				if !isDir && lst.Mode()&os.ModeSymlink != 0 {
					if st, err := os.Stat(p); err == nil && st.IsDir() {
						isDir = true
					}
				}
				var emit string
				var child [][]string
				for _, t := range states {
					if strings.ReplaceAll(t[0], "\\", "") != name {
						continue
					}
					switch {
					case len(t) == 1:
						emit = join(shown, name)
					case len(t) == 2 && t[1] == "":
						if isDir {
							emit = join(shown, name) + "/"
						}
					default:
						child = append(child, t[1:])
					}
				}
				emitKid(name, isDir, child, emit)
			}
			return
		}
		ents, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		names := make([]string, 0, len(ents)+1)
		isDirOf := map[string]bool{}
		if top && dotmatch {
			names = append(names, ".")
			isDirOf["."] = true
		}
		for _, e := range ents {
			names = append(names, e.Name())
			d := e.IsDir()
			if !d && e.Type()&os.ModeSymlink != 0 {
				if st, err := os.Stat(filepath.Join(dir, e.Name())); err == nil && st.IsDir() {
					d = true
				}
			}
			isDirOf[e.Name()] = d
		}
		for _, n := range names {
			isDir := isDirOf[n]
			var emit string
			var child [][]string
			for _, s := range states {
				seg := s[0]
				if seg == "**" {
					if len(s) > 1 && isDir && n != "." {
						if strings.HasPrefix(n, ".") && !dotmatch {
							continue
						}
						if e, err := os.Lstat(filepath.Join(dir, n)); err == nil && e.Mode()&os.ModeSymlink != 0 {
							continue
						}
						child = append(child, s)
					}
					continue
				}
				var ok bool
				if hasMeta(seg) {
					ok = matchSeg(seg, n, dotmatch)
				} else {
					ok = strings.ReplaceAll(seg, "\\", "") == n
				}
				if !ok {
					continue
				}
				switch {
				case len(s) == 1:
					emit = join(shown, n)
				case len(s) == 2 && s[1] == "":
					if isDir {
						emit = join(shown, n) + "/"
					}
				default:
					child = append(child, s[1:])
				}
			}
			emitKid(n, isDir, child, emit)
		}
	}
	visit(root, shown, [][]string{segs}, true)
	return results
}

// glob runs the patterns and returns the matches in Ruby's order.
func glob(base string, patterns []string, flags int) []string {
	var all []string
	seen := map[string]bool{}
	for _, p := range patterns {
		for _, q := range expandBraces(p) {
			for _, m := range globOne(base, q, flags) {
				if !seen[m] {
					seen[m] = true
					all = append(all, m)
				}
			}
		}
	}
	return all
}
