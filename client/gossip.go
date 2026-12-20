package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// The Gossip plugin's endpoints, called as the person through the plugin call route (there is no route of their own): the plugin must be on, and
// the answer of the plugin is decoded as it is. A plugin that answers an error status gives it as an error that says the plugin's own words.

func (c *Client) gossipCall(ctx context.Context, env, path string, out any) error {
	res, err := c.CallPlugin(ctx, env, api.GossipPlugin, api.PluginCallRequest{Method: "GET", Path: path})
	if err != nil {
		if strings.Contains(err.Error(), "not enabled") {
			return fmt.Errorf("%w (turn Gossip on: wei plugin enable gossip)", err)
		}
		return err
	}
	if res.Status != 200 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal([]byte(res.Body), &e)
		if e.Error == "" {
			e.Error = res.Body
		}
		return fmt.Errorf("gossip: %s (HTTP %d)", e.Error, res.Status)
	}
	if err := json.Unmarshal([]byte(res.Body), out); err != nil {
		return fmt.Errorf("gossip: the plugin's answer can't be read: %w", err)
	}
	return nil
}

// GossipStatus is what the plugin says of its repository: the certificate, and every machine's refs.
func (c *Client) GossipStatus(ctx context.Context, env string) (api.GossipStatus, error) {
	var out api.GossipStatus
	err := c.gossipCall(ctx, env, "/v1/status", &out)
	return out, err
}

// GossipLog is the commits of one ref of one machine; limit 0 is the plugin's default.
func (c *Client) GossipLog(ctx context.Context, env, machine, ref string, limit int) (api.GossipLog, error) {
	q := url.Values{"machine": {machine}, "ref": {ref}}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var out api.GossipLog
	err := c.gossipCall(ctx, env, "/v1/log?"+q.Encode(), &out)
	return out, err
}

// GossipDiff is the change a ref brings, or (with a base) its difference from another machine's ref.
func (c *Client) GossipDiff(ctx context.Context, env, machine, ref, baseMachine, baseRef string) (api.GossipDiff, error) {
	q := url.Values{"machine": {machine}, "ref": {ref}}
	if baseMachine != "" {
		q.Set("base_machine", baseMachine)
		q.Set("base_ref", baseRef)
	}
	var out api.GossipDiff
	err := c.gossipCall(ctx, env, "/v1/diff?"+q.Encode(), &out)
	return out, err
}
