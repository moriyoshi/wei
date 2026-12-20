package vagrantfile

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const gossipRemotesFull = `  config.wei.gossip.remotes = [{
    name: "origin",
    url: "https://git.example.org/team/repo.git",
    fetch: { every: 3600 },
    push: [
      { from: "*/wip/*", action: :deny },
      { machine: "web", to: "wei/*", action: :allow, sign: :resign, where: { commits: 50, ff: true }, rate: 6 },
      { "label" => "ai", "kind" => "notes", "action" => "ask", protected: :ask, key: "SHA256:abc", override: :never, where: { files: 20, bytes: 1000000 } },
    ],
  }]
`

// `config.wei.gossip.remotes` proposes the remotes of the environment's Gossip: the shape is the API's (field names, enums as symbols or strings),
// `fetch` given means enabled, and nothing is a Problem.
func TestConfigWeiGossipRemotesProposes(t *testing.T) {
	for _, interp := range interpreters {
		t.Run(interp, func(t *testing.T) {
			needInterp(t, interp)
			cfg := loadWei(t, interp, gossipRemotesFull)
			if len(cfg.Problems) != 0 || len(cfg.Warnings) != 0 {
				t.Fatalf("%s\n%v", problems(cfg), cfg.Warnings)
			}
			want := []WeiGossipRemote{{
				Name: "origin", URL: "https://git.example.org/team/repo.git",
				Fetch: &WeiGossipFetch{Enabled: true, EverySeconds: 3600},
				Push: []WeiGossipPushRule{
					{From: "*/wip/*", Action: "deny"},
					{Machine: "web", To: "wei/*", Action: "allow", Sign: "resign", Where: &WeiGossipPushWhere{Commits: 50, FF: true}, Rate: 6},
					{Label: "ai", Kind: "notes", Action: "ask", Protected: "ask", Key: "SHA256:abc", Override: "never", Where: &WeiGossipPushWhere{Files: 20, Bytes: 1000000}},
				},
			}}
			if !reflect.DeepEqual(cfg.WeiGossipRemotes, want) {
				t.Errorf("got  %+v\nwant %+v", cfg.WeiGossipRemotes, want)
			}

			one := func(body string) []WeiGossipRemote {
				t.Helper()
				c := loadWei(t, interp, body)
				if len(c.Problems) != 0 {
					t.Fatalf("%s\n%s", body, problems(c))
				}
				return c.WeiGossipRemotes
			}
			if got := one("  config.wei.gossip.remotes = [{ name: \"a\", url: \"https://git.example.org/t/r.git\", fetch: { enabled: true, every_seconds: 600 } }]\n"); got[0].Fetch == nil || *got[0].Fetch != (WeiGossipFetch{Enabled: true, EverySeconds: 600}) {
				t.Errorf("enabled/every_seconds: %+v", got)
			}
			if got := one("  config.wei.gossip.remotes = [{ name: \"a\", url: \"https://git.example.org/t/r.git\", fetch: true }]\n"); got[0].Fetch == nil || !got[0].Fetch.Enabled || got[0].Fetch.EverySeconds != 0 {
				t.Errorf("fetch: true: %+v", got)
			}
			if got := one("  config.wei.gossip.remotes = [{ name: \"a\", url: \"https://git.example.org/t/r.git\" }]\n"); got[0].Fetch != nil || len(got[0].Push) != 0 {
				t.Errorf("no fetch said: %+v", got)
			}
			if got := one("  config.wei.gossip.remotes << { name: \"a\", url: \"https://git.example.org/t/r.git\" }\n"); len(got) != 1 {
				t.Errorf("appended: %+v", got)
			}
			if got := one("  config.wei.gossip.remotes = { name: \"a\", url: \"https://git.example.org/t/r.git\" }\n"); len(got) != 1 {
				t.Errorf("one hash: %+v", got)
			}
			if got := one(""); len(got) != 0 {
				t.Errorf("nothing said: %+v", got)
			}
			if got := one("  config.wei.gossip.remotes = nil\n"); len(got) != 0 {
				t.Errorf("nil: %+v", got)
			}
		})
	}
}

// What the loader refuses, naming `config.wei.gossip.remotes[N].<key>` and never repeating a value.
func TestConfigWeiGossipRemotesRefuses(t *testing.T) {
	const secret = "hunter2-s3cr3t-value"
	const ok = `{ name: "a", url: "https://git.example.org/t/r.git"`
	var sixteen, seventeen []string
	for i := 0; i < 17; i++ {
		r := `{ name: "r` + string(rune('a'+i)) + `", url: "https://git.example.org/t/r.git" }`
		if i < 16 {
			sixteen = append(sixteen, r)
		}
		seventeen = append(seventeen, r)
	}
	cases := map[string]struct{ body, want string }{
		"credential":          {"  config.wei.gossip.remotes = [" + ok + ", credential: \"" + secret + "\" }]\n", "config.wei.gossip.remotes[0].credential: is a credential"},
		"credentials":         {"  config.wei.gossip.remotes = [" + ok + ", credentials: { token: \"" + secret + "\" } }]\n", "config.wei.gossip.remotes[0].credentials: is a credential"},
		"token":               {"  config.wei.gossip.remotes = [" + ok + ", token: \"" + secret + "\" }]\n", "config.wei.gossip.remotes[0].token: is a credential"},
		"password":            {"  config.wei.gossip.remotes = [" + ok + ", password: \"" + secret + "\" }]\n", "config.wei.gossip.remotes[0].password: is a credential"},
		"secret":              {"  config.wei.gossip.remotes = [" + ok + ", secret: \"" + secret + "\" }]\n", "config.wei.gossip.remotes[0].secret: is a credential"},
		"key":                 {"  config.wei.gossip.remotes = [" + ok + ", key: \"" + secret + "\" }]\n", "config.wei.gossip.remotes[0].key: is a credential"},
		"auth":                {"  config.wei.gossip.remotes = [" + ok + ", auth: \"" + secret + "\" }]\n", "config.wei.gossip.remotes[0].auth: is a credential"},
		"header":              {"  config.wei.gossip.remotes = [" + ok + ", header: \"Authorization: " + secret + "\" }]\n", "config.wei.gossip.remotes[0].header: is a credential"},
		"userinfo":            {"  config.wei.gossip.remotes = [" + ok + ", userinfo: \"" + secret + "\" }]\n", "config.wei.gossip.remotes[0].userinfo: is a credential"},
		"a string key":        {"  config.wei.gossip.remotes = [" + ok + ", \"Token\" => \"" + secret + "\" }]\n", "config.wei.gossip.remotes[0].Token: is a credential"},
		"on the second":       {"  config.wei.gossip.remotes = [" + ok + " }, { name: \"b\", url: \"https://git.example.org/t/b.git\", password: \"" + secret + "\" }]\n", "config.wei.gossip.remotes[1].password: is a credential"},
		"in a fetch":          {"  config.wei.gossip.remotes = [" + ok + ", fetch: { every: 3600, token: \"" + secret + "\" } }]\n", "config.wei.gossip.remotes[0].fetch.token: is a credential"},
		"in a rule":           {"  config.wei.gossip.remotes = [" + ok + ", push: [{ from: \"*\", password: \"" + secret + "\" }] }]\n", "config.wei.gossip.remotes[0].push[0].password: is a credential"},
		"an unknown key":      {"  config.wei.gossip.remotes = [" + ok + ", mirror: true }]\n", "config.wei.gossip.remotes[0].mirror: is not a field here"},
		"a typo":              {"  config.wei.gossip.remotes = [" + ok + ", fech: true }]\n", "did you mean fetch?"},
		"an unknown fetch":    {"  config.wei.gossip.remotes = [" + ok + ", fetch: { hourly: true } }]\n", "config.wei.gossip.remotes[0].fetch.hourly: is not a field here"},
		"an unknown rule key": {"  config.wei.gossip.remotes = [" + ok + ", push: [{ from: \"*\", allow: true }] }]\n", "config.wei.gossip.remotes[0].push[0].allow: is not a field here"},
		"an unknown bound":    {"  config.wei.gossip.remotes = [" + ok + ", push: [{ from: \"*\", where: { lines: 3 } }] }]\n", "config.wei.gossip.remotes[0].push[0].where.lines: is not a field here"},
		"url is a number":     {"  config.wei.gossip.remotes = [{ name: \"a\", url: 3 }]\n", "config.wei.gossip.remotes[0].url: is text"},
		"name is a list":      {"  config.wei.gossip.remotes = [{ name: [\"a\"], url: \"https://git.example.org/t/r.git\" }]\n", "config.wei.gossip.remotes[0].name: is text"},
		"fetch is text":       {"  config.wei.gossip.remotes = [" + ok + ", fetch: \"hourly\" }]\n", "config.wei.gossip.remotes[0].fetch: is true or"},
		"every is text":       {"  config.wei.gossip.remotes = [" + ok + ", fetch: { every: \"3600\" } }]\n", "config.wei.gossip.remotes[0].fetch.every: is a whole number"},
		"every twice":         {"  config.wei.gossip.remotes = [" + ok + ", fetch: { every: 3600, every_seconds: 600 } }]\n", "config.wei.gossip.remotes[0].fetch.every_seconds: says what every does"},
		"enabled is text":     {"  config.wei.gossip.remotes = [" + ok + ", fetch: { enabled: \"yes\" } }]\n", "config.wei.gossip.remotes[0].fetch.enabled: is true or false"},
		"push is text":        {"  config.wei.gossip.remotes = [" + ok + ", push: [\"allow\"] }]\n", "config.wei.gossip.remotes[0].push[0]: is a hash"},
		"rate is text":        {"  config.wei.gossip.remotes = [" + ok + ", push: [{ from: \"*\", rate: \"6\" }] }]\n", "config.wei.gossip.remotes[0].push[0].rate: is a whole number"},
		"action is a number":  {"  config.wei.gossip.remotes = [" + ok + ", push: [{ from: \"*\", action: 1 }] }]\n", "config.wei.gossip.remotes[0].push[0].action: is text"},
		"where is a number":   {"  config.wei.gossip.remotes = [" + ok + ", push: [{ from: \"*\", where: 5 }] }]\n", "config.wei.gossip.remotes[0].push[0].where: is a hash"},
		"ff is text":          {"  config.wei.gossip.remotes = [" + ok + ", push: [{ from: \"*\", where: { ff: \"true\" } }] }]\n", "config.wei.gossip.remotes[0].push[0].where.ff: is true or false"},
		"commits is a float":  {"  config.wei.gossip.remotes = [" + ok + ", push: [{ from: \"*\", where: { commits: 1.5 } }] }]\n", "config.wei.gossip.remotes[0].push[0].where.commits: is a whole number"},
		"a remote is text":    {"  config.wei.gossip.remotes = [\"https://git.example.org/t/r.git\"]\n", "config.wei.gossip.remotes[0]: is a hash"},
		"no name":             {"  config.wei.gossip.remotes = [{ url: \"https://git.example.org/t/r.git\" }]\n", "config.wei.gossip.remotes[0].name: is needed"},
		"no url":              {"  config.wei.gossip.remotes = [{ name: \"a\" }]\n", "config.wei.gossip.remotes[0].url: is needed"},
		"seventeen remotes":   {"  config.wei.gossip.remotes = [" + strings.Join(seventeen, ", ") + "]\n", "config.wei.gossip.remotes: lists 17 remotes: at most 16"},
		"an unknown setting":  {"  config.wei.gossip.mirrors = []\n", "config.wei.gossip.mirrors: unknown setting"},
		"a typo of remotes":   {"  config.wei.gossip.remote = []\n", "did you mean config.wei.gossip.remotes?"},
		"inside a machine":    {"  config.vm.define \"a\" do |a|\n    a.wei.gossip.remotes = [" + ok + " }]\n  end\n", "config.wei: is for the whole Vagrantfile"},
	}
	for _, interp := range interpreters {
		t.Run(interp, func(t *testing.T) {
			needInterp(t, interp)
			for what, c := range cases {
				cfg := loadWei(t, interp, c.body)
				got := problems(cfg)
				if !strings.Contains(got, c.want) {
					t.Errorf("%s: want a problem with %q, got:\n%s", what, c.want, got)
				}
				if strings.Contains(got, secret) || strings.Contains(strings.Join(warningTexts(cfg), "\n"), secret) {
					t.Errorf("%s: a problem repeats a value:\n%s", what, got)
				}
				if len(cfg.WeiGossipRemotes) != 0 && what != "inside a machine" && what != "seventeen remotes" {
					// A refused remote is not carried on (the others may be).
					for _, r := range cfg.WeiGossipRemotes {
						if r.Name == "a" && what != "on the second" {
							t.Errorf("%s: the refused remote is in the result: %+v", what, r)
						}
					}
				}
				if what == "inside a machine" && len(cfg.WeiGossipRemotes) != 0 {
					t.Errorf("a machine's block proposed a remote: %+v", cfg.WeiGossipRemotes)
				}
				if what == "seventeen remotes" && len(cfg.WeiGossipRemotes) != 0 {
					t.Errorf("17 remotes: some were carried on: %d", len(cfg.WeiGossipRemotes))
				}
			}
			if cfg := loadWei(t, interp, "  config.wei.gossip.remotes = ["+strings.Join(sixteen, ", ")+"]\n"); len(cfg.Problems) != 0 || len(cfg.WeiGossipRemotes) != 16 {
				t.Errorf("16 remotes: %d\n%s", len(cfg.WeiGossipRemotes), problems(cfg))
			}
		})
	}
}

func warningTexts(cfg *Config) []string {
	var out []string
	for _, w := range cfg.Warnings {
		out = append(out, w.Setting+": "+w.Message)
	}
	return out
}

// The Vagrantfile's result carries no field that looks like a credential, whatever the Vagrantfile said.
func TestConfigWeiGossipRemotesCarryNoCredential(t *testing.T) {
	for _, interp := range interpreters {
		t.Run(interp, func(t *testing.T) {
			needInterp(t, interp)
			cfg := loadWei(t, interp, gossipRemotesFull)
			raw, err := json.Marshal(cfg.WeiGossipRemotes)
			if err != nil {
				t.Fatal(err)
			}
			var tree any
			if err := json.Unmarshal(raw, &tree); err != nil {
				t.Fatal(err)
			}
			var walk func(path string, v any)
			walk = func(path string, v any) {
				switch x := v.(type) {
				case map[string]any:
					for k, w := range x {
						low := strings.ToLower(k)
						// `key` of a push rule is the fingerprint of a signing key, which is public.
						if (path != "[].push[]" || k != "key") && (strings.Contains(low, "token") || strings.Contains(low, "secret") || strings.Contains(low, "password") ||
							strings.Contains(low, "credential") || strings.Contains(low, "auth") || strings.Contains(low, "header") || strings.Contains(low, "userinfo") || low == "key") {
							t.Errorf("%s.%s looks like a credential in %s", path, k, raw)
						}
						walk(path+"."+k, w)
					}
				case []any:
					for _, w := range x {
						walk(path+"[]", w)
					}
				}
			}
			walk("", tree)
		})
	}
}
