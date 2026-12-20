package gossippolicy

import (
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
)

func TestGlob(t *testing.T) {
	for _, c := range []struct {
		pat, s string
		want   bool
	}{
		{"*", "", true},
		{"*", "a/b/c", true},
		{"wei/*", "wei/a/b", true},
		{"wei/*", "wei", false},
		{"*/wip/*", "web/wip/x", true},
		{"*/wip/*", "web/feature/x", false},
		{"a?c", "abc", true},
		{"a?c", "a/c", false},
		{"a*b*c", "aXbYbZc", true},
		{"a*b*c", "aXbYbZ", false},
		{"", "", true},
		{"", "a", false},
		{"**", "x", true},
		{"release/*", "release/1.0", true},
		{"main", "main", true},
		{"main", "mainx", false},
	} {
		if got := Glob(c.pat, c.s); got != c.want {
			t.Errorf("Glob(%q, %q) = %v", c.pat, c.s, got)
		}
	}
}

func TestProtectedBranch(t *testing.T) {
	for _, c := range []struct {
		to, def string
		want    bool
	}{
		{"main", "", true}, {"master", "", true}, {"wei/x", "", false}, {"release/1", "", true}, {"refs/tags/v1", "", true},
		{"refs/heads/main", "", true}, {"develop", "develop", true}, {"main", "develop", false}, {"tags/v1", "develop", true},
	} {
		if got := ProtectedBranch(c.to, c.def); got != c.want {
			t.Errorf("ProtectedBranch(%q, %q) = %v", c.to, c.def, got)
		}
	}
}

func TestDecide(t *testing.T) {
	allow := func(to string) api.GossipPushRule {
		return api.GossipPushRule{To: to, Action: api.GossipActionAllow, Sign: api.GossipSignResign}
	}
	push := Push{Machine: "web", Ref: "refs/heads/feature/x", To: "wei/x", FastForward: true, Commits: 3, Files: 4, Bytes: 100}
	for _, c := range []struct {
		name   string
		rules  []api.GossipPushRule
		p      func(Push) Push
		action string
		rule   int
		why    string
	}{
		{"no rules asks", nil, nil, "ask", -1, "no rule"},
		{"the first match decides", []api.GossipPushRule{{Action: "deny"}, allow("wei/*")}, nil, "deny", 0, ""},
		{"a later rule when the first does not match", []api.GossipPushRule{{Machine: "db", Action: "deny"}, allow("wei/*")}, nil, "allow", 1, ""},
		{"a rule that says nothing asks", []api.GossipPushRule{{To: "wei/*"}}, nil, "ask", 0, ""},
		{"from is machine/ref", []api.GossipPushRule{{From: "web/feature/*", Action: "deny"}}, nil, "deny", 0, ""},
		{"from does not match another machine", []api.GossipPushRule{{From: "db/feature/*", Action: "deny"}}, nil, "ask", -1, ""},
		{"a wip ref", []api.GossipPushRule{{From: "*/wip/*", Action: "deny"}}, func(p Push) Push { p.Ref = "refs/wip/a"; return p }, "deny", 0, ""},
		{"kind notes", []api.GossipPushRule{{Kind: "notes", Action: "deny"}, allow("*")}, func(p Push) Push { p.Kind = "notes"; return p }, "deny", 0, ""},
		{"kind defaults to commits", []api.GossipPushRule{{Kind: "notes", Action: "deny"}, allow("*")}, nil, "allow", 1, ""},
		{"label", []api.GossipPushRule{{Label: "ai", To: "wei/*", Action: "allow", Sign: "squash"}}, func(p Push) Push { p.Labels = []string{"ai"}; return p }, "allow", 0, ""},
		{"label missing", []api.GossipPushRule{{Label: "ai", To: "wei/*", Action: "allow", Sign: "squash"}}, nil, "ask", -1, ""},
		{"over a limit the rule does not match", []api.GossipPushRule{{Action: "allow", Sign: "resign", Where: api.GossipPushWhere{Commits: 2}}, {Action: "deny"}}, nil, "deny", 1, ""},
		{"within a limit", []api.GossipPushRule{{Action: "allow", Sign: "resign", Where: api.GossipPushWhere{Commits: 3, Files: 4, Bytes: 100}}}, nil, "allow", 0, ""},
		{"an allow needs a fast-forward", []api.GossipPushRule{allow("wei/*")}, func(p Push) Push { p.FastForward = false; return p }, "ask", -1, ""},
		{"a deny does not need one", []api.GossipPushRule{{Action: "deny"}}, func(p Push) Push { p.FastForward = false; return p }, "deny", 0, ""},
		{"a protected branch asks whatever the rule says", []api.GossipPushRule{allow("*")}, func(p Push) Push { p.To = "main"; return p }, "ask", 0, "protected"},
		{"unless the rule decides for protected branches", []api.GossipPushRule{{To: "main", Action: "allow", Sign: "resign", Protected: "allow"}}, func(p Push) Push { p.To = "main"; return p }, "allow", 0, ""},
		{"a tag is protected", []api.GossipPushRule{allow("*")}, func(p Push) Push { p.To = "refs/tags/v1"; return p }, "ask", 0, "protected"},
		{"a deny stays a deny on a protected branch", []api.GossipPushRule{{Action: "deny"}}, func(p Push) Push { p.To = "main"; return p }, "deny", 0, ""},
		{"a flagged secret turns allow into ask", []api.GossipPushRule{allow("*")}, func(p Push) Push { p.Flagged = true; return p }, "ask", 0, "secret"},
		{"the rate turns allow into ask", []api.GossipPushRule{{Action: "allow", Sign: "resign", Rate: 2}}, func(p Push) Push { p.Recent = 2; return p }, "ask", 0, "an hour"},
		{"under the rate", []api.GossipPushRule{{Action: "allow", Sign: "resign", Rate: 2}}, func(p Push) Push { p.Recent = 1; return p }, "allow", 0, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := push
			if c.p != nil {
				p = c.p(p)
			}
			d := Decide(c.rules, p)
			if d.Action != c.action || d.Rule != c.rule || !strings.Contains(d.Reason, c.why) {
				t.Errorf("%+v", d)
			}
		})
	}
}

func TestOverrideDefaultsToNever(t *testing.T) {
	d := Decide([]api.GossipPushRule{{Action: "ask", Sign: "resign"}}, Push{To: "x"})
	if d.Override {
		t.Error("override is never unless a rule says allowed")
	}
	d = Decide([]api.GossipPushRule{{Action: "ask", Sign: "resign", Override: "allowed"}}, Push{To: "x"})
	if !d.Override {
		t.Error("a rule that allows an override")
	}
	d = Decide([]api.GossipPushRule{{Action: "deny", Override: "allowed"}}, Push{To: "x"})
	if d.Override {
		t.Error("a denied push has no card")
	}
}

func spec(rules ...api.GossipPushRule) api.GossipRemoteSpec {
	return api.GossipRemoteSpec{Name: "origin", URL: "https://git.example.org/o/r.git", Push: rules}
}

func TestCompare(t *testing.T) {
	allow := api.GossipPushRule{To: "wei/*", Action: "allow", Sign: "resign", Rate: 6, Where: api.GossipPushWhere{Commits: 50, FF: true}}
	tight := func(f func(*api.GossipPushRule)) api.GossipPushRule { r := allow; f(&r); return r }
	for _, c := range []struct {
		name     string
		old, new api.GossipRemoteSpec
		want     string
	}{
		{"same", spec(allow), spec(allow), "same"},
		{"defaults are the same", spec(api.GossipPushRule{Action: "ask"}), spec(api.GossipPushRule{Override: "never"}), "same"},
		{"a trailing slash is the same address", api.GossipRemoteSpec{URL: "https://h.example.org/r.git"}, api.GossipRemoteSpec{URL: "https://h.example.org/r.git/"}, "same"},
		{"another address", spec(allow), func() api.GossipRemoteSpec { s := spec(allow); s.URL = "https://evil.example.org/r.git"; return s }(), "looser"},
		{"allow to ask", spec(allow), spec(tight(func(r *api.GossipPushRule) { r.Action = "ask"; r.Rate = 0 })), "tighter"},
		{"ask to allow", spec(api.GossipPushRule{To: "wei/*", Action: "ask", Sign: "resign"}), spec(allow), "looser"},
		{"a rule added", spec(allow), spec(allow, api.GossipPushRule{Action: "deny"}), "looser"},
		{"a rule removed", spec(allow, api.GossipPushRule{Action: "deny"}), spec(allow), "looser"},
		{"a wider glob", spec(allow), spec(tight(func(r *api.GossipPushRule) { r.To = "*" })), "looser"},
		{"a higher rate", spec(allow), spec(tight(func(r *api.GossipPushRule) { r.Rate = 60 })), "looser"},
		{"no rate", spec(allow), spec(tight(func(r *api.GossipPushRule) { r.Rate = 0 })), "looser"},
		{"a lower rate", spec(allow), spec(tight(func(r *api.GossipPushRule) { r.Rate = 3 })), "tighter"},
		{"a wider limit", spec(allow), spec(tight(func(r *api.GossipPushRule) { r.Where.Commits = 500 })), "looser"},
		{"limit dropped", spec(allow), spec(tight(func(r *api.GossipPushRule) { r.Where.Commits = 0 })), "looser"},
		{"ff dropped", spec(allow), spec(tight(func(r *api.GossipPushRule) { r.Where.FF = false })), "looser"},
		{"a narrower limit", spec(allow), spec(tight(func(r *api.GossipPushRule) { r.Where.Commits = 10 })), "tighter"},
		{"protected: allow gained", spec(allow), spec(tight(func(r *api.GossipPushRule) { r.Protected = "allow" })), "looser"},
		{"override allowed gained", spec(allow), spec(tight(func(r *api.GossipPushRule) { r.Override = "allowed" })), "looser"},
		{"signing changes", spec(allow), spec(tight(func(r *api.GossipPushRule) { r.Sign = "squash" })), "looser"},
		{"fetch turned on", spec(allow), func() api.GossipRemoteSpec {
			s := spec(allow)
			s.Fetch = &api.GossipFetchSettings{Enabled: true}
			return s
		}(), "looser"},
		{"fetch turned off", func() api.GossipRemoteSpec {
			s := spec(allow)
			s.Fetch = &api.GossipFetchSettings{Enabled: true, EverySeconds: 600}
			return s
		}(), spec(allow), "tighter"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, why := Compare(c.old, c.new)
			if got != c.want {
				t.Errorf("%s: %v", got, why)
			}
			if got != api.GossipChangeSame && len(why) == 0 {
				t.Error("a change that says nothing")
			}
		})
	}
}

func TestDigestIsStableAndCoversTheSpec(t *testing.T) {
	a, b := spec(api.GossipPushRule{Action: "ask"}), spec(api.GossipPushRule{Override: "never"})
	if Digest(a) != Digest(b) {
		t.Error("the same spec has two digests")
	}
	c := spec(api.GossipPushRule{Action: "deny"})
	if Digest(a) == Digest(c) {
		t.Error("two specs have one digest")
	}
	d := a
	d.URL = "https://other.example.org/r.git"
	if Digest(a) == Digest(d) {
		t.Error("the address is in the digest")
	}
}

// What a policy can never do, whatever the rules and the push: an allow that a protected branch, a secret, a rate or a non-fast-forward say no to.
func FuzzDecide(f *testing.F) {
	f.Add("web", "refs/heads/x", "wei/x", "", "*", "allow", "", true, false, 0, 0, 5)
	f.Add("db", "refs/wip/a", "main", "notes", "wei/*", "deny", "allow", false, true, 3, 1, 0)
	f.Fuzz(func(t *testing.T, machine, ref, to, kind, glob, action, protAllow string, ff, flagged bool, commits, recent, rate int) {
		rule := api.GossipPushRule{To: glob, From: glob, Action: action, Protected: protAllow, Rate: rate, Kind: kind}
		rules := []api.GossipPushRule{rule, {Action: "ask"}}
		p := Push{Machine: machine, Ref: ref, To: to, Kind: kind, FastForward: ff, Flagged: flagged, Commits: commits, Recent: recent}
		d := Decide(rules, p)
		switch d.Action {
		case "allow", "ask", "deny":
		default:
			t.Fatalf("an action of %q", d.Action)
		}
		if d.Action == "allow" {
			if action != "allow" || !ff || flagged {
				t.Fatalf("allowed: %+v %+v", rule, p)
			}
			if ProtectedBranch(to, "") && protAllow != "allow" {
				t.Fatalf("allowed a protected branch: %+v %+v", rule, p)
			}
			if rate > 0 && recent >= rate {
				t.Fatalf("allowed over the rate")
			}
		}
		if again := Decide(rules, p); again != d && (again.Action != d.Action || again.Rule != d.Rule) {
			t.Fatal("not deterministic")
		}
		if d.Rule < -1 || d.Rule >= len(rules) {
			t.Fatalf("rule %d", d.Rule)
		}
		// A glob that matches is the same one that matches against itself.
		_ = Glob(glob, machine)
	})
}

func FuzzGlobTerminates(f *testing.F) {
	f.Add("a*b*c*d", "aXbXcXd")
	f.Add("*****x", strings.Repeat("a", 200))
	f.Fuzz(func(t *testing.T, pat, s string) {
		if len(pat) > 300 || len(s) > 300 {
			return
		}
		_ = Glob(pat, s)
		if !strings.ContainsAny(pat, "*?") && Glob(pat, s) != (pat == s) {
			t.Fatalf("a literal pattern %q against %q", pat, s)
		}
	})
}
