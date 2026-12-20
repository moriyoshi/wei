package provision

import (
	"context"
	"errors"
	"net/http"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/gossipremote"
	"github.com/moriyoshi/wei/internal/rest/response"
)

// GossipRemotes is the environments' Gossip remotes as the handlers need them (internal/gossipremote.Service implements it).
type GossipRemotes interface {
	List(env string) api.GossipRemotes
	Get(env, name string) (api.GossipRemote, error)
	Add(env string, spec api.GossipRemoteSpec, by string) (api.GossipRemote, error)
	Update(env, name string, u api.GossipRemoteUpdate, by string) (api.GossipRemote, error)
	Remove(ctx context.Context, env, name, by string) error
	SetCredential(env, name string, req api.GossipCredentialRequest, by string) (api.GossipRemote, error)
	ClearCredential(env, name, by string) (api.GossipRemote, error)
	Fetch(ctx context.Context, env, name, by string) (api.GossipFetchResult, error)
	Policy(env, name string, q api.GossipPolicyQuery) (api.GossipPolicyDecision, error)
	Confirm(env, name, digest, by string) (api.GossipRemote, error)
	Decline(env, name, by string) error
	Pushes(env string) api.GossipPushes
	PushByID(env, id string) (api.GossipPush, error)
	Request(ctx context.Context, env string, q api.GossipPushRequest, by string) (api.GossipPush, error)
	Decide(ctx context.Context, env, id string, d api.GossipPushDecision, by string) (api.GossipPush, error)
}

// gossipRemotes checks the environment and the remote's name (when the route has one), and returns the service.
func (h *Handler) gossipRemotes(w http.ResponseWriter, r *http.Request, p params, named bool) (GossipRemotes, bool) {
	if !name(w, "env", p["env"]) {
		return nil, false
	}
	if named && !name(w, "remote", p["remote"]) {
		return nil, false
	}
	if h.d.Gossip == nil {
		response.Error(w, http.StatusConflict, "this daemon has no Gossip remotes (its engine can't offer plugins)", &api.ErrorMetadata{Code: api.CodePluginsUnavailable})
		return nil, false
	}
	if _, err := h.d.Engine.GetEnvironment(r.Context(), p["env"]); err != nil {
		h.fail(w, r, err)
		return nil, false
	}
	return h.d.Gossip, true
}

// gossipPerson is gossipRemotes for what only a person decides: not over plain http from another computer (a credential is typed here, and where a
// push may go is a decision).
func (h *Handler) gossipPerson(w http.ResponseWriter, r *http.Request, p params, named bool) (GossipRemotes, bool) {
	g, ok := h.gossipRemotes(w, r, p, named)
	if !ok {
		return nil, false
	}
	if insecureOrigin(r) {
		response.Error(w, http.StatusForbidden, "where Gossip fetches from and the credential it uses are not set over plain http: open the web UI at an https address, or at the loopback address, or use the command line or the Unix socket", &api.ErrorMetadata{Code: api.CodeInsecureOrigin})
		return nil, false
	}
	return g, true
}

// gossipFail maps what the service says to the answer.
func (h *Handler) gossipFail(w http.ResponseWriter, r *http.Request, err error) {
	var ge *gossipremote.Error
	if errors.As(err, &ge) {
		switch {
		case ge.Status == http.StatusBadRequest && ge.Pointer != "":
			response.InvalidField(w, ge.Pointer, ge.Msg)
		case ge.Status == http.StatusBadRequest:
			response.Error(w, ge.Status, ge.Msg, nil)
		default:
			var meta *api.ErrorMetadata
			if ge.Code != "" {
				meta = &api.ErrorMetadata{Code: ge.Code}
			}
			response.Error(w, ge.Status, ge.Msg, meta)
		}
		return
	}
	h.fail(w, r, err)
}

func (h *Handler) listGossipRemotes(w http.ResponseWriter, r *http.Request, p params) {
	g, ok := h.gossipRemotes(w, r, p, false)
	if !ok {
		return
	}
	response.Sync(w, g.List(p["env"]))
}

func (h *Handler) getGossipRemote(w http.ResponseWriter, r *http.Request, p params) {
	g, ok := h.gossipRemotes(w, r, p, true)
	if !ok {
		return
	}
	v, err := g.Get(p["env"], p["remote"])
	if err != nil {
		h.gossipFail(w, r, err)
		return
	}
	response.Sync(w, v)
}

func (h *Handler) addGossipRemote(w http.ResponseWriter, r *http.Request, p params) {
	g, ok := h.gossipPerson(w, r, p, false)
	if !ok {
		return
	}
	var spec api.GossipRemoteSpec
	if !h.body(w, r, &spec) {
		return
	}
	v, err := g.Add(p["env"], spec, h.egressBy())
	if err != nil {
		h.gossipFail(w, r, err)
		return
	}
	response.Sync(w, v)
}

func (h *Handler) setGossipRemote(w http.ResponseWriter, r *http.Request, p params) {
	g, ok := h.gossipPerson(w, r, p, true)
	if !ok {
		return
	}
	var u api.GossipRemoteUpdate
	if !h.body(w, r, &u) {
		return
	}
	v, err := g.Update(p["env"], p["remote"], u, h.egressBy())
	if err != nil {
		h.gossipFail(w, r, err)
		return
	}
	response.Sync(w, v)
}

func (h *Handler) deleteGossipRemote(w http.ResponseWriter, r *http.Request, p params) {
	g, ok := h.gossipPerson(w, r, p, true)
	if !ok {
		return
	}
	if err := g.Remove(context.WithoutCancel(r.Context()), p["env"], p["remote"], h.egressBy()); err != nil {
		h.gossipFail(w, r, err)
		return
	}
	response.Empty(w)
}

func (h *Handler) setGossipRemoteCredential(w http.ResponseWriter, r *http.Request, p params) {
	g, ok := h.gossipPerson(w, r, p, true)
	if !ok {
		return
	}
	var req api.GossipCredentialRequest
	if !h.body(w, r, &req) {
		return
	}
	v, err := g.SetCredential(p["env"], p["remote"], req, h.egressBy())
	if err != nil {
		h.gossipFail(w, r, err)
		return
	}
	response.Sync(w, v)
}

func (h *Handler) deleteGossipRemoteCredential(w http.ResponseWriter, r *http.Request, p params) {
	g, ok := h.gossipPerson(w, r, p, true)
	if !ok {
		return
	}
	v, err := g.ClearCredential(p["env"], p["remote"], h.egressBy())
	if err != nil {
		h.gossipFail(w, r, err)
		return
	}
	response.Sync(w, v)
}

func (h *Handler) fetchGossipRemote(w http.ResponseWriter, r *http.Request, p params) {
	g, ok := h.gossipPerson(w, r, p, true)
	if !ok {
		return
	}
	res, err := g.Fetch(r.Context(), p["env"], p["remote"], "person ("+h.egressBy()+")")
	if err != nil {
		h.gossipFail(w, r, err)
		return
	}
	response.Sync(w, res)
}

func (h *Handler) evaluateGossipRemotePolicy(w http.ResponseWriter, r *http.Request, p params) {
	g, ok := h.gossipRemotes(w, r, p, true)
	if !ok {
		return
	}
	var q api.GossipPolicyQuery
	if !h.body(w, r, &q) {
		return
	}
	d, err := g.Policy(p["env"], p["remote"], q)
	if err != nil {
		h.gossipFail(w, r, err)
		return
	}
	response.Sync(w, d)
}

func (h *Handler) confirmGossipProposal(w http.ResponseWriter, r *http.Request, p params) {
	g, ok := h.gossipPerson(w, r, p, true)
	if !ok {
		return
	}
	var c api.GossipConfirm
	if !h.body(w, r, &c) {
		return
	}
	v, err := g.Confirm(p["env"], p["remote"], c.Digest, h.egressBy())
	if err != nil {
		h.gossipFail(w, r, err)
		return
	}
	response.Sync(w, v)
}

func (h *Handler) declineGossipProposal(w http.ResponseWriter, r *http.Request, p params) {
	g, ok := h.gossipPerson(w, r, p, true)
	if !ok {
		return
	}
	if err := g.Decline(p["env"], p["remote"], h.egressBy()); err != nil {
		h.gossipFail(w, r, err)
		return
	}
	response.Empty(w)
}

// ---- pushes ----

func (h *Handler) listGossipPushes(w http.ResponseWriter, r *http.Request, p params) {
	g, ok := h.gossipRemotes(w, r, p, false)
	if !ok {
		return
	}
	response.Sync(w, g.Pushes(p["env"]))
}

func (h *Handler) getGossipPush(w http.ResponseWriter, r *http.Request, p params) {
	g, ok := h.gossipRemotes(w, r, p, false)
	if !ok {
		return
	}
	v, err := g.PushByID(p["env"], p["push"])
	if err != nil {
		h.gossipFail(w, r, err)
		return
	}
	response.Sync(w, v)
}

func (h *Handler) requestGossipPush(w http.ResponseWriter, r *http.Request, p params) {
	g, ok := h.gossipPerson(w, r, p, false)
	if !ok {
		return
	}
	var q api.GossipPushRequest
	if !h.body(w, r, &q) {
		return
	}
	v, err := g.Request(r.Context(), p["env"], q, "person ("+h.egressBy()+")")
	if err != nil {
		h.gossipFail(w, r, err)
		return
	}
	response.Sync(w, v)
}

func (h *Handler) decideGossipPush(w http.ResponseWriter, r *http.Request, p params) {
	g, ok := h.gossipPerson(w, r, p, false)
	if !ok {
		return
	}
	var d api.GossipPushDecision
	if !h.body(w, r, &d) {
		return
	}
	v, err := g.Decide(r.Context(), p["env"], p["push"], d, "person ("+h.egressBy()+")")
	if err != nil {
		h.gossipFail(w, r, err)
		return
	}
	response.Sync(w, v)
}
