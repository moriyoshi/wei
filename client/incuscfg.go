package client

import (
	"context"

	"github.com/moriyoshi/wei/api"
)

func incusConfigPath(env, machine string) string {
	return envPath(env) + "/machines/" + machine + "/incus-config"
}

// IncusConfig reads what a machine's incus_config gets: the keys applied, the keys held back with the reason, and what a person allowed.
func (c *Client) IncusConfig(ctx context.Context, env, machine string) (api.IncusConfigState, error) {
	var out api.IncusConfigState
	err := c.do(ctx, "GET", incusConfigPath(env, machine), nil, &out)
	return out, err
}

// DecideIncusConfig allows, declines or takes back keys of a machine's incus_config, each with the value that was shown. Only a person does
// this. A key that is not held with that value now is 409 incus_config_changed and nothing changes.
func (c *Client) DecideIncusConfig(ctx context.Context, env, machine string, d api.IncusConfigDecision) (api.IncusConfigState, error) {
	var out api.IncusConfigState
	err := c.do(ctx, "POST", incusConfigPath(env, machine)+"/:decide", d, &out)
	return out, err
}

// IncusConfigAllowlist reads the daemon's list of the Incus options that are applied without asking.
func (c *Client) IncusConfigAllowlist(ctx context.Context) (api.IncusConfigAllowlist, error) {
	var out api.IncusConfigAllowlist
	err := c.do(ctx, "GET", "/incus-config/allowlist", nil, &out)
	return out, err
}
