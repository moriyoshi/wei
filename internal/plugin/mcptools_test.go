package plugin_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/plugin/probe"
)

// newToolRig is the probe plugin with one more caller on its echo endpoint (an AI agent) and a tool on it, which is what a first-party plugin's
// manifest does for Gossip's tools.
func newToolRig(t *testing.T, mutate func(*plugin.Manifest)) *rig {
	t.Helper()
	p := probe.Plugin(func() ([]byte, string, error) { return []byte("img"), "abcdef0123456789", nil })
	for i, e := range p.Manifest.Endpoints {
		if e.Name == "echo" {
			e.Callers = append(slices.Clone(e.Callers), api.PluginCallerMCP)
			e.MCP = &plugin.MCPTool{Name: "probe_echo", Description: "Echoes what it was called with.",
				Input: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"text":{"type":"string","maxLength":20},"machine":{"type":"string","maxLength":63}}}`)}
			p.Manifest.Endpoints[i] = e
		}
	}
	p.Manifest.Permissions = append(p.Manifest.Permissions, "serves-agents:echo")
	if mutate != nil {
		mutate(&p.Manifest)
	}
	reg, err := plugin.NewRegistry(p)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, eng: newStub(t, reg), vol: &stubVolumes{}, reg: reg, dir: t.TempDir()}
	r.open(nil)
	return r
}

func TestAToolCallIsTheEndpointsCallAsTheAgentOfTheMachine(t *testing.T) {
	r := newToolRig(t, nil)
	ctx := context.Background()
	if ds := r.svc.MCPTools(); len(ds) != 1 || ds[0].Plugin != "probe" || ds[0].Endpoint.MCP.Name != "probe_echo" {
		t.Fatalf("%+v", ds)
	}
	// Not turned on: the tool says so.
	if _, err := r.svc.CallTool(ctx, "shop", "web", "probe_echo", map[string]any{}); !errors.Is(err, plugin.ErrNotEnabled) {
		t.Fatalf("%v", err)
	}
	r.enable()
	r.eng.setMachines(running("web"))
	r.wait("running", func() bool { return r.state() == api.PluginRunning })
	res, err := r.svc.CallTool(ctx, "shop", "web", "probe_echo", map[string]any{"text": "hello world", "machine": "web", "environment": "shop"})
	if err != nil {
		t.Fatal(err)
	}
	var echo struct {
		Headers map[string][]string
		Query   string
		URL     string
	}
	_ = json.Unmarshal([]byte(res.Body), &echo)
	if echo.Headers["Wei-Caller"][0] != "mcp" || echo.Headers["Wei-Machine"][0] != "web" || echo.Headers["Wei-Environment"][0] != "shop" || len(echo.Headers["Wei-Person"]) != 0 {
		t.Fatalf("the plugin was not told who called: %s", res.Body)
	}
	if !strings.Contains(res.Body, "text=hello+world") || strings.Contains(res.Body, "environment") {
		t.Fatalf("the arguments are not the query: %s", res.Body)
	}
	// An argument the schema does not list, or one over its bound, never reaches the plugin; an unknown tool is unknown.
	var ae *plugin.ArgError
	for _, args := range []map[string]any{{"text": strings.Repeat("x", 21)}, {"other": "x"}, {"text": 5}, {"machine": "../x\x00"}} {
		if _, err := r.svc.CallTool(ctx, "shop", "web", "probe_echo", args); !errors.As(err, &ae) {
			t.Errorf("%v: %v", args, err)
		}
	}
	if _, err := r.svc.CallTool(ctx, "shop", "web", "probe_push", nil); !errors.Is(err, plugin.ErrNoTool) {
		t.Fatalf("%v", err)
	}
}

// A manifest that declares a tool on an endpoint no AI agent may call, or a tool that is not well formed, does not make a plugin.
func TestAManifestWithAToolThatIsNotWellFormedIsRefused(t *testing.T) {
	for name, mutate := range map[string]func(*plugin.Manifest){
		"no mcp caller": func(m *plugin.Manifest) {
			for i, e := range m.Endpoints {
				if e.Name == "echo" {
					e.Callers = []string{api.PluginCallerPerson}
					m.Endpoints[i] = e
				}
			}
			m.Permissions = slices.DeleteFunc(m.Permissions, func(p string) bool { return p == "serves-agents:echo" || p == "serves-machines:echo" })
		},
		"no permission": func(m *plugin.Manifest) {
			m.Permissions = slices.DeleteFunc(m.Permissions, func(p string) bool { return p == "serves-agents:echo" })
		},
		"bad schema": func(m *plugin.Manifest) {
			for i, e := range m.Endpoints {
				if e.Name == "echo" {
					e.MCP.Input = json.RawMessage(`{"type":"object"}`)
					m.Endpoints[i] = e
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := probe.Plugin(func() ([]byte, string, error) { return nil, "", nil })
			for i, e := range p.Manifest.Endpoints {
				if e.Name == "echo" {
					e.Callers = append(slices.Clone(e.Callers), api.PluginCallerMCP)
					e.MCP = &plugin.MCPTool{Name: "probe_echo", Description: "x", Input: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{}}`)}
					p.Manifest.Endpoints[i] = e
				}
			}
			p.Manifest.Permissions = append(p.Manifest.Permissions, "serves-agents:echo")
			mutate(&p.Manifest)
			if err := p.Manifest.Validate(); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}
