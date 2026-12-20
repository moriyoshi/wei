package gossippolicy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// Digest names a remote's spec: confirming a proposal says it back, so that what a person applies is what was shown. It covers everything of the spec
// and nothing else (never a credential: a spec has none).
func Digest(s api.GossipRemoteSpec) string {
	b, _ := json.Marshal(normal(s))
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:16]
}

// normal fills what a spec leaves to the default, so that a spec that says it and one that does not have one digest and compare the same.
func normal(s api.GossipRemoteSpec) api.GossipRemoteSpec {
	s.Committer = nil // (who the commits go out as is a person's; a proposal has none, and it is never a thing that loosens)
	s.URL = strings.TrimRight(s.URL, "/")
	f := api.GossipFetchSettings{}
	if s.Fetch != nil {
		f = *s.Fetch
	}
	if f.Enabled && f.EverySeconds == 0 {
		f.EverySeconds = 3600
	}
	s.Fetch = &f
	rules := make([]api.GossipPushRule, len(s.Push))
	for i, r := range s.Push {
		if r.Action == "" {
			r.Action = api.GossipActionAsk
		}
		if r.Override == "" {
			r.Override = api.GossipOverrideNever
		}
		rules[i] = r
	}
	s.Push = rules
	return s
}

// Compare says how a proposed spec differs from the accepted one: the change (api.GossipChangeSame, Tighter, Looser; "new" is for the caller, which has
// no accepted spec) and, for each difference, a sentence. It is conservative: a change that is not clearly narrower is looser, and a looser change is
// never applied without a person.
//
// The new spec is tighter when the address is the same, it fetches no more often, and it has the same rules in the same places, each of which does no
// more than before: the same action or a lower one (deny, ask, allow), limits no wider, a rate no higher, `protected: allow` kept or dropped, an override
// that was not allowed still not allowed. Anything else (a rule added, removed, moved or matching differently, a signing change) is looser: a person
// reads it.
func Compare(old, new api.GossipRemoteSpec) (change string, changes []string) {
	o, n := normal(old), normal(new)
	if reflect.DeepEqual(o, n) {
		return api.GossipChangeSame, nil
	}
	tighter := true
	say := func(loose bool, f string, a ...any) {
		changes = append(changes, fmt.Sprintf(f, a...))
		if loose {
			tighter = false
		}
	}
	if o.URL != n.URL {
		say(true, "the address changes from %s to %s (the credential does not follow it)", o.URL, n.URL)
	}
	switch {
	case !o.Fetch.Enabled && n.Fetch.Enabled:
		say(true, "fetching by itself is turned on (every %d seconds)", n.Fetch.EverySeconds)
	case o.Fetch.Enabled && !n.Fetch.Enabled:
		say(false, "fetching by itself is turned off")
	case o.Fetch.Enabled && n.Fetch.EverySeconds < o.Fetch.EverySeconds:
		say(true, "it fetches every %d seconds instead of every %d", n.Fetch.EverySeconds, o.Fetch.EverySeconds)
	case o.Fetch.Enabled && n.Fetch.EverySeconds > o.Fetch.EverySeconds:
		say(false, "it fetches every %d seconds instead of every %d", n.Fetch.EverySeconds, o.Fetch.EverySeconds)
	}
	if len(o.Push) != len(n.Push) {
		say(true, "the push policy has %d rule(s) instead of %d", len(n.Push), len(o.Push))
	} else {
		for i := range o.Push {
			if reflect.DeepEqual(o.Push[i], n.Push[i]) {
				continue
			}
			if looser := ruleLooser(o.Push[i], n.Push[i]); looser != "" {
				say(true, "push rule %d: %s", i+1, looser)
			} else {
				say(false, "push rule %d is narrower", i+1)
			}
		}
	}
	if tighter {
		return api.GossipChangeTighter, changes
	}
	return api.GossipChangeLooser, changes
}

func rank(a string) int {
	switch a {
	case api.GossipActionDeny:
		return 0
	case api.GossipActionAllow:
		return 2
	}
	return 1
}

// ruleLooser says what in a rule lets more go than in the rule it replaces ("" when nothing does).
func ruleLooser(o, n api.GossipPushRule) string {
	switch {
	case o.From != n.From || o.Machine != n.Machine || o.Label != n.Label || o.Kind != n.Kind || o.To != n.To:
		return "it matches other pushes"
	case n.Action != api.GossipActionDeny && (o.Sign != n.Sign || o.Key != n.Key): // (a rule that denies signs nothing)
		return "it signs another way"
	case rank(n.Action) > rank(o.Action):
		return fmt.Sprintf("the action goes from %s to %s", o.Action, n.Action)
	case n.Protected == api.GossipActionAllow && o.Protected != api.GossipActionAllow:
		return "it decides for protected branches"
	case n.Override == api.GossipOverrideAllowed && o.Override != api.GossipOverrideAllowed:
		return "a person may choose another way to sign at the card"
	case n.Action == api.GossipActionAllow && (n.Rate > o.Rate && o.Rate > 0 || n.Rate == 0 && o.Rate > 0):
		return "it lets more pushes go an hour"
	case wider(o.Where.Commits, n.Where.Commits) || wider(o.Where.Files, n.Where.Files) || wider64(o.Where.Bytes, n.Where.Bytes) || o.Where.FF && !n.Where.FF:
		return "its limits are wider"
	}
	return ""
}

// wider says whether a limit (0 is no limit) grew.
func wider(o, n int) bool { return o > 0 && (n == 0 || n > o) }

func wider64(o, n int64) bool { return o > 0 && (n == 0 || n > o) }

// Describe is the one-line text of a spec's push policy for a card or a log line.
func Describe(rules []api.GossipPushRule) string {
	if len(rules) == 0 {
		return "no rules: every push asks"
	}
	var parts []string
	for _, r := range rules {
		parts = append(parts, r.Action)
	}
	return fmt.Sprintf("%d rule(s): %s", len(rules), strings.Join(slices.Compact(parts), ", "))
}
