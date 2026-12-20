package egress

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/egress/dest"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)} }
func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *clock) add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

func testPolicy(t *testing.T, cfg Config) (*Policy, *clock) {
	t.Helper()
	cfg.Enabled, cfg.Ask = true, true
	clk := newClock()
	ref := NewRefuserWith(func() []netip.Prefix { return []netip.Prefix{netip.MustParsePrefix("203.0.114.7/32")} })
	p, err := OpenPolicy("", cfg, ref, clk.now)
	if err != nil {
		t.Fatal(err)
	}
	return p, clk
}

func tgt(t *testing.T, host string, port int) dest.Target {
	t.Helper()
	x, err := dest.ParseTarget(host, port)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func q(t *testing.T, host string, port int) Query {
	return Query{Env: "e", Machine: "web", Target: tgt(t, host, port), Proto: "tcp", Ask: true}
}

func add(t *testing.T, p *Policy, r Rule) Rule {
	t.Helper()
	r.Env = "e"
	got, err := p.Add(r, "test")
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// The order of the design: never reachable, the cap, deny rules, allow rules, the question.
func TestEvaluationOrder(t *testing.T) {
	p, _ := testPolicy(t, Config{Cap: Cap{Deny: []string{"blocked.example"}, Ports: []int{80, 443}}})
	if v := p.Evaluate(q(t, "pypi.org", 443)); v.Outcome != Asked {
		t.Fatalf("nothing says: %+v", v)
	}
	add(t, p, Rule{Action: Allow, Host: "*.example", Ports: []int{80, 443}})
	add(t, p, Rule{Action: Deny, Host: "bad.example"})
	if v := p.Evaluate(q(t, "ok.example", 443)); v.Outcome != Allowed {
		t.Errorf("allowed by *.example: %+v", v)
	}
	if v := p.Evaluate(q(t, "bad.example", 443)); v.Outcome != Denied {
		t.Errorf("deny beats allow: %+v", v)
	}
	// the cap beats an allow rule: another port, and the denied name
	if v := p.Evaluate(q(t, "ok.example", 8080)); v.Outcome != Denied {
		t.Errorf("port outside the cap: %+v", v)
	}
	if v := p.Evaluate(q(t, "blocked.example", 443)); v.Outcome != Denied {
		t.Errorf("name denied by the cap: %+v", v)
	}
	// what is never reachable beats everything, `*` included
	add(t, p, Rule{Action: Allow, Host: "*", Ports: []int{80, 443}})
	for _, c := range []struct {
		host string
		port int
	}{{"10.0.0.1", 443}, {"127.0.0.1", 80}, {"169.254.169.254", 80}, {"203.0.114.7", 443}, {"localhost", 80}, {"printer.local", 80}, {"[::1]", 80}} {
		if v := p.Evaluate(q(t, c.host, c.port)); v.Outcome != Refused {
			t.Errorf("%s:%d: %+v", c.host, c.port, v)
		}
	}
	if v := p.Evaluate(q(t, "8.8.8.8", 443)); v.Outcome != Allowed {
		t.Errorf("* allows the public internet: %+v", v)
	}
}

func TestAskSettings(t *testing.T) {
	p, _ := testPolicy(t, Config{})
	qq := q(t, "pypi.org", 443)
	qq.Ask = false
	if v := p.Evaluate(qq); v.Outcome != Denied {
		t.Errorf("the machine says nobody is asked: %+v", v)
	}
	p2, _ := testPolicy(t, Config{})
	p2.cfg.Ask = false
	if v := p2.Evaluate(q(t, "pypi.org", 443)); v.Outcome != Denied {
		t.Errorf("the daemon says nobody is asked: %+v", v)
	}
	p3, _ := testPolicy(t, Config{})
	p3.cfg.Enabled = false
	if v := p3.Evaluate(q(t, "pypi.org", 443)); v.Outcome != Denied {
		t.Errorf("off: %+v", v)
	}
}

func TestRulesOfAMachineAndOfEverybody(t *testing.T) {
	p, _ := testPolicy(t, Config{})
	add(t, p, Rule{Action: Allow, Host: "only-web.example", Machine: "web"})
	other := q(t, "only-web.example", 443)
	other.Machine = "db"
	if v := p.Evaluate(other); v.Outcome != Asked {
		t.Errorf("another machine: %+v", v)
	}
	if v := p.Evaluate(q(t, "only-web.example", 443)); v.Outcome != Allowed {
		t.Errorf("the machine: %+v", v)
	}
	otherEnv := q(t, "only-web.example", 443)
	otherEnv.Env = "other"
	if v := p.Evaluate(otherEnv); v.Outcome != Asked {
		t.Errorf("another environment: %+v", v)
	}
}

func TestRuleValidationAndRefusals(t *testing.T) {
	p, _ := testPolicy(t, Config{Cap: Cap{Allow: []string{"*.example.org", "8.8.8.0/24"}, MaxRulesPerEnv: 3}})
	for _, h := range []string{"10.0.0.0/8", "127.0.0.1", "169.254.169.254", "fe80::/10", "localhost", "*.localhost", "x.local", "*.internal", "203.0.114.7"} {
		_, err := p.Add(Rule{Env: "e", Action: Allow, Host: h}, "t")
		var re *RefusedError
		if !errors.As(err, &re) || re.Code != CodeRefusedDestination {
			t.Errorf("%s: %v", h, err)
		}
	}
	for _, h := range []string{"evil.test", "9.9.9.9", "*"} {
		_, err := p.Add(Rule{Env: "e", Action: Allow, Host: h}, "t")
		var re *RefusedError
		if !errors.As(err, &re) || re.Code != CodeCap {
			t.Errorf("%s: %v", h, err)
		}
	}
	for _, r := range []Rule{{Host: "a.example.org", Action: "maybe"}, {Host: "a.example.org", Ports: []int{0}}, {Host: "a.example.org", Protocol: "gopher"},
		{Host: "a.example.org", Methods: []string{"get"}}, {Host: "a.example.org", PathPrefixes: []string{"/a/../b"}, Protocol: "http"},
		{Host: "a.example.org", Protocol: "tls", Methods: []string{"GET"}}, {Host: "a.example.org", During: "provision", UntilStop: true}, {Host: "a b"}} {
		r.Env = "e"
		if r.Action == "" {
			r.Action = Allow
		}
		_, err := p.Add(r, "t")
		var fe *FieldError
		if !errors.As(err, &fe) {
			t.Errorf("%+v: %v", r, err)
		}
	}
	for i := range 3 {
		add(t, p, Rule{Action: Allow, Host: "a.example.org", Ports: []int{443 + i}})
	}
	_, err := p.Add(Rule{Env: "e", Action: Allow, Host: "b.example.org"}, "t")
	var re *RefusedError
	if !errors.As(err, &re) || re.Code != CodeTooManyRules {
		t.Errorf("too many: %v", err)
	}
	// The same rule again is the rule that is there.
	if r, err := p.Add(Rule{Env: "e", Action: Allow, Host: "a.example.org", Ports: []int{443}}, "t"); err != nil || len(p.List("e")) != 3 || r.ID == "" {
		t.Errorf("again: %v %d", err, len(p.List("e")))
	}
}

// Rules that were saved when the cap was wider are inactive, not enforced half.
func TestCapChangesDeactivateRules(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "egress.json")
	clk := newClock()
	ref := NewRefuserWith(func() []netip.Prefix { return nil })
	p, err := OpenPolicy(path, Config{Enabled: true, Ask: true}, ref, clk.now)
	if err != nil {
		t.Fatal(err)
	}
	add(t, p, Rule{Action: Allow, Host: "pypi.org"})
	add(t, p, Rule{Action: Allow, Host: "evil.test"})
	p.Flush()
	p2, err := OpenPolicy(path, Config{Enabled: true, Ask: true, Cap: Cap{Allow: []string{"pypi.org"}}}, ref, clk.now)
	if err != nil {
		t.Fatal(err)
	}
	if v := p2.Evaluate(q(t, "pypi.org", 443)); v.Outcome != Allowed {
		t.Errorf("inside the cap: %+v", v)
	}
	if v := p2.Evaluate(q(t, "evil.test", 443)); v.Outcome == Allowed {
		t.Errorf("outside the cap: %+v", v)
	}
	var capped int
	for _, r := range p2.List("e") {
		if strings.HasPrefix(p2.RuleState(r), "capped") {
			capped++
		}
	}
	if capped != 1 {
		t.Errorf("%d capped", capped)
	}
}

func TestSpecRulesModes(t *testing.T) {
	for mode, want := range map[string]Outcome{SpecHonor: Allowed, SpecPropose: Asked, SpecIgnore: Asked} {
		p, _ := testPolicy(t, Config{SpecRules: mode})
		if probs := p.SyncSpec("e", "web", []Rule{{Action: Allow, Host: "pypi.org", Ports: []int{443}}}); len(probs) != 0 {
			t.Fatal(probs)
		}
		if v := p.Evaluate(q(t, "pypi.org", 443)); v.Outcome != want {
			t.Errorf("%s: %+v", mode, v)
		}
		// a spec deny rule is honoured in every mode
		p.SyncSpec("e", "web", []Rule{{Action: Allow, Host: "pypi.org"}, {Action: Deny, Host: "pypi.org", Ports: []int{80}}})
		if v := p.Evaluate(q(t, "pypi.org", 80)); v.Outcome != Denied {
			t.Errorf("%s deny: %+v", mode, v)
		}
		if mode == SpecPropose {
			if n := p.Adopt("e", "web"); n != 1 {
				t.Errorf("adopted %d", n)
			}
			if v := p.Evaluate(q(t, "pypi.org", 443)); v.Outcome != Allowed {
				t.Errorf("after adopting: %+v", v)
			}
		}
	}
}

func TestSpecRulesAreReplacedAsASetAndKeepTheirIdentity(t *testing.T) {
	p, _ := testPolicy(t, Config{Cap: Cap{Allow: []string{"*.example.org"}}})
	probs := p.SyncSpec("e", "web", []Rule{{Action: Allow, Host: "a.example.org", Ports: []int{443}}, {Action: Allow, Host: "outside.test"}, {Action: Allow, Host: "10.0.0.1"}})
	if len(probs) != 2 {
		t.Fatalf("problems: %v", probs)
	}
	first := p.List("e")
	if len(first) != 1 {
		t.Fatalf("%+v", first)
	}
	p.Hit(first[0].ID)
	p.SyncSpec("e", "web", []Rule{{Action: Allow, Host: "a.example.org", Ports: []int{443}}, {Action: Allow, Host: "b.example.org"}})
	now := p.List("e")
	if len(now) != 2 {
		t.Fatalf("%+v", now)
	}
	for _, r := range now {
		if r.Host == "a.example.org" && (r.ID != first[0].ID || r.Hits != 1) {
			t.Errorf("the rule lost its identity: %+v", r)
		}
	}
	// a person's rule is not touched, and a spec rule can't be deleted or edited through the person's routes
	add(t, p, Rule{Action: Allow, Host: "mine.example.org"})
	p.SyncSpec("e", "web", nil)
	left := p.List("e")
	if len(left) != 1 || left[0].Host != "mine.example.org" {
		t.Errorf("%+v", left)
	}
	p.SyncSpec("e", "web", []Rule{{Action: Allow, Host: "c.example.org"}})
	var spec Rule
	for _, r := range p.List("e") {
		if r.Source == SourceSpec {
			spec = r
		}
	}
	if _, err := p.Delete("e", spec.ID); err == nil {
		t.Error("a spec rule was deleted")
	} else {
		var re *RefusedError
		if !errors.As(err, &re) || re.Code != CodeRuleFromSpec {
			t.Errorf("%v", err)
		}
	}
	if _, err := p.Update("e", spec.ID, func(r *Rule) { r.Host = "x.example.org" }); err == nil {
		t.Error("a spec rule was changed")
	}
}

func TestTimeBoxes(t *testing.T) {
	p, clk := testPolicy(t, Config{})
	add(t, p, Rule{Action: Allow, Host: "during.example", During: "provision"})
	add(t, p, Rule{Action: Allow, Host: "until.example", UntilStop: true})
	add(t, p, Rule{Action: Allow, Host: "short.example", Expires: clk.now().Add(time.Minute)})
	qa := func(host string, prov bool) Outcome {
		x := q(t, host, 443)
		x.Provisioning = prov
		return p.Evaluate(x).Outcome
	}
	if qa("during.example", false) == Allowed || qa("during.example", true) != Allowed {
		t.Error("during provision")
	}
	if qa("until.example", false) != Allowed {
		t.Error("until stop")
	}
	if n := p.MachineStopped("e", "web"); n != 1 || qa("until.example", false) == Allowed {
		t.Errorf("after the stop (%d)", n)
	}
	if qa("short.example", false) != Allowed {
		t.Error("before it ends")
	}
	clk.add(2 * time.Minute)
	if qa("short.example", false) == Allowed {
		t.Error("after it ends")
	}
}

func TestAddressTargetsAreMatchedByTheNamesTheMachineLookedUp(t *testing.T) {
	p, _ := testPolicy(t, Config{})
	add(t, p, Rule{Action: Allow, Host: "pypi.org"})
	add(t, p, Rule{Action: Allow, Host: "8.8.4.0/24", Ports: []int{53}})
	x := q(t, "151.101.0.223", 443)
	if v := p.Evaluate(x); v.Outcome != Asked {
		t.Fatalf("no lookup: %+v", v)
	}
	x.Names = []string{"pypi.org"}
	if v := p.Evaluate(x); v.Outcome != Allowed {
		t.Errorf("looked up as pypi.org: %+v", v)
	}
	if v := p.Evaluate(q(t, "8.8.4.4", 53)); v.Outcome != Allowed {
		t.Errorf("cidr: %+v", v)
	}
	if v := p.Evaluate(q(t, "8.8.4.4", 443)); v.Outcome == Allowed {
		t.Errorf("cidr, another port: %+v", v)
	}
	// A rule for an address is not matched by a name that happens to resolve to it: the name is what was asked.
	if v := p.Evaluate(q(t, "dns.example", 53)); v.Outcome == Allowed {
		t.Errorf("a name against an address rule: %+v", v)
	}
}

func TestPersistence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state", "egress.json")
	clk := newClock()
	ref := NewRefuserWith(func() []netip.Prefix { return nil })
	p, err := OpenPolicy(path, Config{Enabled: true, Ask: true}, ref, clk.now)
	if err != nil {
		t.Fatal(err)
	}
	r := add(t, p, Rule{Action: Allow, Host: "pypi.org", Ports: []int{443}, Protocol: "tls"})
	p.SetAsk("e", "ci", false)
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", fi, err)
	}
	p2, err := OpenPolicy(path, Config{Enabled: true, Ask: true}, ref, clk.now)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := p2.Get("e", r.ID)
	if !ok || got.Host != "pypi.org" || got.Protocol != "tls" || p2.Asks("e", "ci") || !p2.Asks("e", "web") {
		t.Fatalf("%+v %v", got, ok)
	}
	if v := p2.Evaluate(q(t, "pypi.org", 443)); v.Outcome != Allowed {
		t.Errorf("%+v", v)
	}
	// A file that can't be read is kept aside, and the feature starts with no rules.
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	p3, err := OpenPolicy(path, Config{Enabled: true, Ask: true}, ref, clk.now)
	if p3 == nil || err == nil {
		t.Fatalf("%v %v", p3, err)
	}
	if b, err := os.ReadFile(path + ".damaged"); err != nil || string(b) != "{not json" {
		t.Errorf("%q %v", b, err)
	}
	if len(p3.List("e")) != 0 {
		t.Error("rules from a damaged file")
	}
	// A file of a newer version is not overwritten.
	if err := os.WriteFile(path, []byte(`{"version":99}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenPolicy(path, Config{Enabled: true, Ask: true}, ref, clk.now); err == nil {
		t.Error("a newer file was read")
	}
	// A rule that no longer parses is dropped.
	if err := os.WriteFile(path, []byte(`{"version":1,"rules":[{"id":"x","env":"e","action":"allow","host":"a b","proto":"tcp","source":"person"},{"id":"y","env":"e","action":"allow","host":"ok.example","proto":"tcp","source":"person"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p4, err := OpenPolicy(path, Config{Enabled: true, Ask: true}, ref, clk.now)
	if err != nil || len(p4.List("e")) != 1 {
		t.Errorf("%v %+v", err, p4.List("e"))
	}
}

// ---- the questions ----

func testPending(t *testing.T, cfg Config) (*pendingSet, *Policy, *clock) {
	t.Helper()
	p, clk := testPolicy(t, cfg)
	au := NewAudit("", nil, clk.now)
	ps := newPendingSet(p, au, clk.now, nil)
	ps.hold = func() time.Duration { return 200 * time.Millisecond }
	return ps, p, clk
}

func ask(ps *pendingSet, qq Query) chan askResult {
	ch := make(chan askResult, 1)
	go func() {
		r, _ := ps.Ask(context.Background(), qq, nil, "connect")
		ch <- r
	}()
	return ch
}

func waitList(t *testing.T, ps *pendingSet, n int) []Pending {
	t.Helper()
	for range 500 {
		var w []Pending
		for _, p := range ps.List("e") {
			if p.State == StateWaiting {
				w = append(w, p)
			}
		}
		if len(w) >= n {
			return w
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no %d waiting: %+v", n, ps.List("e"))
	return nil
}

func TestSameQuestionIsOneQuestionAndOneAnswerSettlesAll(t *testing.T) {
	ps, p, _ := testPending(t, Config{})
	ps.hold = func() time.Duration { return 10 * time.Second }
	a := ask(ps, q(t, "pypi.org", 443))
	b := ask(ps, q(t, "pypi.org", 443))
	other := q(t, "pypi.org", 443)
	other.Machine = "db"
	c := ask(ps, other)
	w := waitList(t, ps, 1)
	for range 200 {
		if w = waitList(t, ps, 1); len(w) == 1 && w[0].Attempts == 3 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(w) != 1 || w[0].Attempts != 3 || len(w[0].Machines) != 2 {
		t.Fatalf("one question for three connections: %+v", w)
	}
	if _, _, err := ps.Decide("e", w[0].ID, Answer{Decision: Allow, Scope: "environment", By: "test"}); err != nil {
		t.Fatal(err)
	}
	for _, ch := range []chan askResult{a, b, c} {
		select {
		case r := <-ch:
			if r != ResolvedDecided {
				t.Errorf("result %v", r)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a connection was not released")
		}
	}
	if v := p.Evaluate(q(t, "pypi.org", 443)); v.Outcome != Allowed {
		t.Errorf("the rule: %+v", v)
	}
	if v := p.Evaluate(other); v.Outcome != Allowed {
		t.Errorf("the rule is the environment's: %+v", v)
	}
}

func TestAnAnswerOfTheOppositeKindIsRefusedAndTheSameIsIdempotent(t *testing.T) {
	ps, p, _ := testPending(t, Config{})
	ps.hold = func() time.Duration { return 10 * time.Second }
	ask(ps, q(t, "x.example", 443))
	w := waitList(t, ps, 1)[0]
	if _, rules, err := ps.Decide("e", w.ID, Answer{Decision: Allow, Scope: "machine", By: "a"}); err != nil || len(rules) != 1 {
		t.Fatalf("%v %v", rules, err)
	}
	if _, rules, err := ps.Decide("e", w.ID, Answer{Decision: Allow, Scope: "machine", By: "b"}); err != nil || len(rules) != 0 {
		t.Errorf("the same answer again: %v %v", rules, err)
	}
	var ad *ErrAlreadyDecided
	if _, _, err := ps.Decide("e", w.ID, Answer{Decision: Deny, Scope: "machine", By: "b"}); !errors.As(err, &ad) {
		t.Errorf("the opposite: %v", err)
	}
	if len(p.List("e")) != 1 {
		t.Errorf("the opposite answer left a rule: %+v", p.List("e"))
	}
	if _, _, err := ps.Decide("e", "p_nope", Answer{Decision: Allow, Scope: "once"}); !errors.Is(err, ErrNoPending) {
		t.Errorf("%v", err)
	}
	if _, _, err := ps.Decide("other", w.ID, Answer{Decision: Allow, Scope: "once"}); !errors.Is(err, ErrNoPending) {
		t.Errorf("another environment: %v", err)
	}
	if _, _, err := ps.Decide("e", w.ID, Answer{Decision: "maybe", Scope: "once"}); err == nil {
		t.Error("a decision that is neither")
	}
}

func TestTwoWindowsAnsweringTogetherLeaveOneRule(t *testing.T) {
	ps, p, _ := testPending(t, Config{})
	ps.hold = func() time.Duration { return 10 * time.Second }
	ask(ps, q(t, "x.example", 443))
	w := waitList(t, ps, 1)[0]
	var wg sync.WaitGroup
	results := make([]error, 2)
	for i, d := range []string{Allow, Deny} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, results[i] = ps.Decide("e", w.ID, Answer{Decision: d, Scope: "machine", By: "w"})
		}()
	}
	wg.Wait()
	if (results[0] == nil) == (results[1] == nil) {
		t.Fatalf("exactly one wins: %v %v", results[0], results[1])
	}
	if n := len(p.List("e")); n != 1 {
		t.Errorf("%d rules", n)
	}
}

func TestAllowOnceLastsForTheConfiguredTime(t *testing.T) {
	ps, p, clk := testPending(t, Config{OnceSeconds: 60})
	ps.hold = func() time.Duration { return 10 * time.Second }
	ask(ps, q(t, "x.example", 443))
	w := waitList(t, ps, 1)[0]
	if _, _, err := ps.Decide("e", w.ID, Answer{Decision: Allow, Scope: "once", By: "t"}); err != nil {
		t.Fatal(err)
	}
	if v := p.Evaluate(q(t, "x.example", 443)); v.Outcome != Allowed {
		t.Fatalf("%+v", v)
	}
	clk.add(61 * time.Second)
	if v := p.Evaluate(q(t, "x.example", 443)); v.Outcome == Allowed {
		t.Errorf("after the time: %+v", v)
	}
}

func TestDenyOnceIsRememberedForAMinute(t *testing.T) {
	ps, p, clk := testPending(t, Config{})
	ps.hold = func() time.Duration { return 10 * time.Second }
	ask(ps, q(t, "x.example", 443))
	w := waitList(t, ps, 1)[0]
	if _, _, err := ps.Decide("e", w.ID, Answer{Decision: Deny, Scope: "once", By: "t"}); err != nil {
		t.Fatal(err)
	}
	if v := p.Evaluate(q(t, "x.example", 443)); v.Outcome != Denied {
		t.Errorf("%+v", v)
	}
	clk.add(61 * time.Second)
	if v := p.Evaluate(q(t, "x.example", 443)); v.Outcome != Asked {
		t.Errorf("after the minute: %+v", v)
	}
}

func TestHoldTimeExpiresAndARetryAsksAgain(t *testing.T) {
	ps, _, _ := testPending(t, Config{})
	r, _ := ps.Ask(context.Background(), q(t, "x.example", 443), nil, "connect")
	if r != ResolvedTimeout {
		t.Fatalf("%v", r)
	}
	var expired []Pending
	for _, p := range ps.List("e") {
		if p.State == StateExpired {
			expired = append(expired, p)
		}
	}
	if len(expired) != 1 {
		t.Fatalf("an expired question stays listed: %+v", ps.List("e"))
	}
	ask(ps, q(t, "x.example", 443))
	if w := waitList(t, ps, 1); len(w) != 1 || w[0].ID == expired[0].ID {
		t.Errorf("a retry is a new question: %+v", w)
	}
}

func TestPerMachineAndTotalCaps(t *testing.T) {
	ps, _, _ := testPending(t, Config{Limits: Limits{PendingPerMachine: 2, PendingTotal: 3}})
	ps.hold = func() time.Duration { return 10 * time.Second }
	ask(ps, q(t, "a.example", 443))
	ask(ps, q(t, "b.example", 443))
	waitList(t, ps, 2)
	if r, _ := ps.Ask(context.Background(), q(t, "c.example", 443), nil, "connect"); r != ResolvedLimit {
		t.Errorf("per machine: %v", r)
	}
	// the same destination from the machine that already asks is no new question
	ask(ps, q(t, "a.example", 443))
	other := q(t, "c.example", 443)
	other.Machine = "db"
	ask(ps, other)
	waitList(t, ps, 3)
	third := q(t, "d.example", 443)
	third.Machine = "cache"
	if r, _ := ps.Ask(context.Background(), third, nil, "connect"); r != ResolvedLimit {
		t.Errorf("in all: %v", r)
	}
}

func TestRepeatedDenialsMuteAMachine(t *testing.T) {
	ps, _, clk := testPending(t, Config{})
	ps.hold = func() time.Duration { return 10 * time.Second }
	for i := range muteAfter {
		ask(ps, q(t, "h"+string(rune('a'+i))+".example", 443))
	}
	for _, w := range waitList(t, ps, muteAfter) {
		if _, _, err := ps.Decide("e", w.ID, Answer{Decision: Deny, Scope: "once", By: "t"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := ps.Muted("e", "web"); !ok {
		t.Fatal("not muted")
	}
	if r, _ := ps.Ask(context.Background(), q(t, "new.example", 443), nil, "connect"); r != ResolvedMuted {
		t.Errorf("%v", r)
	}
	var line *Pending
	for _, p := range ps.List("e") {
		if p.State == StateMuted {
			line = &p
		}
	}
	if line == nil {
		t.Fatal("the muted machine has no line")
	}
	if !ps.Unmute("e", "web", "t") {
		t.Error("unmute")
	}
	clk.add(time.Second)
	ask(ps, q(t, "new.example", 443))
	waitList(t, ps, 1)
}

func TestMuteEndsByItself(t *testing.T) {
	ps, _, clk := testPending(t, Config{})
	for range muteAfter {
		ps.mu.Lock()
		ps.recordDenialLocked("e", "web")
		ps.mu.Unlock()
	}
	if _, ok := ps.Muted("e", "web"); !ok {
		t.Fatal("not muted")
	}
	clk.add(muteFor + time.Second)
	if _, ok := ps.Muted("e", "web"); ok {
		t.Error("still muted")
	}
}

func TestSuggestionsForABareAddressNameTheLookups(t *testing.T) {
	ps, _, _ := testPending(t, Config{})
	ps.hold = func() time.Duration { return 10 * time.Second }
	x := q(t, "151.101.0.223", 443)
	x.Names = []string{"pypi.org", "files.pythonhosted.org"}
	ask(ps, x)
	w := waitList(t, ps, 1)[0]
	if len(w.Names) != 2 {
		t.Fatalf("%+v", w)
	}
	var hosts []string
	for _, r := range Suggestions(w) {
		hosts = append(hosts, r.Host)
	}
	want := map[string]bool{"151.101.0.223": true, "pypi.org": true, "files.pythonhosted.org": true}
	for _, h := range hosts {
		delete(want, h)
	}
	if len(want) != 0 {
		t.Errorf("suggestions %v", hosts)
	}
}

func TestNames(t *testing.T) {
	clk := newClock()
	n := NewNames(clk.now)
	a := netip.MustParseAddr("1.2.3.4")
	for i := range 40 {
		n.Record("e", "m", "h"+string(rune('a'+i%26))+string(rune('a'+i/26))+".example", []netip.Addr{netip.MustParseAddr("9.9.9.9")})
	}
	n.Record("e", "m", "pypi.org", []netip.Addr{a})
	if got := n.NamesFor("e", "m", a); len(got) != 1 || got[0] != "pypi.org" {
		t.Errorf("%v", got)
	}
	if got := n.Recent("e", "m"); len(got) > 32 {
		t.Errorf("the ring holds %d", len(got))
	}
	if got := n.NamesFor("e", "other", a); len(got) != 0 {
		t.Errorf("another machine's lookups: %v", got)
	}
	clk.add(2 * time.Hour)
	if got := n.NamesFor("e", "m", a); len(got) != 0 {
		t.Errorf("an old lookup: %v", got)
	}
	n.Record("e", "m", "again.example", []netip.Addr{a})
	n.Forget("e", "m")
	if len(n.Recent("e", "m")) != 0 {
		t.Error("forget")
	}
}

func TestAuditAggregatesAndRotates(t *testing.T) {
	clk := newClock()
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.jsonl")
	a := NewAudit(path, nil, clk.now)
	for range 50 {
		a.Aggregate(Entry{Kind: LogDeny, Env: "e", Machine: "web", Destination: "x.example", Port: 443})
	}
	a.FlushAll()
	es := a.Recent("e", time.Time{}, 0)
	if len(es) != 1 || es[0].Count != 50 {
		t.Fatalf("%+v", es)
	}
	for i := range 700 {
		a.Note(Entry{Kind: LogAllow, Env: "e", Machine: "web", Destination: "h.example", Port: i + 1})
	}
	if es := a.Recent("e", time.Time{}, 0); len(es) != 500 {
		t.Errorf("the memory holds %d", len(es))
	}
	a.Close()
	if fi, err := os.Stat(path); err != nil || fi.Size() == 0 || fi.Mode().Perm() != 0o600 {
		t.Errorf("%v %v", fi, err)
	}
	a2 := NewAudit(path, nil, clk.now)
	a2.Note(Entry{Kind: LogAllow, Env: "e2", Destination: "a\nb\x00c"})
	for _, e := range a2.Recent("e2", time.Time{}, 0) {
		for _, c := range e.Destination {
			if c < ' ' {
				t.Errorf("a control character in the log: %q", e.Destination)
			}
		}
	}
	a2.Forget("e2")
	if len(a2.Recent("e2", time.Time{}, 0)) != 0 {
		t.Error("forget")
	}
	a2.Close()
}

// `*.name` is one label and `**.name` is any depth; neither is the bare name. A rule of the right kind matches a connection, a
// lookup of the name, and the address that a lookup of a matching name gave.
func TestWildcardKindsInRules(t *testing.T) {
	p, _ := testPolicy(t, Config{})
	add(t, p, Rule{Action: Allow, Host: "*.one.example", Ports: []int{443}})
	add(t, p, Rule{Action: Allow, Host: "**.deep.example", Ports: []int{443}})
	for _, c := range []struct {
		host string
		want Outcome
	}{
		{"a.one.example", Allowed}, {"a.b.one.example", Asked}, {"one.example", Asked},
		{"a.deep.example", Allowed}, {"a.b.c.deep.example", Allowed}, {"deep.example", Asked},
	} {
		if v := p.Evaluate(q(t, c.host, 443)); v.Outcome != c.want {
			t.Errorf("%s: %+v, want %v", c.host, v, c.want)
		}
	}
	// the address a lookup of a covered name gave
	a := q(t, "93.184.216.34", 443)
	a.Names = []string{"x.y.deep.example"}
	if v := p.Evaluate(a); v.Outcome != Allowed {
		t.Errorf("an address that a name under **.deep.example gave: %+v", v)
	}
	a.Names = []string{"x.y.one.example"}
	if v := p.Evaluate(a); v.Outcome != Asked {
		t.Errorf("an address that a name two labels under *.one.example gave: %+v", v)
	}
	// a lookup of a name (the dns gate) follows the same matching
	l := lookupQ("a.b.one.example")
	if v := p.Evaluate(l); v.Outcome != Asked {
		t.Errorf("lookup of a.b.one.example: %+v", v)
	}
	l = lookupQ("a.b.deep.example")
	if v := p.Evaluate(l); v.Outcome != Allowed {
		t.Errorf("lookup of a.b.deep.example: %+v", v)
	}
}

// The rule that is named in the verdict (and counted) is the most specific one that allows: a name, then `*.name`, then `**.name`
// (a longer suffix first within a kind), whatever the order they were made in.
func TestMostSpecificAllowRuleIsTheOneNamed(t *testing.T) {
	p, _ := testPolicy(t, Config{})
	for _, h := range []string{"**.example.org", "*.example.org", "**.b.example.org", "a.b.example.org"} {
		add(t, p, Rule{Action: Allow, Host: h, Ports: []int{443}})
	}
	for host, want := range map[string]string{
		"a.b.example.org": "a.b.example.org",
		"c.b.example.org": "**.b.example.org",
		"x.example.org":   "*.example.org",
		"x.y.example.org": "**.example.org",
	} {
		v := p.Evaluate(q(t, host, 443))
		if v.Outcome != Allowed || v.Rule == nil || v.Rule.Host != want {
			t.Errorf("%s: %+v, want rule %s", host, v, want)
		}
	}
}

// A cap on `*.name` lets a rule for a name or `*.name` one label under it, and refuses `**.name`, which reaches deeper; a cap on
// `**.name` lets all of them.
func TestWildcardKindsAndTheCap(t *testing.T) {
	p, _ := testPolicy(t, Config{Cap: Cap{Allow: []string{"*.one.example", "**.deep.example"}}})
	for _, h := range []string{"a.one.example", "*.one.example", "a.deep.example", "a.b.deep.example", "*.deep.example", "*.a.deep.example", "**.deep.example", "**.a.deep.example"} {
		if _, err := p.Add(Rule{Env: "e", Action: Allow, Host: h}, "t"); err != nil {
			t.Errorf("%s inside the cap: %v", h, err)
		}
	}
	for _, h := range []string{"**.one.example", "a.b.one.example", "*.a.one.example", "one.example", "deep.example", "**.example"} {
		_, err := p.Add(Rule{Env: "e", Action: Allow, Host: h}, "t")
		var re *RefusedError
		if !errors.As(err, &re) || re.Code != CodeCap {
			t.Errorf("%s outside the cap: %v", h, err)
		}
	}
	// the cap on connections follows the same matching
	if v := p.Evaluate(q(t, "a.b.one.example", 443)); v.Outcome != Denied {
		t.Errorf("a name two labels under *.one.example is outside the cap: %+v", v)
	}
	d, _ := testPolicy(t, Config{Cap: Cap{Deny: []string{"**.banned.example"}}})
	if v := d.Evaluate(q(t, "a.b.banned.example", 443)); v.Outcome != Denied {
		t.Errorf("cap.deny **.banned.example: %+v", v)
	}
	if v := d.Evaluate(q(t, "banned.example", 443)); v.Outcome == Denied {
		t.Errorf("cap.deny **.banned.example does not cover the bare name: %+v", v)
	}
}

// `**.local` and `*.local` are never reachable like `local` itself.
func TestWildcardOfAnUnreachableDomainIsRefused(t *testing.T) {
	p, _ := testPolicy(t, Config{})
	for _, h := range []string{"**.local", "*.local", "**.internal", "**.localhost"} {
		_, err := p.Add(Rule{Env: "e", Action: Allow, Host: h}, "t")
		var re *RefusedError
		if !errors.As(err, &re) || re.Code != CodeRefusedDestination {
			t.Errorf("%s: %v", h, err)
		}
	}
}

func TestSuggestionsOfferTheDeepWildcard(t *testing.T) {
	got := Suggestions(Pending{Dest: "archive.ubuntu.com", Port: 443, Proto: "tcp"})
	var hosts []string
	for _, r := range got {
		hosts = append(hosts, r.Host)
	}
	want := []string{"archive.ubuntu.com", "archive.ubuntu.com", "**.ubuntu.com", "**.ubuntu.com"}
	if strings.Join(hosts, " ") != strings.Join(want, " ") {
		t.Errorf("%v, want %v", hosts, want)
	}
	// the offer covers the name that was asked, however deep it is
	deep := Suggestions(Pending{Dest: "a.b.ubuntu.com", Port: 443, Proto: "tcp"})
	last := deep[len(deep)-1]
	p, _ := dest.ParsePattern(last.Host)
	if !p.MatchName("a.b.ubuntu.com") {
		t.Errorf("%s does not cover a.b.ubuntu.com", last.Host)
	}
}
