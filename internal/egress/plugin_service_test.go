package egress_test

import (
	"context"
	"strings"
	"testing"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/egress"
	"github.com/moriyoshi/wei/internal/egress/egresstest"
)

// A plugin's container is a subject with a real guest agent in listen-only mode: what its manifest does not ask for is refused with no question,
// what it asks for is a question that a person answers with `once` or `plugin`, and the environment's view lists it apart from the machines.
func TestPluginSubjectEndToEnd(t *testing.T) {
	host := egresstest.NewHost(t)
	inet := egresstest.NewInternet(t)
	ref := egress.NewRefuserWith(func() []netipPrefix { return nil })
	guest := host.Add("e", "plugin:gossip")
	web := host.Add("e", "web")
	_ = web
	svc, err := egress.New(egress.Options{Config: egress.Config{Enabled: true, Ask: true, HoldSeconds: 20}, Host: host, Refuser: ref, Dialer: inet.Dialer(ref), ReconcileEvery: 50 * time.Millisecond, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	svc.SetDeclared("e", "gossip", egress.Declared{Entries: []string{"mirror.example.org:80"}})
	svc.Start(context.Background())
	t.Cleanup(svc.Close)
	inet.Name("mirror.example.org", "8.8.4.4")
	inet.Name("evil.example.org", "8.8.8.8")
	inet.HTTP("8.8.4.4", 80, helloHandler("origin"))
	inet.HTTP("8.8.8.8", 80, helloHandler("evil"))

	deadline := time.Now().Add(10 * time.Second)
	for {
		if p, ok := svc.PluginEgress("e", "gossip"); ok && p.State == "ok" {
			if p.Plugin != "gossip" || p.Kind != provapi.EgressPluginFirstParty || len(p.Declared) != 1 || p.Declared[0] != "mirror.example.org:80" {
				t.Fatalf("%+v", p)
			}
			break
		}
		if time.Now().After(deadline) {
			p, ok := svc.PluginEgress("e", "gossip")
			t.Fatalf("the plugin's proxy was not attached: %v %+v", ok, p)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st := guest.GetStatus(); len(st.Settings) != 1 || !strings.Contains(st.Settings[0], "listening only") {
		t.Errorf("the agent wrote settings in a plugin's container: %+v", st)
	}
	env := svc.Environment("e")
	if len(env.Plugins) != 1 || env.Plugins[0].Plugin != "gossip" {
		t.Errorf("plugins: %+v", env.Plugins)
	}
	for _, m := range env.Machines {
		if strings.HasPrefix(string(m.Machine), "plugin:") {
			t.Errorf("a plugin is listed as a machine: %+v", m)
		}
	}

	c := guest.ProxyClient()
	// Outside the manifest: refused, with no question.
	resp, err := c.Get("http://evil.example.org/x")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 || resp.Header.Get("X-Wei-Egress") != "refused" {
		t.Errorf("outside the manifest: %d %v", resp.StatusCode, resp.Header)
	}
	if n := len(svc.PendingOf("e")); n != 0 {
		t.Errorf("%d questions for what the manifest does not ask for", n)
	}
	// Inside it: a question, answered with plugin.
	type res struct {
		st   int
		body string
	}
	ch := make(chan res, 1)
	go func() {
		st, body, _ := get(t, c, "http://mirror.example.org/a")
		ch <- res{st, body}
	}()
	var q provapi.EgressPending
	for i := 0; i < 500; i++ {
		if ps := svc.PendingOf("e"); len(ps) > 0 && ps[0].State == "waiting" {
			q = ps[0]
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(q.Plugins) != 1 || q.Plugins[0] != "gossip" || len(q.Machines) != 0 || q.Destination != "mirror.example.org" {
		t.Fatalf("the question: %+v", q)
	}
	if _, err := svc.Decide("e", q.ID, provapi.EgressDecision{Decision: "allow", Scope: "environment"}, "t"); err == nil {
		t.Fatal("environment was taken for a plugin's question")
	}
	if _, err := svc.Decide("e", q.ID, provapi.EgressDecision{Decision: "allow", Scope: "plugin"}, "t"); err != nil {
		t.Fatal(err)
	}
	if r := <-ch; r.st != 200 || r.body != "origin GET /a" {
		t.Fatalf("%+v", r)
	}
	p, _ := svc.PluginEgress("e", "gossip")
	if len(p.Rules) != 1 || p.Rules[0].Plugin != "gossip" || p.Counters.Allowed == 0 || p.Counters.Refused == 0 {
		t.Errorf("%+v", p)
	}
	// The same destination for a machine is its own question: the plugin's rule is not its rule.
	if len(svc.Rules("e")) != 1 {
		t.Errorf("rules: %+v", svc.Rules("e"))
	}
	// Plugin rules and log lines say the plugin, not a machine.
	for _, e := range svc.Log("e", time.Time{}, 100) {
		if strings.HasPrefix(e.Machine, "plugin:") {
			t.Errorf("a log line names the subject as a machine: %+v", e)
		}
	}
}
