package gossipremote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/changelog"
	"github.com/moriyoshi/wei/internal/plugin"
)

const (
	keyA   = "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	keyB   = "SHA256:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
	treeOK = "33333333333333333333333333333333333333aa"
	tip    = "1111111111111111111111111111111111111111"
)

// fakeSigner is the daemon's agent: keys it lists, and a "signature" that says which key made it over what.
type fakeSigner struct {
	mu     sync.Mutex
	keys   []SigningKey
	err    error
	signed []string
}

func (f *fakeSigner) SigningKeys(context.Context) ([]SigningKey, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.keys, f.err
}

func (f *fakeSigner) SignSSHSIG(_ context.Context, fp, ns string, msg []byte) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.signed = append(f.signed, fp+"|"+ns)
	return []byte("-----BEGIN SSH SIGNATURE-----\nfake " + fp + "\n-----END SSH SIGNATURE-----\n"), nil
}

func (f *fakeSigner) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.signed) }

var person = &api.GossipIdentity{Name: "The Person", Email: "person@example.org"}

// pushRig is a remote that has a credential, a policy and a committer, an agent with a key, and a plugin that has something to push.
type pushRig struct {
	*rig
	sg *fakeSigner
}

func newPushRig(t *testing.T, rules ...api.GossipPushRule) *pushRig {
	t.Helper()
	r := newRig(t)
	sg := &fakeSigner{keys: []SigningKey{{Fingerprint: keyA, Type: "ssh-ed25519", Comment: "test"}}}
	r.s.o.Signer = func() Signer { return sg }
	r.s.o.PushTTL = time.Hour
	r.add("origin", gh)
	if _, err := r.s.SetCredential("e", "origin", api.GossipCredentialRequest{Kind: "bearer", Secret: sentinel}, "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.Update("e", "origin", api.GossipRemoteUpdate{URL: gh, Push: rules, Committer: person}, "web"); err != nil {
		t.Fatal(err)
	}
	r.pl.preview = &pluginPreview{GossipPushPreview: api.GossipPushPreview{Kind: api.GossipKindCommits, Tip: tip, Base: "2222222222222222222222222222222222222222", FastForward: true,
		Commits: 2, Files: 3, Bytes: 100, List: []api.GossipPushCommit{{Commit: tip, Author: "Ada", Subject: "add a"}}, Flags: []api.GossipPushFlag{}}, Trees: []string{treeOK}}
	return &pushRig{rig: r, sg: sg}
}

func (r *pushRig) req(ref, to string) api.GossipPushRequest {
	return api.GossipPushRequest{Remote: "origin", Machine: "web", Ref: ref, To: to}
}

func (r *pushRig) push(q api.GossipPushRequest) api.GossipPush {
	r.t.Helper()
	p, err := r.s.Request(context.Background(), "e", q, "person (web)")
	if err != nil {
		r.t.Fatalf("%+v: %v", q, err)
	}
	return p
}

// settle waits for a push that goes to end.
func (r *pushRig) settle(id string) api.GossipPush {
	r.t.Helper()
	for i := 0; i < 500; i++ {
		p, err := r.s.PushByID("e", id)
		if err != nil {
			r.t.Fatal(err)
		}
		if p.State != api.GossipPushRunning {
			return p
		}
		time.Sleep(5 * time.Millisecond)
	}
	r.t.Fatal("the push did not end")
	return api.GossipPush{}
}

func (r *pushRig) lines(action string) []api.ChangeEntry {
	r.t.Helper()
	ents, _ := r.log.List(changelog.Query{Limit: 200})
	var out []api.ChangeEntry
	for _, e := range ents.Entries {
		if e.Action == action {
			out = append(out, e)
		}
	}
	return out
}

func (r *pushRig) ruleNow() plugin.EgressDaemonRule {
	r.eg.mu.Lock()
	defer r.eg.mu.Unlock()
	return r.eg.rules["e/gossip/remote:origin"]
}

func allowWei() api.GossipPushRule {
	return api.GossipPushRule{To: "wei/*", Action: api.GossipActionAllow, Sign: api.GossipSignResign}
}

func hasReceive(d plugin.EgressDaemonRule) bool {
	for _, p := range d.PathPrefixes {
		if strings.HasSuffix(p, "/git-receive-pack") {
			return true
		}
	}
	for _, q := range d.Queries {
		if q == "service=git-receive-pack" {
			return true
		}
	}
	return false
}

func TestAFetchOnlyRuleCarriesNoPushPath(t *testing.T) {
	r := newPushRig(t)
	got := r.ruleNow()
	if strings.Join(got.Queries, ",") != "service=git-upload-pack" || hasReceive(got) {
		t.Errorf("the rule of a remote with nothing going: %+v", got)
	}
}

func TestARulesPushGoesWithoutAskingAndTheRuleCarriesThePushPathOnlyWhileItGoes(t *testing.T) {
	r := newPushRig(t, allowWei())
	var during plugin.EgressDaemonRule
	var asked map[string]any
	r.pl.pushHook = func(body map[string]any) {
		asked = body
		during = r.ruleNow()
		// (the plugin asks for a signature as it makes the commits: a commit of the trees that were shown)
		if _, err := r.s.SignCommit(context.Background(), "e", fmt.Sprint(body["id"]), "git", commitText(treeOK, "The Person", "person@example.org")); err != nil {
			t.Errorf("a commit of the push was not signed: %v", err)
		}
	}
	p := r.push(r.req("feature/x", "wei/x"))
	if p.State != api.GossipPushRunning || p.DecidedBy != "rule" || p.Decision.Action != "allow" || p.Sign != "resign" || p.Key != keyA || p.Ref != "refs/heads/feature/x" || p.To != "refs/heads/wei/x" {
		t.Fatalf("%+v", p)
	}
	end := r.settle(p.ID)
	if end.State != api.GossipPushPushed || end.Pushed == "" || end.Signed != 2 || end.Ended == nil {
		t.Fatalf("%+v", end)
	}
	if !hasReceive(during) || strings.Join(during.Queries, ",") != "service=git-upload-pack,service=git-receive-pack" {
		t.Errorf("the rule did not carry the push path while it went: %+v", during)
	}
	if hasReceive(r.ruleNow()) {
		t.Errorf("the rule carries the push path after the push: %+v", r.ruleNow())
	}
	if asked["tip"] != tip || asked["sign"] != "resign" || asked["lease"] != nil || asked["force"] != nil {
		t.Errorf("what the plugin was told: %+v", asked)
	}
	if c, _ := asked["committer"].(map[string]any); c["name"] != "The Person" || c["email"] != "person@example.org" {
		t.Errorf("the committer: %+v", asked["committer"])
	}
	if r.sg.count() != 1 || r.sg.signed[0] != keyA+"|git" {
		t.Errorf("the agent signed %v", r.sg.signed)
	}
	// the log has it
	if len(r.lines("push_allow")) != 1 || len(r.lines("push")) != 1 || r.lines("push")[0].Outcome != api.OutcomeOK || !strings.Contains(r.lines("push")[0].Detail, "web/feature/x to origin:wei/x") {
		t.Errorf("the audit lines: %+v %+v", r.lines("push_allow"), r.lines("push"))
	}
	r.nothing(sentinel)
}

func TestAPushThatNeedsACardWaitsForAPersonAndGoesWhenSheApproves(t *testing.T) {
	r := newPushRig(t, allowWei())
	p := r.push(r.req("feature/x", "other/x")) // (no rule matches: a person is asked)
	if p.State != api.GossipPushWaiting || p.ExpiresAt == nil || p.Decision.Action != "ask" || p.Decision.Rule != -1 {
		t.Fatalf("%+v", p)
	}
	time.Sleep(20 * time.Millisecond)
	if r.pl.pushed[p.ID] {
		t.Fatal("a push that waits for a person went")
	}
	if l := r.s.Pushes("e"); l.Waiting != 1 || len(l.Pushes) != 1 {
		t.Errorf("%+v", l)
	}
	if len(r.lines("push_ask")) != 1 {
		t.Errorf("the card is in the log: %+v", r.lines("push_ask"))
	}
	done, err := r.s.Decide(context.Background(), "e", p.ID, api.GossipPushDecision{Decision: "approve"}, "person (web)")
	if err != nil || done.State != api.GossipPushRunning || done.DecidedBy != "person (web)" || done.ExpiresAt != nil {
		t.Fatalf("%+v %v", done, err)
	}
	if end := r.settle(p.ID); end.State != api.GossipPushPushed {
		t.Fatalf("%+v", end)
	}
	if l := r.lines("push_decide"); len(l) != 1 || !strings.Contains(l[0].Detail, "approved") || l[0].By != "person (web)" {
		t.Errorf("%+v", l)
	}
	if _, err := r.s.Decide(context.Background(), "e", p.ID, api.GossipPushDecision{Decision: "approve"}, "person (web)"); err == nil || err.(*Error).Code != api.CodeGossipPushNotWaiting {
		t.Errorf("a card answered twice: %v", err)
	}
}

func TestADeclinedCardSendsNothing(t *testing.T) {
	r := newPushRig(t)
	p := r.push(r.req("feature/x", "wei/x"))
	if p.State != api.GossipPushWaiting {
		t.Fatalf("%+v", p)
	}
	d, err := r.s.Decide(context.Background(), "e", p.ID, api.GossipPushDecision{Decision: "decline"}, "person (web)")
	if err != nil || d.State != api.GossipPushDeclined {
		t.Fatalf("%+v %v", d, err)
	}
	time.Sleep(20 * time.Millisecond)
	if r.pl.pushed[p.ID] || r.sg.count() != 0 || hasReceive(r.ruleNow()) {
		t.Error("a declined push went")
	}
}

func TestADeniedPushIsRefusedAndLoggedAndNothingIsSent(t *testing.T) {
	r := newPushRig(t, api.GossipPushRule{To: "locked/*", Action: api.GossipActionDeny}, allowWei())
	p := r.push(r.req("feature/x", "locked/x"))
	if p.State != api.GossipPushDenied || p.Error == "" || p.Decision.Action != "deny" || p.Ended == nil {
		t.Fatalf("%+v", p)
	}
	time.Sleep(20 * time.Millisecond)
	if r.pl.pushed[p.ID] || hasReceive(r.ruleNow()) {
		t.Error("a denied push went")
	}
	if l := r.lines("push_deny"); len(l) != 1 || l[0].Outcome != api.OutcomeFailed || !strings.Contains(l[0].Detail, "locked/x") {
		t.Errorf("%+v", l)
	}
	// a card is no way round it: a rule that turns to deny after the card was made refuses the approval
	r2 := newPushRig(t)
	card := r2.push(r2.req("feature/x", "wei/x"))
	if _, err := r2.s.Update("e", "origin", api.GossipRemoteUpdate{URL: gh, Push: []api.GossipPushRule{{To: "wei/*", Action: api.GossipActionDeny}}, Committer: person}, "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := r2.s.Decide(context.Background(), "e", card.ID, api.GossipPushDecision{Decision: "approve"}, "person (web)"); err == nil || err.(*Error).Code != api.CodeGossipPushDenied {
		t.Errorf("an approval of what the policy now denies: %v", err)
	}
	if now, _ := r2.s.PushByID("e", card.ID); now.State != api.GossipPushDenied {
		t.Errorf("%+v", now)
	}
}

func TestAForcePushIsAskedForAndARuleNeverLetsItGo(t *testing.T) {
	r := newPushRig(t, allowWei())
	r.pl.preview.FastForward = false
	_, err := r.s.Request(context.Background(), "e", r.req("feature/x", "wei/x"), "person (web)")
	if e, ok := err.(*Error); !ok || e.Code != api.CodeGossipNotFastForward || e.Status != http.StatusConflict {
		t.Fatalf("a push that rewrites the remote's branch, with no force: %v", err)
	}
	if l := r.lines("push_refused"); len(l) != 1 || !strings.Contains(l[0].Detail, "not a fast-forward") {
		t.Errorf("the refusal is in the log: %+v", l)
	}
	q := r.req("feature/x", "wei/x")
	q.Force = true
	p := r.push(q)
	if p.State != api.GossipPushWaiting || !p.Force {
		t.Fatalf("a rule that allows is not for a forced push: %+v", p)
	}
	d, err := r.s.Decide(context.Background(), "e", p.ID, api.GossipPushDecision{Decision: "decline"}, "person (web)")
	if err != nil || d.State != api.GossipPushDeclined {
		t.Fatal(d, err)
	}
	time.Sleep(20 * time.Millisecond)
	if len(r.pl.pushed) != 0 {
		t.Error("the plugin was told to push")
	}
	// approved: it goes with the lease on what the preview saw
	var body map[string]any
	r.pl.pushHook = func(b map[string]any) { body = b }
	p = r.push(q)
	if _, err := r.s.Decide(context.Background(), "e", p.ID, api.GossipPushDecision{Decision: "approve"}, "person (web)"); err != nil {
		t.Fatal(err)
	}
	r.settle(p.ID)
	if body["force"] != true || body["lease"] != r.pl.preview.Base {
		t.Errorf("%+v", body)
	}
	// a squash is not a forced push
	r.pl.preview.FastForward = false
	q.Sign = api.GossipSignSquash
	if _, err := r.s.Request(context.Background(), "e", q, "person (web)"); err == nil {
		t.Error("a sign that is not the rule's was taken")
	}
}

func TestAFlaggedSecretTurnsAnAllowIntoACard(t *testing.T) {
	r := newPushRig(t, allowWei())
	r.pl.preview.Flags = []api.GossipPushFlag{{File: "deploy/id_rsa", Kind: "private-key"}}
	p := r.push(r.req("feature/x", "wei/x"))
	if p.State != api.GossipPushWaiting || !strings.Contains(p.Decision.Reason, "secret") || len(p.Preview.Flags) != 1 {
		t.Fatalf("%+v", p)
	}
	if l := r.lines("push_ask"); len(l) != 1 || !strings.Contains(l[0].Detail, "1 flag") {
		t.Errorf("%+v", l)
	}
}

func TestTheRateTurnsAnAllowIntoACardAfterTheRulesPushesHaveGone(t *testing.T) {
	rule := allowWei()
	rule.Rate = 2
	r := newPushRig(t, rule)
	for i := 0; i < 2; i++ {
		p := r.push(r.req("feature/x", fmt.Sprintf("wei/%d", i)))
		if p.State != api.GossipPushRunning {
			t.Fatalf("push %d: %+v", i, p)
		}
		r.settle(p.ID)
	}
	p := r.push(r.req("feature/x", "wei/3"))
	if p.State != api.GossipPushWaiting || !strings.Contains(p.Decision.Reason, "an hour") {
		t.Fatalf("the third push of the hour: %+v", p)
	}
	r.advance(61 * time.Minute)
	if p := r.push(r.req("feature/x", "wei/4")); p.State != api.GossipPushRunning {
		t.Errorf("an hour later: %+v", p)
	}
}

func TestAPushAsksForWhatItNeedsAndNamesIt(t *testing.T) {
	// no committer
	r := newPushRig(t, allowWei())
	if _, err := r.s.Update("e", "origin", api.GossipRemoteUpdate{URL: gh, Push: []api.GossipPushRule{allowWei()}}, "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.Request(context.Background(), "e", r.req("f", "wei/x"), "p"); err == nil || err.(*Error).Code != api.CodeGossipNoIdentity || err.(*Error).Pointer != "/committer" {
		t.Errorf("no committer: %v", err)
	}
	// no key / many keys / the rule's key missing
	r = newPushRig(t, allowWei())
	r.sg.keys = nil
	if _, err := r.s.Request(context.Background(), "e", r.req("f", "wei/x"), "p"); err == nil || err.(*Error).Code != api.CodeGossipNoKey {
		t.Errorf("no key: %v", err)
	}
	r.sg.keys = []SigningKey{{Fingerprint: keyA}, {Fingerprint: keyB}}
	if _, err := r.s.Request(context.Background(), "e", r.req("f", "wei/x"), "p"); err == nil || err.(*Error).Code != api.CodeGossipNoKey {
		t.Errorf("two keys and none named: %v", err)
	}
	rule := allowWei()
	rule.Key = keyB
	r2 := newPushRig(t, rule)
	r2.sg.keys = []SigningKey{{Fingerprint: keyA}, {Fingerprint: keyB}}
	if p := r2.push(r2.req("f", "wei/x")); p.Key != keyB {
		t.Errorf("the rule's key: %+v", p)
	}
	r2.sg.keys = []SigningKey{{Fingerprint: keyA}}
	if _, err := r2.s.Request(context.Background(), "e", r2.req("f", "wei/y"), "p"); err == nil || err.(*Error).Code != api.CodeGossipNoKey {
		t.Errorf("the rule's key is not in the agent: %v", err)
	}
	// a rule that sends the commits as they are needs neither
	none := api.GossipPushRule{To: "wei/*", Action: api.GossipActionAllow, Sign: api.GossipSignNone}
	r3 := newPushRig(t, none)
	r3.sg.keys = nil
	if p := r3.push(r3.req("f", "wei/x")); p.State != api.GossipPushRunning || p.Key != "" {
		t.Errorf("%+v", p)
	}
	// no credential
	r4 := newPushRig(t, allowWei())
	if _, err := r4.s.ClearCredential("e", "origin", "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := r4.s.Request(context.Background(), "e", r4.req("f", "wei/x"), "p"); err == nil || err.(*Error).Code != api.CodeGossipNoCredential {
		t.Errorf("no credential: %v", err)
	}
	// nothing to push, a ref that is not there, a bad name, a missing remote, the upstream
	r5 := newPushRig(t, allowWei())
	r5.pl.previewSt = http.StatusConflict
	if _, err := r5.s.Request(context.Background(), "e", r5.req("f", "wei/x"), "p"); err == nil || err.(*Error).Code != api.CodeGossipNothingToPush {
		t.Errorf("nothing to push: %v", err)
	}
	r5.pl.previewSt = 0
	r5.pl.preview = nil
	if _, err := r5.s.Request(context.Background(), "e", r5.req("f", "wei/x"), "p"); err == nil || err.(*Error).Status != http.StatusNotFound {
		t.Errorf("no such ref: %v", err)
	}
	for _, q := range []api.GossipPushRequest{{Remote: "origin", Machine: "web", Ref: "f", To: "--force"}, {Remote: "origin", Machine: "upstream", Ref: "f", To: "wei/x"},
		{Remote: "origin", Machine: "web", Ref: "refs/wip/private-notes/x", To: "wei/x"}, {Remote: "origin", Machine: "web", Ref: "a..b", To: "wei/x"}} {
		if _, err := r5.s.Request(context.Background(), "e", q, "p"); err == nil || err.(*Error).Status != http.StatusBadRequest || err.(*Error).Pointer == "" {
			t.Errorf("%+v: %v", q, err)
		}
	}
	if _, err := r5.s.Request(context.Background(), "e", api.GossipPushRequest{Remote: "nope", Machine: "web", Ref: "f", To: "wei/x"}, "p"); err == nil || err.(*Error).Status != http.StatusNotFound {
		t.Errorf("no such remote: %v", err)
	}
}

func TestAPersonMayChooseHowToSignOnlyWhereTheRuleLetsHer(t *testing.T) {
	r := newPushRig(t)
	p := r.push(r.req("f", "wei/x"))
	if _, err := r.s.Decide(context.Background(), "e", p.ID, api.GossipPushDecision{Decision: "approve", Sign: "squash"}, "p"); err == nil || err.(*Error).Pointer != "/sign" {
		t.Errorf("a sign the rule does not let a person choose: %v", err)
	}
	rule := api.GossipPushRule{To: "wei/*", Action: api.GossipActionAsk, Sign: api.GossipSignResign, Override: api.GossipOverrideAllowed}
	r = newPushRig(t, rule)
	var body map[string]any
	r.pl.pushHook = func(b map[string]any) { body = b }
	p = r.push(r.req("f", "wei/x"))
	if !p.Override {
		t.Fatalf("%+v", p)
	}
	if _, err := r.s.Decide(context.Background(), "e", p.ID, api.GossipPushDecision{Decision: "approve", Sign: "squash"}, "p"); err != nil {
		t.Fatal(err)
	}
	r.settle(p.ID)
	if body["sign"] != "squash" {
		t.Errorf("%+v", body)
	}
}

func TestOnlyTheCommitsOfAGoingPushAreSigned(t *testing.T) {
	r := newPushRig(t, allowWei())
	ctx := context.Background()
	other := commitText("4444444444444444444444444444444444444444", "The Person", "person@example.org")
	good := commitText(treeOK, "The Person", "person@example.org")
	var checks int
	r.pl.pushHook = func(body map[string]any) {
		id := fmt.Sprint(body["id"])
		refuse := func(what string, push, ns string, data []byte) {
			checks++
			_, err := r.s.SignCommit(ctx, "e", push, ns, data)
			var sr *plugin.SignRefusal
			if !errors.As(err, &sr) || sr.Status != http.StatusForbidden {
				t.Errorf("%s: signed or failed otherwise: %v", what, err)
			}
		}
		refuse("another namespace", id, "file", good)
		refuse("another push", "p_other", "git", good)
		refuse("a tree that was not shown", id, "git", other)
		refuse("another committer", id, "git", commitText(treeOK, "Someone Else", "x@y.z"))
		refuse("not a commit", id, "git", []byte("hello"))
		refuse("a commit that is signed", id, "git", []byte(strings.Replace(string(good), "\n\nmessage", "\ngpgsig -----BEGIN SSH SIGNATURE-----\n x\n -----END SSH SIGNATURE-----\n\nmessage", 1)))
		// the two that were shown are signed, a third is more than the push has
		for i := 0; i < 2; i++ {
			if _, err := r.s.SignCommit(ctx, "e", id, "git", good); err != nil {
				t.Errorf("commit %d: %v", i, err)
			}
		}
		refuse("more than the push has", id, "git", good)
	}
	p := r.push(r.req("f", "wei/x"))
	r.settle(p.ID)
	if checks != 7 {
		t.Errorf("%d checks ran", checks)
	}
	if r.sg.count() != 2 {
		t.Errorf("the agent signed %d (only the two commits of the push)", r.sg.count())
	}
	// the push is over: nothing is signed for it
	if _, err := r.s.SignCommit(ctx, "e", p.ID, "git", good); err == nil {
		t.Error("a commit was signed after the push ended")
	}
	if len(r.lines("push_sign_refused")) != 2 {
		t.Errorf("a plugin that keeps asking is one line of the log for each push it names: %d", len(r.lines("push_sign_refused")))
	}
}

func TestACardThatNobodyAnswersExpires(t *testing.T) {
	r := newPushRig(t)
	p := r.push(r.req("f", "wei/x"))
	r.advance(2 * time.Hour)
	got, err := r.s.PushByID("e", p.ID)
	if err != nil || got.State != api.GossipPushExpired {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := r.s.Decide(context.Background(), "e", p.ID, api.GossipPushDecision{Decision: "approve"}, "p"); err == nil || err.(*Error).Code != api.CodeGossipPushNotWaiting {
		t.Errorf("an expired card was approved: %v", err)
	}
	if len(r.lines("push_expire")) != 1 {
		t.Errorf("%+v", r.lines("push_expire"))
	}
}

func TestAFailedPushIsKeptWithWhyAndTheRuleIsNarrowedAgain(t *testing.T) {
	r := newPushRig(t, allowWei())
	r.pl.pushFail = "git push: remote rejected it"
	p := r.push(r.req("f", "wei/x"))
	end := r.settle(p.ID)
	if end.State != api.GossipPushFailed || !strings.Contains(end.Error, "remote rejected") {
		t.Fatalf("%+v", end)
	}
	if hasReceive(r.ruleNow()) {
		t.Error("the rule still carries the push path")
	}
	if l := r.lines("push"); len(l) != 1 || l[0].Outcome != api.OutcomeFailed {
		t.Errorf("%+v", l)
	}
	// a push that failed still counts for the rate: it was let go
	rule := allowWei()
	rule.Rate = 1
	r = newPushRig(t, rule)
	r.pl.pushFail = "no"
	r.settle(r.push(r.req("f", "wei/a")).ID)
	if p := r.push(r.req("f", "wei/b")); p.State != api.GossipPushWaiting {
		t.Errorf("%+v", p)
	}
}

func TestThePushWindowEndsWithoutTheGoroutine(t *testing.T) {
	r := newPushRig(t)
	k := key("e", "origin")
	r.s.mu.Lock()
	r.s.windows[k] = r.clock().Add(time.Minute)
	delete(r.s.synced, k)
	r.s.syncRuleLocked("e", "origin", r.s.remoteLocked("e", "origin"), nil)
	r.s.mu.Unlock()
	if !hasReceive(r.ruleNow()) {
		t.Fatal("the window did not widen the rule")
	}
	r.advance(2 * time.Minute)
	r.s.Reconcile(context.Background())
	if hasReceive(r.ruleNow()) {
		t.Error("the loop did not narrow the rule when the window passed")
	}
}

func TestPushesSurviveARestartAndOneThatWentIsFailed(t *testing.T) {
	r := newPushRig(t, allowWei())
	card := r.push(r.req("f", "other/x"))
	r.pl.pushRuns = 1 << 30 // (the push never ends)
	going := r.push(r.req("f", "wei/x"))
	time.Sleep(30 * time.Millisecond)
	r.s.Stop()
	s2 := r.make()
	got, err := s2.PushByID("e", card.ID)
	if err != nil || got.State != api.GossipPushWaiting {
		t.Errorf("a card that waits is still there: %+v %v", got, err)
	}
	got, err = s2.PushByID("e", going.ID)
	if err != nil || got.State != api.GossipPushFailed || !strings.Contains(got.Error, "restarted") {
		t.Errorf("a push that went when the daemon stopped: %+v %v", got, err)
	}
	r.nothing(sentinel)
	b, _ := json.Marshal(s2.Pushes("e"))
	if strings.Contains(string(b), "BEGIN") {
		t.Errorf("the pushes hold a key or a signature: %s", b)
	}
}

func TestStopWaitsForAPushThatGoesAndWritesNothingAfterIt(t *testing.T) {
	r := newPushRig(t, allowWei())
	release, inCall := make(chan struct{}), make(chan struct{})
	var once sync.Once
	r.pl.pushHook = func(map[string]any) { once.Do(func() { close(inCall) }); <-release } // (a call to the plugin that is going when the daemon stops)
	going := r.push(r.req("f", "wei/x"))
	<-inCall
	stopped := make(chan struct{})
	go func() { r.s.Stop(); close(stopped) }()
	select {
	case <-stopped:
		t.Fatal("Stop returned while the push's goroutine was still in a call")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("Stop did not return when the push's goroutine ended")
	}
	before := stateFile(t, r.dir)
	time.Sleep(50 * time.Millisecond)
	if after := stateFile(t, r.dir); after != before {
		t.Errorf("the service wrote after Stop returned:\n%s\n%s", before, after)
	}
	got, err := r.s.PushByID("e", going.ID)
	if err != nil || got.State != api.GossipPushRunning {
		t.Errorf("a push that goes when the daemon stops stays running until the next start says what became of it: %+v %v", got, err)
	}
	// Nothing starts after Stop: a push asked for now is ended, not left to a goroutine that never comes.
	late := r.push(r.req("f", "wei/y"))
	if late.State == api.GossipPushRunning {
		t.Errorf("a push after Stop: %+v", late)
	}
}

func stateFile(t *testing.T, dir string) string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, e := range ents {
		if !e.IsDir() {
			c, _ := os.ReadFile(filepath.Join(dir, e.Name()))
			fmt.Fprintf(&b, "%s: %s\n", e.Name(), c)
		}
	}
	return b.String()
}

func TestARemoteThatIsRemovedEndsItsCards(t *testing.T) {
	r := newPushRig(t)
	p := r.push(r.req("f", "wei/x"))
	if err := r.s.Remove(context.Background(), "e", "origin", "web"); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.s.PushByID("e", p.ID); got.State != api.GossipPushDeclined {
		t.Errorf("%+v", got)
	}
}

// commitText is a commit as the plugin asks for it to be signed: a tree, a parent-less commit by an author, a committer, a message.
func commitText(tree, name, email string) []byte {
	return []byte("tree " + tree + "\nauthor Ada <ada@guest.invalid> 1700000000 +0000\ncommitter " + name + " <" + email + "> 1767000000 +0000\n\nmessage\n")
}
