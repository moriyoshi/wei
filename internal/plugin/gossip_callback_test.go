package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
)

type oneEnvSpecs struct{ spec api.EnvironmentSpec }

func (oneEnvSpecs) ListEnvironments(context.Context) ([]api.Environment, error) { return nil, nil }
func (o oneEnvSpecs) GetEnvironmentSpec(_ context.Context, env string) (api.EnvironmentSpec, error) {
	if env != "e" {
		return api.EnvironmentSpec{}, nil // an environment that is not there has no machines
	}
	return o.spec, nil
}

// The callback `gossip.machine-config` answers about one machine of the plugin's own environment, from the daemon's spec, and nothing else of the spec.
func TestGossipMachineConfigCallback(t *testing.T) {
	spec := api.EnvironmentSpec{Machines: []api.MachineSpec{{
		Name: "web",
		Gossip: &api.GossipSpec{Gather: api.GossipGatherInterval, Paths: []api.GossipPath{{Path: "/srv/app", Notes: []string{"memory"}}},
			Notes: []api.GossipNotes{{Path: "/home/u/notes", Name: "diary", Private: true}}},
		SyncedFolders: []api.SyncedFolder{{Guest: "/vagrant", Host: "/secret/host/path"}},
	}, {Name: "db"}}}
	s := &Service{o: Options{Specs: oneEnvSpecs{spec}}}
	ask := func(env, query string) (int, string) {
		r := &rt{env: env, m: Manifest{Name: api.GossipPlugin}}
		req := httptest.NewRequest("GET", "/v1/gossip/machine-config?"+query, nil)
		a := s.gossipMachineConfig(context.Background(), r, req)
		return a.Status, string(a.Body)
	}
	st, body := ask("e", "machine=web")
	if st != http.StatusOK {
		t.Fatalf("%d %s", st, body)
	}
	var cfg api.GossipMachineConfig
	if err := json.Unmarshal([]byte(body), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Machine != "web" || cfg.Gather != api.GossipGatherInterval || len(cfg.Paths) != 1 || len(cfg.Notes) != 1 || !cfg.Notes[0].Private ||
		len(cfg.Skip) != 1 || cfg.Skip[0] != "/vagrant" {
		t.Errorf("%+v", cfg)
	}
	if strings.Contains(body, "/secret/host/path") {
		t.Errorf("a host path is in the answer: %s", body)
	}
	// A machine with no gossip settings gathers nothing, by hand; a machine that is not there, or a name that is none, is refused; so is another environment's.
	if st, body := ask("e", "machine=db"); st != 200 || !strings.Contains(body, `"gather":"manual"`) {
		t.Errorf("db: %d %s", st, body)
	}
	for _, q := range []string{"machine=nope", "machine=../x", "machine=", ""} {
		if st, _ := ask("e", q); st == 200 {
			t.Errorf("%q was answered", q)
		}
	}
	if st, _ := ask("other", "machine=web"); st == 200 {
		t.Error("another environment's machine was answered")
	}
	if (&Service{}).gossipMachineConfig(context.Background(), &rt{env: "e"}, httptest.NewRequest("GET", "/?machine=web", nil)).Status == 200 {
		t.Error("answered with no specs")
	}
}
