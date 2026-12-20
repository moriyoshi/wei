package vagrantcli

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/rest/response"
)

func samplePluginEgress() api.EgressPlugin {
	return api.EgressPlugin{Plugin: "gossip", Environment: "shop", Kind: api.EgressPluginFirstParty, State: "ok", Port: 3128,
		Declared: []string{"github.com:443", api.PluginEgressDaemon}, DaemonRules: true, Connections: 2,
		Counters: api.EgressCounters{Allowed: 7, Denied: 1, Refused: 3},
		Rules: []api.EgressRule{
			{ID: "r_9", Environment: "shop", Plugin: "gossip", Action: "allow", Host: "github.com", Ports: []int{443}, Source: "person"},
			{ID: "r_10", Environment: "shop", Plugin: "gossip", Action: "allow", Host: "git.example.org", Ports: []int{443}, Source: "daemon", CreatedBy: "gossip remote origin", Inspect: true},
		},
		Pending: []api.EgressPending{{ID: "p_1", Environment: "shop", Plugins: []string{"gossip"}, Destination: "github.com", Port: 443, State: "waiting", Attempts: 1}}}
}

// egressFake answers the routes of the egress commands, with a plugin among the subjects.
func egressFake(t *testing.T) *fakeWei {
	pl := samplePluginEgress()
	machineQ := api.EgressPending{ID: "p_2", Environment: "shop", Machines: []string{"web"}, Destination: "pypi.org", Port: 443, State: "waiting", Attempts: 1}
	rules := append([]api.EgressRule{{ID: "r_1", Environment: "shop", Action: "deny", Host: "bad.example.net", Ports: []int{443}, Source: "person"},
		{ID: "r_2", Environment: "shop", Machine: "web", Action: "allow", Host: "pypi.org", Ports: []int{443}, Source: "spec"}}, pl.Rules...)
	base := "/wei/1.0/environments/shop"
	return newFakeWei(t, func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		key := r.Method + " " + r.URL.Path
		switch key {
		case "GET /wei/1.0/egress":
			syncJSON(w, api.EgressOverview{Enabled: true, Helper: api.EgressHelper{State: "ok"}, Settings: api.EgressSettings{OnceSeconds: 240}, Pending: append([]api.EgressPending{machineQ}, pl.Pending...)})
		case "GET " + base + "/egress":
			syncJSON(w, api.EgressEnvironment{Environment: "shop", Rules: rules, Machines: []api.EgressMachine{}, Plugins: []api.EgressPlugin{pl}})
		case "GET " + base + "/egress/rules":
			syncJSON(w, rules)
		case "GET " + base + "/plugins/gossip/egress":
			syncJSON(w, pl)
		case "GET " + base + "/plugins/nothing/egress":
			response.NotFound(w, "the plugin has no way out")
		case "POST " + base + "/plugins/gossip/egress/rules":
			var req api.EgressRuleRequest
			jsonOf(t, string(body), &req)
			if req.Host == "evil.example.net" {
				response.Error(w, http.StatusBadRequest, "invalid request", &api.ErrorMetadata{Code: api.CodeEgressNotDeclared,
					Fields: api.FieldErrors{{Pointer: "/host", Reason: "the plugin's manifest does not ask for evil.example.net:443", Code: api.CodeEgressNotDeclared}}})
				return true
			}
			syncJSON(w, api.EgressRule{ID: "r_20", Environment: "shop", Plugin: "gossip", Action: req.Action, Host: req.Host, Ports: req.Ports, Source: "person"})
		case "POST " + base + "/egress/rules":
			var req api.EgressRuleRequest
			jsonOf(t, string(body), &req)
			syncJSON(w, api.EgressRule{ID: "r_21", Environment: "shop", Machine: req.Machine, Action: req.Action, Host: req.Host, Ports: req.Ports, Source: "person"})
		case "DELETE " + base + "/plugins/gossip/egress/rules/r_9", "DELETE " + base + "/egress/rules/r_1":
			response.Empty(w)
		case "POST " + base + "/egress/pending/p_1", "POST " + base + "/egress/pending/p_2":
			var d api.EgressDecision
			jsonOf(t, string(body), &d)
			if d.Scope == "once" {
				syncJSON(w, api.EgressDecisionResult{Pending: pl.Pending[0], Rules: []api.EgressRule{}})
				return true
			}
			syncJSON(w, api.EgressDecisionResult{Pending: pl.Pending[0], Rules: []api.EgressRule{{ID: "r_30", Environment: "shop", Plugin: "gossip", Action: d.Decision, Host: "github.com", Ports: []int{443}, Source: "person"}}})
		default:
			return false
		}
		return true
	})
}

func TestEgressStatusHasARowForEachPlugin(t *testing.T) {
	t.Parallel()
	f := egressFake(t)
	res := f.do("egress", "status", "--env", "shop")
	if res.code != 0 {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	contains(t, "status", res.out, "shop/plugin gossip", "plugin (first party), proxy attached", "may ask for: github.com:443, rules that the daemon makes",
		"2 connection(s) open; 7 allowed, 1 denied, 3 refused", "gossip (plugin)", "shop/web")
	lacks(t, "status", res.out, "No machine of environment")
	res = f.do("--machine-readable", "egress", "status", "--env", "shop")
	contains(t, "mr", res.out, "shop/plugin:gossip,egress-state,ok", "plugin:gossip")
}

func TestEgressAllowAndDenyForAPlugin(t *testing.T) {
	t.Parallel()
	f := egressFake(t)
	res := f.do("egress", "allow", "github.com", "--plugin", "gossip", "--port", "443", "--env", "shop")
	if res.code != 0 {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	contains(t, "allow", res.out, "Rule r_20: allow github.com port 443 for plugin gossip")
	var req api.EgressRuleRequest
	jsonOf(t, f.calls("POST", "/plugins/gossip/egress/rules")[0].Body, &req)
	if req.Action != "allow" || req.Host != "github.com" || req.Machine != "" || req.ExpiresIn != 0 {
		t.Errorf("%+v", req)
	}
	// --once is the daemon's window for an answer of once
	f.do("egress", "deny", "github.com", "--plugin", "gossip", "--once", "--env", "shop")
	req = api.EgressRuleRequest{}
	jsonOf(t, f.calls("POST", "/plugins/gossip/egress/rules")[1].Body, &req)
	if req.Action != "deny" || req.ExpiresIn != 240 {
		t.Errorf("--once: %+v", req)
	}
	// What the manifest does not declare: the API's refusal, naming the field.
	res = f.do("egress", "allow", "evil.example.net", "--plugin", "gossip", "--env", "shop")
	if res.code == 0 {
		t.Fatal("accepted")
	}
	contains(t, "refusal", res.errOut, "the destination (/host)", "does not ask for evil.example.net", "plugin egress gossip")
	// A machine and a plugin exclude each other, and nothing is sent.
	n := f.count()
	for _, args := range [][]string{
		{"egress", "allow", "github.com", "--plugin", "gossip", "--machine", "web"},
		{"egress", "allow", "github.com", "--plugin", "gossip", "--once", "--for", "1h"},
		{"egress", "allow", "github.com", "--scope", "environment"},
		{"egress", "allow", "github.com", "--once", "--scope", "machine"},
	} {
		res := f.do(append(args, "--env", "shop")...)
		if res.code == 0 {
			t.Errorf("%v accepted", args)
		}
	}
	if f.count() != n {
		t.Errorf("refused commands asked the daemon:\n%s", f.log())
	}
	res = f.do("egress", "allow", "github.com", "--plugin", "gossip", "--machine", "web", "--env", "shop")
	contains(t, "exclude", res.errOut, "--plugin and --machine exclude each other")
}

func TestEgressQuestionsOfAPlugin(t *testing.T) {
	t.Parallel()
	f := egressFake(t)
	res := f.do("egress", "pending")
	contains(t, "pending", res.out, "shop/gossip (plugin)", "github.com:443", "asked by a plugin", "shop/web", "pypi.org:443")
	lacks(t, "pending", res.out, "plugin:gossip")
	res = f.do("--machine-readable", "egress", "pending")
	contains(t, "mr", res.out, "shop/plugin:gossip")

	// The default answer is for the plugin; once is the other one.
	res = f.do("egress", "allow", "p_1")
	if res.code != 0 {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	contains(t, "answer", res.out, "Rule r_30: allow github.com port 443 for plugin gossip")
	var d api.EgressDecision
	jsonOf(t, f.calls("POST", "/pending/p_1")[0].Body, &d)
	if d.Scope != "plugin" || d.Decision != "allow" {
		t.Errorf("%+v", d)
	}
	f.do("egress", "deny", "p_1", "--once")
	d = api.EgressDecision{}
	jsonOf(t, f.calls("POST", "/pending/p_1")[1].Body, &d)
	if d.Scope != "once" || d.Decision != "deny" {
		t.Errorf("%+v", d)
	}
	n := f.count()
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"egress", "allow", "p_1", "--scope", "environment"}, "--scope environment"},
		{[]string{"egress", "allow", "p_1", "--scope", "machine"}, "--scope machine"},
		{[]string{"egress", "allow", "p_1", "--machine", "web"}, "--machine"},
		{[]string{"egress", "allow", "p_1", "--plugin", "other"}, "--plugin other"},
		{[]string{"egress", "allow", "p_2", "--scope", "plugin"}, "--scope plugin"},
		{[]string{"egress", "allow", "p_2", "--plugin", "gossip"}, "--plugin"},
	} {
		res := f.do(c.args...)
		if res.code == 0 || !strings.Contains(res.errOut, c.want) {
			t.Errorf("%v: %d %s", c.args, res.code, res.errOut)
		}
	}
	if f.count() != n+6*1 { // each of them read the questions, and none answered
		for _, r := range f.reqs[n:] {
			if r.Method == "POST" {
				t.Errorf("a refused answer was sent: %+v", r)
			}
		}
	}
	// A machine's question still defaults to the machine.
	f.do("egress", "allow", "p_2")
	d = api.EgressDecision{}
	jsonOf(t, f.calls("POST", "/pending/p_2")[0].Body, &d)
	if d.Scope != "machine" {
		t.Errorf("%+v", d)
	}
}

func TestEgressRulesHaveAForColumnAndDaemonRulesStay(t *testing.T) {
	t.Parallel()
	f := egressFake(t)
	res := f.do("egress", "rules", "--env", "shop")
	if res.code != 0 {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	contains(t, "rules", res.out, "FOR", "MADE BY", "the environment", "plugin gossip", "web ", "made by the daemon (gossip remote origin)", "from person", "from spec")
	for _, line := range strings.Split(res.out, "\n") {
		switch {
		case strings.Contains(line, "bad.example.net"):
			contains(t, "the environment's rule", line, "the environment")
		case strings.Contains(line, "git.example.org"):
			contains(t, "the daemon's rule", line, "plugin gossip", "made by the daemon")
			lacks(t, "the daemon's rule", line, "from daemon")
		}
	}
	// A daemon rule is not removed by the person's command; the others are, by their own route.
	n := f.count()
	res = f.do("egress", "rules", "rm", "r_10", "--env", "shop")
	if res.code == 0 || !strings.Contains(res.errOut, "made by the daemon") || !strings.Contains(res.errOut, "gossip remote") {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	for _, r := range f.reqs[n:] {
		if r.Method == "DELETE" {
			t.Errorf("a daemon rule was asked to be deleted: %+v", r)
		}
	}
	if res := f.do("egress", "rules", "rm", "r_9", "--env", "shop"); res.code != 0 {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	if len(f.calls("DELETE", "/plugins/gossip/egress/rules/r_9")) != 1 {
		t.Errorf("a plugin's rule goes by the plugin's route:\n%s", f.log())
	}
	if res := f.do("egress", "rules", "rm", "r_1", "--env", "shop"); res.code != 0 || len(f.calls("DELETE", "/egress/rules/r_1")) != 1 {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	res = f.do("--machine-readable", "egress", "rules", "--env", "shop")
	contains(t, "mr", res.out, "r_10,egress-rule,allow", "plugin gossip")
}

func TestPluginEgressShowsWhatItMayAskForItsRulesAndItsProxy(t *testing.T) {
	t.Parallel()
	f := egressFake(t)
	res := f.do("plugin", "egress", "gossip", "--env", "shop")
	if res.code != 0 {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	contains(t, "plugin egress", res.out, "gossip (first party) in shop: proxy attached", "may ask for github.com:443", "rules that the daemon makes on your confirmed word",
		"2 connection(s) open; 7 allowed, 1 denied, 3 refused", "Rules:", "r_9", "from person", "r_10", "made by the daemon (gossip remote origin)", "(HTTPS inspected)",
		"Waiting for you:", "gossip (plugin)")
	res = f.do("plugin", "egress", "nothing", "--env", "shop")
	if res.code == 0 {
		t.Fatal("a plugin with no way out was shown")
	}
	contains(t, "404", res.errOut, "no way out of its own")
	_ = time.Second
}
