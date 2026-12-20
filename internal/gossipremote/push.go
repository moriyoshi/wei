package gossipremote

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/changelog"
	"github.com/moriyoshi/wei/internal/gossipcommit"
	"github.com/moriyoshi/wei/internal/gossippolicy"
	"github.com/moriyoshi/wei/internal/plugin"
)

// The push to a remote (.agents/docs/design/gossip.md, "G5"). A person asks (the web UI, the command line, the API); the remote's push policy decides: a rule
// lets it go, a card waits for a person, or it is refused. What goes is made in the plugin, from the machine's commits: each is re-made with the person as
// its committer and signed (or all are squashed into one), and the daemon signs them with a key of its own SSH agent, one commit at a time, only commits of the
// trees the person (or the rule) was shown. The plugin holds no key; the host adds the remote's credential on the way out, so the plugin holds no token. While
// the push goes, and no longer, the remote's egress rule carries the push's path as well.

// Signer has the daemon's SSH agent sign a commit.
type Signer interface {
	SigningKeys(ctx context.Context) ([]SigningKey, error)
	SignSSHSIG(ctx context.Context, fingerprint, namespace string, msg []byte) ([]byte, error)
}

// SigningKey is a key the agent can sign commits with.
type SigningKey struct {
	Fingerprint, Type, Comment string
}

// pushRec is a push as the daemon keeps it: the API's record, and what the daemon needs of it.
type pushRec struct {
	api.GossipPush
	// RuleDigest names the rule that decided, by what it says (the rate counts the pushes a rule let go, whatever its place in the list becomes).
	RuleDigest string `json:"rule_digest,omitempty"`
	// Trees are the trees of the commits the preview showed: the only trees a commit may have to be signed.
	Trees []string `json:"trees,omitempty"`
	// Lease is the tip of the remote's branch that the preview saw (a forced push is to it).
	Lease string `json:"lease,omitempty"`
}

// grant is the permission to sign for one push that goes: it lives in memory only, and ends with the push.
type grant struct {
	env     string
	key     string
	trees   map[string]bool
	who     gossipcommit.Identity
	left    int
	expires time.Time
}

const (
	hour = time.Hour
)

func newPushID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "p_" + hex.EncodeToString(b[:])
}

func ruleDigest(r api.GossipPushRule) string {
	b, _ := json.Marshal(r)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

func (s *Service) windowOpenLocked(k string) bool {
	until, ok := s.windows[k]
	return ok && s.o.Now().Before(until)
}

func (s *Service) signer() Signer {
	if s.o.Signer == nil {
		return nil
	}
	return s.o.Signer()
}

// recoverPushes is what a daemon that starts does with the pushes it kept: one that was going has ended with the daemon (the plugin's own may still finish: the
// remote then has it, and the next fetch shows it), a card still waits.
func (s *Service) recoverPushes() {
	for _, es := range s.data.Envs {
		for _, p := range es.Pushes {
			if p.State == api.GossipPushRunning {
				p.State, p.Error = api.GossipPushFailed, "the daemon was restarted while the push went: whether the remote has it is seen at the next fetch"
				now := s.o.Now().UTC()
				p.Ended = &now
			}
		}
	}
}

func (s *Service) pushLock(k string) chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.pushLocks[k]
	if c == nil {
		c = make(chan struct{}, 1)
		s.pushLocks[k] = c
	}
	return c
}

// ---- reading ----

func (p *pushRec) view() api.GossipPush {
	v := p.GossipPush
	v.Preview.List = slices.Clone(v.Preview.List)
	v.Preview.Flags = slices.Clone(v.Preview.Flags)
	if v.Preview.List == nil {
		v.Preview.List = []api.GossipPushCommit{}
	}
	if v.Preview.Flags == nil {
		v.Preview.Flags = []api.GossipPushFlag{}
	}
	return v
}

// Pushes is GET .../gossip/pushes: the newest first.
func (s *Service) Pushes(env string) api.GossipPushes {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expirePushesLocked()
	out := api.GossipPushes{Pushes: []api.GossipPush{}}
	if es := s.data.Envs[env]; es != nil {
		for i := len(es.Pushes) - 1; i >= 0; i-- {
			out.Pushes = append(out.Pushes, es.Pushes[i].view())
			if es.Pushes[i].State == api.GossipPushWaiting {
				out.Waiting++
			}
		}
	}
	return out
}

// PushByID is GET .../gossip/pushes/{id}.
func (s *Service) PushByID(env, id string) (api.GossipPush, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expirePushesLocked()
	p := s.pushLocked(env, id)
	if p == nil {
		return api.GossipPush{}, notFound("no push " + id + " in this environment")
	}
	return p.view(), nil
}

func (s *Service) pushLocked(env, id string) *pushRec {
	if es := s.data.Envs[env]; es != nil {
		for _, p := range es.Pushes {
			if p.ID == id {
				return p
			}
		}
	}
	return nil
}

// expirePushesLocked ends the cards that nobody answered in time.
func (s *Service) expirePushesLocked() {
	now := s.o.Now()
	for env, es := range s.data.Envs {
		for _, p := range es.Pushes {
			if p.State == api.GossipPushWaiting && p.ExpiresAt != nil && !now.Before(*p.ExpiresAt) {
				s.endLocked(env, p, api.GossipPushExpired, "nobody answered the card in time")
				s.note(env, "push_expire", string(p.Remote), "daemon", api.OutcomeFailed, s.describe(p)+": nobody answered the card in time")
			}
		}
	}
}

func (s *Service) endLocked(env string, p *pushRec, state, why string) {
	now := s.o.Now().UTC()
	p.State, p.Ended = state, &now
	if why != "" {
		p.Error = changelog.Clean(why, 300)
	}
	s.saveLocked()
}

func (s *Service) describe(p *pushRec) string {
	to := strings.TrimPrefix(strings.TrimPrefix(p.To, "refs/heads/"), "refs/")
	d := fmt.Sprintf("%s/%s to %s:%s, %d commit(s)", p.Machine, strings.TrimPrefix(p.Ref, "refs/heads/"), p.Remote, to, p.Preview.Commits)
	if p.Force {
		d += ", forced"
	}
	if p.Sign != "" {
		d += ", " + p.Sign
	}
	if p.Key != "" {
		d += " with key " + p.Key
	}
	if len(p.Preview.Flags) > 0 {
		d += fmt.Sprintf(", %d flag(s)", len(p.Preview.Flags))
	}
	return d
}

// ---- asking ----

func (s *Service) previewOf(ctx context.Context, env string, r api.GossipPushRequest, ref, to string) (*pluginPreview, error) {
	body, _ := json.Marshal(map[string]string{"remote": string(r.Remote), "machine": r.Machine, "ref": ref, "to": to})
	res, err := s.call(ctx, env, "POST", "/v1/preview", string(body))
	if err != nil {
		return nil, err
	}
	if res.Status != http.StatusOK {
		var e struct{ Error string }
		_ = json.Unmarshal([]byte(res.Body), &e)
		why := changelog.Clean(e.Error, 300)
		switch res.Status {
		case http.StatusConflict:
			return nil, conflict(api.CodeGossipNothingToPush, why)
		case http.StatusNotFound:
			return nil, notFound("the machine " + r.Machine + " has no ref " + ref + " in Gossip: " + why)
		case http.StatusBadRequest:
			return nil, invalid("/ref", why)
		}
		return nil, conflict(api.CodePluginDown, "the plugin could not read the push: "+why)
	}
	var pv pluginPreview
	dec := json.NewDecoder(strings.NewReader(res.Body))
	if err := dec.Decode(&pv); err != nil {
		return nil, conflict(api.CodePluginDown, "the plugin's preview can't be read")
	}
	return &pv, nil
}

type pluginPreview struct {
	api.GossipPushPreview
	Trees []string `json:"trees"`
}

// listKeys asks the daemon's agent which keys it has to sign commits with (before a lock is taken: the agent may take a while to answer).
func (s *Service) listKeys(ctx context.Context) ([]SigningKey, error) {
	sg := s.signer()
	if sg == nil {
		return nil, errors.New("the daemon has no SSH agent to sign with: name one in its configuration (ssh_agent.socket or ssh_agent.command)")
	}
	return sg.SigningKeys(ctx)
}

// pickKey says which key signs: the rule's, or the only one the agent has.
func pickKey(keys []SigningKey, kerr error, want string) (string, error) {
	if kerr != nil {
		return "", conflict(api.CodeGossipNoKey, changelog.Clean(kerr.Error(), 300))
	}
	if want != "" {
		for _, k := range keys {
			if k.Fingerprint == want {
				return want, nil
			}
		}
		return "", conflict(api.CodeGossipNoKey, "the daemon's SSH agent has no Ed25519 key "+want+" (the key the rule names)")
	}
	switch len(keys) {
	case 0:
		return "", conflict(api.CodeGossipNoKey, "the daemon's SSH agent has no Ed25519 key to sign commits with")
	case 1:
		return keys[0].Fingerprint, nil
	}
	return "", conflict(api.CodeGossipNoKey, fmt.Sprintf("the daemon's SSH agent has %d Ed25519 keys: the rule names the one that signs (key: SHA256:...)", len(keys)))
}

// Request is POST .../gossip/pushes: it looks at what would go, asks the remote's policy, and lets it go, waits for a person, or refuses. The record is the answer.
func (s *Service) Request(ctx context.Context, env string, q api.GossipPushRequest, by string) (api.GossipPush, error) {
	if fe := api.GossipPushRequestErrors(q); len(fe) > 0 {
		return api.GossipPush{}, errorsOf(fe)
	}
	ref, _ := api.NormalGossipPushRef(q.Ref)
	to, _ := api.NormalGossipPushTo(q.To)
	name := string(q.Remote)
	s.mu.Lock()
	r := s.remoteLocked(env, name)
	if r == nil {
		s.mu.Unlock()
		return api.GossipPush{}, notFound("no remote " + name + " in this environment")
	}
	if why := s.ready(env); why != "" {
		s.mu.Unlock()
		code := api.CodePluginDown
		if !s.enabled(env) {
			code = api.CodePluginOff
		}
		return api.GossipPush{}, conflict(code, why)
	}
	if !r.Credential.Set {
		s.mu.Unlock()
		return api.GossipPush{}, conflict(api.CodeGossipNoCredential, "the remote "+name+" has no credential: a push needs one (the host adds it on the way out; the plugin holds none)")
	}
	s.mu.Unlock()
	// What the remote has now is what the push is judged against: a fetch of a moment ago may be behind a commit that landed since.
	if f, err := s.fetch(ctx, env, name, "daemon"); err != nil {
		return api.GossipPush{}, err
	} else if !f.OK {
		return api.GossipPush{}, conflict(api.CodePluginDown, "the remote could not be fetched before the push: "+f.Error)
	}
	pv, err := s.previewOf(ctx, env, q, ref, to)
	if err != nil {
		return api.GossipPush{}, err
	}
	keys, kerr := s.listKeys(ctx)
	force := q.Force && !pv.FastForward
	rec := &pushRec{GossipPush: api.GossipPush{ID: newPushID(), Remote: q.Remote, Machine: q.Machine, Ref: ref, To: to, Force: force, By: by, Created: s.o.Now().UTC(),
		Preview: pv.GossipPushPreview}, Trees: pv.Trees, Lease: pv.Base}
	if !pv.FastForward && !q.Force {
		s.note(env, "push_refused", name, by, api.OutcomeFailed, s.describe(rec)+": the remote's branch has commits the ref lacks (not a fast-forward); a forced push is asked for with force")
		return api.GossipPush{}, conflict(api.CodeGossipNotFastForward, "the remote's branch "+to+" has commits that "+q.Machine+"/"+ref+" lacks: pushing it would rewrite them. Ask for a forced push (force) if that is meant; a person is asked then")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	r = s.remoteLocked(env, name)
	if r == nil {
		return api.GossipPush{}, notFound("no remote " + name + " in this environment")
	}
	p := gossippolicy.Push{Machine: q.Machine, Ref: ref, To: to, Kind: pv.Kind, Commits: pv.Commits, Files: pv.Files, Bytes: pv.Bytes, FastForward: pv.FastForward && !force, Flagged: len(pv.Flags) > 0}
	d := gossippolicy.Decide(r.Spec.Push, p)
	if d.Rule >= 0 {
		rec.RuleDigest = ruleDigest(r.Spec.Push[d.Rule])
		// The rate is the deciding rule's: how many pushes it let go in the last hour (a second look, now that the rule is known).
		p.Recent = s.recentLocked(env, rec.RuleDigest)
		d = gossippolicy.Decide(r.Spec.Push, p)
	}
	rec.Decision = d
	if d.Rule >= 0 {
		rec.Rule = fmt.Sprintf("rule %d (%s)", d.Rule+1, d.Action)
	}
	rec.Override = d.Override
	rec.Sign = d.Sign
	if rec.Sign == "" {
		rec.Sign = api.GossipSignResign
	}
	if q.Sign != "" {
		if !d.Override {
			return api.GossipPush{}, invalid("/sign", "the rule that decides this push does not let a person choose how it is signed (override: allowed)")
		}
		rec.Sign = q.Sign
	}
	if rec.Sign == api.GossipSignSquash && force {
		return api.GossipPush{}, invalid("/force", "a squash goes on top of what the remote has, and a forced push rewrites it: re-sign it, or send it as it is")
	}
	rec.Committer = r.Spec.Committer
	if d.Action != api.GossipActionDeny && rec.Sign != api.GossipSignNone {
		if rec.Committer == nil {
			return api.GossipPush{}, &Error{Status: http.StatusConflict, Code: api.CodeGossipNoIdentity, Pointer: "/committer", Msg: "the remote " + name + " does not say who the commits go out as: set its committer (name and email)"}
		}
		// (what cannot work is said at once, and not when a person has said yes)
		key, err := pickKey(keys, kerr, d.Key)
		if err != nil {
			return api.GossipPush{}, err
		}
		rec.Key = key
	}
	switch d.Action {
	case api.GossipActionDeny:
		rec.DecidedBy = "rule"
		s.endLocked(env, rec, api.GossipPushDenied, d.Reason)
		s.addLocked(env, rec)
		s.note(env, "push_deny", name, by, api.OutcomeFailed, s.describe(rec)+": "+d.Reason)
	case api.GossipActionAsk:
		rec.State = api.GossipPushWaiting
		exp := s.o.Now().Add(s.o.PushTTL).UTC()
		rec.ExpiresAt = &exp
		s.addLocked(env, rec)
		s.note(env, "push_ask", name, by, api.OutcomeOK, s.describe(rec)+": a card waits for a person ("+d.Reason+")")
	default:
		now := s.o.Now().UTC()
		rec.DecidedBy, rec.Decided = "rule", &now
		s.addLocked(env, rec)
		s.note(env, "push_allow", name, by, api.OutcomeOK, s.describe(rec)+": "+d.Reason)
		s.startLocked(env, rec, r)
	}
	return rec.view(), nil
}

func (s *Service) addLocked(env string, p *pushRec) {
	es := s.envLocked(env, true)
	es.Pushes = append(es.Pushes, p)
	if over := len(es.Pushes) - api.MaxGossipPushKept; over > 0 {
		// The oldest that are not waiting or going go first.
		kept := es.Pushes[:0]
		for _, o := range es.Pushes {
			if over > 0 && o.State != api.GossipPushWaiting && o.State != api.GossipPushRunning {
				over--
				continue
			}
			kept = append(kept, o)
		}
		es.Pushes = kept
	}
	s.saveLocked()
}

// recentLocked is how many pushes the rule let go (without a card) in the last hour.
func (s *Service) recentLocked(env, digest string) int {
	n := 0
	cut := s.o.Now().Add(-hour)
	if es := s.data.Envs[env]; es != nil {
		for _, p := range es.Pushes {
			if p.RuleDigest == digest && p.DecidedBy == "rule" && p.State != api.GossipPushDenied && p.Created.After(cut) {
				n++
			}
		}
	}
	return n
}

// ---- answering a card ----

// Decide is POST .../pushes/{id}/decision: a person approves or declines a card. An approval asks the policy again (the rules may have changed since the card
// was made: a rule that denies the push now refuses it) and signs as the rule says unless the rule lets the person choose.
func (s *Service) Decide(ctx context.Context, env, id string, dec api.GossipPushDecision, by string) (api.GossipPush, error) {
	var keys []SigningKey
	var kerr error
	if dec.Decision == "approve" {
		keys, kerr = s.listKeys(ctx)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expirePushesLocked()
	p := s.pushLocked(env, id)
	if p == nil {
		return api.GossipPush{}, notFound("no push " + id + " in this environment")
	}
	if p.State != api.GossipPushWaiting {
		return api.GossipPush{}, conflict(api.CodeGossipPushNotWaiting, "the push is not waiting for a person (it is "+p.State+")")
	}
	name := string(p.Remote)
	r := s.remoteLocked(env, name)
	if r == nil {
		s.endLocked(env, p, api.GossipPushDeclined, "the remote was removed")
		return api.GossipPush{}, conflict(api.CodeGossipPushNotWaiting, "the remote "+name+" was removed: the push is ended")
	}
	if dec.Decision == "decline" {
		p.DecidedBy = by
		s.endLocked(env, p, api.GossipPushDeclined, "a person said no")
		now := s.o.Now().UTC()
		p.Decided = &now
		s.note(env, "push_decide", name, by, api.OutcomeOK, s.describe(p)+": declined")
		return p.view(), nil
	}
	if dec.Sign != "" && !p.Override {
		return api.GossipPush{}, invalid("/sign", "the rule that asked does not let a person choose how it is signed (override: allowed)")
	}
	pol := gossippolicy.Push{Machine: p.Machine, Ref: p.Ref, To: p.To, Kind: p.Preview.Kind, Commits: p.Preview.Commits, Files: p.Preview.Files, Bytes: p.Preview.Bytes,
		FastForward: p.Preview.FastForward && !p.Force, Flagged: len(p.Preview.Flags) > 0}
	if now := gossippolicy.Decide(r.Spec.Push, pol); now.Action == api.GossipActionDeny {
		s.endLocked(env, p, api.GossipPushDenied, now.Reason)
		s.note(env, "push_deny", name, by, api.OutcomeFailed, s.describe(p)+": "+now.Reason+" (the policy changed after the card was made)")
		return api.GossipPush{}, &Error{Status: http.StatusConflict, Code: api.CodeGossipPushDenied, Msg: "the remote's policy denies this push now: " + now.Reason}
	}
	if dec.Sign != "" {
		p.Sign = dec.Sign
		if p.Sign == api.GossipSignSquash && p.Force {
			return api.GossipPush{}, invalid("/sign", "a squash goes on top of what the remote has, and a forced push rewrites it")
		}
	}
	if p.Sign != api.GossipSignNone {
		if r.Spec.Committer == nil {
			return api.GossipPush{}, &Error{Status: http.StatusConflict, Code: api.CodeGossipNoIdentity, Pointer: "/committer", Msg: "the remote " + name + " does not say who the commits go out as: set its committer (name and email)"}
		}
		p.Committer = r.Spec.Committer
		key, err := pickKey(keys, kerr, p.Decision.Key)
		if err != nil {
			return api.GossipPush{}, err
		}
		p.Key = key
	}
	now := s.o.Now().UTC()
	p.DecidedBy, p.Decided, p.ExpiresAt = by, &now, nil
	s.note(env, "push_decide", name, by, api.OutcomeOK, s.describe(p)+": approved")
	s.startLocked(env, p, r)
	return p.view(), nil
}

// ---- going ----

// startLocked lets the push go: the record is running, and a goroutine does the work.
func (s *Service) startLocked(env string, p *pushRec, r *remote) {
	p.State, p.Error = api.GossipPushRunning, ""
	s.saveLocked()
	var who api.GossipIdentity // (none when the commits go out as they are)
	if p.Committer != nil {
		who = *p.Committer
	}
	ctx, id, rawURL := s.runCtx, p.ID, r.Spec.URL
	if !s.spawnLocked(func() { s.run(ctx, env, id, rawURL, who) }) {
		s.endLocked(env, p, api.GossipPushFailed, "the daemon is stopping")
	}
}

type pushAnswer struct {
	ID      string    `json:"id"`
	Running bool      `json:"running"`
	OK      bool      `json:"ok"`
	Error   string    `json:"error"`
	Pushed  string    `json:"pushed"`
	Signed  int       `json:"signed"`
	At      time.Time `json:"at"`
}

func (s *Service) run(ctx context.Context, env, id, rawURL string, who api.GossipIdentity) {
	s.mu.Lock()
	p := s.pushLocked(env, id)
	if p == nil {
		s.mu.Unlock()
		return
	}
	name := string(p.Remote)
	k := key(env, name)
	snap := *p
	s.mu.Unlock()

	// One push to a remote at a time (its window and its lease are of one).
	lock := s.pushLock(k)
	select {
	case lock <- struct{}{}:
		defer func() { <-lock }()
	case <-ctx.Done():
		return // (the daemon is stopping: the record stays "running", and the next start says what happened to it, see recoverPushes)
	}

	left := snap.Preview.Commits
	if snap.Sign == api.GossipSignSquash {
		left = 1
	}
	if snap.Sign != api.GossipSignNone {
		trees := map[string]bool{}
		for _, t := range snap.Trees {
			trees[t] = true
		}
		s.mu.Lock()
		s.grants[env+"/"+id] = &grant{env: env, key: snap.Key, trees: trees, who: gossipcommit.Identity{Name: who.Name, Email: who.Email}, left: left, expires: s.o.Now().Add(s.o.PushLimit)}
		s.mu.Unlock()
	}
	ans := s.carryOut(ctx, env, name, rawURL, snap)
	s.mu.Lock()
	delete(s.grants, env+"/"+id)
	delete(s.windows, k)
	if r := s.remoteLocked(env, name); r != nil {
		s.syncRuleLocked(env, name, r, nil) // (the rule is narrowed again now, and by the loop if this does not reach it)
	}
	s.mu.Unlock()
	if ctx.Err() != nil {
		return // (stopped while the push went: whether the remote has it is not known, and the next start says so, see recoverPushes)
	}
	s.finish(env, id, ans)
}

func (s *Service) carryOut(ctx context.Context, env, name, rawURL string, p pushRec) pushAnswer {
	k := key(env, name)
	fail := func(why string) pushAnswer { return pushAnswer{Error: changelog.Clean(why, 300)} }
	// The rule carries the push path from now until the window ends.
	s.mu.Lock()
	r := s.remoteLocked(env, name)
	if r == nil {
		s.mu.Unlock()
		return fail("the remote was removed")
	}
	s.windows[k] = s.o.Now().Add(s.o.PushLimit)
	delete(s.synced, k)
	s.syncRuleLocked(env, name, r, nil)
	note := s.ruleNote[k]
	inForce := s.ruleInForceLocked(env, name)
	s.mu.Unlock()
	if note != "" || !inForce {
		return fail("the egress rule of the remote could not carry the push: " + note)
	}
	if why := s.waitInspection(ctx, env, true); why != "" {
		return fail(why)
	}
	ask := map[string]any{"id": p.ID, "remote": name, "url": rawURL, "machine": p.Machine, "ref": p.Ref, "to": p.To, "tip": p.Preview.Tip, "sign": p.Sign, "committer": p.Committer}
	if p.Force {
		ask["force"], ask["lease"] = true, p.Lease
	}
	body, _ := json.Marshal(ask)
	res, err := s.call(ctx, env, "POST", "/v1/push", string(body))
	deadline := s.o.Now().Add(s.o.PushLimit)
	for {
		if err != nil {
			return fail(err.Error())
		}
		if res.Status != http.StatusOK {
			var e struct{ Error string }
			_ = json.Unmarshal([]byte(res.Body), &e)
			if e.Error == "" {
				e.Error = fmt.Sprintf("the plugin answered %d", res.Status)
			}
			return fail(e.Error)
		}
		var a pushAnswer
		if json.Unmarshal([]byte(res.Body), &a) != nil {
			return fail("the plugin's answer can't be read")
		}
		if !a.Running {
			return a
		}
		if s.o.Now().After(deadline) {
			return fail("the push is still going after " + s.o.PushLimit.String() + ": it goes on in the plugin, and whether the remote has it is seen at the next fetch")
		}
		select {
		case <-ctx.Done():
			return fail("the wait for the push was ended")
		case <-time.After(s.o.FetchPoll):
		}
		res, err = s.call(ctx, env, "GET", "/v1/push?id="+p.ID, "")
	}
}

// finish records how a push ended and writes the line of the log.
func (s *Service) finish(env, id string, a pushAnswer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.pushLocked(env, id)
	if p == nil {
		return
	}
	p.Signed = a.Signed
	outcome := api.OutcomeOK
	if a.OK {
		p.Pushed = a.Pushed
		s.endLocked(env, p, api.GossipPushPushed, "")
		s.note(env, "push", string(p.Remote), "daemon", outcome, fmt.Sprintf("%s: the remote's %s is at %s", s.describe(p), strings.TrimPrefix(p.To, "refs/heads/"), short(a.Pushed)))
		return
	}
	s.endLocked(env, p, api.GossipPushFailed, a.Error)
	s.note(env, "push", string(p.Remote), "daemon", api.OutcomeFailed, s.describe(p)+": "+p.Error)
}

func short(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// ---- signing ----

// SignCommit is the callback `sign.sshsig` of the plugin: it signs a commit of a push that is going, if the commit is one the person or the rule was shown.
func (s *Service) SignCommit(ctx context.Context, env, push, namespace string, data []byte) ([]byte, error) {
	refuse := func(status int, why string) ([]byte, error) {
		s.mu.Lock()
		k := env + "/" + push
		first := !s.refusedNoted[k]
		if len(s.refusedNoted) > 256 {
			clear(s.refusedNoted)
		}
		s.refusedNoted[k] = true
		sub := "gossip"
		if p := s.pushLocked(env, push); p != nil {
			sub = string(p.Remote)
		}
		s.mu.Unlock()
		if first { // (one line a push: a plugin that keeps asking does not fill the log)
			s.note(env, "push_sign_refused", sub, "daemon", api.OutcomeFailed, "push "+changelog.Clean(push, 40)+": "+why)
		}
		return nil, &plugin.SignRefusal{Status: status, Msg: why}
	}
	if namespace != api.GossipSignNamespace {
		return refuse(http.StatusForbidden, "a commit is signed in the namespace git, and no other")
	}
	s.mu.Lock()
	g := s.grants[env+"/"+push]
	if g == nil || !s.o.Now().Before(g.expires) {
		s.mu.Unlock()
		return refuse(http.StatusForbidden, "no push of that id is going that signs: nothing is signed for it")
	}
	if g.left <= 0 {
		s.mu.Unlock()
		return refuse(http.StatusForbidden, "the push has had all the signatures it was let have")
	}
	if err := gossipcommit.CheckForSigning(data, g.trees, g.who); err != nil {
		s.mu.Unlock()
		return refuse(http.StatusForbidden, "not a commit of this push: "+err.Error())
	}
	g.left--
	fp := g.key
	s.mu.Unlock()
	sg := s.signer()
	if sg == nil {
		return nil, errors.New("the daemon has no SSH agent")
	}
	sig, err := sg.SignSSHSIG(ctx, fp, api.GossipSignNamespace, data)
	if err != nil {
		return nil, err
	}
	return sig, nil
}

var _ plugin.GossipSigner = (*Service)(nil)

// endCardsLocked ends the cards of a remote that is removed.
func (s *Service) endCardsLocked(env, name string) {
	if es := s.data.Envs[env]; es != nil {
		for _, p := range es.Pushes {
			if string(p.Remote) == name && p.State == api.GossipPushWaiting {
				s.endLocked(env, p, api.GossipPushDeclined, "the remote was removed")
			}
		}
	}
}
