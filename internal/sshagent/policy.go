package sshagent

import (
	"fmt"
	"sort"
	"strings"

	provapi "github.com/moriyoshi/wei/api"
)

// Policy is a machine's policy in the form the filter uses.
type Policy struct {
	Enabled bool
	// Keys are fingerprints; empty means every key.
	Keys map[string]bool
	// Hosts are the resolved entries; empty (and !HostsSet) means no restriction.
	Hosts []HostEntry
	// HostsSet says that `hosts` was given: a restriction that resolved to no key at all refuses every signature (it never turns
	// into "no restriction").
	HostsSet bool
	Confirm  string
	Source   string
	// Problems are the entries that could not be used.
	Problems []string
}

// Limits of a policy.
const (
	MaxPolicyKeys  = 256
	MaxPolicyHosts = 128
)

// ParsePolicy compiles a policy. fatal errors name the field (keys[2], hosts[0], confirm, source); what resolves to nothing is a
// problem, kept in the result, because it only takes access away.
func ParsePolicy(p provapi.SSHAgentPolicy, kh KnownHosts) (pol Policy, problems []error) {
	pol = Policy{Enabled: p.Enabled, Confirm: p.Confirm, Source: p.Source}
	if pol.Confirm == "" {
		pol.Confirm = provapi.SSHAgentConfirmEach
	}
	if pol.Source == "" {
		pol.Source = provapi.SSHAgentSourceAny
	}
	switch pol.Confirm {
	case provapi.SSHAgentConfirmEach, provapi.SSHAgentConfirmNever:
	default:
		problems = append(problems, fmt.Errorf("confirm: %q is not each or never", p.Confirm))
	}
	switch pol.Source {
	case provapi.SSHAgentSourceAny, provapi.SSHAgentSourceCLI, provapi.SSHAgentSourceDaemon:
	default:
		problems = append(problems, fmt.Errorf("source: %q is not any, cli or daemon", p.Source))
	}
	if len(p.Keys) > MaxPolicyKeys {
		problems = append(problems, fmt.Errorf("keys: at most %d", MaxPolicyKeys))
	}
	for i, k := range p.Keys {
		if !ValidFingerprint(k) {
			problems = append(problems, fmt.Errorf("keys[%d]: %q is not a SHA256 fingerprint (SHA256: and 43 characters, as `ssh-keygen -l` prints it)", i, k))
			continue
		}
		if pol.Keys == nil {
			pol.Keys = map[string]bool{}
		}
		pol.Keys[k] = true
	}
	if len(p.Hosts) > MaxPolicyHosts {
		problems = append(problems, fmt.Errorf("hosts: at most %d", MaxPolicyHosts))
	}
	for i, h := range p.Hosts {
		pol.HostsSet = true
		e, err := ParseHostEntry(h, kh)
		if err != nil {
			problems = append(problems, fmt.Errorf("hosts[%d]: %v", i, err))
			continue
		}
		pol.Hosts = append(pol.Hosts, e)
	}
	for _, e := range problems {
		pol.Problems = append(pol.Problems, e.Error())
	}
	return pol, problems
}

// KeyAllowed says whether the machine may list and sign with the key.
func (p *Policy) KeyAllowed(fp string) bool { return p.Keys == nil || p.Keys[fp] }

// HostNames returns the names of the entries that give the host key, and whether any does.
func (p *Policy) HostNames(fp string) ([]string, bool) {
	var names []string
	ok := false
	for _, e := range p.Hosts {
		if contains(e.Fingerprints, fp) {
			ok = true
			names = append(names, e.Names...)
		}
	}
	sort.Strings(names)
	return dedup(names), ok
}

func dedup(l []string) []string {
	var out []string
	for i, s := range l {
		if i == 0 || s != l[i-1] {
			out = append(out, s)
		}
	}
	return out
}

// Resolved lists the entries for the API.
func (p *Policy) Resolved() []provapi.SSHAgentHost {
	var out []provapi.SSHAgentHost
	for _, e := range p.Hosts {
		out = append(out, provapi.SSHAgentHost{Names: e.Names, Fingerprints: e.Fingerprints})
	}
	return out
}

// Normalize fills the defaults of an API policy, for storing and showing.
func Normalize(p provapi.SSHAgentPolicy) provapi.SSHAgentPolicy {
	if p.Confirm == "" {
		p.Confirm = provapi.SSHAgentConfirmEach
	}
	if p.Source == "" {
		p.Source = provapi.SSHAgentSourceAny
	}
	for i, k := range p.Keys {
		p.Keys[i] = strings.TrimSpace(k)
	}
	return p
}

// PolicyOfSpec is the policy a spec asks for: forward_agent turns it on, `agent` says how.
func PolicyOfSpec(forward bool, a *provapi.SSHAgentSpec) provapi.SSHAgentPolicy {
	p := provapi.SSHAgentPolicy{Enabled: forward}
	if a != nil {
		p.Keys, p.Hosts, p.Confirm, p.Source = a.Keys, a.Hosts, a.Confirm, a.Source
	}
	return Normalize(p)
}
