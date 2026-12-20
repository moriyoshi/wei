// Package gossippolicy judges what a remote's push policy says of a push, and how a changed remote differs from the accepted one
// (.agents/docs/design/gossip.md, "Upstream remotes and their policies"). Both are pure functions: no clock, no file, no network. The rules are
// api.GossipPushRule; a person sets them, the Vagrantfile proposes them, and nothing here decides who may.
package gossippolicy

import (
	"fmt"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// Push is what the policy is asked about: one push of one machine's ref to one branch of the remote.
type Push struct {
	// Machine is the machine whose ref goes, Ref the ref as the machine names it (`refs/heads/feature/x`, `feature/x`, `refs/wip/x`).
	Machine string
	Ref     string
	// To is the remote's branch (`wei/x`, `main`) or a full tag ref (`refs/tags/v1`).
	To string
	// Kind is commits (the default), snapshot or notes.
	Kind string
	// Labels are the machine's labels (`ai`).
	Labels []string
	// Commits, Files and Bytes are the size of what goes; zero is unknown and then meets no limit (the preview fills them in before a push).
	Commits, Files int
	Bytes          int64
	// FastForward says that the push only adds commits to the remote's branch.
	FastForward bool
	// Flagged: the preview found something that looks like a secret.
	Flagged bool
	// Recent is how many pushes the deciding rule let go in the last hour.
	Recent int
	// DefaultBranch is the remote's default branch (`main`); "" when it is not known, and then main and master are taken as default branches.
	DefaultBranch string
}

// Decision is api.GossipPolicyDecision.
type Decision = api.GossipPolicyDecision

// ProtectedBranch says whether a push to the branch always asks (unless the rule that matched says `protected: allow`): the remote's default branch,
// `release/*`, and any tag. (The Gossip design's question 6, recommended: yes.)
func ProtectedBranch(to, defaultBranch string) bool {
	b := strings.TrimPrefix(to, "refs/heads/")
	switch {
	case strings.HasPrefix(to, "refs/tags/"), strings.HasPrefix(b, "tags/"):
		return true
	case strings.HasPrefix(b, "release/"), b == "release":
		return true
	case defaultBranch != "":
		return b == strings.TrimPrefix(defaultBranch, "refs/heads/")
	}
	return b == "main" || b == "master"
}

// Decide says what the policy does with a push. The first rule that matches decides; with none the answer is `ask`. A rule matches when every field it
// sets matches the push and the push is within its `where` limits (a push that is over a limit is not the rule's: a later rule, or the default, decides),
// and an `allow` rule only matches a fast-forward. Three things turn an `allow` into an `ask` and nothing turns an `ask` or `deny` into an `allow`: a
// protected branch (unless the rule says `protected: allow`), a flagged secret, and a rule that has let its rate go in the last hour.
func Decide(rules []api.GossipPushRule, p Push) Decision {
	kind := p.Kind
	if kind == "" {
		kind = api.GossipKindCommits
	}
	protected := ProtectedBranch(p.To, p.DefaultBranch)
	for i, r := range rules {
		if !matches(r, p, kind) {
			continue
		}
		// An action that is not allow or deny asks (the API refuses any other word; a rule that came by another way is read the safe way).
		action := r.Action
		if action != api.GossipActionAllow && action != api.GossipActionDeny {
			action = api.GossipActionAsk
		}
		d := Decision{Action: action, Rule: i, Sign: r.Sign, Key: r.Key, Override: r.Override == api.GossipOverrideAllowed, Protected: protected,
			Reason: fmt.Sprintf("rule %d says %s", i+1, action)}
		if action == api.GossipActionAllow {
			switch {
			case protected && r.Protected != api.GossipActionAllow:
				d.Action, d.Reason = api.GossipActionAsk, fmt.Sprintf("rule %d allows it, and %s is a protected branch (a rule lets a push to one go with `protected: allow`)", i+1, p.To)
			case p.Flagged:
				d.Action, d.Reason = api.GossipActionAsk, fmt.Sprintf("rule %d allows it, and the push has something that looks like a secret", i+1)
			case r.Rate > 0 && p.Recent >= r.Rate:
				d.Action, d.Reason = api.GossipActionAsk, fmt.Sprintf("rule %d allows %d push(es) an hour and they have gone", i+1, r.Rate)
			}
		}
		if d.Action == api.GossipActionDeny {
			d.Override = false
		}
		return d
	}
	return Decision{Action: api.GossipActionAsk, Rule: -1, Protected: protected, Reason: "no rule matches: a person is asked"}
}

func matches(r api.GossipPushRule, p Push, kind string) bool {
	if r.Kind != "" && r.Kind != kind {
		return false
	}
	if r.Machine != "" && !Glob(r.Machine, p.Machine) {
		return false
	}
	if r.Label != "" {
		found := false
		for _, l := range p.Labels {
			if Glob(r.Label, l) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	if r.From != "" && !Glob(r.From, p.Machine+"/"+short(p.Ref)) {
		return false
	}
	if r.To != "" && !Glob(r.To, strings.TrimPrefix(p.To, "refs/heads/")) {
		return false
	}
	w := r.Where
	if w.Commits > 0 && p.Commits > w.Commits || w.Files > 0 && p.Files > w.Files || w.Bytes > 0 && p.Bytes > w.Bytes {
		return false
	}
	if (w.FF || r.Action == api.GossipActionAllow) && !p.FastForward {
		return false
	}
	return true
}

// short is a ref as a rule names it: `feature/x` for a branch, `wip/x` for a work-in-progress ref.
func short(ref string) string {
	ref = strings.TrimPrefix(ref, "refs/")
	return strings.TrimPrefix(ref, "heads/")
}

// Glob matches s against a pattern in which `*` is any run of characters (the `/` too: `wei/*` is `wei/a/b`) and `?` is one character that is not `/`.
// Nothing else is special. It takes time linear in the sizes (no backtracking blow-up).
func Glob(pattern, s string) bool {
	p, i := 0, 0
	star, mark := -1, 0
	for i < len(s) {
		switch {
		case p < len(pattern) && pattern[p] == '*':
			star, mark = p, i
			p++
		case p < len(pattern) && (pattern[p] == s[i] && pattern[p] != '?' || pattern[p] == '?' && s[i] != '/'):
			p++
			i++
		case star >= 0:
			p = star + 1
			mark++
			i = mark
		default:
			return false
		}
	}
	for p < len(pattern) && pattern[p] == '*' {
		p++
	}
	return p == len(pattern)
}
