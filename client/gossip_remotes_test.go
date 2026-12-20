package client_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
)

// Each call of the plugin egress and Gossip remote client goes to the route of the API, with the method and the body it says, and decodes the
// metadata of the answer.
func TestPluginEgressAndGossipRemoteRoutes(t *testing.T) {
	type seen struct{ method, path, body string }
	var got []seen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, seen{r.Method, r.URL.EscapedPath(), string(b)})
		w.Header().Set("Content-Type", "application/json")
		meta := `{}`
		switch {
		case strings.HasSuffix(r.URL.Path, "/egress/rules") && r.Method == "GET":
			meta = `[{"id":"r_1","action":"allow","host":"github.com"}]`
		case strings.HasSuffix(r.URL.Path, "/remotes") && r.Method == "GET":
			meta = `{"remotes":[{"name":"o"}],"proposals":[],"egress":"ok"}`
		case strings.HasSuffix(r.URL.Path, "/fetch"):
			meta = `{"remote":"o","fetch":{"ok":true,"refs":3},"refs":[]}`
		case strings.HasSuffix(r.URL.Path, "/policy"):
			meta = `{"action":"ask","rule":-1,"reason":"default"}`
		case r.Method == "DELETE" && !strings.HasSuffix(r.URL.Path, "/credential"):
			_, _ = w.Write([]byte(`{"type":"sync","status":"Success","status_code":200}`))
			return
		}
		_, _ = w.Write([]byte(`{"type":"sync","status":"Success","status_code":200,"metadata":` + meta + `}`))
	}))
	defer srv.Close()
	c := client.NewHTTP(srv.URL)
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err := c.GetPluginEgress(ctx, "shop", "gossip")
	must(err)
	rules, err := c.ListPluginEgressRules(ctx, "shop", "gossip")
	must(err)
	if len(rules) != 1 || rules[0].ID != "r_1" {
		t.Errorf("%+v", rules)
	}
	_, err = c.AddPluginEgressRule(ctx, "shop", "gossip", api.EgressRuleRequest{Action: "allow", Host: "github.com"})
	must(err)
	_, err = c.UpdatePluginEgressRule(ctx, "shop", "gossip", "r 1", api.EgressRuleRequest{Host: "github.com"})
	must(err)
	must(c.DeletePluginEgressRule(ctx, "shop", "gossip", "r_1"))
	l, err := c.ListGossipRemotes(ctx, "shop")
	must(err)
	if len(l.Remotes) != 1 || l.Egress != "ok" {
		t.Errorf("%+v", l)
	}
	_, err = c.AddGossipRemote(ctx, "shop", api.GossipRemoteSpec{Name: "o", URL: "https://github.com/a/b.git"})
	must(err)
	_, err = c.GetGossipRemote(ctx, "shop", "o")
	must(err)
	_, err = c.SetGossipRemote(ctx, "shop", "o", api.GossipRemoteUpdate{URL: "https://github.com/a/b.git"})
	must(err)
	_, err = c.SetGossipRemoteCredential(ctx, "shop", "o", api.GossipCredentialRequest{Kind: "bearer", Secret: "tok"})
	must(err)
	_, err = c.DeleteGossipRemoteCredential(ctx, "shop", "o")
	must(err)
	res, err := c.FetchGossipRemote(ctx, "shop", "o")
	must(err)
	if !res.Fetch.OK || res.Fetch.Refs != 3 {
		t.Errorf("%+v", res)
	}
	d, err := c.EvaluateGossipRemotePolicy(ctx, "shop", "o", api.GossipPolicyQuery{Machine: "web", Ref: "x", To: "y"})
	must(err)
	if d.Action != "ask" || d.Rule != -1 {
		t.Errorf("%+v", d)
	}
	_, err = c.ConfirmGossipProposal(ctx, "shop", "o", "sha256:abcdef01")
	must(err)
	must(c.DeclineGossipProposal(ctx, "shop", "o"))
	must(c.DeleteGossipRemote(ctx, "shop", "o"))

	want := []seen{
		{"GET", "/wei/1.0/environments/shop/plugins/gossip/egress", ""},
		{"GET", "/wei/1.0/environments/shop/plugins/gossip/egress/rules", ""},
		{"POST", "/wei/1.0/environments/shop/plugins/gossip/egress/rules", `{"action":"allow","host":"github.com"}`},
		{"PATCH", "/wei/1.0/environments/shop/plugins/gossip/egress/rules/r%201", `{"host":"github.com"}`},
		{"DELETE", "/wei/1.0/environments/shop/plugins/gossip/egress/rules/r_1", ""},
		{"GET", "/wei/1.0/environments/shop/gossip/remotes", ""},
		{"POST", "/wei/1.0/environments/shop/gossip/remotes", `{"name":"o","url":"https://github.com/a/b.git"}`},
		{"GET", "/wei/1.0/environments/shop/gossip/remotes/o", ""},
		{"PUT", "/wei/1.0/environments/shop/gossip/remotes/o", `{"url":"https://github.com/a/b.git"}`},
		{"PUT", "/wei/1.0/environments/shop/gossip/remotes/o/credential", `{"kind":"bearer","secret":"tok"}`},
		{"DELETE", "/wei/1.0/environments/shop/gossip/remotes/o/credential", ""},
		{"POST", "/wei/1.0/environments/shop/gossip/remotes/o/fetch", ""},
		{"POST", "/wei/1.0/environments/shop/gossip/remotes/o/policy", ""},
		{"POST", "/wei/1.0/environments/shop/gossip/remotes/proposals/o", `{"digest":"sha256:abcdef01"}`},
		{"DELETE", "/wei/1.0/environments/shop/gossip/remotes/proposals/o", ""},
		{"DELETE", "/wei/1.0/environments/shop/gossip/remotes/o", ""},
	}
	if len(got) != len(want) {
		t.Fatalf("%d requests, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		g := got[i]
		if g.method != w.method || g.path != w.path {
			t.Errorf("%d: %s %s, want %s %s", i, g.method, g.path, w.method, w.path)
		}
		if w.body != "" && g.body != w.body {
			t.Errorf("%d: body %s, want %s", i, g.body, w.body)
		}
	}
	var q api.GossipPolicyQuery
	if err := json.Unmarshal([]byte(got[12].body), &q); err != nil || q.Machine != "web" {
		t.Errorf("the policy query: %s", got[12].body)
	}
}
