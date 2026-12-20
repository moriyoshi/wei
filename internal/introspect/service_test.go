package introspect

import (
	"bytes"
	"context"
	"errors"
	"github.com/moriyoshi/wei/internal/agent/guest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/introspect/catalog"
	"github.com/moriyoshi/wei/internal/mcpauth"
	"github.com/moriyoshi/wei/internal/service"
)

// The table of what can be granted is the tools the host's MCP server really has: a tool that is added to the server without a row here
// is not grantable (default deny), and a row without a tool is stale. Either is caught here.
func TestTheTableIsTheToolsOfTheHostServer(t *testing.T) {
	r := newRig(t, nil)
	have, err := NewHostProvider(r.srv).Tools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// What the provider lists is the table's tools that the server has (it joins the two), none of them missing.
	if len(have) != len(catalog.Tools()) {
		t.Errorf("the provider lists %d tools, the table has %d", len(have), len(catalog.Tools()))
	}
	// The server's own list, without the table.
	local := r.srv.Local()
	body := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	raw, _, err := local.Do(context.Background(), mcpauthAll(), body)
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`"name":"([a-z_]+)","`)
	var server []string
	for _, m := range re.FindAllStringSubmatch(string(raw), -1) {
		server = append(server, m[1])
	}
	for _, n := range server {
		if _, ok := catalog.LookupTool(n); !ok {
			t.Errorf("the host's tool %s has no row in the table of grantable tools: add one (a grantable row, or a line of the never-grantable list) before it ships", n)
		}
	}
	for _, tl := range catalog.Tools() {
		if !slices.Contains(server, tl.Name) {
			t.Errorf("the table lists %s, which the host's MCP server does not have", tl.Name)
		}
		if _, ok := catalog.LookupGroup(tl.Group); !ok {
			t.Errorf("%s is in the group %s, which does not exist", tl.Name, tl.Group)
		}
		if tl.Acting != mustGroup(tl.Group).Acting {
			t.Errorf("%s: acting does not agree with its group", tl.Name)
		}
	}
	if len(server) < 20 {
		t.Errorf("only %d tools were found in %s", len(server), raw)
	}
}

func mustGroup(n string) catalog.Group { g, _ := catalog.LookupGroup(n); return g }

func mcpauthAll() mcpauth.Caller {
	return mcpauth.Caller{Owner: "t", Name: "t", AllEnvironments: true, Allow: []api.MCPAllow{api.AllowTerminal, api.AllowScreen, api.AllowObserve}}
}

func TestNeverGrantableToolsAreRefusedByName(t *testing.T) {
	for _, n := range []string{"token_create", "mcp_token_revoke", "egress_allow", "egress_decide", "ssh_agent_decide", "sshagent_allow", "introspect_grant", "policy_set", "settings_put",
		"machine_destroy", "machine_up", "environment_delete", "snapshot_restore", "box_delete", "host_exec", "exec", "file_read", "upload_put", "gossip_push", "plugin_install", "daemon_restart"} {
		if err := catalog.CheckName(n); err == nil || !strings.Contains(err.Error(), "can never be granted") {
			t.Errorf("%s: %v", n, err)
		}
		fe := GrantFieldError(api.IntrospectionGrant{Tool: n, Scope: api.IntrospectSelf})
		if fe == nil || !fe.Never || fe.Pointer != "/tool" {
			t.Errorf("%s: %+v", n, fe)
		}
	}
	// A name that is neither grantable nor on the list is refused as unknown, and says what can be named.
	err := catalog.CheckName("frobnicate")
	if err == nil || !strings.Contains(err.Error(), "not a tool or a group") || !strings.Contains(err.Error(), "observe") {
		t.Error(err)
	}
	// None of the grantable tools or groups is on the never list.
	for _, tl := range catalog.Tools() {
		if _, never := catalog.Never(tl.Name); never {
			t.Errorf("%s is grantable and never-grantable at once", tl.Name)
		}
	}
	for _, g := range catalog.Groups() {
		if _, never := catalog.Never(g.Name); never {
			t.Errorf("group %s is on the never list", g.Name)
		}
	}
}

func TestScopesAreLimitedByWhatTheToolDoes(t *testing.T) {
	cases := []struct {
		g    api.IntrospectionGrant
		fail string // the field that is wrong, "" for none
	}{
		{grant("observe", api.IntrospectSelf), ""},
		{grant("observe", api.IntrospectEnvironment), ""},
		{grant("logs_search", api.IntrospectMachines, "db"), ""},
		{grant("screen-view", api.IntrospectEnvironment), ""},
		{grant("terminal", api.IntrospectSelf), ""},
		{grant("terminal", api.IntrospectEnvironment), "/scope"},
		{grant("terminal_send", api.IntrospectMachines, "db"), "/scope"},
		{grant("screen_input", api.IntrospectEnvironment), "/scope"},
		{grant("screen-control", api.IntrospectMachines, "web"), "/scope"},
		{grant("screen-control", api.IntrospectSelf), ""},
		{grant("observe", api.IntrospectMachines), "/machines"},
		{grant("observe", api.IntrospectSelf, "db"), "/machines"},
		{grant("observe", api.IntrospectEnvironment, "db"), "/machines"},
		{grant("observe", "galaxy"), "/scope"},
		{grant("observe", ""), "/scope"},
		{grant("nothing", api.IntrospectSelf), "/tool"},
		{grant("", api.IntrospectSelf), "/tool"},
	}
	for _, c := range cases {
		fe := GrantFieldError(c.g)
		switch {
		case c.fail == "" && fe != nil:
			t.Errorf("%+v: %v", c.g, fe)
		case c.fail != "" && (fe == nil || fe.Pointer != c.fail):
			t.Errorf("%+v: %v (want %s)", c.g, fe, c.fail)
		}
	}
	// Resolve never gives what a grant that was refused would not have given.
	eff := Resolve(web, []api.IntrospectionGrant{grant("terminal", api.IntrospectEnvironment), grant("terminal_send", api.IntrospectMachines, "db"), grant("frobnicate", api.IntrospectSelf), grant("token_create", api.IntrospectSelf)}, Caps{})
	if len(eff) != 0 {
		t.Errorf("%v", eff)
	}
}

func TestSpecValidationRefusesWhatCanNeverBeGranted(t *testing.T) {
	ms := api.NewMachineSpec("web", "images:debian/13/cloud")
	ms.Introspection = &api.IntrospectionSpec{Requests: []api.IntrospectionGrant{grant("observe", api.IntrospectSelf), grant("egress_allow", api.IntrospectSelf), grant("terminal", api.IntrospectEnvironment), grant("frobnicate", api.IntrospectSelf)}}
	spec := api.EnvironmentSpec{ProjectPath: "/home/u/p", Owner: api.Owner{UID: 1000, GID: 1000}, Machines: []api.MachineSpec{ms}}
	errs := api.ValidateSpec(spec, api.SpecOptions{})
	got := map[string]string{}
	for _, e := range errs {
		got[e.Pointer] = e.Code
	}
	if got["/machines/0/introspection/requests/1/tool"] != api.CodeIntrospectionNever || got["/machines/0/introspection/requests/3/tool"] != api.CodeIntrospectionNever {
		t.Errorf("%v", got)
	}
	if _, ok := got["/machines/0/introspection/requests/2/scope"]; !ok {
		t.Errorf("%v", got)
	}
	if _, ok := got["/machines/0/introspection/requests/0/tool"]; ok {
		t.Errorf("%v", got)
	}
}

func TestProposeHonorIgnore(t *testing.T) {
	asks := []api.IntrospectionGrant{grant("observe", api.IntrospectSelf), grant("terminal", api.IntrospectSelf), grant("logs_search", api.IntrospectMachines, "db")}
	mod := func(policy string) func(*Config, *api.EnvironmentSpec) {
		return func(c *Config, s *api.EnvironmentSpec) {
			c.SpecPolicy = policy
			s.Machines[0].Introspection = &api.IntrospectionSpec{Requests: asks}
		}
	}
	ctx := context.Background()

	t.Run("propose", func(t *testing.T) {
		r := newRig(t, mod(SpecPropose))
		v, err := r.svc.Machine(ctx, "shop", "web")
		if err != nil {
			t.Fatal(err)
		}
		if len(v.Grants) != 0 || len(v.Proposals) != 3 || v.Proposals[0].State != api.ProposalPending {
			t.Fatalf("%+v", v)
		}
		if !v.Endpoint.On || v.Endpoint.Origin != "vagrantfile" {
			t.Errorf("requests turn the endpoint on: %+v", v.Endpoint)
		}
		if got := r.svc.effective(Ident{"shop", "web"}); len(got) != 0 {
			t.Fatalf("a proposal is a grant: %v", got)
		}
		// Adopt one by id.
		v, err = r.svc.Decide(ctx, "shop", "web", "adopt", v.Proposals[1].ID, "socket")
		if err != nil {
			t.Fatal(err)
		}
		if len(v.Grants) != 1 || v.Grants[0].Tool != "terminal" || v.Grants[0].Origin != "person" || v.Grants[0].By != "socket" || v.Proposals[1].State != api.ProposalAdopted {
			t.Fatalf("%+v", v)
		}
		if _, ok := r.svc.effective(Ident{"shop", "web"})["terminal_send"]; !ok {
			t.Error("the adopted grant is not in force")
		}
		// Decline the rest.
		v, err = r.svc.Decide(ctx, "shop", "web", "decline", "", "web")
		if err != nil {
			t.Fatal(err)
		}
		if v.Proposals[0].State != api.ProposalDeclined || v.Proposals[2].State != api.ProposalDeclined {
			t.Fatalf("%+v", v.Proposals)
		}
		if _, err := r.svc.Decide(ctx, "shop", "web", "adopt", "ip_000000000000", "web"); !errors.Is(err, ErrNoProposal) {
			t.Errorf("%v", err)
		}
		// What was decided is kept across a restart of the daemon.
		again := newServiceOver(r)
		v, _ = again.Machine(ctx, "shop", "web")
		if len(v.Grants) != 1 || v.Proposals[0].State != api.ProposalDeclined {
			t.Fatalf("after a restart: %+v", v)
		}
	})

	t.Run("honor", func(t *testing.T) {
		r := newRig(t, mod(SpecHonor))
		v, _ := r.svc.Machine(ctx, "shop", "web")
		if len(v.Grants) != 3 || v.Grants[0].Origin != "vagrantfile" {
			t.Fatalf("%+v", v)
		}
		if _, ok := r.svc.effective(Ident{"shop", "web"})["logs_search"]; !ok {
			t.Fatal("honored, and not in force")
		}
		// A person can revoke what the Vagrantfile gave.
		v, err := r.svc.Revoke(ctx, "shop", "web", "terminal", "", "web")
		if err != nil {
			t.Fatal(err)
		}
		if len(v.Grants) != 2 {
			t.Fatalf("%+v", v.Grants)
		}
		if _, ok := r.svc.effective(Ident{"shop", "web"})["terminal_open"]; ok {
			t.Error("revoked and still in force")
		}
	})

	t.Run("honor still refuses what can never be given", func(t *testing.T) {
		// A spec that got past validation (an older daemon's, or a store written by hand) with a request of the never list or beyond its
		// tool's scope gives nothing under honor.
		r := newRig(t, func(c *Config, s *api.EnvironmentSpec) { c.SpecPolicy = SpecHonor })
		eff := Resolve(Ident{"shop", "web"}, []api.IntrospectionGrant{grant("token_create", api.IntrospectSelf), grant("terminal", api.IntrospectEnvironment), grant("observe", api.IntrospectEnvironment)}, r.svc.caps())
		if _, ok := eff["token_create"]; ok || len(eff["terminal_open"].Machines) != 0 || eff["terminal_open"].Environment {
			t.Errorf("%v", eff)
		}
		if !eff["logs_search"].Environment {
			t.Errorf("%v", eff)
		}
	})

	t.Run("ignore", func(t *testing.T) {
		r := newRig(t, mod(SpecIgnore))
		v, _ := r.svc.Machine(ctx, "shop", "web")
		if len(v.Grants) != 0 || len(v.Proposals) != 3 || v.Proposals[0].State != api.ProposalIgnored {
			t.Fatalf("%+v", v)
		}
		if v.Endpoint.On {
			t.Errorf("ignored requests turned the endpoint on: %+v", v.Endpoint)
		}
		if _, err := r.svc.Decide(ctx, "shop", "web", "adopt", v.Proposals[0].ID, "web"); err == nil {
			t.Error("an ignored proposal was adopted")
		}
		// A person can still grant.
		if _, err := r.svc.Grant(ctx, "shop", "web", grant("observe", api.IntrospectSelf), "web"); err != nil {
			t.Fatal(err)
		}
	})
}

func newServiceOver(r *rig) *Service { return r.newService() }

func TestTheDaemonCapsWhatAnyGrantCanBe(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, func(c *Config, s *api.EnvironmentSpec) {
		c.AllowTools = []string{"observe", "screen_screenshot"}
		c.MaxScope = catalog.Self
	})
	var ce *CapError
	if _, err := r.svc.Grant(ctx, "shop", "web", grant("terminal", api.IntrospectSelf), "web"); !errors.As(err, &ce) {
		t.Errorf("a group that allow_tools does not list: %v", err)
	}
	if _, err := r.svc.Grant(ctx, "shop", "web", grant("observe", api.IntrospectEnvironment), "web"); !errors.As(err, &ce) {
		t.Errorf("a scope that max_scope does not allow: %v", err)
	}
	if _, err := r.svc.Grant(ctx, "shop", "web", grant("logs_search", api.IntrospectSelf), "web"); err != nil {
		t.Errorf("a tool of an allowed group: %v", err)
	}
	if _, err := r.svc.Grant(ctx, "shop", "web", grant("screen_screenshot", api.IntrospectSelf), "web"); err != nil {
		t.Errorf("a tool that is listed: %v", err)
	}
	// A cap that was tightened after a grant was made holds the grant back without deleting it.
	r.cfg.AllowTools = []string{"observe"}
	again := newServiceOver(r)
	v, _ := again.Machine(ctx, "shop", "web")
	capped := 0
	for _, g := range v.Grants {
		if g.Capped != "" {
			capped++
			if g.Tool != "screen_screenshot" {
				t.Errorf("%+v", g)
			}
		}
	}
	if capped != 1 {
		t.Fatalf("%+v", v.Grants)
	}
	if _, ok := again.effective(Ident{"shop", "web"})["screen_screenshot"]; ok {
		t.Error("a capped grant is in force")
	}
}

func TestGrantsAreValidatedAgainstTheEnvironment(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, nil)
	var fe *FieldError
	if _, err := r.svc.Grant(ctx, "shop", "web", grant("observe", api.IntrospectMachines, "db", "ghost"), "web"); !errors.As(err, &fe) || fe.Pointer != "/machines/1" {
		t.Errorf("%v", err)
	}
	// Another environment's machine is not nameable, even one that exists there.
	if _, err := r.svc.Grant(ctx, "other", "web", grant("observe", api.IntrospectMachines, "db"), "web"); !errors.As(err, &fe) || fe.Pointer != "/machines/0" {
		t.Errorf("%v", err)
	}
	if _, err := r.svc.Grant(ctx, "shop", "nobody", grant("observe", api.IntrospectSelf), "web"); !errors.Is(err, ErrNoMachine) {
		t.Errorf("%v", err)
	}
	if _, err := r.svc.Grant(ctx, "shop", "web", grant("observe", api.IntrospectMachines, "db"), "web"); err != nil {
		t.Fatal(err)
	}
	// The same grant again changes nothing.
	v, err := r.svc.Grant(ctx, "shop", "web", grant("observe", api.IntrospectMachines, "db"), "socket")
	if err != nil || len(v.Grants) != 1 || v.Grants[0].By != "web" {
		t.Errorf("%+v %v", v, err)
	}
	// Switched off: nothing can be granted.
	off := newRig(t, func(c *Config, s *api.EnvironmentSpec) { c.Enabled = false })
	if _, err := off.svc.Grant(ctx, "shop", "web", grant("observe", api.IntrospectSelf), "web"); !errors.Is(err, ErrOff) {
		t.Errorf("%v", err)
	}
	if o := off.svc.Overview(ctx); o.Enabled {
		t.Error("the overview says it is on")
	}
}

// The machine's own AI agent, through the guest agent's socket and the daemon's service, with the host's real tools: it lists only what
// is granted, reads its own terminal and logs, and is refused another machine's and anything never grantable.
func TestAMachineUsesItsOwnToolsAndNothingElse(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, nil)
	for _, g := range []api.IntrospectionGrant{grant("observe", api.IntrospectSelf), grant("terminal", api.IntrospectSelf)} {
		if _, err := r.svc.Grant(ctx, "shop", "web", g, "socket"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.svc.SetEndpoint(ctx, "shop", "web", ptr(true), "socket"); err != nil {
		t.Fatal(err)
	}
	c := r.endpoint("shop", "web")
	init := c.rpc("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test"}})
	if init["result"].(map[string]any)["protocolVersion"] != "2025-06-18" {
		t.Fatalf("%v", init)
	}
	got := toolNames(c.rpc("tools/list", nil))
	for _, n := range []string{"machines_list", "logs_search", "terminal_open", "terminal_send", "terminal_read"} {
		if !slices.Contains(got, n) {
			t.Errorf("%s is not listed: %v", n, got)
		}
	}
	for _, n := range []string{"screen_open", "screen_input", "screen_screenshot"} {
		if slices.Contains(got, n) {
			t.Errorf("%s is listed", n)
		}
	}

	// Its own terminal.
	open := c.call("terminal_open", map[string]any{})
	if ok, why := refused(open); ok {
		t.Fatal(why)
	}
	if txt := text(open); !strings.Contains(txt, "machine: shop/web") {
		t.Fatalf("%s", txt)
	}
	h := regexp.MustCompile(`term_[0-9a-f]{16}`).FindString(text(open))
	if h == "" {
		t.Fatal(text(open))
	}
	if ok, why := refused(c.call("terminal_send", map[string]any{"handle": h, "text": "echo hi\n"})); ok {
		t.Fatal(why)
	}
	read := c.call("terminal_read", map[string]any{"handle": h, "pattern": `echo hi\n`, "timeout_s": 10})
	if !strings.Contains(text(read), "echo hi") {
		t.Fatalf("%s", text(read))
	}
	// Its own logs: the tool answers (the fake keeps none, which it says), as for the machine itself.
	logs := c.call("logs_search", map[string]any{})
	if txt := text(logs); !strings.Contains(txt, "shop/web") && !strings.Contains(strings.ToLower(txt), "log") {
		t.Fatalf("%s", txt)
	}

	// Another machine's, another environment's, and what can never be had.
	for _, args := range []map[string]any{{"machine": "db"}, {"environment": "other", "machine": "web"}, {"environment": "other"}} {
		if ok, _ := refused(c.call("logs_search", args)); !ok {
			t.Errorf("logs_search %v was served", args)
		}
		if ok, _ := refused(c.call("terminal_open", args)); !ok {
			t.Errorf("terminal_open %v was served", args)
		}
	}
	for _, n := range []string{"token_create", "egress_allow", "machine_destroy", "screen_open"} {
		ok, why := refused(c.call(n, map[string]any{}))
		if !ok {
			t.Errorf("%s was served", n)
		}
		_ = why
	}
	// machines_list shows the machine's environment (a person may have granted that), and never another.
	ml := text(c.call("machines_list", map[string]any{}))
	if strings.Contains(ml, "environment other") {
		t.Errorf("%s", ml)
	}

	// Every call is in the audit.
	log := r.svc.Log("shop", "web", 0)
	var tools []string
	refusedN := 0
	for _, e := range log.Entries {
		if e.Method == "tools/call" {
			tools = append(tools, e.Tool)
			if e.Result == "refused" {
				refusedN++
			}
		}
	}
	if !slices.Contains(tools, "terminal_open") || !slices.Contains(tools, "token_create") || refusedN < 8 {
		t.Errorf("%v (%d refused)", tools, refusedN)
	}
	// Its terminals are its own: a person's token can't see them under another owner (they belong to the machine's introspection).
	if n := len(r.terms.List(Ident{"shop", "web"}.Owner())); n != 1 {
		t.Errorf("%d terminals", n)
	}
	// Revoking the terminal group closes what the machine opened with it, and the next call is refused.
	if _, err := r.svc.Revoke(ctx, "shop", "web", "terminal", "", "web"); err != nil {
		t.Fatal(err)
	}
	if n := len(r.terms.List(Ident{"shop", "web"}.Owner())); n != 0 {
		for _, i := range r.terms.List(Ident{"shop", "web"}.Owner()) {
			if i.State == api.TerminalRunning {
				t.Errorf("a terminal is still open after the revocation: %+v", i)
			}
		}
	}
	if ok, _ := refused(c.call("terminal_send", map[string]any{"handle": h, "text": "echo again\n"})); !ok {
		t.Error("terminal_send after the revocation")
	}
	if got := toolNames(c.rpc("tools/list", nil)); slices.Contains(got, "terminal_open") {
		t.Errorf("%v", got)
	}
}

func ptr[T any](v T) *T { return &v }

func TestAnEndpointThatIsOnButHasNoGrantsListsNothing(t *testing.T) {
	r := newRig(t, func(c *Config, s *api.EnvironmentSpec) {
		s.Machines[0].Introspection = &api.IntrospectionSpec{Endpoint: ptr(true)}
	})
	c := r.endpoint("shop", "web")
	if l := toolNames(c.rpc("tools/list", nil)); len(l) != 0 {
		t.Fatalf("%v", l)
	}
	if ok, _ := refused(c.call("logs_search", map[string]any{})); !ok {
		t.Fatal("served")
	}
	// A machine that did not ask has no endpoint.
	v, _ := r.svc.Machine(context.Background(), "shop", "db")
	if v.Endpoint.On || v.Endpoint.State != "off" {
		t.Errorf("%+v", v.Endpoint)
	}
}

func TestTheEndpointFollowsTheMachine(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, func(c *Config, s *api.EnvironmentSpec) {
		s.Machines[0].Introspection = &api.IntrospectionSpec{Endpoint: ptr(true)}
	})
	_ = r.endpoint("shop", "web")
	// A person turns it off: the socket is removed.
	if _, err := r.svc.SetEndpoint(ctx, "shop", "web", ptr(false), "web"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the endpoint to go", func() bool {
		v, _ := r.svc.Machine(ctx, "shop", "web")
		return v.Endpoint.State == "off"
	})
	// And back to what the Vagrantfile says.
	if _, err := r.svc.SetEndpoint(ctx, "shop", "web", nil, "web"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the endpoint to come back", func() bool {
		v, _ := r.svc.Machine(ctx, "shop", "web")
		return v.Endpoint.State == "connected"
	})
}

func waitFor(t *testing.T, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if f() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// The gateway is not the only barrier: the caller it gives the tools reaches the machine's own environment and the kinds of tool that
// the grants name, and the tools check that themselves. Called directly, as if the gateway had let everything through, another
// environment and an ungranted kind are still refused.
func TestTheCallerTheToolsSeeIsNarrowOnItsOwn(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, nil)
	h := NewHostProvider(r.srv)
	eff := Resolve(Ident{"shop", "web"}, []api.IntrospectionGrant{grant("observe", api.IntrospectEnvironment)}, Caps{})
	c := eff.Caller(Ident{"shop", "web"})
	if c.AllEnvironments || !slices.Equal(c.Environments, []string{"shop"}) || !slices.Equal(c.Allow, []api.MCPAllow{api.AllowObserve}) {
		t.Fatalf("%+v", c)
	}
	res, err := h.Call(ctx, c, "logs_search", map[string]any{"environment": "other", "machine": "web"})
	if err != nil || !strings.Contains(string(res), `"isError":true`) {
		t.Errorf("another environment: %v %s", err, res)
	}
	res, err = h.Call(ctx, c, "terminal_open", map[string]any{"environment": "shop", "machine": "web"})
	if err != nil || !strings.Contains(string(res), `"isError":true`) || !strings.Contains(string(res), "may not use terminal") {
		t.Errorf("an ungranted kind: %v %s", err, res)
	}
	res, err = h.Call(ctx, c, "logs_search", map[string]any{"environment": "shop", "machine": "db"})
	if err != nil || strings.Contains(string(res), "may not use") {
		t.Errorf("a peer in the environment: %v %s", err, res)
	}
	// The terminals one machine opens are not another's.
	two := mcpauthFor(Ident{"shop", "db"}, api.AllowTerminal)
	one := mcpauthFor(Ident{"shop", "web"}, api.AllowTerminal)
	open, err := h.Call(ctx, one, "terminal_open", map[string]any{"environment": "shop", "machine": "web"})
	if err != nil {
		t.Fatal(err)
	}
	hd := regexp.MustCompile(`term_[0-9a-f]{16}`).FindString(string(open))
	res, _ = h.Call(ctx, two, "terminal_read", map[string]any{"handle": hd})
	if !strings.Contains(string(res), `"isError":true`) {
		t.Errorf("another machine's handle was served: %s", res)
	}
}

func mcpauthFor(id Ident, kinds ...api.MCPAllow) mcpauth.Caller {
	return mcpauth.Caller{Owner: id.Owner(), Name: id.String(), Allow: kinds, Environments: []string{id.Env}}
}

// A client that sends its questions and closes its input (a script, `wei-agent mcp < file`) still gets every answer.
func TestAnswersArriveAfterTheClientClosedItsInput(t *testing.T) {
	r := newRig(t, func(c *Config, s *api.EnvironmentSpec) {
		s.Machines[0].Introspection = &api.IntrospectionSpec{Endpoint: ptr(true)}
	})
	if _, err := r.svc.Grant(context.Background(), "shop", "web", grant("observe", api.IntrospectSelf), "socket"); err != nil {
		t.Fatal(err)
	}
	_ = r.endpoint("shop", "web")
	r.eng.mu.Lock()
	sock := r.eng.sockets["shop/web"]
	r.eng.mu.Unlock()
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}` + "\n" +
		`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}` + "\n" +
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"machines_list","arguments":{}}}` + "\n")
	var out, errOut bytes.Buffer
	if code := guest.MCPMain([]string{"--socket", sock}, in, &out, &errOut, func(string) string { return "" }); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if n := strings.Count(out.String(), "\n"); n != 3 {
		t.Fatalf("%d answers (%s); log %+v", n, errOut.String(), r.svc.Log("", "", 0).Entries)
	}
}

// What a person decided about a machine is gone with the machine: after `destroy` and `up`, what the Vagrantfile asks for is a new
// proposal that a person confirms, whatever they did with it before (adopted or declined).
func TestADestroyedMachinesProposalsComeBackAsNewOnes(t *testing.T) {
	ctx := context.Background()
	asks := []api.IntrospectionGrant{grant("observe", api.IntrospectSelf), grant("terminal", api.IntrospectSelf)}
	r := newRig(t, func(c *Config, s *api.EnvironmentSpec) {
		c.SpecPolicy = SpecPropose
		s.Machines[0].Introspection = &api.IntrospectionSpec{Requests: asks}
	})
	v, err := r.svc.Decide(ctx, "shop", "web", "adopt", "", "web")
	if err != nil || len(v.Grants) == 0 {
		t.Fatalf("adopt: %+v %v", v, err)
	}
	off := false
	if _, err := r.svc.SetEndpoint(ctx, "shop", "web", &off, "web"); err != nil {
		t.Fatal(err)
	}
	r.svc.MachineGone("shop", "web")
	r.svc.SyncSpec(ctx, "shop", &api.EnvironmentSpec{}) // the `up` that follows
	v, err = r.svc.Machine(ctx, "shop", "web")
	if err != nil || len(v.Grants) != 0 || len(v.Proposals) != len(asks) {
		t.Fatalf("after destroy and up: %+v %v", v, err)
	}
	for _, p := range v.Proposals {
		if p.State != api.ProposalPending {
			t.Errorf("a proposal is %s, not pending: %+v", p.State, p)
		}
	}
	if !v.Endpoint.On || v.Endpoint.Origin != "vagrantfile" {
		t.Errorf("the person's endpoint choice outlived the machine: %+v", v.Endpoint)
	}
	if got := r.svc.effective(Ident{"shop", "web"}); len(got) != 0 {
		t.Fatalf("a proposal is a grant: %v", got)
	}
}

// The daemon's service contract (internal/service): a destroyed machine's state is gone (its grants, its endpoint choice, what a person
// declined), and a deleted environment's with it; another machine's stays.
func TestServiceContractMachineGoneForgetsTheMachineAndEnvironmentGoneTheRest(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, nil)
	var _ service.Service = r.svc
	if _, err := r.svc.Grant(ctx, "shop", "web", grant("observe", api.IntrospectSelf), "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Grant(ctx, "shop", "db", grant("observe", api.IntrospectSelf), "db"); err != nil {
		t.Fatal(err)
	}
	r.svc.MachineGone("shop", "web")
	v, err := r.svc.Machine(ctx, "shop", "web")
	if err != nil || len(v.Grants) != 0 {
		t.Fatalf("after MachineGone, the destroyed machine: %+v %v", v.Grants, err)
	}
	if v, err = r.svc.Machine(ctx, "shop", "db"); err != nil || len(v.Grants) != 1 {
		t.Fatalf("after MachineGone, another machine: %+v %v", v.Grants, err)
	}
	r.svc.SyncSpec(ctx, "shop", &api.EnvironmentSpec{})
	r.svc.EnvironmentGone("shop")
	v, err = r.svc.Machine(ctx, "shop", "web")
	if err != nil || len(v.Grants) != 0 {
		t.Fatalf("after EnvironmentGone: %+v %v", v.Grants, err)
	}
}
