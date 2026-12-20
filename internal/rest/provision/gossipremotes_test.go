package provision_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/gossipremote"
	"github.com/moriyoshi/wei/internal/rest/provision"
)

// stubRemotes answers every call with err (or an empty remote), and keeps what it was asked.
type stubRemotes struct {
	err   error
	calls []string
	cred  api.GossipCredentialRequest
}

func (s *stubRemotes) List(env string) api.GossipRemotes {
	s.calls = append(s.calls, "list "+env)
	return api.GossipRemotes{Remotes: []api.GossipRemote{}, Proposals: []api.GossipRemoteProposal{}}
}
func (s *stubRemotes) Get(env, name string) (api.GossipRemote, error) {
	s.calls = append(s.calls, "get "+name)
	return api.GossipRemote{Name: api.Name(name)}, s.err
}
func (s *stubRemotes) Add(env string, spec api.GossipRemoteSpec, by string) (api.GossipRemote, error) {
	s.calls = append(s.calls, "add "+string(spec.Name)+" by "+by)
	return api.GossipRemote{Name: spec.Name, URL: spec.URL}, s.err
}
func (s *stubRemotes) Update(env, name string, u api.GossipRemoteUpdate, by string) (api.GossipRemote, error) {
	s.calls = append(s.calls, "update "+name)
	return api.GossipRemote{Name: api.Name(name)}, s.err
}
func (s *stubRemotes) Remove(ctx context.Context, env, name, by string) error {
	s.calls = append(s.calls, "remove "+name)
	return s.err
}
func (s *stubRemotes) SetCredential(env, name string, req api.GossipCredentialRequest, by string) (api.GossipRemote, error) {
	s.calls = append(s.calls, "credential "+name)
	s.cred = req
	return api.GossipRemote{Name: api.Name(name), Credential: api.GossipCredential{Kind: req.Kind, Set: true}}, s.err
}
func (s *stubRemotes) ClearCredential(env, name, by string) (api.GossipRemote, error) {
	s.calls = append(s.calls, "clear "+name)
	return api.GossipRemote{Name: api.Name(name)}, s.err
}
func (s *stubRemotes) Fetch(ctx context.Context, env, name, by string) (api.GossipFetchResult, error) {
	s.calls = append(s.calls, "fetch "+name+" by "+by)
	return api.GossipFetchResult{Remote: api.Name(name), Refs: []api.GossipRef{}}, s.err
}
func (s *stubRemotes) Policy(env, name string, q api.GossipPolicyQuery) (api.GossipPolicyDecision, error) {
	s.calls = append(s.calls, "policy "+name)
	return api.GossipPolicyDecision{Action: "ask", Rule: -1}, s.err
}
func (s *stubRemotes) Confirm(env, name, digest, by string) (api.GossipRemote, error) {
	s.calls = append(s.calls, "confirm "+name+" "+digest)
	return api.GossipRemote{Name: api.Name(name)}, s.err
}
func (s *stubRemotes) Decline(env, name, by string) error {
	s.calls = append(s.calls, "decline "+name)
	return s.err
}

func (s *stubRemotes) Pushes(env string) api.GossipPushes {
	s.calls = append(s.calls, "pushes "+env)
	return api.GossipPushes{Pushes: []api.GossipPush{}}
}
func (s *stubRemotes) PushByID(env, id string) (api.GossipPush, error) {
	s.calls = append(s.calls, "push "+id)
	return api.GossipPush{ID: id}, s.err
}
func (s *stubRemotes) Request(ctx context.Context, env string, q api.GossipPushRequest, by string) (api.GossipPush, error) {
	s.calls = append(s.calls, "request "+q.Machine+"/"+q.Ref+" to "+q.To+" by "+by)
	return api.GossipPush{ID: "p_0123456789abcdef", State: api.GossipPushWaiting}, s.err
}
func (s *stubRemotes) Decide(ctx context.Context, env, id string, d api.GossipPushDecision, by string) (api.GossipPush, error) {
	s.calls = append(s.calls, "decide "+id+" "+d.Decision+" by "+by)
	return api.GossipPush{ID: id}, s.err
}

func gossipEnv(t *testing.T, origin string, stub *stubRemotes) *env {
	t.Helper()
	e := newEnvAt(t, provision.Socket, origin, func(d *provision.Deps) { d.Gossip = stub })
	e.put("shop")
	return e
}

func TestGossipRemotesRoutes(t *testing.T) {
	stub := &stubRemotes{}
	e := gossipEnv(t, "", stub)
	base := "/environments/shop/gossip/remotes"
	for _, c := range []struct{ method, path, body, call string }{
		{"GET", base, "", "list shop"},
		{"POST", base, `{"name":"origin","url":"https://git.example.org/o/r.git"}`, "add origin by socket"},
		{"GET", base + "/origin", "", "get origin"},
		{"PUT", base + "/origin", `{"url":"https://git.example.org/o/r.git"}`, "update origin"},
		{"DELETE", base + "/origin", "", "remove origin"},
		{"PUT", base + "/origin/credential", `{"kind":"bearer","secret":"abc"}`, "credential origin"},
		{"DELETE", base + "/origin/credential", "", "clear origin"},
		{"POST", base + "/origin/fetch", "", "fetch origin by person (socket)"},
		{"POST", base + "/origin/policy", `{"machine":"web","ref":"x","to":"y"}`, "policy origin"},
		{"POST", base + "/proposals/origin", `{"digest":"0123456789abcdef"}`, "confirm origin 0123456789abcdef"},
		{"DELETE", base + "/proposals/origin", "", "decline origin"},
		{"GET", "/environments/shop/gossip/pushes", "", "pushes shop"},
		{"POST", "/environments/shop/gossip/pushes", `{"remote":"origin","machine":"web","ref":"feature/x","to":"wei/x"}`, "request web/feature/x to wei/x by person (socket)"},
		{"GET", "/environments/shop/gossip/pushes/p_0123456789abcdef", "", "push p_0123456789abcdef"},
		{"POST", "/environments/shop/gossip/pushes/p_0123456789abcdef/decision", `{"decision":"approve"}`, "decide p_0123456789abcdef approve by person (socket)"},
	} {
		stub.calls = nil
		var body any
		if c.body != "" {
			body = c.body
		}
		if r := e.do(c.method, c.path, body); r.status != 200 || len(stub.calls) != 1 || stub.calls[0] != c.call {
			t.Errorf("%s %s: %d %s (%v)", c.method, c.path, r.status, r.raw, stub.calls)
		}
	}
	// The secret is the request's and nobody else's: an answer does not echo it.
	stub.cred = api.GossipCredentialRequest{}
	r := e.do("PUT", base+"/origin/credential", `{"kind":"bearer","secret":"SENTINEL-abc"}`)
	if stub.cred.Secret != "SENTINEL-abc" || r.status != 200 || containsStr(string(r.raw), "SENTINEL-abc") {
		t.Errorf("%d %s", r.status, r.raw)
	}
	// A body with a member that is not part of the request is refused (no credential in a spec).
	if r := e.do("POST", base, `{"name":"origin","url":"https://git.example.org/o/r.git","token":"SENTINEL-abc"}`); r.status != 400 || containsStr(string(r.raw), "SENTINEL-abc") {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r := e.do("GET", "/environments/nope/gossip/remotes", nil); r.status != 404 {
		t.Errorf("an environment that is not there: %d %s", r.status, r.raw)
	}
	if r := e.do("GET", base+"/Bad%20Name", nil); r.status != 400 {
		t.Errorf("a bad name: %d %s", r.status, r.raw)
	}
}

func containsStr(a, b string) bool { return b != "" && strings.Contains(a, b) }

func TestGossipRemotesAnswersTheServicesRefusals(t *testing.T) {
	stub := &stubRemotes{}
	e := gossipEnv(t, "", stub)
	base := "/environments/shop/gossip/remotes"
	for _, c := range []struct {
		err    *gossipremote.Error
		status int
		code   string
		field  string
	}{
		{&gossipremote.Error{Status: 400, Pointer: "/url", Msg: "only https"}, 400, "", "/url"},
		{&gossipremote.Error{Status: 409, Code: api.CodeGossipRemoteExists, Msg: "exists"}, 409, api.CodeGossipRemoteExists, ""},
		{&gossipremote.Error{Status: 409, Code: api.CodeGossipProposalChanged, Msg: "changed"}, 409, api.CodeGossipProposalChanged, ""},
		{&gossipremote.Error{Status: 409, Code: api.CodePluginOff, Msg: "off"}, 409, api.CodePluginOff, ""},
		{&gossipremote.Error{Status: 404, Msg: "no such remote"}, 404, "", ""},
		{&gossipremote.Error{Status: 409, Code: api.CodeGossipNotFastForward, Msg: "not a fast-forward"}, 409, api.CodeGossipNotFastForward, ""},
		{&gossipremote.Error{Status: 409, Code: api.CodeGossipNoIdentity, Pointer: "/committer", Msg: "no committer"}, 409, api.CodeGossipNoIdentity, ""},
		{&gossipremote.Error{Status: 409, Code: api.CodeGossipPushNotWaiting, Msg: "not waiting"}, 409, api.CodeGossipPushNotWaiting, ""},
	} {
		stub.err = c.err
		r := e.do("POST", base+"/origin/fetch", nil)
		if r.status != c.status || (c.code != "" && r.meta()["code"] != c.code) {
			t.Errorf("%+v: %d %s", c.err, r.status, r.raw)
		}
		if c.field != "" {
			if f := firstField(r); f == nil || f["pointer"] != c.field {
				t.Errorf("%+v: %s", c.err, r.raw)
			}
		}
	}
}

func TestGossipRemotesAreAPersonsToChange(t *testing.T) {
	stub := &stubRemotes{}
	e := gossipEnv(t, "http://192.0.2.7:8460", stub)
	base := "/environments/shop/gossip/remotes"
	if r := e.do("GET", base, nil); r.status != 200 {
		t.Errorf("reading: %d %s", r.status, r.raw)
	}
	if r := e.do("GET", "/environments/shop/gossip/pushes", nil); r.status != 200 {
		t.Errorf("reading the pushes: %d %s", r.status, r.raw)
	}
	stub.calls = nil
	for _, c := range []struct{ method, path, body string }{
		{"POST", base, `{"name":"origin","url":"https://git.example.org/o/r.git"}`}, {"PUT", base + "/origin", `{"url":"https://git.example.org/o/r.git"}`}, {"DELETE", base + "/origin", ""},
		{"PUT", base + "/origin/credential", `{"kind":"bearer","secret":"abc"}`}, {"DELETE", base + "/origin/credential", ""}, {"POST", base + "/origin/fetch", ""},
		{"POST", base + "/proposals/origin", `{"digest":"0123456789abcdef"}`}, {"DELETE", base + "/proposals/origin", ""},
		{"POST", "/environments/shop/gossip/pushes", `{"remote":"origin","machine":"web","ref":"x","to":"y"}`},
		{"POST", "/environments/shop/gossip/pushes/p_0123456789abcdef/decision", `{"decision":"approve"}`},
	} {
		var body any
		if c.body != "" {
			body = c.body
		}
		if r := e.do(c.method, c.path, body); r.status != http.StatusForbidden || r.meta()["code"] != api.CodeInsecureOrigin {
			t.Errorf("%s %s: %d %s", c.method, c.path, r.status, r.raw)
		}
	}
	if len(stub.calls) != 0 {
		t.Errorf("the service was asked: %v", stub.calls)
	}
}

func TestADaemonWithNoGossipRemotesSaysSo(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.put("shop")
	if r := e.do("GET", "/environments/shop/gossip/remotes", nil); r.status != 409 || r.meta()["code"] != api.CodePluginsUnavailable {
		t.Errorf("%d %s", r.status, r.raw)
	}
}
