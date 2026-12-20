package egress

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	provapi "github.com/moriyoshi/wei/api"
)

const gossipSub = "plugin:gossip"

func pluginPolicy(t *testing.T) (*Policy, *clock) {
	t.Helper()
	p, clk := testPolicy(t, Config{})
	p.SetDeclared("e", gossipSub, Declared{Entries: []string{"github.com:443", "**.example.org:443"}, Daemon: true})
	p.SetDeclared("e", "plugin:other", Declared{})
	return p, clk
}

func pq(t *testing.T, subject, host string, port int) Query {
	return Query{Env: "e", Machine: subject, Target: tgt(t, host, port), Proto: "tcp", Ask: true}
}

// Every use of appliesTo (Evaluate, NeedsCA, MachineStopped, the answers to questions) for the subjects a rule may meet: a machine, a plugin, another
// plugin. An allow rule of the environment never reaches a plugin; a deny rule of it does.
func TestAppliesToTable(t *testing.T) {
	rules := map[string]Rule{
		"env allow":    {Env: "e", Action: Allow},
		"env deny":     {Env: "e", Action: Deny},
		"web allow":    {Env: "e", Machine: "web", Action: Allow},
		"gossip allow": {Env: "e", Machine: gossipSub, Action: Allow},
		"gossip deny":  {Env: "e", Machine: gossipSub, Action: Deny},
		"other env":    {Env: "x", Action: Deny},
	}
	subjects := []string{"web", "db", gossipSub, "plugin:other"}
	want := map[string]map[string]bool{
		"env allow":    {"web": true, "db": true, gossipSub: false, "plugin:other": false},
		"env deny":     {"web": true, "db": true, gossipSub: true, "plugin:other": true},
		"web allow":    {"web": true},
		"gossip allow": {gossipSub: true},
		"gossip deny":  {gossipSub: true},
		"other env":    {},
	}
	for name, r := range rules {
		for _, sub := range subjects {
			r := r
			if got := appliesTo(&r, Query{Env: "e", Machine: sub}); got != want[name][sub] {
				t.Errorf("rule %q for subject %q: appliesTo = %v, want %v", name, sub, got, want[name][sub])
			}
		}
	}
}

func TestEvaluatePluginSubjects(t *testing.T) {
	p, _ := pluginPolicy(t)
	// An allow rule of the environment lets a machine through and never a plugin.
	add(t, p, Rule{Action: Allow, Host: "github.com", Ports: []int{443}})
	if v := p.Evaluate(q(t, "github.com", 443)); v.Outcome != Allowed {
		t.Fatalf("the machine: %+v", v)
	}
	v := p.Evaluate(pq(t, gossipSub, "github.com", 443))
	if v.Outcome != Asked {
		t.Fatalf("a declared destination of a plugin is a question, whatever the environment allows: %+v", v)
	}
	// What the manifest does not ask for is refused with no question, with the reason said.
	v = p.Evaluate(pq(t, gossipSub, "evil.example.net", 443))
	if v.Outcome != Refused || !strings.Contains(v.Reason, "manifest") {
		t.Errorf("outside the manifest: %+v", v)
	}
	v = p.Evaluate(pq(t, gossipSub, "github.com", 80))
	if v.Outcome != Refused {
		t.Errorf("a declared host on another port: %+v", v)
	}
	// A pattern of the manifest covers the names under it, on its port.
	if v := p.Evaluate(pq(t, gossipSub, "git.example.org", 443)); v.Outcome != Asked {
		t.Errorf("**.example.org: %+v", v)
	}
	// A deny rule of the environment reaches a plugin, whatever its manifest says.
	add(t, p, Rule{Action: Deny, Host: "github.com"})
	if v := p.Evaluate(pq(t, gossipSub, "github.com", 443)); v.Outcome != Denied {
		t.Errorf("an environment-wide deny: %+v", v)
	}
	// Another plugin declared nothing.
	if v := p.Evaluate(pq(t, "plugin:other", "git.example.org", 443)); v.Outcome != Refused {
		t.Errorf("another plugin: %+v", v)
	}
	// A plugin of an environment that has no subject at all.
	if v := p.Evaluate(Query{Env: "elsewhere", Machine: gossipSub, Target: tgt(t, "github.com", 443), Proto: "tcp", Ask: true}); v.Outcome != Refused {
		t.Errorf("a plugin nobody declared: %+v", v)
	}
}

func TestPersonRuleForAPluginNeedsTheManifest(t *testing.T) {
	p, _ := pluginPolicy(t)
	// Refused at the door, naming the host.
	_, err := p.Add(Rule{Env: "e", Machine: gossipSub, Action: Allow, Host: "evil.example.net", Ports: []int{443}}, "test")
	var re *RefusedError
	if !errors.As(err, &re) || re.Code != CodeNotDeclared || re.Field != "host" {
		t.Fatalf("an allow rule outside the manifest: %v", err)
	}
	if _, err := p.Add(Rule{Env: "e", Machine: gossipSub, Action: Allow, Host: "github.com"}, "test"); err == nil {
		t.Error("a rule with no port was saved for a plugin: every port is not what a manifest entry names")
	}
	// A deny rule may name anything.
	if _, err := p.Add(Rule{Env: "e", Machine: gossipSub, Action: Deny, Host: "evil.example.net"}, "test"); err != nil {
		t.Errorf("deny: %v", err)
	}
	r, err := p.Add(Rule{Env: "e", Machine: gossipSub, Action: Allow, Host: "github.com", Ports: []int{443}}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if v := p.Evaluate(pq(t, gossipSub, "github.com", 443)); v.Outcome != Allowed || v.Rule == nil || v.Rule.ID != r.ID {
		t.Fatalf("%+v", v)
	}
	if st := p.RuleState(r); st != "" {
		t.Errorf("state %q", st)
	}
	// A manifest that drops the line takes the rule out of force and keeps it; it is back when a manifest asks again.
	p.SetDeclared("e", gossipSub, Declared{Entries: []string{"**.example.org:443"}})
	if v := p.Evaluate(pq(t, gossipSub, "github.com", 443)); v.Outcome != Refused {
		t.Errorf("after the manifest dropped it: %+v", v)
	}
	if st := p.RuleState(r); !strings.HasPrefix(st, "not_declared") {
		t.Errorf("state %q", st)
	}
	if _, ok := p.Get("e", r.ID); !ok {
		t.Error("the rule was dropped")
	}
	p.SetDeclared("e", gossipSub, Declared{Entries: []string{"github.com:443"}})
	if v := p.Evaluate(pq(t, gossipSub, "github.com", 443)); v.Outcome != Allowed {
		t.Errorf("after a manifest asks again: %+v", v)
	}
}

func TestInspectionNeedsTheRightSubject(t *testing.T) {
	p, _ := pluginPolicy(t)
	p.inspectOK = nil
	add(t, p, Rule{Action: Allow, Host: "github.com", Ports: []int{443}, Inspect: true})
	if !p.NeedsCA("e", "web") {
		t.Error("a machine of the environment needs the CA")
	}
	if p.NeedsCA("e", gossipSub) {
		t.Error("an environment-wide allow rule that inspects reached a plugin")
	}
	if _, err := p.Add(Rule{Env: "e", Machine: gossipSub, Action: Allow, Host: "github.com", Ports: []int{443}, Inspect: true}, "t"); err != nil {
		t.Fatal(err)
	}
	if !p.NeedsCA("e", gossipSub) {
		t.Error("a plugin's own inspecting rule needs the CA in its container")
	}
	if p.NeedsCA("e", "plugin:other") {
		t.Error("another plugin")
	}
}

func TestMachineStoppedAndPlugins(t *testing.T) {
	p, _ := pluginPolicy(t)
	envRule := add(t, p, Rule{Action: Allow, Host: "a.example", Ports: []int{443}, UntilStop: true})
	pluginRule, err := p.Add(Rule{Env: "e", Machine: gossipSub, Action: Allow, Host: "github.com", Ports: []int{443}, UntilStop: true}, "t")
	if err != nil {
		t.Fatal(err)
	}
	if n := p.MachineStopped("e", gossipSub); n != 1 {
		t.Errorf("a plugin stopped: %d rules ended", n)
	}
	if _, ok := p.Get("e", envRule.ID); !ok {
		t.Error("the stop of a plugin ended an environment's rule")
	}
	if _, ok := p.Get("e", pluginRule.ID); ok {
		t.Error("the plugin's own rule outlived its stop")
	}
	pluginRule, _ = p.Add(Rule{Env: "e", Machine: gossipSub, Action: Allow, Host: "github.com", Ports: []int{443}, UntilStop: true}, "t")
	if n := p.MachineStopped("e", "web"); n != 1 {
		t.Errorf("a machine stopped: %d", n)
	}
	if _, ok := p.Get("e", pluginRule.ID); !ok {
		t.Error("the stop of a machine ended a plugin's rule")
	}
}

func TestDaemonRulesAreNotAPersonsToChange(t *testing.T) {
	p, _ := pluginPolicy(t)
	probs := p.SyncDaemonOwned("e", gossipSub, "remote:origin", []DaemonRule{{Rule: Rule{Action: Allow, Host: "git.undeclared.example", Ports: []int{443}}}}, "gossip remote origin")
	if len(probs) > 0 {
		t.Fatal(probs)
	}
	rs := p.DaemonRules("e", gossipSub, "remote:origin")
	if len(rs) != 1 || rs[0].Source != SourceDaemon || rs[0].CreatedBy != "gossip remote origin" || rs[0].Owner != "remote:origin" {
		t.Fatalf("%+v", rs)
	}
	// It needs no declaration.
	if v := p.Evaluate(pq(t, gossipSub, "git.undeclared.example", 443)); v.Outcome != Allowed {
		t.Errorf("%+v", v)
	}
	// A person changes nothing about it.
	_, err := p.Delete("e", rs[0].ID)
	var re *RefusedError
	if !errors.As(err, &re) || re.Code != CodeRuleFromDaemon || !strings.Contains(re.Why, "gossip remote origin") {
		t.Errorf("delete: %v", err)
	}
	_, err = p.Update("e", rs[0].ID, func(r *Rule) { r.Host = "x.example" })
	if !errors.As(err, &re) || re.Code != CodeRuleFromDaemon {
		t.Errorf("update: %v", err)
	}
	// The forget of a person's rules leaves it.
	if n := p.ForgetPersonal("e"); n != 0 {
		t.Errorf("forget removed %d", n)
	}
	// The id stays across syncs of the same owner, whatever else about the rule changed (the host of a remote).
	id := rs[0].ID
	p.SyncDaemonOwned("e", gossipSub, "remote:origin", []DaemonRule{{Rule: Rule{Action: Allow, Host: "git2.undeclared.example", Ports: []int{443}}}}, "gossip remote origin")
	rs = p.DaemonRules("e", gossipSub, "remote:origin")
	if len(rs) != 1 || rs[0].ID != id || rs[0].Host != "git2.undeclared.example" {
		t.Errorf("the id did not stay: %+v", rs)
	}
	// A plugin whose manifest asks for no daemon rules is given none.
	probs = p.SyncDaemonOwned("e", "plugin:other", "remote:x", []DaemonRule{{Rule: Rule{Action: Allow, Host: "x.example", Ports: []int{443}}}}, "x")
	if len(probs) != 1 {
		t.Errorf("a plugin without egress:daemon was given a rule: %v", probs)
	}
	if n := p.DropDaemon("e", gossipSub, "remote:origin"); n != 1 {
		t.Errorf("dropped %d", n)
	}
}

func TestDaemonCredentialsLiveInTheSecretsOnly(t *testing.T) {
	dir := t.TempDir()
	svc, err := New(Options{Config: Config{Enabled: true, Ask: true}, Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	svc.SetDeclared("e", "gossip", Declared{Entries: []string{"github.com:443"}, Daemon: true})
	svc.Policy().inspectOK = nil
	rule := func() DaemonRule {
		return DaemonRule{Rule: Rule{Action: Allow, Host: "git.example.org", Ports: []int{443}, Inspect: true}}
	}
	dr := rule()
	dr.Values = map[string]string{"Authorization": "Bearer SENTINEL-TOKEN"}
	if probs := svc.SyncPluginDaemon("e", "gossip", "remote:origin", "gossip remote origin", []DaemonRule{dr}, "gossip remote origin"); len(probs) > 0 {
		t.Fatal(probs)
	}
	rs := svc.policy.DaemonRules("e", gossipSub, "remote:origin")
	if len(rs) != 1 || len(rs[0].Credentials) != 1 {
		t.Fatalf("%+v", rs)
	}
	if v, ok := svc.secrets.Lookup(rs[0].ID, "authorization"); !ok || v != "Bearer SENTINEL-TOKEN" {
		t.Fatalf("the value was not kept: %q %v", v, ok)
	}
	// A sync with no values keeps the values the rule has.
	if probs := svc.SyncPluginDaemon("e", "gossip", "remote:origin", "gossip remote origin", []DaemonRule{rule()}, "gossip remote origin"); len(probs) > 0 {
		t.Fatal(probs)
	}
	rs2 := svc.policy.DaemonRules("e", gossipSub, "remote:origin")
	if rs2[0].ID != rs[0].ID || len(rs2[0].Credentials) != 1 {
		t.Fatalf("the credential did not stay: %+v", rs2)
	}
	if _, ok := svc.secrets.Lookup(rs[0].ID, "authorization"); !ok {
		t.Fatal("the value was pruned")
	}
	// What the API says never has the value, and the policy's file neither.
	for _, r := range svc.PluginRules("e", "gossip") {
		b := strings.Join([]string{r.CreatedBy, r.Host, r.Source}, " ")
		if strings.Contains(b, "SENTINEL") || len(r.Credentials) != 1 || !r.Credentials[0].Set || r.Plugin != "gossip" || r.Machine != "" {
			t.Errorf("%+v", r)
		}
	}
	// Empty values remove them, and the rule stops listing the header.
	dr = rule()
	dr.Values = map[string]string{}
	svc.SyncPluginDaemon("e", "gossip", "remote:origin", "gossip remote origin", []DaemonRule{dr}, "gossip remote origin")
	if _, ok := svc.secrets.Lookup(rs[0].ID, "authorization"); ok {
		t.Error("the value outlived the credential")
	}
	// And a removal removes the secret with the rule.
	dr.Values = map[string]string{"Authorization": "Bearer SENTINEL-TOKEN"}
	svc.SyncPluginDaemon("e", "gossip", "remote:origin", "gossip remote origin", []DaemonRule{dr}, "gossip remote origin")
	svc.DropPluginDaemon("e", "gossip", "remote:origin", "gossip remote origin")
	if _, ok := svc.secrets.Lookup(rs[0].ID, "authorization"); ok {
		t.Error("the value outlived the rule")
	}
	svc.Flush()
	// No file but the secrets' ever holds the value.
	checkNoSentinel(t, dir)
}

func TestPluginQuestionsAreItsOwnAndAnsweredWithOnceOrPlugin(t *testing.T) {
	svc, err := New(Options{Config: Config{Enabled: true, Ask: true, HoldSeconds: 30}, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	svc.SetDeclared("e", "gossip", Declared{Entries: []string{"github.com:443"}})
	ask := func(subject, host string) {
		go func() {
			qq := Query{Env: "e", Machine: subject, Target: tgt(t, host, 443), Proto: "tcp", Ask: true}
			svc.pending.Ask(context.Background(), qq, nil, "connect")
		}()
	}
	ask("web", "github.com")
	ask(gossipSub, "github.com")
	var ps []provapi.EgressPending
	for i := 0; i < 200 && len(ps) < 2; i++ {
		time.Sleep(10 * time.Millisecond)
		ps = svc.PendingOf("e")
	}
	if len(ps) != 2 {
		t.Fatalf("a plugin's question merged with a machine's: %+v", ps)
	}
	var mq, pqn provapi.EgressPending
	for _, p := range ps {
		if len(p.Plugins) == 1 {
			pqn = p
		} else {
			mq = p
		}
	}
	if len(pqn.Plugins) != 1 || pqn.Plugins[0] != "gossip" || len(pqn.Machines) != 0 {
		t.Fatalf("the plugin's question: %+v", pqn)
	}
	if len(pqn.Suggestions) != 1 || pqn.Suggestions[0].Host != "github.com" || len(pqn.Suggestions[0].Ports) != 1 {
		t.Errorf("a plugin's question offers one rule, this name and this port: %+v", pqn.Suggestions)
	}
	for _, scope := range []string{"machine", "environment"} {
		_, err := svc.Decide("e", pqn.ID, provapi.EgressDecision{Decision: "allow", Scope: scope}, "t")
		var fe *FieldError
		if err == nil || !strings.Contains(err.Error(), "scope") {
			t.Errorf("a plugin's question answered with %s: %v %v", scope, err, fe)
		}
	}
	if _, err := svc.Decide("e", mq.ID, provapi.EgressDecision{Decision: "allow", Scope: "plugin"}, "t"); err == nil {
		t.Error("a machine's question answered with plugin")
	}
	res, err := svc.Decide("e", pqn.ID, provapi.EgressDecision{Decision: "allow", Scope: "plugin"}, "t")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rules) != 1 || res.Rules[0].Plugin != "gossip" || res.Rules[0].Machine != "" || res.Rules[0].Source != SourcePerson {
		t.Fatalf("%+v", res.Rules)
	}
	// The machine's question is still there.
	if got := svc.PendingOf("e"); len(got) == 0 {
		t.Fatal("answering a plugin's question settled a machine's")
	}
	for _, p := range svc.PendingOf("e") {
		if p.ID == mq.ID && p.State != "waiting" {
			t.Errorf("the machine's question was settled: %+v", p)
		}
	}
}

func TestPluginLimits(t *testing.T) {
	lim := Limits{ConnectionsPerMachine: 64, PendingPerMachine: 8}
	if connMax(gossipSub, lim) != PluginConnections || connMax("web", lim) != 64 || pendingMax(gossipSub, lim) != PluginPending || pendingMax("web", lim) != 8 {
		t.Error("the limits of a plugin")
	}
	if connMax(gossipSub, Limits{ConnectionsPerMachine: 4}) != 4 {
		t.Error("a plugin never has more than the configuration gives a machine")
	}
}

func TestForgetPlugin(t *testing.T) {
	svc, err := New(Options{Config: Config{Enabled: true, Ask: true}, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	svc.SetDeclared("e", "gossip", Declared{Entries: []string{"github.com:443"}})
	if _, err := svc.AddPluginRule("e", "gossip", provapi.EgressRuleRequest{Host: "github.com", Ports: []int{443}}, "t"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddRule("e", provapi.EgressRuleRequest{Host: "pypi.org", Ports: []int{443}}, "t"); err != nil {
		t.Fatal(err)
	}
	if got := svc.PluginRules("e", "gossip"); len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	svc.ForgetPlugin("e", "gossip")
	if got := svc.PluginRules("e", "gossip"); len(got) != 0 {
		t.Errorf("%+v", got)
	}
	if got := svc.Rules("e"); len(got) != 1 {
		t.Errorf("a machine's rule went with the plugin: %+v", got)
	}
	if _, err := svc.AddPluginRule("e", "gossip", provapi.EgressRuleRequest{Host: "github.com", Ports: []int{443}}, "t"); err == nil {
		t.Error("a rule was saved for a plugin that declares nothing")
	}
}

func TestPluginRuleRouteRefusesAMachine(t *testing.T) {
	svc, err := New(Options{Config: Config{Enabled: true, Ask: true}, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	svc.SetDeclared("e", "gossip", Declared{Entries: []string{"github.com:443"}})
	_, err = svc.AddPluginRule("e", "gossip", provapi.EgressRuleRequest{Host: "github.com", Ports: []int{443}, Machine: "web"}, "t")
	var fe *FieldError
	if !errors.As(err, &fe) || fe.Field != "machine" {
		t.Errorf("%v", err)
	}
}

// checkNoSentinel fails if any file under dir other than the secrets' holds the token.
func checkNoSentinel(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() == "egress-secrets.json" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err == nil && strings.Contains(string(b), "SENTINEL") {
			t.Errorf("%s holds the token", e.Name())
		}
	}
}
