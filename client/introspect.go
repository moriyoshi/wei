package client

import (
	"context"
	"net/url"
	"strconv"

	"github.com/moriyoshi/wei/api"
)

func introspectionPath(env, machine string) string {
	return machinePath(env, machine) + "/introspection"
}

// Introspection is GET /introspection: what can be granted, and the machines that have an endpoint or a request.
func (c *Client) Introspection(ctx context.Context) (api.IntrospectionOverview, error) {
	var out api.IntrospectionOverview
	err := c.do(ctx, "GET", "/introspection", nil, &out)
	return out, err
}

// MachineIntrospection is a machine's endpoint, its grants and the proposals of its Vagrantfile.
func (c *Client) MachineIntrospection(ctx context.Context, env, machine string) (api.IntrospectionMachine, error) {
	var out api.IntrospectionMachine
	err := c.do(ctx, "GET", introspectionPath(env, machine), nil, &out)
	return out, err
}

// SetIntrospectionEndpoint turns a machine's endpoint on or off (nil: what the Vagrantfile says).
func (c *Client) SetIntrospectionEndpoint(ctx context.Context, env, machine string, on *bool) (api.IntrospectionMachine, error) {
	var out api.IntrospectionMachine
	err := c.do(ctx, "PUT", introspectionPath(env, machine), api.IntrospectionEndpointRequest{Enabled: on}, &out)
	return out, err
}

// GrantIntrospection lets a machine's AI agent use a tool or a group at a scope.
func (c *Client) GrantIntrospection(ctx context.Context, env, machine string, g api.IntrospectionGrant) (api.IntrospectionMachine, error) {
	var out api.IntrospectionMachine
	err := c.do(ctx, "POST", introspectionPath(env, machine)+"/grants", g, &out)
	return out, err
}

// RevokeIntrospection takes grants away: every one that names tool, or only the one at scope ("": any).
func (c *Client) RevokeIntrospection(ctx context.Context, env, machine, tool string, scope api.IntrospectionScope) (api.IntrospectionMachine, error) {
	var out api.IntrospectionMachine
	q := url.Values{"tool": {tool}}
	if scope != "" {
		q.Set("scope", string(scope))
	}
	err := c.do(ctx, "DELETE", introspectionPath(env, machine)+"/grants?"+q.Encode(), nil, &out)
	return out, err
}

// DecideIntrospection adopts or declines the Vagrantfile's proposals: one by id, or every one that waits ("").
func (c *Client) DecideIntrospection(ctx context.Context, env, machine, decision, id string) (api.IntrospectionMachine, error) {
	var out api.IntrospectionMachine
	err := c.do(ctx, "POST", introspectionPath(env, machine)+"/proposals", api.IntrospectionProposalDecision{Decision: decision, ID: id}, &out)
	return out, err
}

// IntrospectionLog is the audit of the calls machines' AI agents made ("" for every environment, or machine).
func (c *Client) IntrospectionLog(ctx context.Context, env, machine string, limit int) (api.IntrospectionLog, error) {
	var out api.IntrospectionLog
	q := url.Values{}
	if env != "" {
		q.Set("environment", env)
	}
	if machine != "" {
		q.Set("machine", machine)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	p := "/introspection/log"
	if len(q) > 0 {
		p += "?" + q.Encode()
	}
	err := c.do(ctx, "GET", p, nil, &out)
	return out, err
}
