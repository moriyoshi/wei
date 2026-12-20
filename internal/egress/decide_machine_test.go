package egress

import (
	"errors"
	"testing"
	"time"
)

// Two machines asked the same question; "only this machine" names which one gets the rule.
func TestScopeMachineNamesTheMachineWhenSeveralAsked(t *testing.T) {
	ps, p, _ := testPending(t, Config{})
	ps.hold = func() time.Duration { return 10 * time.Second }
	a := ask(ps, q(t, "pypi.org", 443))
	other := q(t, "pypi.org", 443)
	other.Machine = "db"
	b := ask(ps, other)
	var w Pending
	for range 400 {
		if l := waitList(t, ps, 1); len(l[0].Machines) == 2 {
			w = l[0]
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(w.Machines) != 2 {
		t.Fatalf("one question for two machines: %+v", w)
	}
	// A machine that did not ask, and a name without the scope, are refused, naming the field, and decide nothing.
	var fe *FieldError
	if _, _, err := ps.Decide("e", w.ID, Answer{Decision: Allow, Scope: "machine", Machine: "other", By: "t"}); !errors.As(err, &fe) || fe.Field != "machine" {
		t.Errorf("a machine that did not ask: %v", err)
	}
	if _, _, err := ps.Decide("e", w.ID, Answer{Decision: Allow, Scope: "environment", Machine: "db", By: "t"}); !errors.As(err, &fe) || fe.Field != "machine" {
		t.Errorf("a machine with the wrong scope: %v", err)
	}
	if len(p.List("e")) != 0 {
		t.Fatalf("a refused answer made a rule: %+v", p.List("e"))
	}
	_, rules, err := ps.Decide("e", w.ID, Answer{Decision: Allow, Scope: "machine", Machine: "db", By: "t"})
	if err != nil || len(rules) != 1 || rules[0].Machine != "db" {
		t.Fatalf("one rule, for db: %+v %v", rules, err)
	}
	for _, ch := range []chan askResult{a, b} {
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatal("a connection was not released")
		}
	}
	if v := p.Evaluate(other); v.Outcome != Allowed {
		t.Errorf("db: %+v", v)
	}
	if v := p.Evaluate(q(t, "pypi.org", 443)); v.Outcome == Allowed {
		t.Errorf("web has no rule of its own: %+v", v)
	}
}

// An answer's `inspect` is not dropped on the way to the rule.
func TestADecisionKeepsInspect(t *testing.T) {
	ps, p, _ := testPending(t, Config{})
	ps.hold = func() time.Duration { return 10 * time.Second }
	ask(ps, q(t, "api.example", 443))
	w := waitList(t, ps, 1)[0]
	_, rules, err := ps.Decide("e", w.ID, Answer{Decision: Allow, Scope: "environment", By: "t", Rule: &Rule{Inspect: true}})
	if err != nil || len(rules) != 1 || !rules[0].Inspect {
		t.Fatalf("%+v %v", rules, err)
	}
	if l := p.List("e"); len(l) != 1 || !l[0].Inspect {
		t.Errorf("the saved rule: %+v", l)
	}
}

// "Forget my rules" removes what people made and nothing else: the rules of the Vagrantfile stay, and so do the byte rates (the
// machine's spec and the daemon's limit), the muting and the other environments.
func TestForgetPersonalLeavesSpecRulesAndRates(t *testing.T) {
	p, _ := testPolicy(t, Config{Limits: Limits{BytesPerSecond: 4096}})
	mine := func(env, host string, source string) {
		t.Helper()
		if _, err := p.Add(Rule{Env: env, Action: Allow, Host: host, Source: source}, "test"); err != nil {
			t.Fatal(err)
		}
	}
	mine("e", "mine.example.org", SourcePerson)
	mine("e", "daemon.example.org", SourceDaemon)
	mine("other", "mine.example.org", SourcePerson)
	if problems := p.SyncSpec("e", "", []Rule{{Env: "e", Action: Allow, Host: "spec.example.org", Source: SourceSpec}}); len(problems) > 0 {
		t.Fatal(problems)
	}
	p.SyncRates("e", map[string]int64{"web": 2048})
	if got := p.Rate("e", "web"); got != 2048 {
		t.Fatalf("the spec's rate is %d", got)
	}
	if n := p.ForgetPersonal("e"); n != 2 {
		t.Fatalf("forgot %d rules, want the person's and the daemon's", n)
	}
	var left []string
	for _, r := range p.List("e") {
		left = append(left, r.Host+"/"+r.Source)
	}
	if len(left) != 1 || left[0] != "spec.example.org/"+SourceSpec {
		t.Fatalf("what is left of e: %v", left)
	}
	if len(p.List("other")) != 1 {
		t.Fatal("another environment lost its rule")
	}
	if got := p.Rate("e", "web"); got != 2048 {
		t.Fatalf("the spec's rate went with the rules: %d", got)
	}
	if got := p.Rate("e", "db"); got != 4096 {
		t.Fatalf("the daemon's limit went with the rules: %d", got)
	}
}
