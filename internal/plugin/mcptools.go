package plugin

import (
	"context"
	"errors"
	"fmt"

	"github.com/moriyoshi/wei/api"
)

// This file is how a plugin's endpoint is a tool of a machine's MCP endpoint (internal/introspect, .agents/docs/design/gossip.md, "The guest agent's MCP
// endpoint"): the manifest says which endpoints are tools, and a call is the same dispatch as any other, as the caller kind `mcp` with the machine
// whose AI agent it is. The permission `serves-agents:<endpoint>` that a person accepted when turning the plugin on is checked there as for any call.

// MCPDecl is a tool that a first-party plugin's manifest declares, with the endpoint behind it.
type MCPDecl struct {
	Plugin   string
	Endpoint Endpoint
}

// MCPTools lists the tools of the plugins that ship with the daemon. A third-party plugin has none (its manifest is refused if it declares one).
func (s *Service) MCPTools() []MCPDecl {
	var out []MCPDecl
	for _, p := range s.o.Registry.List() {
		if p.Package != nil {
			continue
		}
		for _, e := range p.Manifest.Endpoints {
			if e.MCP != nil {
				out = append(out, MCPDecl{Plugin: p.Manifest.Name, Endpoint: e})
			}
		}
	}
	return out
}

// ErrNoTool says that no plugin of the daemon has the tool.
var ErrNoTool = errors.New("no such tool")

// CallTool runs a plugin's tool for the AI agent of a machine of an environment. args are the tool's arguments after the introspection gateway judged
// them (`environment` is dropped, the rest is checked against the manifest's schema again here). The result is the plugin's answer; the error is
// ErrNoTool, ErrNotEnabled, an invalid argument (*ArgError), or a *Refusal when the daemon did not let the call through or could not reach the plugin.
func (s *Service) CallTool(ctx context.Context, env, machine, tool string, args map[string]any) (api.PluginCallResult, error) {
	for _, d := range s.MCPTools() {
		if d.Endpoint.MCP.Name != tool {
			continue
		}
		req, err := d.Endpoint.BuildRequest(args)
		if err != nil {
			return api.PluginCallResult{}, &ArgError{err}
		}
		return s.Call(ctx, env, d.Plugin, Caller{Kind: api.PluginCallerMCP, Machine: machine},
			api.PluginCallRequest{Method: req.Method, Path: req.Path, Body: string(req.Body)})
	}
	return api.PluginCallResult{}, ErrNoTool
}

// ArgError is a tool call's arguments that the manifest's schema does not allow.
type ArgError struct{ Err error }

func (e *ArgError) Error() string { return fmt.Sprint(e.Err) }
func (e *ArgError) Unwrap() error { return e.Err }
