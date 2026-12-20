package client

import (
	"context"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
)

// MetricsQuery is the window and the step of a machine's series. Zero fields
// take the daemon's defaults: the last hour, 15 seconds a point.
type MetricsQuery struct {
	Since, Until time.Time
	// Step is the seconds between points; the daemon raises it to what the
	// figures are kept at for the window, and says what it used.
	Step int
}

// MachineMetrics returns what a machine used over a window: its series with
// the operations that ran in the window, so a chart can mark them.
func (c *Client) MachineMetrics(ctx context.Context, env, machine string, q MetricsQuery) (api.MachineMetrics, error) {
	v := url.Values{}
	if !q.Since.IsZero() {
		v.Set("since", q.Since.UTC().Format(time.RFC3339))
	}
	if !q.Until.IsZero() {
		v.Set("until", q.Until.UTC().Format(time.RFC3339))
	}
	if q.Step > 0 {
		v.Set("step", strconv.Itoa(q.Step))
	}
	path := machinePath(env, machine) + "/metrics"
	if len(v) > 0 {
		path += "?" + v.Encode()
	}
	var out api.MachineMetrics
	err := c.do(ctx, "GET", path, nil, &out)
	return out, err
}

// EnvironmentMetrics returns the latest values of the machines of an
// environment (only the named ones if there are some), for a list.
func (c *Client) EnvironmentMetrics(ctx context.Context, env string, machines ...string) (api.MetricsLatest, error) {
	path := envPath(env) + "/metrics"
	if len(machines) > 0 {
		path += "?machines=" + url.QueryEscape(strings.Join(machines, ","))
	}
	var out api.MetricsLatest
	err := c.do(ctx, "GET", path, nil, &out)
	return out, err
}

// EnvironmentTrend returns processors, memory, disk and network of the running
// machines of an environment over a window, in one answer, for small charts.
func (c *Client) EnvironmentTrend(ctx context.Context, env string, q MetricsQuery) (api.MetricsTrend, error) {
	v := url.Values{}
	if !q.Since.IsZero() {
		v.Set("since", q.Since.UTC().Format(time.RFC3339))
	}
	if !q.Until.IsZero() {
		v.Set("until", q.Until.UTC().Format(time.RFC3339))
	}
	if q.Step > 0 {
		v.Set("step", strconv.Itoa(q.Step))
	}
	path := envPath(env) + "/metrics/trend"
	if len(v) > 0 {
		path += "?" + v.Encode()
	}
	var out api.MetricsTrend
	err := c.do(ctx, "GET", path, nil, &out)
	return out, err
}
