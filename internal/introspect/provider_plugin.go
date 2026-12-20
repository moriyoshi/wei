package introspect

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/introspect/catalog"
	"github.com/moriyoshi/wei/internal/mcpauth"
	"github.com/moriyoshi/wei/internal/plugin"
)

// PluginHost is the plugin service as the plugin provider needs it (internal/plugin.Service). It may be nil or not yet there: then the provider lists
// the declared tools of the manifests it was given and answers every call with "the plugin is not on".
type PluginHost interface {
	MCPTools() []plugin.MCPDecl
	CallTool(ctx context.Context, env, machine, tool string, args map[string]any) (api.PluginCallResult, error)
}

// MaxToolText bounds the text a plugin's tool returns to the model.
const MaxToolText = 128 << 10

// PluginProvider serves the tools that first-party plugins declare in their manifests (an endpoint with an `mcp` tool: Gossip's `gossip_status` and the
// rest) to the gateway as a second provider. The table of what can be granted for them is catalog.PluginTools: a tool that a manifest declares and the
// table has no row for is not listed and can't be granted (default deny), and a test fails for it (TestEveryPluginToolHasARowAndEveryRowATool).
//
// A call is the endpoint's call as the caller kind `mcp` with the machine whose AI agent made it, the owner "introspect:ENV/MACHINE" that the gateway
// gives: the daemon, not the arguments, says which machine and environment. The plugin's answer is the tool's text, cut at MaxToolText.
type PluginProvider struct {
	// Host is the plugin service (a function, because the service starts after this one).
	Host func() PluginHost
	// Declared lists the tools to offer; when nil, the host's.
	Declared func() []plugin.MCPDecl
}

// NewPluginProvider makes the provider over a plugin service that may start later.
func NewPluginProvider(host func() PluginHost) *PluginProvider { return &PluginProvider{Host: host} }

func (p *PluginProvider) decls() []plugin.MCPDecl {
	if p.Declared != nil {
		return p.Declared()
	}
	if p.Host != nil {
		if h := p.Host(); h != nil {
			return h.MCPTools()
		}
	}
	return nil
}

// Tools implements Provider: the declared tools that the table has a row for.
func (p *PluginProvider) Tools(context.Context) ([]ProvidedTool, error) {
	var out []ProvidedTool
	for _, d := range p.decls() {
		row, ok := catalog.LookupPluginTool(d.Endpoint.MCP.Name)
		if !ok || row.Plugin != d.Plugin {
			continue
		}
		var schema map[string]any
		if err := json.Unmarshal(d.Endpoint.MCP.Input, &schema); err != nil {
			continue
		}
		def := map[string]any{
			"name":        row.Name,
			"title":       row.Name,
			"description": d.Endpoint.MCP.Description,
			"inputSchema": schema,
			"annotations": map[string]any{"readOnlyHint": !row.Acting, "destructiveHint": false, "openWorldHint": false},
		}
		out = append(out, ProvidedTool{Tool: row, Definition: def})
	}
	return out, nil
}

// Call implements Provider.
func (p *PluginProvider) Call(ctx context.Context, c mcpauth.Caller, tool string, args map[string]any) (json.RawMessage, error) {
	env, machine, ok := ownerOf(c)
	if !ok {
		return textResult("This call has no machine it comes from.", true), nil
	}
	var h PluginHost
	if p.Host != nil {
		h = p.Host()
	}
	if h == nil {
		return textResult("Plugins are not available on this host.", true), nil
	}
	res, err := h.CallTool(ctx, env, machine, tool, args)
	var (
		ae *plugin.ArgError
		rf *plugin.Refusal
	)
	switch {
	case err == nil:
	case errors.As(err, &ae):
		return nil, &RPCError{Code: codeInvalidParams, Message: ae.Error()}
	case errors.Is(err, plugin.ErrNotEnabled):
		name, _ := pluginOf(tool)
		return textResult(pluginTitle(name)+" is not turned on in this environment: a person turns it on in the environment's page or with `wei plugin enable "+name+"`.", true), nil
	case errors.Is(err, plugin.ErrNoTool), errors.Is(err, plugin.ErrUnknown):
		return textResult("This host has no such tool.", true), nil
	case errors.As(err, &rf):
		return textResult(oneLine(rf.Error(), 300), true), nil
	case ctx.Err() != nil:
		return nil, ctx.Err()
	default:
		return nil, err
	}
	if res.Status != http.StatusOK {
		_, title := pluginOf(tool)
		return textResult(failureText(title, res), true), nil
	}
	body := res.Body
	if body == "" && res.BodyBase64 != "" {
		return textResult("The plugin answered with something that is not text.", true), nil
	}
	return textResult(clipText(body), false), nil
}

// HandleMachine implements Provider: the plugin tools have no handles.
func (p *PluginProvider) HandleMachine(string, string) (string, string, bool) { return "", "", false }

// CloseOwner implements Provider: a plugin tool opens nothing.
func (p *PluginProvider) CloseOwner(string, string) {}

// ownerOf reads the machine from the owner "introspect:ENV/MACHINE" that the gateway gives, and checks it against the environments of the caller.
func ownerOf(c mcpauth.Caller) (env, machine string, ok bool) {
	rest, found := strings.CutPrefix(c.Owner, "introspect:")
	if !found {
		return "", "", false
	}
	env, machine, found = strings.Cut(rest, "/")
	if !found || env == "" || machine == "" || len(c.Environments) != 1 || c.Environments[0] != env {
		return "", "", false
	}
	return env, machine, true
}

// pluginOf is the plugin that declares a tool and how its words call it.
func pluginOf(tool string) (name, title string) {
	row, _ := catalog.LookupPluginTool(tool)
	return row.Plugin, pluginTitle(row.Plugin)
}

// pluginTitle is how a message names a plugin.
func pluginTitle(name string) string {
	switch name {
	case "gossip":
		return "Gossip"
	case "certs":
		return "The certificate manager"
	case "jobs":
		return "The job queue"
	}
	return "The plugin " + name
}

// failureText is what the plugin said when it did not answer 200: its `error` text (cleaned), or the status.
func failureText(title string, res api.PluginCallResult) string {
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal([]byte(res.Body), &e) == nil && e.Error != "" {
		return oneLine(title+" says: "+e.Error, 400)
	}
	return title + " answered with the status " + http.StatusText(res.Status) + "."
}

func clipText(s string) string {
	if len(s) <= MaxToolText {
		return s
	}
	cut := MaxToolText
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "\n[cut: the answer is longer than " + "128 KiB]"
}

func textResult(text string, isError bool) json.RawMessage {
	b, _ := json.Marshal(map[string]any{"content": []map[string]any{{"type": "text", "text": text}}, "isError": isError})
	return b
}
