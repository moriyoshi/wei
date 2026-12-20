package sshagent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sort"
	"sync"
	"time"

	provapi "github.com/moriyoshi/wei/api"
)

// Errors of decisions.
var (
	ErrNotFound = errors.New("no such request")
	// ErrAlreadyDecided is returned with the request as it stands.
	ErrAlreadyDecided = errors.New("the request was decided already")
)

// Limits of the questions a machine may raise.
const (
	// PerMachine is how many distinct questions of one machine may wait.
	PerMachine = 8
	// muteAfter denials or expiries within muteWindow mute a machine for muteFor.
	muteAfter  = 5
	muteWindow = 10 * time.Minute
	muteFor    = 10 * time.Minute
	// denyMemory is how long a "deny once" is remembered for the same request.
	denyMemory = 30 * time.Second
	// keepExpired is how long a request stays listed after it ended.
	keepExpired = 10 * time.Minute
)

// asked is one question.
type asked struct {
	provapi.SSHAgentAsked
	mkey  string
	akey  string
	done  chan struct{}
	users int   // programs that wait for the answer now
	err   error // result: nil allowed
	timer *time.Timer
	endAt time.Time
}

// Pending holds the questions that wait for a person, the grants, and the machines that are muted. One for the daemon.
type Pending struct {
	mu       sync.Mutex
	now      func() time.Time
	hold     time.Duration
	maxGrant time.Duration
	items    map[string]*asked
	waiting  map[string]*asked // by ask key
	grants   map[string]time.Time
	denied   map[string]time.Time
	hist     map[string][]time.Time
	muted    map[string]time.Time
	changed  func()
	log      func(env, machine string, e provapi.SSHAgentLogEntry)
}

// NewPending makes the store. hold is how long a question waits (the daemon's ssh_agent.confirm_seconds); changed is called (without
// the lock) when what a person sees changed; log receives the audit entries of decisions.
func NewPending(now func() time.Time, hold, maxGrant time.Duration, changed func(), log func(env, machine string, e provapi.SSHAgentLogEntry)) *Pending {
	if now == nil {
		now = time.Now
	}
	if changed == nil {
		changed = func() {}
	}
	if log == nil {
		log = func(string, string, provapi.SSHAgentLogEntry) {}
	}
	return &Pending{now: now, hold: hold, maxGrant: maxGrant, items: map[string]*asked{}, waiting: map[string]*asked{}, grants: map[string]time.Time{},
		denied: map[string]time.Time{}, hist: map[string][]time.Time{}, muted: map[string]time.Time{}, changed: changed, log: log}
}

func newID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "sa_" + hex.EncodeToString(b[:])
}

// purposeKey is what a grant and an ask are about besides the machine and the key; "" means it can't be granted.
func purposeKey(p Purpose) string {
	switch p.Kind {
	case PurposeUserauth:
		return "ua:" + p.HostFP
	case PurposeSSHSIG:
		return "sig:" + p.Namespace
	}
	return ""
}

func askKey(mkey, fp string, p Purpose) string {
	// A user authentication as another user of the same host is the same question: the host is what a person decides on.
	switch p.Kind {
	case PurposeUserauth, PurposeSSHSIG:
		return mkey + "|" + fp + "|" + purposeKey(p)
	}
	return mkey + "|" + fp + "|other:" + p.Digest
}

// For returns the confirmer of one machine.
func (p *Pending) For(env, machine string) Confirmer { return machineConfirmer{p, env, machine} }

type machineConfirmer struct {
	p            *Pending
	env, machine string
}

func (m machineConfirmer) Confirm(ctx context.Context, q Question) error {
	return m.p.ask(ctx, m.env, m.machine, q)
}

func (p *Pending) ask(ctx context.Context, env, machine string, q Question) error {
	mkey := env + "/" + machine
	now := p.now()
	var changed bool
	p.mu.Lock()
	p.gcLocked(now)
	if pk := purposeKey(q.Purpose); pk != "" {
		if exp, ok := p.grants[mkey+"|"+q.Key.Fingerprint+"|"+pk]; ok && now.Before(exp) {
			p.mu.Unlock()
			return nil
		}
	}
	ak := askKey(mkey, q.Key.Fingerprint, q.Purpose)
	if until, ok := p.muted[mkey]; ok && now.Before(until) {
		p.mu.Unlock()
		return ErrBusy
	}
	if until, ok := p.denied[ak]; ok && now.Before(until) {
		p.mu.Unlock()
		return ErrDenied
	}
	it := p.waiting[ak]
	if it != nil {
		it.Attempts++
		it.LastAt = now
		changed = true
	} else {
		n := 0
		for _, o := range p.waiting {
			if o.mkey == mkey {
				n++
			}
		}
		if n >= PerMachine {
			p.mu.Unlock()
			return ErrBusy
		}
		it = &asked{mkey: mkey, akey: ak, done: make(chan struct{})}
		it.ID, it.Environment, it.Machine, it.State = newID(), env, machine, "waiting"
		it.Key, it.Purpose, it.Program = q.Key, purposeAPI(q.Purpose, q.HostNames), q.Program
		it.Attempts, it.CreatedAt, it.LastAt, it.ExpiresAt = 1, now, now, now.Add(p.hold)
		p.items[it.ID], p.waiting[ak] = it, it
		id := it.ID
		it.timer = time.AfterFunc(p.hold, func() { p.expire(id) })
		changed = true
	}
	it.users++
	p.mu.Unlock()
	if changed {
		p.changed()
	}
	select {
	case <-it.done:
		return it.err
	case <-ctx.Done():
		p.leave(it)
		return ctx.Err()
	}
}

// leave is a program that stopped waiting (it was killed, or its connection ended). A question that nobody waits for any more
// is withdrawn: an answer to it could not be used, and a person would be asked about something that is over. It does not count
// against the machine, since nobody was refused.
func (p *Pending) leave(it *asked) {
	now := p.now()
	p.mu.Lock()
	it.users--
	if it.users > 0 || it.State != "waiting" {
		p.mu.Unlock()
		return
	}
	p.finishLocked(it, "expired", ErrExpired, now)
	env, machine := it.Environment, it.Machine
	p.mu.Unlock()
	p.log(env, machine, provapi.SSHAgentLogEntry{Time: now, Machine: machine, Kind: "decide", Outcome: "expired", Reason: "the program stopped waiting", Key: it.Key.Fingerprint, Purpose: it.Purpose})
	p.changed()
}

func purposeAPI(p Purpose, names []string) provapi.SSHAgentPurpose {
	return provapi.SSHAgentPurpose{Kind: p.Kind, User: cleanText(p.User, 64), HostFingerprint: p.HostFP, HostType: p.HostType, HostNames: names, Namespace: cleanText(p.Namespace, 64), Digest: p.Digest}
}

// finishLocked ends a waiting question with err and the state.
func (p *Pending) finishLocked(it *asked, state string, err error, now time.Time) {
	it.State, it.err, it.endAt = state, err, now
	delete(p.waiting, it.akey)
	if it.timer != nil {
		it.timer.Stop()
	}
	close(it.done)
}

// noteBadLocked counts a denial or an expiry against the machine and mutes it when they pile up.
func (p *Pending) noteBadLocked(mkey string, now time.Time) {
	h := p.hist[mkey][:0]
	for _, t := range p.hist[mkey] {
		if now.Sub(t) < muteWindow {
			h = append(h, t)
		}
	}
	h = append(h, now)
	p.hist[mkey] = h
	if len(h) >= muteAfter {
		p.muted[mkey] = now.Add(muteFor)
		delete(p.hist, mkey)
	}
}

func (p *Pending) expire(id string) {
	now := p.now()
	p.mu.Lock()
	it := p.items[id]
	if it == nil || it.State != "waiting" {
		p.mu.Unlock()
		return
	}
	p.finishLocked(it, "expired", ErrExpired, now)
	p.noteBadLocked(it.mkey, now)
	env, machine := it.Environment, it.Machine
	p.mu.Unlock()
	p.log(env, machine, provapi.SSHAgentLogEntry{Time: now, Machine: machine, Kind: "decide", Outcome: "expired", Key: it.Key.Fingerprint, Purpose: it.Purpose})
	p.changed()
}

func (p *Pending) gcLocked(now time.Time) {
	for id, it := range p.items {
		if it.State != "waiting" && now.Sub(it.endAt) > keepExpired {
			delete(p.items, id)
		}
	}
	for k, t := range p.grants {
		if now.After(t) {
			delete(p.grants, k)
		}
	}
	for k, t := range p.denied {
		if now.After(t) {
			delete(p.denied, k)
		}
	}
	for k, t := range p.muted {
		if now.After(t) {
			delete(p.muted, k)
		}
	}
}

// Decide records a person's answer. It returns the request as it stands. A decision that differs from one made already is
// ErrAlreadyDecided (with the request); the same one again is not an error.
func (p *Pending) Decide(env, id string, d provapi.SSHAgentDecision, by string) (provapi.SSHAgentAsked, error) {
	now := p.now()
	p.mu.Lock()
	p.gcLocked(now)
	it := p.items[id]
	if it == nil || it.Environment != env {
		p.mu.Unlock()
		return provapi.SSHAgentAsked{}, ErrNotFound
	}
	scope := d.Scope
	if scope == "" {
		scope = "once"
	}
	allow := d.Decision == "allow"
	if it.State == "allowed" || it.State == "denied" {
		same := (it.State == "allowed") == allow
		out := it.SSHAgentAsked
		p.mu.Unlock()
		if same {
			return out, nil
		}
		return out, ErrAlreadyDecided
	}
	wasWaiting := it.State == "waiting"
	var grant time.Time
	if allow && scope == "minutes" {
		mins := time.Duration(d.Minutes) * time.Minute
		if mins <= 0 {
			mins = 10 * time.Minute
		}
		if p.maxGrant > 0 && mins > p.maxGrant {
			mins = p.maxGrant
		}
		if pk := purposeKey(Purpose{Kind: it.Purpose.Kind, HostFP: it.Purpose.HostFingerprint, Namespace: it.Purpose.Namespace}); pk != "" {
			grant = now.Add(mins)
			p.grants[it.mkey+"|"+it.Key.Fingerprint+"|"+pk] = grant
		}
	}
	it.DecidedBy, it.Scope = by, scope
	if wasWaiting {
		if allow {
			p.finishLocked(it, "allowed", nil, now)
		} else {
			p.finishLocked(it, "denied", ErrDenied, now)
			p.denied[it.akey] = now.Add(denyMemory)
			p.noteBadLocked(it.mkey, now)
		}
	}
	out := it.SSHAgentAsked
	machine := it.Machine
	p.mu.Unlock()
	kind, outcome := "decide", "denied"
	if allow {
		outcome = "allowed"
	}
	e := provapi.SSHAgentLogEntry{Time: now, Machine: machine, Kind: kind, Outcome: outcome, Reason: scope, Key: out.Key.Fingerprint, Purpose: out.Purpose, By: by}
	p.log(env, machine, e)
	if !grant.IsZero() {
		p.log(env, machine, provapi.SSHAgentLogEntry{Time: now, Machine: machine, Kind: "grant", Outcome: "allowed", Reason: grant.Format(time.RFC3339), Key: out.Key.Fingerprint, Purpose: out.Purpose, By: by})
	}
	p.changed()
	return out, nil
}

// List returns the questions of an environment (every environment when env is empty), waiting first, then the newest.
func (p *Pending) List(env string) []provapi.SSHAgentAsked {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.gcLocked(p.now())
	out := []provapi.SSHAgentAsked{}
	for _, it := range p.items {
		if env == "" || it.Environment == env {
			out = append(out, it.SSHAgentAsked)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		wi, wj := out[i].State == "waiting", out[j].State == "waiting"
		if wi != wj {
			return wi
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out
}

// Forget drops what is kept of a machine: its questions (refused), grants and mute. A policy that changes or a machine that stops
// calls it.
func (p *Pending) Forget(env, machine string) {
	mkey := env + "/" + machine
	now := p.now()
	p.mu.Lock()
	for id, it := range p.items {
		if it.mkey != mkey {
			continue
		}
		if it.State == "waiting" {
			p.finishLocked(it, "expired", ErrExpired, now)
		}
		delete(p.items, id)
	}
	for k := range p.grants {
		if len(k) > len(mkey) && k[:len(mkey)+1] == mkey+"|" {
			delete(p.grants, k)
		}
	}
	delete(p.muted, mkey)
	delete(p.hist, mkey)
	p.mu.Unlock()
	p.changed()
}
