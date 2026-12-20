package introspect

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/introspect/catalog"
	"github.com/moriyoshi/wei/internal/mcpauth"
	"github.com/moriyoshi/wei/internal/mcpserver"
)

// ProvidedTool is a tool of a provider with its row of the table of what can be granted.
type ProvidedTool struct {
	catalog.Tool
	// Definition is the tool as MCP lists it (name, title, description, inputSchema, annotations).
	Definition map[string]any
}

// Provider is a source of tools for the endpoint. The host's MCP tools are one provider (HostProvider); the Gossip plugin's tools (a
// plugin manifest's `mcp` endpoints, docs/design/gossip.md) are another that comes later. The gateway does the same for every provider:
// it lists only what the machine's grants name, rewrites the arguments that the scope fixes, and checks the handles; a provider answers
// as the Caller it is given and trusts nothing of the machine.
type Provider interface {
	// Tools lists what the provider can serve, with the table's rows for them.
	Tools(ctx context.Context) ([]ProvidedTool, error)
	// Call runs a tool as caller with arguments that the gateway has already judged and completed. It returns the tool's result as
	// MCP's CallToolResult JSON.
	Call(ctx context.Context, c mcpauth.Caller, tool string, args map[string]any) (json.RawMessage, error)
	// HandleMachine says which machine a handle of owner is on (for tools whose shape is Handle).
	HandleMachine(owner, handle string) (env, machine string, ok bool)
	// CloseOwner ends what owner opened (its terminals, its screens), for the reason given.
	CloseOwner(owner, reason string)
}

// HostProvider serves the host's MCP tools (internal/mcpserver) in process.
type HostProvider struct {
	srv   *mcpserver.Server
	local *mcpserver.Local
}

// NewHostProvider makes the provider of the host's own tools.
func NewHostProvider(srv *mcpserver.Server) *HostProvider {
	return &HostProvider{srv: srv, local: srv.Local()}
}

// Tools implements Provider: what the server lists, joined with the table. A tool that the server has and the table does not is not
// grantable (the table is the allow list), and is left out.
func (h *HostProvider) Tools(ctx context.Context) ([]ProvidedTool, error) {
	// Everything the server has, as an owner that no machine can be.
	all := mcpauth.Caller{Owner: "introspect-catalogue", Name: "catalogue", AllEnvironments: true,
		Allow: []api.MCPAllow{api.AllowTerminal, api.AllowScreen, api.AllowObserve}}
	var out []ProvidedTool
	cursor := ""
	for page := 0; page < 20; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		res, err := h.rpc(ctx, all, "tools/list", params)
		if err != nil {
			return nil, err
		}
		var l struct {
			Tools      []map[string]any `json:"tools"`
			NextCursor string           `json:"nextCursor"`
		}
		if err := json.Unmarshal(res, &l); err != nil {
			return nil, fmt.Errorf("the host's tool list is not understood: %w", err)
		}
		for _, d := range l.Tools {
			name, _ := d["name"].(string)
			if t, ok := catalog.LookupTool(name); ok {
				out = append(out, ProvidedTool{Tool: t, Definition: d})
			}
		}
		if l.NextCursor == "" {
			break
		}
		cursor = l.NextCursor
	}
	return out, nil
}

// rpc makes one request of the server as caller and returns its result (or its error as an error).
func (h *HostProvider) rpc(ctx context.Context, c mcpauth.Caller, method string, params any) (json.RawMessage, error) {
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	raw, status, err := h.local.Do(ctx, c, body)
	if err != nil {
		return nil, err
	}
	var r struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if jerr := json.Unmarshal(raw, &r); jerr != nil {
		return nil, fmt.Errorf("the host's MCP server answered %d with something that is not JSON-RPC", status)
	}
	if r.Error != nil {
		return nil, &RPCError{Code: r.Error.Code, Message: r.Error.Message}
	}
	if r.Result == nil {
		return nil, fmt.Errorf("the host's MCP server answered %d with no result", status)
	}
	return r.Result, nil
}

// Call implements Provider.
func (h *HostProvider) Call(ctx context.Context, c mcpauth.Caller, tool string, args map[string]any) (json.RawMessage, error) {
	if args == nil {
		args = map[string]any{}
	}
	return h.rpc(ctx, c, "tools/call", map[string]any{"name": tool, "arguments": args})
}

// HandleMachine implements Provider.
func (h *HostProvider) HandleMachine(owner, handle string) (string, string, bool) {
	return h.srv.HandleMachine(owner, handle)
}

// CloseOwner implements Provider.
func (h *HostProvider) CloseOwner(owner, reason string) { h.srv.CloseOwner(owner, reason) }

// RPCError is a JSON-RPC error, as an error value.
type RPCError struct {
	Code    int
	Message string
}

func (e *RPCError) Error() string { return "JSON-RPC error " + strconv.Itoa(e.Code) + ": " + e.Message }

// CloseOwnersWithPrefix ends what every owner whose name starts with prefix opened.
func (h *HostProvider) CloseOwnersWithPrefix(prefix, reason string) {
	h.srv.CloseOwnersWithPrefix(prefix, reason)
}
