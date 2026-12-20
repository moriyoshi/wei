package client

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// The jobs plugin's endpoints, called as the person through the plugin call route (there is no route of their own): the plugin must be on, and its own
// words are the error when it refuses.

func (c *Client) jobsCall(ctx context.Context, env, method, path string, body any, out any) error {
	req := api.PluginCallRequest{Method: method, Path: path}
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		req.Body = string(b)
	}
	res, err := c.CallPlugin(ctx, env, api.JobsPlugin, req)
	if err != nil {
		if strings.Contains(err.Error(), "not enabled") {
			return fmt.Errorf("%w (turn the job queue on: wei plugin enable jobs)", err)
		}
		return err
	}
	if res.Status != 200 {
		var e struct {
			Error string `json:"error"`
			Field string `json:"field"`
		}
		_ = json.Unmarshal([]byte(res.Body), &e)
		if e.Error == "" {
			e.Error = res.Body
		}
		if e.Field != "" {
			e.Error = e.Field + ": " + e.Error
		}
		return fmt.Errorf("jobs: %s (HTTP %d)", e.Error, res.Status)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal([]byte(res.Body), out); err != nil {
		return fmt.Errorf("jobs: the plugin's answer can't be read: %w", err)
	}
	return nil
}

// Jobs is the queue of the environment's jobs plugin: the slots, the memory, the running jobs and the waiting ones.
func (c *Client) Jobs(ctx context.Context, env string) (api.JobsStatus, error) {
	var out api.JobsStatus
	err := c.jobsCall(ctx, env, "GET", "/v1/jobs", nil, &out)
	return out, err
}

// CancelJob takes a queued job out of the queue, or ends a running job's lease (its machine's agent then stops the command).
func (c *Client) CancelJob(ctx context.Context, env, id string) (api.JobReleased, error) {
	var out api.JobReleased
	err := c.jobsCall(ctx, env, "POST", "/v1/cancel", api.JobIDRequest{ID: id}, &out)
	return out, err
}

// MoveJob puts a queued job first of its kind (first), or just before another job of the same kind (before); it returns the queue as it is then.
func (c *Client) MoveJob(ctx context.Context, env string, req api.JobMoveRequest) (api.JobsStatus, error) {
	var out api.JobsStatus
	err := c.jobsCall(ctx, env, "POST", "/v1/move", req, &out)
	return out, err
}
