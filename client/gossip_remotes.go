package client

import (
	"context"
	"net/url"

	"github.com/moriyoshi/wei/api"
)

// The remotes of an environment's Gossip (.agents/docs/design/gossip.md, "G4"): they are the daemon's, so these are routes of the daemon and not calls
// of the plugin (see gossip.go). Only a person changes them. No answer has a credential: `credential.set` says that the daemon holds one.

func gossipRemotesPath(env string) string { return envPath(env) + "/gossip/remotes" }

func gossipRemotePath(env, remote string) string {
	return gossipRemotesPath(env) + "/" + url.PathEscape(remote)
}

// ListGossipRemotes lists the remotes and the proposals of the Vagrantfile that nobody confirmed.
func (c *Client) ListGossipRemotes(ctx context.Context, env string) (api.GossipRemotes, error) {
	var out api.GossipRemotes
	err := c.do(ctx, "GET", gossipRemotesPath(env), nil, &out)
	return out, err
}

// AddGossipRemote makes a remote, and the egress rule that lets the plugin reach it.
func (c *Client) AddGossipRemote(ctx context.Context, env string, spec api.GossipRemoteSpec) (api.GossipRemote, error) {
	var out api.GossipRemote
	err := c.do(ctx, "POST", gossipRemotesPath(env), spec, &out)
	return out, err
}

// GetGossipRemote is one remote.
func (c *Client) GetGossipRemote(ctx context.Context, env, remote string) (api.GossipRemote, error) {
	var out api.GossipRemote
	err := c.do(ctx, "GET", gossipRemotePath(env, remote), nil, &out)
	return out, err
}

// SetGossipRemote replaces a remote's address, fetch settings and push policy (its credential is a route of its own).
func (c *Client) SetGossipRemote(ctx context.Context, env, remote string, req api.GossipRemoteUpdate) (api.GossipRemote, error) {
	var out api.GossipRemote
	err := c.do(ctx, "PUT", gossipRemotePath(env, remote), req, &out)
	return out, err
}

// DeleteGossipRemote removes a remote, its egress rule and its credential.
func (c *Client) DeleteGossipRemote(ctx context.Context, env, remote string) error {
	return c.do(ctx, "DELETE", gossipRemotePath(env, remote), nil, nil)
}

// SetGossipRemoteCredential gives a remote its credential. The secret is in the one request body and nowhere else: this function neither keeps nor
// logs it, and the error of a refusal never repeats it.
func (c *Client) SetGossipRemoteCredential(ctx context.Context, env, remote string, req api.GossipCredentialRequest) (api.GossipRemote, error) {
	var out api.GossipRemote
	err := c.do(ctx, "PUT", gossipRemotePath(env, remote)+"/credential", req, &out)
	return out, err
}

// DeleteGossipRemoteCredential removes a remote's credential (its rule goes back to the one that needs none).
func (c *Client) DeleteGossipRemoteCredential(ctx context.Context, env, remote string) (api.GossipRemote, error) {
	var out api.GossipRemote
	err := c.do(ctx, "DELETE", gossipRemotePath(env, remote)+"/credential", nil, &out)
	return out, err
}

// FetchGossipRemote fetches the remote now, into the environment's repository (the `upstream` namespace).
func (c *Client) FetchGossipRemote(ctx context.Context, env, remote string) (api.GossipFetchResult, error) {
	var out api.GossipFetchResult
	err := c.do(ctx, "POST", gossipRemotePath(env, remote)+"/fetch", nil, &out)
	return out, err
}

// EvaluateGossipRemotePolicy is a dry run of a remote's push policy: it says what would happen to a push, and pushes nothing.
func (c *Client) EvaluateGossipRemotePolicy(ctx context.Context, env, remote string, q api.GossipPolicyQuery) (api.GossipPolicyDecision, error) {
	var out api.GossipPolicyDecision
	err := c.do(ctx, "POST", gossipRemotePath(env, remote)+"/policy", q, &out)
	return out, err
}

// ConfirmGossipProposal makes a proposal of the Vagrantfile a remote. The digest is the one of the proposal the person was shown: a proposal that has
// changed since is api.CodeGossipProposalChanged.
func (c *Client) ConfirmGossipProposal(ctx context.Context, env, remote, digest string) (api.GossipRemote, error) {
	var out api.GossipRemote
	err := c.do(ctx, "POST", gossipRemotesPath(env)+"/proposals/"+url.PathEscape(remote), api.GossipConfirm{Digest: digest}, &out)
	return out, err
}

// DeclineGossipProposal turns a proposal down: it is not offered again while the Vagrantfile says the same.
func (c *Client) DeclineGossipProposal(ctx context.Context, env, remote string) error {
	return c.do(ctx, "DELETE", gossipRemotesPath(env)+"/proposals/"+url.PathEscape(remote), nil, nil)
}

// The pushes (.agents/docs/design/gossip.md, "G5"): what goes from the environment's repository to a remote. A person asks; the remote's policy lets it go,
// asks a person (a card) or refuses. No answer has a credential or a key: a push names the fingerprint of the key that signs it.

func gossipPushesPath(env string) string { return envPath(env) + "/gossip/pushes" }

// ListGossipPushes lists the pushes, the newest first; those in the state `waiting` are the cards that wait for a person.
func (c *Client) ListGossipPushes(ctx context.Context, env string) (api.GossipPushes, error) {
	var out api.GossipPushes
	err := c.do(ctx, "GET", gossipPushesPath(env), nil, &out)
	return out, err
}

// GetGossipPush is one push.
func (c *Client) GetGossipPush(ctx context.Context, env, id string) (api.GossipPush, error) {
	var out api.GossipPush
	err := c.do(ctx, "GET", gossipPushesPath(env)+"/"+url.PathEscape(id), nil, &out)
	return out, err
}

// RequestGossipPush asks to push a machine's ref to a remote. The answer is the record: running (a rule let it go), waiting (a card) or denied; it does not wait for the
// end of a push (GetGossipPush says how it went).
func (c *Client) RequestGossipPush(ctx context.Context, env string, req api.GossipPushRequest) (api.GossipPush, error) {
	var out api.GossipPush
	err := c.do(ctx, "POST", gossipPushesPath(env), req, &out)
	return out, err
}

// DecideGossipPush answers a card: approve or decline.
func (c *Client) DecideGossipPush(ctx context.Context, env, id string, d api.GossipPushDecision) (api.GossipPush, error) {
	var out api.GossipPush
	err := c.do(ctx, "POST", gossipPushesPath(env)+"/"+url.PathEscape(id)+"/decision", d, &out)
	return out, err
}
