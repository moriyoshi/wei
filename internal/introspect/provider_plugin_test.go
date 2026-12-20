package introspect

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/introspect/catalog"
	"github.com/moriyoshi/wei/internal/mcpauth"
	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/plugin/builtin"
)

// declaredTools are the tools of every plugin the daemon ships, from the manifests (the fake registry has the same manifests as the real one).
func declaredTools(t *testing.T) []plugin.MCPDecl {
	t.Helper()
	reg, err := builtin.FakeRegistry()
	if err != nil {
		t.Fatal(err)
	}
	var out []plugin.MCPDecl
	for _, p := range reg.List() {
		for _, e := range p.Manifest.Endpoints {
			if e.MCP != nil {
				out = append(out, plugin.MCPDecl{Plugin: p.Manifest.Name, Endpoint: e})
			}
		}
	}
	return out
}

// The table of what can be granted of the plugins is the tools their manifests declare: a tool that a manifest declares without a row is not grantable
// (default deny), and a row that no manifest declares is stale. Either is caught here, as the host's table is caught against the host's server.
func TestEveryPluginToolHasARowAndEveryRowATool(t *testing.T) {
	decls := declaredTools(t)
	if len(decls) < 5 {
		t.Fatalf("only %d plugin tools are declared", len(decls))
	}
	have := map[string]plugin.MCPDecl{}
	for _, d := range decls {
		n := d.Endpoint.MCP.Name
		have[n] = d
		row, ok := catalog.LookupPluginTool(n)
		if !ok {
			t.Errorf("the tool %s of the plugin %s has no row in the table of grantable tools: add one (a grantable row, or a line of the never-grantable list) before it ships", n, d.Plugin)
			continue
		}
		if row.Plugin != d.Plugin {
			t.Errorf("%s: the row says the plugin %q, the manifest of %q declares it", n, row.Plugin, d.Plugin)
		}
		if _, never := catalog.Never(n); never {
			t.Errorf("%s is declared as a tool and is on the never-grantable list", n)
		}
		if _, host := catalog.LookupTool(n); host && !ok {
			t.Errorf("%s is a tool of the host too", n)
		}
		g, ok := catalog.LookupGroup(row.Group)
		if !ok || g.Acting != row.Acting {
			t.Errorf("%s: its group %q is missing or does not agree about acting", n, row.Group)
		}
		// A tool that changes something is a POST and acts; a read is a GET.
		isPost := d.Endpoint.Methods[0] != "GET"
		if isPost != row.Acting {
			t.Errorf("%s: the endpoint's method %s and the row's acting=%v disagree", n, d.Endpoint.Methods[0], row.Acting)
		}
		// The endpoint is the AI agents' (permission serves-agents:<endpoint>) and the manifest lists it.
		if !slices.Contains(d.Endpoint.Callers, api.PluginCallerMCP) {
			t.Errorf("%s: the endpoint does not list mcp as a caller", n)
		}
		// The shape says how the machine argument is taken: the schema has a `machine` property exactly when the shape has one.
		s, err := d.Endpoint.MCP.Schema()
		if err != nil {
			t.Fatal(err)
		}
		_, hasMachine := s.Properties["machine"]
		if hasMachine != (row.Shape == catalog.Machine || row.Shape == catalog.OptMachine) {
			t.Errorf("%s: shape %v and the schema's machine property (%v) disagree", n, row.Shape, hasMachine)
		}
		if row.Shape == catalog.Machine && !slices.Contains(s.Required, "machine") {
			t.Errorf("%s: a tool of shape Machine requires its machine", n)
		}
		if _, ok := s.Properties["environment"]; ok {
			t.Errorf("%s: a tool never lists the environment (the daemon says it)", n)
		}
		if row.Shape == catalog.Handle {
			t.Errorf("%s: a plugin tool has no handles", n)
		}
		// Whatever a tool is, none is for the plugin's person-only endpoints: a push, a remote, a card, a credential.
		for _, bad := range []string{"push", "remote", "approve", "decline", "decide", "credential", "fetch", "preview", "sign", "forget"} {
			if strings.Contains(d.Endpoint.Name, bad) || strings.Contains(n, bad) {
				t.Errorf("%s (endpoint %s) names %q: that is never an AI agent's", n, d.Endpoint.Name, bad)
			}
		}
	}
	for _, row := range catalog.PluginTools() {
		if _, ok := have[row.Name]; !ok {
			t.Errorf("the table lists %s, which no plugin's manifest declares", row.Name)
		}
	}
	// The groups of the table that hold plugin tools hold nothing of the host's.
	for _, row := range catalog.PluginTools() {
		for _, h := range catalog.Tools() {
			if h.Group == row.Group {
				t.Errorf("the group %s has a host tool (%s) and a plugin tool (%s)", row.Group, h.Name, row.Name)
			}
		}
	}
}

// stubHost is a plugin service that records what the provider asks of it.
type stubHost struct {
	mu     sync.Mutex
	decls  []plugin.MCPDecl
	calls  []hostCall
	result api.PluginCallResult
	err    error
}

type hostCall struct {
	Env, Machine, Tool string
	Args               map[string]any
}

func (h *stubHost) MCPTools() []plugin.MCPDecl { return h.decls }

func (h *stubHost) CallTool(_ context.Context, env, machine, tool string, args map[string]any) (api.PluginCallResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, hostCall{env, machine, tool, args})
	return h.result, h.err
}

func providerFor(h *stubHost) *PluginProvider {
	return NewPluginProvider(func() PluginHost { return h })
}

func TestThePluginProviderListsOnlyTheToolsTheTableHasRowsFor(t *testing.T) {
	decls := declaredTools(t)
	stray := plugin.MCPDecl{Plugin: "gossip", Endpoint: decls[0].Endpoint}
	m := *decls[0].Endpoint.MCP
	m.Name = "gossip_surprise"
	stray.Endpoint.MCP = &m
	other := plugin.MCPDecl{Plugin: "someone", Endpoint: decls[0].Endpoint} // the row exists but belongs to another plugin
	h := &stubHost{decls: append(slices.Clone(decls), stray, other)}
	got, err := providerFor(h).Tools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range got {
		names = append(names, p.Name)
		if p.Definition["inputSchema"] == nil || p.Definition["description"] == "" {
			t.Errorf("%s has no schema or no description", p.Name)
		}
		ann, _ := p.Definition["annotations"].(map[string]any)
		if ann["readOnlyHint"] != !p.Acting {
			t.Errorf("%s: readOnlyHint %v for acting=%v", p.Name, ann["readOnlyHint"], p.Acting)
		}
	}
	slices.Sort(names)
	want := []string{"certs_list", "certs_status", "certs_trust_coverage", "gossip_branches", "gossip_diff", "gossip_log", "gossip_status", "gossip_sync", "job_acquire", "job_release", "job_status"}
	if !slices.Equal(names, want) {
		t.Fatalf("listed %v, want %v", names, want)
	}
	// With no plugin service at all, nothing is lost but the answers.
	none := NewPluginProvider(func() PluginHost { return nil })
	if ts, err := none.Tools(context.Background()); err != nil || len(ts) != 0 {
		t.Fatalf("%v %v", ts, err)
	}
	res, err := none.Call(context.Background(), mcpauth.Caller{Owner: "introspect:shop/web", Environments: []string{"shop"}}, "gossip_status", nil)
	if err != nil || !strings.Contains(string(res), `"isError":true`) {
		t.Fatalf("%s %v", res, err)
	}
}

// A call through the gateway: the grant's reach fixes the machine, the daemon's word names the caller, and what the plugin said comes back as text.
func TestAPluginToolIsScopedByItsGrantAndCalledAsTheMachine(t *testing.T) {
	h := &stubHost{decls: declaredTools(t), result: api.PluginCallResult{Status: 200, Body: `{"commits":[]}`}}
	p := providerFor(h)
	gw, log := gwFor(p, web, grant("gossip", api.IntrospectSelf))
	w := connect(t, gw, web, NewGate(Limits{CallsPerMinute: 100000, Concurrent: 8, PerConn: 8}, nil))

	// What the machine sees: the four reads, no sync (another group), and no `machine` argument at self scope.
	res := w.rpc("tools/list", map[string]any{})["result"].(map[string]any)
	var names []string
	for _, x := range res["tools"].([]any) {
		tl := x.(map[string]any)
		names = append(names, tl["name"].(string))
		if tl["name"] == "gossip_log" {
			props := tl["inputSchema"].(map[string]any)["properties"].(map[string]any)
			if _, ok := props["machine"]; ok {
				t.Errorf("a grant for self still shows the machine argument: %v", props)
			}
			if !strings.Contains(tl["description"].(string), "Reaches only this machine") {
				t.Errorf("the description does not say the reach: %v", tl["description"])
			}
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"gossip_branches", "gossip_diff", "gossip_log", "gossip_status"}) {
		t.Fatalf("a grant of gossip lists %v", names)
	}

	// The machine's own log: the gateway puts its name in, and the host call carries who the AI agent is (never an argument).
	m := w.call("gossip_log", map[string]any{"ref": "refs/wip/code/app/main", "limit": 5})
	if bad, why := refused(m); bad {
		t.Fatalf("refused: %s", why)
	}
	if len(h.calls) != 1 {
		t.Fatalf("%d host calls", len(h.calls))
	}
	c := h.calls[0]
	if c.Env != "shop" || c.Machine != "web" || c.Tool != "gossip_log" || c.Args["machine"] != "web" || c.Args["ref"] != "refs/wip/code/app/main" {
		t.Fatalf("%+v", c)
	}
	// Another machine's log is not reachable with this grant, in any spelling; sync is not granted at all; a push is not a tool.
	for _, args := range []map[string]any{{"machine": "db", "ref": "x"}, {"environment": "other", "ref": "x"}, {"Machine": "db", "ref": "x"}, {"machine": "web", "ref": "x", "base_machine": "db"}} {
		before := len(h.calls)
		if bad, _ := refused(w.call("gossip_log", args)); !bad {
			t.Errorf("%v was not refused", args)
		}
		if len(h.calls) != before {
			t.Errorf("%v reached the plugin", args)
		}
	}
	for _, tool := range []string{"gossip_sync", "gossip_push", "gossip_approve", "gossip_remote_add"} {
		before := len(h.calls)
		if bad, _ := refused(w.call(tool, map[string]any{})); !bad || len(h.calls) != before {
			t.Errorf("%s was not refused", tool)
		}
	}
	found := false
	for _, e := range *log {
		if e.Tool == "gossip_log" && e.Result == "ok" {
			found = true
		}
	}
	if !found {
		t.Errorf("the call is not in the audit: %+v", *log)
	}
}

func TestSyncIsForTheMachineItselfAndStatusMayReachTheEnvironment(t *testing.T) {
	for _, c := range []struct {
		g    api.IntrospectionGrant
		fail string
	}{
		{grant("gossip", api.IntrospectEnvironment), ""},
		{grant("gossip_log", api.IntrospectMachines, "db"), ""},
		{grant("gossip-sync", api.IntrospectSelf), ""},
		{grant("gossip_sync", api.IntrospectSelf), ""},
		{grant("gossip-sync", api.IntrospectEnvironment), "/scope"},
		{grant("gossip_sync", api.IntrospectMachines, "db"), "/scope"},
		{grant("gossip_push", api.IntrospectSelf), "/tool"},
		{grant("gossip_approve", api.IntrospectSelf), "/tool"},
		{grant("gossip_remote_add", api.IntrospectSelf), "/tool"},
		{grant("gossip_upstream_set", api.IntrospectSelf), "/tool"},
	} {
		fe := GrantFieldError(c.g)
		switch {
		case c.fail == "" && fe != nil:
			t.Errorf("%+v: %v", c.g, fe)
		case c.fail != "" && (fe == nil || fe.Pointer != c.fail):
			t.Errorf("%+v: %v (want %s)", c.g, fe, c.fail)
		}
	}
}

func TestWhatThePluginSaysComesBackAsTheToolsText(t *testing.T) {
	ctx := context.Background()
	c := mcpauth.Caller{Owner: "introspect:shop/web", Environments: []string{"shop"}}
	text := func(res json.RawMessage) (string, bool) {
		var r struct {
			Content []struct{ Text string } `json:"content"`
			IsError bool                    `json:"isError"`
		}
		if err := json.Unmarshal(res, &r); err != nil || len(r.Content) != 1 {
			t.Fatalf("%s %v", res, err)
		}
		return r.Content[0].Text, r.IsError
	}
	for _, tc := range []struct {
		name    string
		res     api.PluginCallResult
		err     error
		wantErr bool
		contain string
	}{
		{"ok", api.PluginCallResult{Status: 200, Body: `{"a":1}`}, nil, false, `{"a":1}`},
		{"plugin error", api.PluginCallResult{Status: 404, Body: `{"error":"no such ref in that machine's namespace"}`}, nil, true, "no such ref"},
		{"plugin error, a body that is not ours", api.PluginCallResult{Status: 500, Body: "<html>"}, nil, true, "answered"},
		{"not text", api.PluginCallResult{Status: 200, BodyBase64: "AAEC"}, nil, true, "not text"},
		{"off", api.PluginCallResult{}, plugin.ErrNotEnabled, true, "not turned on"},
		{"not granted by a person", api.PluginCallResult{}, &plugin.Refusal{Status: http.StatusForbidden, Message: "the endpoint status is not open to a mcp: the permission serves-agents:status was not accepted"}, true, "not accepted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &stubHost{result: tc.res, err: tc.err}
			res, err := providerFor(h).Call(ctx, c, "gossip_status", map[string]any{})
			if err != nil {
				t.Fatal(err)
			}
			got, isErr := text(res)
			if isErr != tc.wantErr || !strings.Contains(got, tc.contain) {
				t.Fatalf("%q isError=%v", got, isErr)
			}
		})
	}
	// An argument the manifest's schema refuses is an invalid-params answer, not a tool result.
	h := &stubHost{err: &plugin.ArgError{Err: errors.New("limit: must be from 1 to 50")}}
	if _, err := providerFor(h).Call(ctx, c, "gossip_log", map[string]any{"limit": 500}); err == nil {
		t.Fatal("no error")
	} else if re := (*RPCError)(nil); !errors.As(err, &re) || re.Code != codeInvalidParams {
		t.Fatalf("%v", err)
	}
	// A caller that is not a machine's introspection endpoint, or whose environments are not exactly its own, is turned back before the plugin.
	h = &stubHost{result: api.PluginCallResult{Status: 200, Body: "{}"}}
	for _, bad := range []mcpauth.Caller{{Owner: "token-1", Environments: []string{"shop"}}, {Owner: "introspect:shop/web"}, {Owner: "introspect:shop/web", Environments: []string{"shop", "x"}},
		{Owner: "introspect:other/web", Environments: []string{"shop"}}, {Owner: "introspect:shop/", Environments: []string{"shop"}}} {
		res, _ := providerFor(h).Call(ctx, bad, "gossip_status", map[string]any{})
		if _, isErr := text(res); !isErr {
			t.Errorf("%+v was answered", bad)
		}
	}
	if len(h.calls) != 0 {
		t.Fatalf("the plugin was asked %d times", len(h.calls))
	}
	// A very long answer is cut, at a character's start.
	h = &stubHost{result: api.PluginCallResult{Status: 200, Body: strings.Repeat("é", MaxToolText)}}
	res, _ := providerFor(h).Call(ctx, c, "gossip_diff", map[string]any{})
	got, _ := text(res)
	if len(got) > MaxToolText+100 || !strings.Contains(got, "[cut") {
		t.Fatalf("a %d byte answer", len(got))
	}
}

// The certificate manager's tools: reads of what the plugin holds up to the whole environment, and the machines' own trust report for the machine itself only. Nothing that
// changes anything is a grantable name, whatever it is called.
func TestTheCertificateManagersToolsAreReadsAndNothingChangesAnything(t *testing.T) {
	for _, c := range []struct {
		g    api.IntrospectionGrant
		fail string
	}{
		{grant("certs", api.IntrospectEnvironment), ""},
		{grant("certs_status", api.IntrospectSelf), ""},
		{grant("certs_list", api.IntrospectMachines, "db"), ""},
		{grant("certs-coverage", api.IntrospectSelf), ""},
		{grant("certs_trust_coverage", api.IntrospectSelf), ""},
		{grant("certs-coverage", api.IntrospectEnvironment), "/scope"},
		{grant("certs_trust_coverage", api.IntrospectMachines, "db"), "/scope"},
		{grant("certs_issue", api.IntrospectSelf), "/tool"},
		{grant("certs_issue_certificate", api.IntrospectSelf), "/tool"},
		{grant("certs_import_client", api.IntrospectSelf), "/tool"},
		{grant("certs_client_import", api.IntrospectSelf), "/tool"},
		{grant("certs_revoke", api.IntrospectSelf), "/tool"},
		{grant("certs_grant_names", api.IntrospectSelf), "/tool"},
		{grant("certs_adopt", api.IntrospectSelf), "/tool"},
		{grant("certs_decline", api.IntrospectSelf), "/tool"},
		{grant("certs_policy_set", api.IntrospectSelf), "/tool"},
		{grant("certs_rotate", api.IntrospectSelf), "/tool"},
		{grant("certs_trust_add", api.IntrospectSelf), "/tool"},
		{grant("certs_trust_remove", api.IntrospectSelf), "/tool"},
		{grant("certs_trust_pin", api.IntrospectSelf), "/tool"},
		{grant("certs_key", api.IntrospectSelf), "/tool"},
		{grant("certs_sign", api.IntrospectSelf), "/tool"},
		{grant("certs_outage", api.IntrospectSelf), "/tool"},
	} {
		fe := GrantFieldError(c.g)
		switch {
		case c.fail == "" && fe != nil:
			t.Errorf("%+v: %v", c.g, fe)
		case c.fail != "" && (fe == nil || fe.Pointer != c.fail):
			t.Errorf("%+v: %v (want %s)", c.g, fe, c.fail)
		}
	}
	// A grant of the reads lists those and no other; a grant of the coverage alone lists it alone. None is acting.
	for _, tc := range []struct {
		g    api.IntrospectionGrant
		want []string
	}{
		{grant("certs", api.IntrospectEnvironment), []string{"certs_list", "certs_status"}},
		{grant("certs-coverage", api.IntrospectSelf), []string{"certs_trust_coverage"}},
	} {
		h := &stubHost{decls: declaredTools(t), result: api.PluginCallResult{Status: 200, Body: "{}"}}
		gw, _ := gwFor(providerFor(h), web, tc.g)
		w := connect(t, gw, web, NewGate(Limits{CallsPerMinute: 100000, Concurrent: 8, PerConn: 8}, nil))
		var names []string
		for _, x := range w.rpc("tools/list", map[string]any{})["result"].(map[string]any)["tools"].([]any) {
			tl := x.(map[string]any)
			names = append(names, tl["name"].(string))
			if ann, _ := tl["annotations"].(map[string]any); ann["readOnlyHint"] != true {
				t.Errorf("%v is not marked read only", tl["name"])
			}
		}
		slices.Sort(names)
		if !slices.Equal(names, tc.want) {
			t.Errorf("%v lists %v, want %v", tc.g.Tool, names, tc.want)
		}
	}
}

// The words of a refusal name the plugin that said it.
func TestAToolOfTheCertificateManagerSpeaksOfIt(t *testing.T) {
	ctx := context.Background()
	c := mcpauth.Caller{Owner: "introspect:shop/web", Environments: []string{"shop"}}
	text := func(res json.RawMessage) string {
		var r struct{ Content []struct{ Text string } }
		if err := json.Unmarshal(res, &r); err != nil || len(r.Content) != 1 {
			t.Fatalf("%s %v", res, err)
		}
		return r.Content[0].Text
	}
	h := &stubHost{err: plugin.ErrNotEnabled}
	res, _ := providerFor(h).Call(ctx, c, "certs_status", map[string]any{})
	if got := text(res); !strings.Contains(got, "certificate manager") || !strings.Contains(got, "wei plugin enable certs") || strings.Contains(got, "Gossip") {
		t.Errorf("%q", got)
	}
	h = &stubHost{result: api.PluginCallResult{Status: 404, Body: `{"error":"the daemon has no report"}`}}
	res, _ = providerFor(h).Call(ctx, c, "certs_trust_coverage", map[string]any{})
	if got := text(res); !strings.Contains(got, "certificate manager says: the daemon has no report") {
		t.Errorf("%q", got)
	}
}
