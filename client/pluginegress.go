package client

import (
	"context"
	"net/url"

	"github.com/moriyoshi/wei/api"
)

// A plugin's way out (.agents/docs/design/plugin-egress.md): the plugin's container is a subject of egress in its environment. Its rules are made
// by a person (or by the daemon, for a feature of the plugin); the questions it raises are answered by `DecideEgress` with the scope once or plugin.

func pluginEgressPath(env, plugin string) string { return pluginPath(env, plugin) + "/egress" }

// GetPluginEgress is a plugin's way out, what its manifest lets it ask for, its rules and its questions.
func (c *Client) GetPluginEgress(ctx context.Context, env, plugin string) (api.EgressPlugin, error) {
	var out api.EgressPlugin
	err := c.do(ctx, "GET", pluginEgressPath(env, plugin), nil, &out)
	return out, err
}

// ListPluginEgressRules lists the rules of a plugin (a person's and the daemon's).
func (c *Client) ListPluginEgressRules(ctx context.Context, env, plugin string) ([]api.EgressRule, error) {
	var out []api.EgressRule
	err := c.do(ctx, "GET", pluginEgressPath(env, plugin)+"/rules", nil, &out)
	return out, err
}

// AddPluginEgressRule allows or denies a destination for a plugin. Only a person does this. An allow rule for a destination the manifest does not declare
// is refused (api.CodeEgressNotDeclared, naming /host).
func (c *Client) AddPluginEgressRule(ctx context.Context, env, plugin string, req api.EgressRuleRequest) (api.EgressRule, error) {
	var out api.EgressRule
	err := c.do(ctx, "POST", pluginEgressPath(env, plugin)+"/rules", req, &out)
	return out, err
}

// UpdatePluginEgressRule changes a rule that a person made for a plugin (a rule of the daemon's is api.CodeRuleFromDaemon).
func (c *Client) UpdatePluginEgressRule(ctx context.Context, env, plugin, id string, req api.EgressRuleRequest) (api.EgressRule, error) {
	var out api.EgressRule
	err := c.do(ctx, "PATCH", pluginEgressPath(env, plugin)+"/rules/"+url.PathEscape(id), req, &out)
	return out, err
}

// DeletePluginEgressRule removes a rule that a person made for a plugin.
func (c *Client) DeletePluginEgressRule(ctx context.Context, env, plugin, id string) error {
	return c.do(ctx, "DELETE", pluginEgressPath(env, plugin)+"/rules/"+url.PathEscape(id), nil, nil)
}
