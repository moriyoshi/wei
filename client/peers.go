package client

import (
	"context"
	"net/url"

	"github.com/moriyoshi/wei/api"
)

func peersPath(env string) string { return envPath(env) + "/peers" }

// Peers is the mode and the rules between the machines of an environment, and what the host holds of them.
func (c *Client) Peers(ctx context.Context, env string) (api.PeerPolicy, error) {
	var out api.PeerPolicy
	err := c.do(ctx, "GET", peersPath(env), nil, &out)
	return out, err
}

// PeerRules lists the rules between the machines of an environment.
func (c *Client) PeerRules(ctx context.Context, env string) ([]api.PeerRule, error) {
	var out []api.PeerRule
	err := c.do(ctx, "GET", peersPath(env)+"/rules", nil, &out)
	return out, err
}

// AddPeerRule allows or denies one machine to reach another (routed peers). Only a person does this.
func (c *Client) AddPeerRule(ctx context.Context, env string, req api.PeerRuleRequest) (api.PeerRule, error) {
	var out api.PeerRule
	err := c.do(ctx, "POST", peersPath(env)+"/rules", req, &out)
	return out, err
}

// DeletePeerRule removes a rule between machines. A rule that is gone is not an error.
func (c *Client) DeletePeerRule(ctx context.Context, env, id string) error {
	return c.do(ctx, "DELETE", peersPath(env)+"/rules/"+url.PathEscape(id), nil, nil)
}

// SetPeersMode opens the routed peers of an environment to each other, or restricts them to what the allow rules say.
func (c *Client) SetPeersMode(ctx context.Context, env, mode string) (api.PeerPolicy, error) {
	var out api.PeerPolicy
	err := c.do(ctx, "PUT", peersPath(env)+"/mode", api.PeerModeRequest{Mode: mode}, &out)
	return out, err
}

// PeerDenied is what the host denied between the machines of an environment lately: the tuples it listed (sender, receiver, protocol, port), how often, and
// whether its list was full.
func (c *Client) PeerDenied(ctx context.Context, env string) (api.PeerDenied, error) {
	var out api.PeerDenied
	err := c.do(ctx, "GET", peersPath(env)+"/denied", nil, &out)
	return out, err
}
