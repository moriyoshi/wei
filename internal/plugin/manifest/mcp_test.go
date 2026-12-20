package manifest

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/moriyoshi/wei/api"
)

func tool(input string) *MCPTool {
	return &MCPTool{Name: "demo_read", Description: "reads", Input: json.RawMessage(input)}
}

const logInput = `{"type":"object","additionalProperties":false,"required":["machine","ref"],"properties":{"machine":{"type":"string","maxLength":63},"ref":{"type":"string","maxLength":20,"enum":["a","b c","x&y=z"]},"limit":{"type":"integer","minimum":1,"maximum":50},"deep":{"type":"boolean"}}}`

func ep(method string, in string) Endpoint {
	return Endpoint{Name: "log", Kind: api.PluginEndpointHTTP, Callers: []string{api.PluginCallerPerson, api.PluginCallerMCP}, Methods: []string{method}, Path: "/v1/log",
		Listener: Listener{Kind: ListenSocket}, MCP: tool(in)}
}

func TestAToolDeclarationIsCheckedNamingTheField(t *testing.T) {
	good := ep("GET", logInput)
	if err := good.checkMCP("endpoints/0", map[string]string{}); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		e    Endpoint
		want string
	}{
		"no mcp caller": {func() Endpoint { e := good; e.Callers = []string{api.PluginCallerPerson}; return e }(), "callers must list mcp"},
		"stream":        {func() Endpoint { e := good; e.Kind = api.PluginEndpointStream; return e }(), "only an http endpoint"},
		"bad name": {func() Endpoint {
			e := good
			e.MCP = &MCPTool{Name: "Gossip", Description: "x", Input: good.MCP.Input}
			return e
		}(), "name"},
		"one word": {func() Endpoint {
			e := good
			e.MCP = &MCPTool{Name: "status", Description: "x", Input: good.MCP.Input}
			return e
		}(), "name"},
		"no description": {func() Endpoint { e := good; e.MCP = &MCPTool{Name: "a_b", Input: good.MCP.Input}; return e }(), "description"},
		"extra props":    {ep("GET", `{"type":"object","properties":{}}`), "additionalProperties"},
		"not object":     {ep("GET", `{"type":"array","additionalProperties":false}`), "object"},
		"unknown key":    {ep("GET", `{"type":"object","additionalProperties":false,"properties":{},"oneOf":[]}`), "subset"},
		"string no max":  {ep("GET", `{"type":"object","additionalProperties":false,"properties":{"a":{"type":"string"}}}`), "maxLength"},
		"int no bounds":  {ep("GET", `{"type":"object","additionalProperties":false,"properties":{"a":{"type":"integer"}}}`), "minimum"},
		"bad type":       {ep("GET", `{"type":"object","additionalProperties":false,"properties":{"a":{"type":"object"}}}`), "not string, integer or boolean"},
		"required ghost": {ep("GET", `{"type":"object","additionalProperties":false,"required":["z"],"properties":{}}`), "not a property"},
		"prop name":      {ep("GET", `{"type":"object","additionalProperties":false,"properties":{"A-b":{"type":"boolean"}}}`), "not a name"},
	} {
		err := c.e.checkMCP("endpoints/0", map[string]string{})
		if err == nil || !strings.Contains(err.Error(), c.want) || !strings.HasPrefix(err.Error(), "endpoints/0/mcp") {
			t.Errorf("%s: %v (want %q)", name, err, c.want)
		}
	}
	names := map[string]string{}
	if err := good.checkMCP("endpoints/0", names); err != nil {
		t.Fatal(err)
	}
	if err := good.checkMCP("endpoints/1", names); err == nil || !strings.Contains(err.Error(), "is the tool of") {
		t.Errorf("a name used twice: %v", err)
	}
}

func TestAToolsArgumentsMakeTheRequestAndNothingElse(t *testing.T) {
	e := ep("GET", logInput)
	r, err := e.BuildRequest(map[string]any{"machine": "web", "ref": "x&y=z", "limit": json.Number("7"), "environment": "shop"})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(r.Path)
	if r.Method != "GET" || u.Path != "/v1/log" || u.Query().Get("ref") != "x&y=z" || u.Query().Get("limit") != "7" || u.Query().Get("machine") != "web" || u.Query().Has("environment") || len(u.Query()) != 3 {
		t.Fatalf("%+v", r)
	}
	// A POST sends a JSON object.
	p := ep("POST", `{"type":"object","additionalProperties":false,"properties":{"deep":{"type":"boolean"}}}`)
	p.Path = "/v1/notes"
	r, err = p.BuildRequest(map[string]any{"deep": true})
	if err != nil || r.Method != "POST" || string(r.Body) != `{"deep":true}` || r.Path != "/v1/notes" {
		t.Fatalf("%+v %v", r, err)
	}
	for name, args := range map[string]map[string]any{
		"unknown":        {"machine": "web", "ref": "a", "base_machine": "db"},
		"missing":        {"machine": "web"},
		"number as str":  {"machine": 7, "ref": "a"},
		"str as int":     {"machine": "web", "ref": "a", "limit": "7"},
		"float":          {"machine": "web", "ref": "a", "limit": 7.5},
		"too small":      {"machine": "web", "ref": "a", "limit": json.Number("0")},
		"too big":        {"machine": "web", "ref": "a", "limit": json.Number("51")},
		"not enum":       {"machine": "web", "ref": "q"},
		"long":           {"machine": strings.Repeat("a", 64), "ref": "a"},
		"newline":        {"machine": "we\nb", "ref": "a"},
		"nul":            {"machine": "we\x00b", "ref": "a"},
		"bad utf8":       {"machine": "we\xffb", "ref": "a"},
		"bool as string": {"machine": "web", "ref": "a", "deep": "true"},
		"nil":            {"machine": nil, "ref": "a"},
		"list":           {"machine": []any{"web"}, "ref": "a"},
		"object":         {"machine": map[string]any{"a": 1}, "ref": "a"},
	} {
		if _, err := e.BuildRequest(args); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := (Endpoint{Name: "x"}).BuildRequest(nil); err == nil {
		t.Error("an endpoint that is not a tool made a request")
	}
}

func FuzzBuildRequest(f *testing.F) {
	f.Add("web", "a", int64(3), true)
	f.Add("we\x00b", "q", int64(-1), false)
	f.Add(strings.Repeat("é", 40), "x&y=z", int64(1<<40), true)
	e := ep("GET", logInput)
	f.Fuzz(func(t *testing.T, machine, ref string, limit int64, deep bool) {
		r, err := e.BuildRequest(map[string]any{"machine": machine, "ref": ref, "limit": limit, "deep": deep})
		if err != nil {
			return
		}
		u, perr := url.ParseRequestURI(r.Path)
		if perr != nil || u.Path != "/v1/log" || len(u.Query()) < 3 {
			t.Fatalf("%q: %v", r.Path, perr)
		}
		if !utf8.ValidString(u.Query().Get("machine")) || strings.ContainsAny(u.Query().Get("machine"), "\x00\n") || limit < 1 || limit > 50 {
			t.Fatalf("a value got through: %q %d", machine, limit)
		}
	})
}
