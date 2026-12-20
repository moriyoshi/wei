package guest

import (
	"errors"
	"path/filepath"
	"strings"
)

// winLookPath finds the program of an argv[0] the way the job's own PATH and
// PATHEXT say, not the agent's. exists says whether a file (not a directory)
// is there. A name with a separator or a drive is used as given, with the
// extensions tried when it has none.
func winLookPath(name, pathVar, pathExt string, exists func(string) bool) (string, error) {
	exts := []string{""}
	if filepath.Ext(name) == "" {
		exts = nil
		for _, e := range strings.Split(pathExt, ";") {
			if e != "" {
				exts = append(exts, strings.ToLower(e))
			}
		}
		if len(exts) == 0 {
			exts = []string{".com", ".exe", ".bat", ".cmd"}
		}
	}
	try := func(base string) string {
		for _, e := range exts {
			if exists(base + e) {
				return base + e
			}
		}
		return ""
	}
	if strings.ContainsAny(name, `\/:`) {
		if p := try(name); p != "" {
			return p, nil
		}
		return "", errors.New(name + ": file not found")
	}
	for _, d := range strings.Split(pathVar, ";") {
		d = strings.Trim(d, `"`)
		if d == "" {
			continue
		}
		if p := try(strings.TrimRight(d, `\/`) + `\` + name); p != "" {
			return p, nil
		}
	}
	return "", errors.New(name + ": executable file not found in PATH")
}

// envValue returns the value of a variable of an environment, by Windows's
// case-insensitive rule.
func envValue(env []string, name string) string {
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

// sortEnv orders an environment block the way Windows wants it: by name,
// without regard to case.
func sortEnv(env []string) []string {
	out := append([]string(nil), env...)
	key := func(s string) string {
		k, _, _ := strings.Cut(s[min(1, len(s)):], "=")
		return strings.ToUpper(s[:min(1, len(s))] + k)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && key(out[j]) < key(out[j-1]); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}
