package egress

import (
	"testing"

	provapi "github.com/moriyoshi/wei/api"
)

// The destinations of a catalog build are the daemon's own rules for a machine: what they list is allowed, everything else is
// refused without a question, and a new set replaces the old.
func TestSyncDaemonGivesTheListedDestinationsAndNothingElse(t *testing.T) {
	p, _ := testPolicy(t, Config{})
	p.SetAsk("catalog-build", "base", false)
	rule := func(host string, ports ...int) Rule { return Rule{Action: Allow, Host: host, Ports: ports} }
	if probs := p.SyncDaemon("catalog-build", "base", []Rule{rule("deb.debian.org", 80, 443)}); len(probs) > 0 {
		t.Fatal(probs)
	}
	ask := func(host string, port int) Verdict {
		return p.Evaluate(Query{Env: "catalog-build", Machine: "base", Target: tgt(t, host, port), Proto: "tcp", Ask: p.Asks("catalog-build", "base")})
	}
	if v := ask("deb.debian.org", 443); v.Outcome != Allowed {
		t.Errorf("a listed destination: %+v", v)
	}
	if v := ask("deb.debian.org", 22); v.Outcome == Allowed || v.Outcome == Asked {
		t.Errorf("a listed host on another port: %+v", v)
	}
	if v := ask("example.org", 443); v.Outcome == Allowed || v.Outcome == Asked {
		t.Errorf("an unlisted host must be refused without a question: %+v", v)
	}
	// Another machine is not affected.
	if v := p.Evaluate(Query{Env: "catalog-build", Machine: "other", Target: tgt(t, "deb.debian.org", 443), Proto: "tcp", Ask: true}); v.Outcome == Allowed {
		t.Errorf("the rules of one machine reached another: %+v", v)
	}
	// A set replaces the set: nothing is allowed after an empty one.
	if probs := p.SyncDaemon("catalog-build", "base", nil); len(probs) > 0 {
		t.Fatal(probs)
	}
	if v := ask("deb.debian.org", 443); v.Outcome == Allowed {
		t.Errorf("a rule outlived its set: %+v", v)
	}
	for _, r := range p.List("catalog-build") {
		t.Errorf("a rule is left: %+v", r)
	}
}

// A destination the daemon's cap forbids is reported, so that the build fails naming it, and is not allowed.
func TestSyncDaemonReportsWhatTheCapRefuses(t *testing.T) {
	p, _ := testPolicy(t, Config{Cap: Cap{Deny: []string{"deb.debian.org"}}})
	probs := p.SyncDaemon("catalog-build", "base", []Rule{{Action: Allow, Host: "deb.debian.org", Ports: []int{443}}, {Action: Allow, Host: "github.com", Ports: []int{443}}})
	if len(probs) != 1 {
		t.Fatalf("%v", probs)
	}
	if rs := p.List("catalog-build"); len(rs) != 1 || rs[0].Host != "github.com" || rs[0].Source != SourceDaemon || rs[0].CreatedBy != "catalog" {
		t.Errorf("%+v", rs)
	}
}

// A rule of the daemon is not a rule of a Vagrantfile: the setting that decides what a Vagrantfile's rules do (egress.spec_rules)
// has no say, and a Vagrantfile's sync leaves it alone.
func TestSyncDaemonRulesSurviveASyncOfTheSpec(t *testing.T) {
	p, _ := testPolicy(t, Config{})
	p.SyncDaemon("e", "web", []Rule{{Action: Allow, Host: "deb.debian.org", Ports: []int{80}}})
	p.SyncSpec("e", "web", nil)
	if rs := p.List("e"); len(rs) != 1 || rs[0].Source != SourceDaemon {
		t.Errorf("%+v", rs)
	}
	_ = provapi.EgressRuleSpec{}
}
