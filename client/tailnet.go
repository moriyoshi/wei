package client

import (
	"context"
	"net/url"
	"strconv"

	"github.com/moriyoshi/wei/api"
)

// Tailnet is GET /tailnet: whether the feature is on, whether its host
// program is there, and every machine that is a member.
func (c *Client) Tailnet(ctx context.Context) (api.TailnetOverview, error) {
	var out api.TailnetOverview
	err := c.do(ctx, "GET", "/tailnet", nil, &out)
	return out, err
}

// SetTailnet turns the Tailscale feature on or off in the running daemon (PUT /tailnet). The answer is the overview.
func (c *Client) SetTailnet(ctx context.Context, enabled bool) (api.TailnetOverview, error) {
	var out api.TailnetOverview
	err := c.do(ctx, "PUT", "/tailnet", api.TailnetSwitchRequest{Enabled: enabled}, &out)
	return out, err
}

// MachineTailnet is a machine's membership (State off when it is none).
func (c *Client) MachineTailnet(ctx context.Context, env, machine string) (api.TailnetMachine, error) {
	var out api.TailnetMachine
	err := c.do(ctx, "GET", machinePath(env, machine)+"/tailnet", nil, &out)
	return out, err
}

// EnableTailnet makes a machine a member, or changes how. Only a person does
// this: it is the person's own command, not something a Vagrantfile asks for.
func (c *Client) EnableTailnet(ctx context.Context, env, machine string, req api.TailnetRequest) (api.TailnetMachine, error) {
	var out api.TailnetMachine
	err := c.do(ctx, "PUT", machinePath(env, machine)+"/tailnet", req, &out)
	return out, err
}

// DisableTailnet takes a machine off the tailnet.
func (c *Client) DisableTailnet(ctx context.Context, env, machine string) error {
	return c.do(ctx, "DELETE", machinePath(env, machine)+"/tailnet", nil, nil)
}

func envKeyPath(env string) string {
	return "/environments/" + url.PathEscape(env) + "/tailnet/auth-key"
}

// TailnetAuthKey says whether the host-wide auth key is kept (never the key).
func (c *Client) TailnetAuthKey(ctx context.Context) (api.TailnetAuthKey, error) {
	var out api.TailnetAuthKey
	err := c.do(ctx, "GET", "/tailnet/auth-key", nil, &out)
	return out, err
}

// SetTailnetAuthKey keeps the host-wide auth key. The key goes out in one request and is not kept here.
func (c *Client) SetTailnetAuthKey(ctx context.Context, key string) (api.TailnetAuthKey, error) {
	var out api.TailnetAuthKey
	err := c.do(ctx, "PUT", "/tailnet/auth-key", api.TailnetAuthKeyRequest{AuthKey: key}, &out)
	return out, err
}

// ClearTailnetAuthKey removes the host-wide auth key.
func (c *Client) ClearTailnetAuthKey(ctx context.Context) (api.TailnetAuthKey, error) {
	var out api.TailnetAuthKey
	err := c.do(ctx, "DELETE", "/tailnet/auth-key", nil, &out)
	return out, err
}

// EnvironmentTailnetKey says whether an environment has an auth key of its own (never the key).
func (c *Client) EnvironmentTailnetKey(ctx context.Context, env string) (api.TailnetEnvKey, error) {
	var out api.TailnetEnvKey
	err := c.do(ctx, "GET", envKeyPath(env), nil, &out)
	return out, err
}

// SetEnvironmentTailnetKey gives an environment an auth key of its own. The key goes out in one request and is not kept here.
func (c *Client) SetEnvironmentTailnetKey(ctx context.Context, env, key string, ephemeral bool) (api.TailnetEnvKey, error) {
	var out api.TailnetEnvKey
	err := c.do(ctx, "PUT", envKeyPath(env), api.TailnetEnvKeyRequest{AuthKey: key, Ephemeral: ephemeral}, &out)
	return out, err
}

// ClearEnvironmentTailnetKey takes an environment's own auth key away.
func (c *Client) ClearEnvironmentTailnetKey(ctx context.Context, env string) (api.TailnetEnvKey, error) {
	var out api.TailnetEnvKey
	err := c.do(ctx, "DELETE", envKeyPath(env), nil, &out)
	return out, err
}

func envMembersPath(env string) string {
	return "/environments/" + url.PathEscape(env) + "/tailnet/members"
}

// EnableTailnetAll puts every machine of the environment on the tailnet with one set of settings, with one result per machine; with
// includeFuture the settings are also the environment's default for machines made later (PUT .../tailnet/members).
func (c *Client) EnableTailnetAll(ctx context.Context, env string, req api.TailnetMembersRequest) (api.TailnetMembersResult, error) {
	var out api.TailnetMembersResult
	err := c.do(ctx, "PUT", envMembersPath(env), req, &out)
	return out, err
}

// DisableTailnetAll takes every machine of the environment off the tailnet and ends its default.
func (c *Client) DisableTailnetAll(ctx context.Context, env string) (api.TailnetMembersResult, error) {
	var out api.TailnetMembersResult
	err := c.do(ctx, "DELETE", envMembersPath(env), nil, &out)
	return out, err
}

// ClearTailnetDefault ends the environment's default and leaves its machines as they are.
func (c *Client) ClearTailnetDefault(ctx context.Context, env string) error {
	return c.do(ctx, "DELETE", "/environments/"+url.PathEscape(env)+"/tailnet/default", nil, nil)
}

func funnelPath(env, machine string, public int) string {
	return machinePath(env, machine) + "/tailnet/funnel/" + strconv.Itoa(public)
}

// TailnetFunnelPort is what a machine's public address on a public port would be, the sentence to show a person, and what stands there now.
func (c *Client) TailnetFunnelPort(ctx context.Context, env, machine string, public int) (api.TailnetFunnelPort, error) {
	var out api.TailnetFunnelPort
	err := c.do(ctx, "GET", funnelPath(env, machine, public), nil, &out)
	return out, err
}

// OpenTailnetFunnel opens a Funnel rule: the machine's port made public at the public port. Only a person does this, and req.ConfirmURL is
// the public address as the person typed it; the daemon refuses anything else.
func (c *Client) OpenTailnetFunnel(ctx context.Context, env, machine string, public int, req api.TailnetFunnelRequest) (api.TailnetFunnelRule, error) {
	var out api.TailnetFunnelRule
	err := c.do(ctx, "PUT", funnelPath(env, machine, public), req, &out)
	return out, err
}

// CloseTailnetFunnel closes a rule (no confirmation is asked to make less public; closing what is not open is not an error).
func (c *Client) CloseTailnetFunnel(ctx context.Context, env, machine string, public int) error {
	return c.do(ctx, "DELETE", funnelPath(env, machine, public), nil, nil)
}

// DeclineTailnetFunnel answers "no" to what the machine's Vagrantfile asks on a public port; the ask stays listed as declined.
func (c *Client) DeclineTailnetFunnel(ctx context.Context, env, machine string, public int) error {
	return c.do(ctx, "POST", funnelPath(env, machine, public)+"/decline", nil, nil)
}
