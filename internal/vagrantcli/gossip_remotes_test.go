package vagrantcli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/vagrantfile"
)

func gossipRemoteConfig(remote vagrantfile.WeiGossipRemote) *vagrantfile.Config {
	return &vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}, WeiGossipRemotes: []vagrantfile.WeiGossipRemote{remote}}
}

// A Vagrantfile that lists remotes (config.wei.gossip.remotes) proposes them: the spec on the daemon carries them as the API's fields, and neither the
// spec nor what `validate` says has a field that looks like a credential.
func TestAVagrantfileProposesGossipRemotes(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(gossipRemoteConfig(vagrantfile.WeiGossipRemote{
		Name: "origin", URL: "https://git.example.org/team/repo.git",
		Fetch: &vagrantfile.WeiGossipFetch{Enabled: true, EverySeconds: 3600},
		Push: []vagrantfile.WeiGossipPushRule{
			{From: "*/wip/*", Action: "deny"},
			{Machine: "web", To: "wei/*", Action: "allow", Sign: "resign", Where: &vagrantfile.WeiGossipPushWhere{Commits: 50, FF: true}, Rate: 6},
		},
	}))
	res := p.must("validate")
	for _, bad := range []string{"token", "secret", "password", "credential", "userinfo"} {
		lacks(t, "validate", strings.ToLower(res.out+res.errOut), bad)
	}
	p.must("up")
	spec, err := r.cl.GetEnvironmentSpec(context.Background(), envNameOf(t, p))
	if err != nil {
		t.Fatal(err)
	}
	if spec.Gossip == nil || len(spec.Gossip.Remotes) != 1 {
		t.Fatalf("the proposal is not in the spec: %+v", spec.Gossip)
	}
	got := spec.Gossip.Remotes[0]
	if got.Name != "origin" || got.URL != "https://git.example.org/team/repo.git" || got.Fetch == nil || !got.Fetch.Enabled || got.Fetch.EverySeconds != 3600 || len(got.Push) != 2 {
		t.Errorf("%+v", got)
	}
	if got.Push[1].Rate != 6 || got.Push[1].Where.Commits != 50 || !got.Push[1].Where.FF || got.Push[1].Sign != "resign" || got.Push[0].Action != "deny" {
		t.Errorf("rules: %+v", got.Push)
	}
	raw, _ := json.Marshal(spec.Gossip)
	for _, bad := range []string{"token", "secret", "password", "credential", "userinfo", "authorization", "header"} {
		if strings.Contains(strings.ToLower(string(raw)), bad) {
			t.Errorf("the spec carries %q: %s", bad, raw)
		}
	}
}

// What the API refuses about a remote is refused before anything is sent, in the Vagrantfile's words, and the refusal does not repeat the address.
func TestAVagrantfileRefusesGossipRemotesNamingTheSetting(t *testing.T) {
	t.Parallel()
	const secret = "hunter2-s3cr3t-value"
	ok := vagrantfile.WeiGossipRemote{Name: "origin", URL: "https://git.example.org/team/repo.git"}
	with := func(f func(*vagrantfile.WeiGossipRemote)) vagrantfile.WeiGossipRemote {
		r := ok
		f(&r)
		return r
	}
	for what, c := range map[string]struct {
		remote vagrantfile.WeiGossipRemote
		want   string
	}{
		"userinfo": {with(func(r *vagrantfile.WeiGossipRemote) {
			r.URL = "https://alice:" + secret + "@git.example.org/team/repo.git"
		}), "config.wei.gossip.remotes[0].url: an address carries no user name or password"},
		"a token":       {with(func(r *vagrantfile.WeiGossipRemote) { r.URL = "https://" + secret + "@git.example.org/team/repo.git" }), "config.wei.gossip.remotes[0].url: an address carries no user name or password"},
		"ssh":           {with(func(r *vagrantfile.WeiGossipRemote) { r.URL = "ssh://git.example.org/team/repo.git" }), "config.wei.gossip.remotes[0].url: only https://"},
		"a query":       {with(func(r *vagrantfile.WeiGossipRemote) { r.URL = "https://git.example.org/team/repo.git?token=" + secret }), "config.wei.gossip.remotes[0].url: an address has no query or fragment"},
		"a name":        {with(func(r *vagrantfile.WeiGossipRemote) { r.Name = "upstream" }), "config.wei.gossip.remotes[0].name:"},
		"a dotted name": {with(func(r *vagrantfile.WeiGossipRemote) { r.Name = "a.b" }), "config.wei.gossip.remotes[0].name:"},
		"too often": {with(func(r *vagrantfile.WeiGossipRemote) {
			r.Fetch = &vagrantfile.WeiGossipFetch{Enabled: true, EverySeconds: 5}
		}), "config.wei.gossip.remotes[0].fetch.every_seconds:"},
		"a rule": {with(func(r *vagrantfile.WeiGossipRemote) {
			r.Push = []vagrantfile.WeiGossipPushRule{{From: "*", Action: "deny"}, {From: "*", Action: "allow"}}
		}), "config.wei.gossip.remotes[0].push[1]"},
		"a bad enum": {with(func(r *vagrantfile.WeiGossipRemote) {
			r.Push = []vagrantfile.WeiGossipPushRule{{From: "*", Action: "permit"}}
		}), "config.wei.gossip.remotes[0].push[0].action:"},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			r := startRig(t)
			p := r.project(gossipRemoteConfig(c.remote))
			for _, cmd := range []string{"validate", "up"} {
				res := p.do(cmd)
				if res.code == 0 {
					t.Fatalf("%s accepted it:\n%s", cmd, res.out)
				}
				all := res.out + res.errOut
				contains(t, cmd, all, c.want, "nothing was sent to the daemon")
				lacks(t, cmd, all, secret)
			}
		})
	}
	t.Run("two remotes with one name", func(t *testing.T) {
		t.Parallel()
		r := startRig(t)
		cfg := gossipRemoteConfig(ok)
		cfg.WeiGossipRemotes = append(cfg.WeiGossipRemotes, ok)
		res := r.project(cfg).do("validate")
		contains(t, "validate", res.out+res.errOut, "config.wei.gossip.remotes[1].name: two remotes have this name")
	})
}
