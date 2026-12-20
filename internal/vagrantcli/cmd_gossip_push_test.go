package vagrantcli

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/rest/response"
)

const pushPath = "/wei/1.0/environments/shop/gossip/pushes"

func samplePush(state string) api.GossipPush {
	now := time.Now()
	p := api.GossipPush{ID: "p_0123456789abcdef", Remote: "origin", Machine: "web", Ref: "refs/heads/feature/x", To: "refs/heads/wei/x", State: state,
		Decision: api.GossipPolicyDecision{Action: "allow", Rule: 0, Reason: "rule 1 says allow"}, Sign: "resign", Key: "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		Committer: &api.GossipIdentity{Name: "The Person", Email: "person@example.org"}, By: "person (socket)", Created: now,
		Preview: api.GossipPushPreview{Kind: "commits", Tip: strings.Repeat("a", 40), FastForward: true, Commits: 2, Files: 3, Bytes: 120,
			List:  []api.GossipPushCommit{{Commit: strings.Repeat("b", 40), Author: "Ada", Subject: "add a\x1b[31m"}},
			Flags: []api.GossipPushFlag{{File: "deploy/id_rsa", Kind: "private-key"}}}}
	if state == api.GossipPushPushed {
		p.Pushed, p.Signed = strings.Repeat("c", 40), 2
	}
	if state == api.GossipPushDenied {
		p.Error = "rule 1 says deny"
	}
	if state == api.GossipPushWaiting {
		exp := now.Add(time.Hour)
		p.ExpiresAt = &exp
	}
	return p
}

func TestGossipPushAsksAndWaitsForTheEndAndSaysWhatWent(t *testing.T) {
	t.Parallel()
	f := newFakeWei(t, func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == pushPath:
			syncJSON(w, samplePush(api.GossipPushRunning))
		case r.Method == http.MethodGet && r.URL.Path == pushPath+"/p_0123456789abcdef":
			syncJSON(w, samplePush(api.GossipPushPushed))
		default:
			return false
		}
		return true
	})
	res := f.do("gossip", "push", "origin", "web", "feature/x", "wei/x", "--env", "shop")
	if res.code != 0 {
		t.Fatalf("exit %d\n%s%s", res.code, res.out, res.errOut)
	}
	contains(t, "push", res.out, "p_0123456789abcdef", "web/feature/x to origin:wei/x", "2 commit(s)", "a fast-forward", "add a", "(Ada)", "FLAGGED", "private-key in deploy/id_rsa",
		"resign with the key SHA256:AAAA", "The Person <person@example.org>", "Pushed:")
	lacks(t, "push", res.out, "\x1b")
	var req api.GossipPushRequest
	jsonOf(t, f.calls("POST", "/gossip/pushes")[0].Body, &req)
	if req.Remote != "origin" || req.Machine != "web" || req.Ref != "feature/x" || req.To != "wei/x" || req.Force || req.Sign != "" {
		t.Errorf("%+v", req)
	}
}

func TestGossipPushThatAsksTellsHowToAnswerAndExitsClean(t *testing.T) {
	t.Parallel()
	f := newFakeWei(t, func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		if r.Method == http.MethodPost && r.URL.Path == pushPath {
			syncJSON(w, samplePush(api.GossipPushWaiting))
			return true
		}
		return false
	})
	res := f.do("gossip", "push", "origin", "web", "feature/x", "wei/x", "--force", "--sign", "squash", "--env", "shop")
	if res.code != 0 {
		t.Fatalf("exit %d\n%s%s", res.code, res.out, res.errOut)
	}
	contains(t, "push", res.out, "waits for you", "gossip approve p_0123456789abcdef", "gossip decline p_0123456789abcdef", "answer before")
	var req api.GossipPushRequest
	jsonOf(t, f.calls("POST", "/gossip/pushes")[0].Body, &req)
	if !req.Force || req.Sign != "squash" {
		t.Errorf("%+v", req)
	}
}

func TestGossipPushThatIsDeniedFailsAndSaysWhy(t *testing.T) {
	t.Parallel()
	f := newFakeWei(t, func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		if r.Method == http.MethodPost && r.URL.Path == pushPath {
			syncJSON(w, samplePush(api.GossipPushDenied))
			return true
		}
		return false
	})
	res := f.do("gossip", "push", "origin", "web", "feature/x", "locked/x", "--env", "shop")
	if res.code == 0 {
		t.Fatalf("a denied push exits 0\n%s", res.out)
	}
	contains(t, "push", res.out+res.errOut, "Refused", "rule 1 says deny")
}

func TestGossipPushRefusalsSayWhatToDoNext(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		code string
		want []string
	}{
		{api.CodeGossipNotFastForward, []string{"--force"}},
		{api.CodeGossipNoIdentity, []string{"gossip remote set origin --committer"}},
		{api.CodeGossipNoKey, []string{"ssh_agent.socket", "Ed25519"}},
		{api.CodeGossipNoCredential, []string{"gossip remote credential origin"}},
		{api.CodeGossipNothingToPush, []string{"Nothing to push"}},
	} {
		f := newFakeWei(t, func(w http.ResponseWriter, r *http.Request, body []byte) bool {
			if r.Method == http.MethodPost && r.URL.Path == pushPath {
				response.Error(w, http.StatusConflict, "it said no", &api.ErrorMetadata{Code: c.code})
				return true
			}
			return false
		})
		res := f.do("gossip", "push", "origin", "web", "feature/x", "wei/x", "--env", "shop")
		if res.code == 0 {
			t.Errorf("%s: exit 0", c.code)
		}
		contains(t, c.code, res.out+res.errOut, c.want...)
	}
}

func TestGossipPushRefusesWhatItCanJudgeWithoutAskingTheDaemon(t *testing.T) {
	t.Parallel()
	f := newFakeWei(t, nil)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"origin", "web", "feature/x", "--force"}, ""},
		{[]string{"origin", "upstream", "feature/x", "wei/x"}, "/machine"},
		{[]string{"origin", "web", "feature/x", "--bad"}, ""},
		{[]string{"origin", "web", "refs/wip/private-notes/x", "wei/x"}, "/ref"},
		{[]string{"origin", "web", "feature/x", "notes/x"}, ""},
		{[]string{"origin", "web", "feature/x", "refs/notes/x"}, "/to"},
	} {
		n := f.count()
		res := f.do(append(append([]string{"gossip", "push"}, c.args...), "--env", "shop")...)
		if c.want != "" {
			if res.code == 0 || !strings.Contains(res.out+res.errOut, c.want) {
				t.Errorf("%v: exit %d\n%s%s", c.args, res.code, res.out, res.errOut)
			}
			if f.count() != n {
				t.Errorf("%v: the daemon was asked", c.args)
			}
		}
	}
}

func TestGossipApproveAndDeclineAnswerACard(t *testing.T) {
	t.Parallel()
	f := newFakeWei(t, func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		if r.Method == http.MethodPost && r.URL.Path == pushPath+"/p_0123456789abcdef/decision" {
			var d api.GossipPushDecision
			jsonOf(t, string(body), &d)
			if d.Decision == "approve" {
				syncJSON(w, samplePush(api.GossipPushRunning))
			} else {
				syncJSON(w, samplePush(api.GossipPushDeclined))
			}
			return true
		}
		if r.Method == http.MethodGet && r.URL.Path == pushPath {
			p := samplePush(api.GossipPushWaiting)
			syncJSON(w, api.GossipPushes{Pushes: []api.GossipPush{p}, Waiting: 1})
			return true
		}
		return false
	})
	res := f.do("gossip", "approve", "p_0123456789abcdef", "--env", "shop")
	if res.code != 0 {
		t.Fatalf("exit %d\n%s%s", res.code, res.out, res.errOut)
	}
	contains(t, "approve", res.out, "Approved", "goes now")
	res = f.do("gossip", "decline", "p_0123456789abcdef", "--env", "shop")
	if res.code != 0 {
		t.Fatalf("exit %d\n%s%s", res.code, res.out, res.errOut)
	}
	contains(t, "decline", res.out, "Declined", "is not sent")
	res = f.do("gossip", "pushes", "--waiting", "--env", "shop")
	contains(t, "pushes", res.out, "p_0123456789abcdef", "waiting", "FLAGGED")
	lacks(t, "pushes", res.out, "\x1b")
}

func TestGossipRemoteSetSendsTheCommitterAndRefusesAMalformedOne(t *testing.T) {
	t.Parallel()
	f := newFakeWei(t, func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/wei/1.0/environments/shop/gossip/remotes/origin":
			syncJSON(w, sampleRemote("origin"))
		case r.Method == http.MethodPut && r.URL.Path == "/wei/1.0/environments/shop/gossip/remotes/origin":
			var u api.GossipRemoteUpdate
			jsonOf(t, string(body), &u)
			rm := sampleRemote("origin")
			rm.Committer = u.Committer
			syncJSON(w, rm)
		default:
			return false
		}
		return true
	})
	res := f.do("gossip", "remote", "set", "origin", "--committer", "The Person <person@example.org>", "--env", "shop")
	if res.code != 0 {
		t.Fatalf("exit %d\n%s%s", res.code, res.out, res.errOut)
	}
	contains(t, "set", res.out, "commits as", "The Person <person@example.org>")
	var u api.GossipRemoteUpdate
	jsonOf(t, f.calls("PUT", "/gossip/remotes/origin")[0].Body, &u)
	if u.Committer == nil || u.Committer.Name != "The Person" || u.Committer.Email != "person@example.org" {
		t.Errorf("%+v", u)
	}
	for _, bad := range []string{"The Person", "<a@b.c>", "A <b>", "A <b@c> <d@e>"} {
		n := len(f.calls("PUT", "/gossip/remotes/origin"))
		res = f.do("gossip", "remote", "set", "origin", "--committer", bad, "--env", "shop")
		if res.code == 0 || len(f.calls("PUT", "/gossip/remotes/origin")) != n {
			t.Errorf("%q: exit %d, %d requests", bad, res.code, len(f.calls("PUT", "/gossip/remotes/origin")))
		}
	}
}
