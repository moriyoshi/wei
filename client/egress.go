package client

import (
	"context"
	"net/url"
	"strconv"
	"time"

	"github.com/moriyoshi/wei/api"
)

func egressPath(env string) string { return envPath(env) + "/egress" }

// Egress is GET /egress: whether the feature is on, and every question that waits for a person.
func (c *Client) Egress(ctx context.Context) (api.EgressOverview, error) {
	var out api.EgressOverview
	err := c.do(ctx, "GET", "/egress", nil, &out)
	return out, err
}

// EnvironmentEgress is the rules, questions and machines of an environment.
func (c *Client) EnvironmentEgress(ctx context.Context, env string) (api.EgressEnvironment, error) {
	var out api.EgressEnvironment
	err := c.do(ctx, "GET", egressPath(env), nil, &out)
	return out, err
}

// MachineEgress is how a machine reaches the internet, and how it is doing.
func (c *Client) MachineEgress(ctx context.Context, env, machine string) (api.EgressMachine, error) {
	var out api.EgressMachine
	err := c.do(ctx, "GET", machinePath(env, machine)+"/egress", nil, &out)
	return out, err
}

// UnmuteEgress lets a muted machine be asked about again.
func (c *Client) UnmuteEgress(ctx context.Context, env, machine string) (api.EgressMachine, error) {
	var out api.EgressMachine
	err := c.do(ctx, "POST", machinePath(env, machine)+"/egress/unmute", nil, &out)
	return out, err
}

// EgressRules lists the rules of an environment.
func (c *Client) EgressRules(ctx context.Context, env string) ([]api.EgressRule, error) {
	var out []api.EgressRule
	err := c.do(ctx, "GET", egressPath(env)+"/rules", nil, &out)
	return out, err
}

// AddEgressRule allows or denies a destination. Only a person does this.
func (c *Client) AddEgressRule(ctx context.Context, env string, req api.EgressRuleRequest) (api.EgressRule, error) {
	var out api.EgressRule
	err := c.do(ctx, "POST", egressPath(env)+"/rules", req, &out)
	return out, err
}

// UpdateEgressRule changes a rule that a person made.
func (c *Client) UpdateEgressRule(ctx context.Context, env, id string, req api.EgressRuleRequest) (api.EgressRule, error) {
	var out api.EgressRule
	err := c.do(ctx, "PATCH", egressPath(env)+"/rules/"+url.PathEscape(id), req, &out)
	return out, err
}

// DeleteEgressRule removes a rule that a person made.
func (c *Client) DeleteEgressRule(ctx context.Context, env, id string) error {
	return c.do(ctx, "DELETE", egressPath(env)+"/rules/"+url.PathEscape(id), nil, nil)
}

// AdoptEgressRules makes the Vagrantfile's proposed allow rules the person's own.
func (c *Client) AdoptEgressRules(ctx context.Context, env string) (api.EgressAdopted, error) {
	var out api.EgressAdopted
	err := c.do(ctx, "POST", egressPath(env)+"/adopt", nil, &out)
	return out, err
}

// ForgetEgressRules removes every rule of an environment that is not the Vagrantfile's. Only a person does this.
func (c *Client) ForgetEgressRules(ctx context.Context, env string) (api.EgressForgotten, error) {
	var out api.EgressForgotten
	err := c.do(ctx, "POST", egressPath(env)+"/forget", nil, &out)
	return out, err
}

// EgressPending lists the questions of an environment.
func (c *Client) EgressPending(ctx context.Context, env string) ([]api.EgressPending, error) {
	var out []api.EgressPending
	err := c.do(ctx, "GET", egressPath(env)+"/pending", nil, &out)
	return out, err
}

// DecideEgress answers a question. Only a person does this.
func (c *Client) DecideEgress(ctx context.Context, env, id string, d api.EgressDecision) (api.EgressDecisionResult, error) {
	var out api.EgressDecisionResult
	err := c.do(ctx, "POST", egressPath(env)+"/pending/"+url.PathEscape(id), d, &out)
	return out, err
}

// EgressLog returns the last entries of the audit log of an environment (limit 0: the default).
func (c *Client) EgressLog(ctx context.Context, env string, since time.Time, limit int) (api.EgressLog, error) {
	q := url.Values{}
	if !since.IsZero() {
		q.Set("since", since.UTC().Format(time.RFC3339))
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	p := egressPath(env) + "/log"
	if len(q) > 0 {
		p += "?" + q.Encode()
	}
	var out api.EgressLog
	err := c.do(ctx, "GET", p, nil, &out)
	return out, err
}

// EgressCA is the CA certificate of an environment's HTTPS inspection (never its key).
func (c *Client) EgressCA(ctx context.Context, env string) (api.EgressCA, error) {
	var out api.EgressCA
	err := c.do(ctx, "GET", egressPath(env)+"/ca", nil, &out)
	return out, err
}

// RotateEgressCA makes the environment's CA again. Only a person does this.
func (c *Client) RotateEgressCA(ctx context.Context, env string) (api.EgressCA, error) {
	var out api.EgressCA
	err := c.do(ctx, "POST", egressPath(env)+"/ca/rotate", nil, &out)
	return out, err
}

// EgressInspection is what the environment's inspected connections do while its certificate manager is not running.
func (c *Client) EgressInspection(ctx context.Context, env string) (api.EgressInspectionSettings, error) {
	var out api.EgressInspectionSettings
	err := c.do(ctx, "GET", egressPath(env)+"/inspection", nil, &out)
	return out, err
}

// SetEgressInspection says whether the environment serves cached certificates while its certificate manager is not running (the default), or
// refuses every inspected connection then. Only a person does this.
func (c *Client) SetEgressInspection(ctx context.Context, env string, serveCached bool) (api.EgressInspectionSettings, error) {
	var out api.EgressInspectionSettings
	err := c.do(ctx, "PUT", egressPath(env)+"/inspection", api.EgressInspectionRequest{ServeCachedLeaves: serveCached}, &out)
	return out, err
}
