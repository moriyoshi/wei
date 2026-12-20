// Package machine maps the provisioning contract onto Incus: instance names,
// the keys that mark an instance as ours, and the config and devices a spec
// turns into. It is pure (no Incus, no network except where noted), so the
// mapping can be tested exhaustively.
package machine

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// maxLabel bounds each of the environment and machine parts of an instance
// name, leaving room for the separators and the hash inside Incus's limit of
// 63 characters.
const maxLabel = 24

// InstanceName derives a valid Incus instance name from an environment and a
// machine name. Contract names allow dots, underscores and capitals, which
// Incus names don't, so those are folded away, and a hash of the original
// pair keeps two names that fold to the same text apart. The result is stable:
// it depends on nothing but its arguments.
func InstanceName(env, machine string) string {
	sum := sha256.Sum256([]byte(env + "\x00" + machine))
	return label(env) + "-" + label(machine) + "-" + hex.EncodeToString(sum[:4])
}

// PluginInstanceName is the name of the instance of a plugin of an environment. The environment part is the daemon-owned one that a
// person's environment can't be named (api.DaemonOwned), so that no machine of a person can take the name, and the name never collides
// with a machine's (a machine's own hash is over a different pair).
func PluginInstanceName(env, plugin string) string {
	return InstanceName(api.DaemonOwned("plugin"), env+"/"+plugin)
}

// ZoneSuffix is what an environment's zone of names ends in.
const ZoneSuffix = "wei.internal"

// Zone is the name of an environment's zone, "<folded environment>.wei.internal" (.agents/docs/design/plugins.md, decision 10): the
// environment's name folded to one DNS label the way InstanceName folds it. Two environments that fold alike have the same zone name, and
// a zone only answers inside its own environment.
func Zone(env string) string { return label(env) + "." + ZoneSuffix }

// label lowercases s and replaces everything but letters and digits with a
// hyphen, so the result is a valid DNS-style label fragment.
func label(s string) string {
	var b strings.Builder
	prevHyphen := true // also trims leading hyphens
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			prevHyphen = false
		default:
			if !prevHyphen {
				b.WriteByte('-')
			}
			prevHyphen = true
		}
	}
	out := strings.TrimRight(b.String(), "-")
	if len(out) > maxLabel {
		out = strings.TrimRight(out[:maxLabel], "-")
	}
	if out == "" {
		out = "x"
	}
	// Incus names must start with a letter.
	if out[0] >= '0' && out[0] <= '9' {
		out = "e" + out
		if len(out) > maxLabel {
			out = strings.TrimRight(out[:maxLabel], "-")
		}
	}
	return out
}

// ValidInstanceName reports whether name is a valid Incus instance name:
// letters, digits and hyphens, starting with a letter, at most 63 long, and
// not ending in a hyphen.
func ValidInstanceName(name string) bool {
	if name == "" || len(name) > 63 || strings.HasSuffix(name, "-") {
		return false
	}
	for i, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
		case (r >= '0' && r <= '9' || r == '-') && i > 0:
		default:
			return false
		}
	}
	return true
}

// GuestHostname returns the hostname a machine gets: the spec's, or the
// machine name made into a valid one, or "" if neither works (the instance
// name then stays).
func GuestHostname(spec, machine string) string {
	if spec != "" {
		return spec
	}
	h := strings.Trim(strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '.':
			return r
		case r >= 'A' && r <= 'Z':
			return r + 'a' - 'A'
		}
		return '-'
	}, machine), "-.")
	if h == "" || len(h) > 63 {
		return ""
	}
	return h
}
