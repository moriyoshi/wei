package guest

import (
	"fmt"
	"slices"
	"strings"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// The firewall rules of the Windows agent: one inbound allow rule for each
// guest port that the host forwards to, in a name of our own. The agent removes
// only rules it made itself: it keeps the list of what it opened, and a rule is
// deleted only if it is on that list and no longer wanted. Rules of the image,
// of the user or of another program are never looked at, let alone changed.

const fwRulePrefix = "wei-agent-"

// legacyFwRulePrefix is the prefix before the product was called wei. A rule with it was made by the old agent
// for a port that was on its list, and is removed as soon as this agent has its own rule for the port or the
// port is no longer wanted (never one the agent has no record of).
const legacyFwRulePrefix = "incus-provision-agent-"

func legacyFwRuleName(r api.PortRule) string {
	return fmt.Sprintf("%s%s-%d", legacyFwRulePrefix, r.Protocol, r.Port)
}

// dropLegacyRule removes the old name's rule for a port, if there is one.
func dropLegacyRule(fw firewall, r api.PortRule) {
	name := legacyFwRuleName(r)
	if has, err := fw.Has(name); err == nil && has {
		_ = fw.Remove(name)
	}
}

// fwRuleName is the name of the rule for a port: no spaces, so that it needs no
// quoting on a command line. It is built from validated numbers and a fixed
// word, never from anything else.
func fwRuleName(r api.PortRule) string {
	return fmt.Sprintf("%s%s-%d", fwRulePrefix, r.Protocol, r.Port)
}

// ownFwRule reports whether a rule name has the form that fwRuleName makes.
func ownFwRule(name string) bool {
	rest, ok := strings.CutPrefix(name, fwRulePrefix)
	if !ok {
		return false
	}
	proto, port, ok := strings.Cut(rest, "-")
	if !ok || (proto != "tcp" && proto != "udp") || port == "" {
		return false
	}
	for _, c := range port {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// firewall is what the reconciliation needs from the system.
type firewall interface {
	Has(name string) (bool, error)
	Add(name string, r api.PortRule) error
	Remove(name string) error
}

// reconcileFirewall makes the rules the ones wanted. applied is what the agent
// opened before; the result is what it has opened now (to be kept for the next
// time), with a message for every rule that could not be made or removed.
func reconcileFirewall(fw firewall, want, applied []api.PortRule) (now []api.PortRule, problems []string) {
	for _, r := range want {
		name := fwRuleName(r)
		has, err := fw.Has(name)
		if err == nil && !has {
			err = fw.Add(name, r)
		}
		if err != nil {
			problems = append(problems, fmt.Sprintf("firewall: %s port %d: %v", r.Protocol, r.Port, err))
			if slices.Contains(applied, r) {
				now = append(now, r) // it may still be there; try again next time
			}
			continue
		}
		now = append(now, r)
		if slices.Contains(applied, r) {
			dropLegacyRule(fw, r)
		}
	}
	for _, r := range applied {
		if slices.Contains(want, r) {
			continue
		}
		dropLegacyRule(fw, r)
		name := fwRuleName(r)
		if !ownFwRule(name) {
			continue // not a name we make: never touch it
		}
		has, err := fw.Has(name)
		if err == nil && has {
			err = fw.Remove(name)
		}
		if err != nil {
			problems = append(problems, fmt.Sprintf("firewall: remove the rule for %s port %d: %v", r.Protocol, r.Port, err))
			now = append(now, r)
		}
	}
	return now, problems
}

// validateOpenPorts checks and orders the list the host sent.
func validateOpenPorts(in []api.PortRule) ([]api.PortRule, error) {
	if len(in) > 256 {
		return nil, fmt.Errorf("open_ports: at most 256 ports")
	}
	var out []api.PortRule
	for _, r := range in {
		if r.Port < 1 || r.Port > 65535 {
			return nil, fmt.Errorf("open_ports: port %d is not from 1 to 65535", r.Port)
		}
		if r.Protocol != "tcp" && r.Protocol != "udp" {
			return nil, fmt.Errorf("open_ports: protocol %q is not tcp or udp", r.Protocol)
		}
		if !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b api.PortRule) int {
		if a.Protocol != b.Protocol {
			return strings.Compare(a.Protocol, b.Protocol)
		}
		return a.Port - b.Port
	})
	return out, nil
}
