package vagrantcli

import (
	"context"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

// The provider block's mcp and introspection reach the spec as the endpoint and requests, and the commands list, grant and revoke.
func TestIntrospectionMappingAndCommands(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web := machine("web")
	on := true
	web.MCP = &on
	web.Introspection = []vagrantfile.IntrospectionRequest{{Tool: "observe"}, {Tool: "usage_get", Scope: "machines", Machines: []string{"db"}}}
	db := machine("db")
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web, db}})
	p.must("up")
	env := envNameOf(t, p)
	spec, err := r.cl.GetEnvironmentSpec(context.Background(), env)
	if err != nil {
		t.Fatal(err)
	}
	is := spec.Machines[0].Introspection
	if is == nil || is.Endpoint == nil || !*is.Endpoint || len(is.Requests) != 2 || is.Requests[0].Scope != api.IntrospectSelf || is.Requests[1].Machines[0] != "db" {
		t.Fatalf("%+v", is)
	}
	if spec.Machines[1].Introspection != nil {
		t.Errorf("db: %+v", spec.Machines[1].Introspection)
	}

	// A request is a proposal, not a grant.
	res := p.must("introspect", "list", "web")
	contains(t, "list", res.out, "endpoint on", "observe", "[pending]")
	if strings.Contains(res.out, "(by you)") {
		t.Errorf("a proposal is shown as a grant:\n%s", res.out)
	}
	res = p.must("introspect", "adopt", "web")
	contains(t, "adopt", res.out, "Adopted", "2 grant(s)")
	res = p.must("introspect", "list", "web")
	contains(t, "list", res.out, "(by you)", "machines db")

	// A grant, and what is refused: a tool that can never be granted, with its reason; a scope the tool does not have.
	p.must("introspect", "grant", "terminal", "db")
	res = p.do("introspect", "grant", "token_create", "db")
	if res.code == 0 {
		t.Fatalf("a never-grantable tool was granted:\n%s", res.out)
	}
	contains(t, "never", res.errOut, "/tool", "never")
	res = p.do("introspect", "grant", "terminal", "db", "--scope", "environment", "--yes")
	if res.code == 0 {
		t.Fatalf("terminal at the environment scope:\n%s", res.out)
	}
	contains(t, "scope", res.errOut, "/scope")
	res = p.do("introspect", "grant", "observe", "db", "--scope", "environment")
	if res.code == 0 {
		t.Fatalf("an environment grant without --yes in a script:\n%s", res.out)
	}
	p.must("introspect", "revoke", "terminal", "db")
	res = p.must("introspect", "list", "db")
	if strings.Contains(res.out, "terminal") {
		t.Errorf("%s", res.out)
	}
	res = p.must("introspect", "tools")
	contains(t, "tools", res.out, "observe", "can never be granted", "token")
	res = p.must("introspect", "endpoint", "off", "web")
	contains(t, "endpoint", res.out, "off")
	p.must("introspect", "log")
}
