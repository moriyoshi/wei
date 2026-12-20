// Package gossipremote keeps the environments' Gossip remotes (.agents/docs/design/gossip.md, "G4"): the list, the credential each one has, the egress rule
// that lets the plugin reach it, the fetch, and the Vagrantfile's proposals. It is the daemon's: the plugin gets an address and a name and runs Git through
// its proxy; it never sees a credential, which the host adds on the way out on an inspected connection (.agents/docs/design/plugin-egress.md).
package gossipremote

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/changelog"
	"github.com/moriyoshi/wei/internal/gossippolicy"
	"github.com/moriyoshi/wei/internal/plugin"
)

// Name is the service's name (the hub's) and the plugin it works for.
const (
	Name     = "gossip-remotes"
	Plugin   = api.GossipPlugin
	certsOf  = "certs"
	owner    = "remote:"
	sourceP  = "person"
	sourceV  = "vagrantfile"
	header   = "Authorization"
	fetchEnd = "/v1/fetch"
)

// Plugins is the plugin service as this one needs it (internal/plugin.Service implements it).
type Plugins interface {
	State(env, name string) (enabled bool, state, reason string)
	Granted(env, name, id string) bool
	Call(ctx context.Context, env, name string, c plugin.Caller, in api.PluginCallRequest) (api.PluginCallResult, error)
	Subscribe() (<-chan struct{}, func())
}

// Options are what the service is made of.
type Options struct {
	// Dir is the daemon's state directory ("" keeps nothing).
	Dir string
	// Plugins returns the plugin service, which is made after this one (nil until it is: the environments have no plugin meanwhile).
	Plugins func() Plugins
	// Egress is the way to the egress service's daemon rules.
	Egress plugin.Egress
	// Changes is the person's change log.
	Changes *changelog.Log
	Log     *slog.Logger
	Now     func() time.Time
	// Poll is how often the schedule looks at the remotes (5 s); FetchPoll how often it asks the plugin of a fetch that is going (2 s).
	Poll, FetchPoll time.Duration
	// FetchLimit is the longest a fetch may take as the daemon waits for it (11 minutes; the plugin's own limit is 10).
	FetchLimit time.Duration
	// Signer has the daemon's SSH agent sign the commits of a push (nil: a push that signs is refused, saying there is no key).
	Signer func() Signer
	// PushTTL is how long a card waits for a person (24 hours); PushLimit how long the daemon waits for a push to end, and so how long the remote's rule may
	// carry the push's path (11 minutes; the plugin's own limit is 10).
	PushTTL, PushLimit time.Duration
}

// Error is a refusal with the answer to give.
type Error struct {
	Status  int
	Code    string
	Pointer string
	Msg     string
}

func (e *Error) Error() string { return e.Msg }

func invalid(pointer, why string) *Error {
	return &Error{Status: http.StatusBadRequest, Pointer: pointer, Msg: why}
}
func conflict(code, why string) *Error {
	return &Error{Status: http.StatusConflict, Code: code, Msg: why}
}
func notFound(why string) *Error { return &Error{Status: http.StatusNotFound, Msg: why} }

// Service is the registry.
type Service struct {
	o   Options
	log *slog.Logger

	mu   sync.Mutex
	data stored
	// synced is what the egress rule of a remote was last made from, so that the loop does not write the policy for nothing.
	synced map[string]string
	// fetching are the fetches that are going: a second asker waits for the first's answer.
	fetching map[string]*flight
	// ruleNote is why a rule could not be made, by remote.
	ruleNote map[string]string
	// The pushes (push.go): the signatures that are allowed, the pushes' windows (the time until which a remote's rule carries the push path), and the lock that
	// lets one push to a remote go at a time.
	grants    map[string]*grant
	windows   map[string]time.Time
	pushLocks map[string]chan struct{}
	// refusedNoted are the pushes whose refused signature was logged (once each).
	refusedNoted map[string]bool
	runCtx       context.Context

	kick chan struct{}
	stop context.CancelFunc
	// wg counts the goroutines the service started (the loop, the pushes that go, the scheduled fetches), so that Stop returns when they have ended and written
	// what they write. closed is set by Stop: nothing starts after it.
	wg     sync.WaitGroup
	closed bool
}

type flight struct {
	done chan struct{}
	res  api.GossipFetched
}

// New makes the service and reads what it kept.
func New(o Options) (*Service, error) {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Poll == 0 {
		o.Poll = 5 * time.Second
	}
	if o.FetchPoll == 0 {
		o.FetchPoll = 2 * time.Second
	}
	if o.FetchLimit == 0 {
		o.FetchLimit = 11 * time.Minute
	}
	st, err := load(o.Dir)
	if err != nil {
		return nil, err
	}
	if o.PushTTL == 0 {
		o.PushTTL = 24 * time.Hour
	}
	if o.PushLimit == 0 {
		o.PushLimit = 11 * time.Minute
	}
	sv := &Service{o: o, log: o.Log, data: st, synced: map[string]string{}, fetching: map[string]*flight{}, ruleNote: map[string]string{}, kick: make(chan struct{}, 1),
		grants: map[string]*grant{}, windows: map[string]time.Time{}, pushLocks: map[string]chan struct{}{}, refusedNoted: map[string]bool{}}
	sv.runCtx, sv.stop = context.WithCancel(context.Background())
	sv.recoverPushes()
	return sv, nil
}

func (s *Service) plugins() Plugins {
	if s.o.Plugins == nil {
		return nil
	}
	return s.o.Plugins()
}

func key(env, name string) string { return env + "/" + name }

// Start runs the loop: it makes the egress rules, and fetches the remotes that are due. It ends with ctx, or with Stop.
func (s *Service) Start(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	prev := s.stop // (the context New made: Stop ends it too)
	ctx, cancel := context.WithCancel(ctx)
	s.stop = func() { prev(); cancel() }
	s.runCtx = ctx
	s.spawnLocked(func() { s.loop(ctx) })
}

// Stop ends the loop and the pushes and fetches that go, and returns when they have ended: what they write to the folder is written by then. Nothing starts
// after it. It is safe to call more than once.
func (s *Service) Stop() {
	s.mu.Lock()
	s.closed = true
	s.stop()
	s.mu.Unlock()
	s.wg.Wait()
}

// spawnLocked runs f in a goroutine that Stop waits for (and does nothing once Stop was called). It says whether f runs.
func (s *Service) spawnLocked(f func()) bool {
	if s.closed {
		return false
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		f()
	}()
	return true
}

func (s *Service) poke() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

func (s *Service) loop(ctx context.Context) {
	var changed <-chan struct{}
	var cancel func()
	defer func() {
		if cancel != nil {
			cancel()
		}
	}()
	tick := time.NewTicker(s.o.Poll)
	defer tick.Stop()
	for {
		if changed == nil {
			if p := s.plugins(); p != nil {
				changed, cancel = p.Subscribe()
			}
		}
		s.Reconcile(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-changed:
		case <-s.kick:
		}
	}
}

// Reconcile makes the rule of every remote, and starts the fetches that are due.
func (s *Service) Reconcile(ctx context.Context) {
	s.mu.Lock()
	var due [][2]string
	now := s.o.Now()
	for env, es := range s.data.Envs {
		for name, r := range es.Remotes {
			s.syncRuleLocked(env, name, r, nil)
			if r.Spec.Fetch != nil && r.Spec.Fetch.Enabled && s.ruleInForceLocked(env, name) && s.ready(env) == "" {
				every := time.Duration(r.Spec.Fetch.EverySeconds) * time.Second
				if every == 0 {
					every = time.Hour
				}
				if r.LastFetch == nil || now.Sub(r.LastFetch.At) >= every {
					if s.fetching[key(env, name)] == nil {
						due = append(due, [2]string{env, name})
					}
				}
			}
		}
	}
	s.expirePushesLocked()
	for _, d := range due {
		s.spawnLocked(func() {
			if _, err := s.fetch(ctx, d[0], d[1], "daemon"); err != nil {
				s.log.Debug("gossip: a scheduled fetch did not run", "environment", d[0], "remote", d[1], "error", err)
			}
		})
	}
	s.mu.Unlock()
}

// ---- the egress rule ----

func ownerOf(name string) string { return owner + name }

// ready says why the plugin can't reach anything now ("" when it can): it is off, it has not accepted the daemon's rules, it is not running, or its proxy is not attached.
func (s *Service) ready(env string) string {
	p := s.plugins()
	if p == nil {
		return "the plugin service has not started"
	}
	on, state, reason := p.State(env, Plugin)
	switch {
	case !on:
		return "the Gossip plugin is off in this environment"
	case !p.Granted(env, Plugin, api.PermissionEgress+":"+api.PluginEgressDaemon):
		return "the permission egress:daemon of the Gossip plugin was not accepted: turn the plugin on again and accept it"
	case state != api.PluginRunning:
		if reason != "" {
			return "the Gossip plugin is " + state + ": " + reason
		}
		return "the Gossip plugin is " + state
	}
	if s.o.Egress != nil {
		if ok, why := s.o.Egress.Attached(env, Plugin); !ok {
			return "the plugin's way out is not attached yet: " + why
		}
	}
	return ""
}

// enabled says whether the plugin is on and has accepted the daemon's rules: then its rules are made (the plugin need not be running for them).
func (s *Service) enabled(env string) bool {
	p := s.plugins()
	if p == nil {
		return false
	}
	on, _, _ := p.State(env, Plugin)
	return on && p.Granted(env, Plugin, api.PermissionEgress+":"+api.PluginEgressDaemon)
}

func (s *Service) ruleInForceLocked(env, name string) bool {
	if s.o.Egress == nil {
		return false
	}
	_, state, ok := s.o.Egress.DaemonRuleOf(env, Plugin, ownerOf(name))
	return ok && state == ""
}

// ruleOf is the rule the daemon makes for a remote: its host and port, and for one that has a credential an inspected connection that lets Git's read through
// (`info/refs?service=git-upload-pack` and `git-upload-pack`) and nothing of a push. While a push is going (push is true: its window is open) the rule also
// carries the push's two requests (`info/refs?service=git-receive-pack` and `git-receive-pack`), and no longer than that.
func ruleOf(r *remote, push bool) (plugin.EgressDaemonRule, string) {
	host, port, path, _ := api.ParseGossipRemoteURL(r.Spec.URL)
	d := plugin.EgressDaemonRule{Host: host, Ports: []int{port}}
	if r.Credential.Set {
		d.Inspect = true
		d.Methods = []string{"GET", "POST"}
		d.PathPrefixes = []string{path + "/info/refs", path + "/git-upload-pack"}
		d.Queries = []string{"service=git-upload-pack"}
		if push {
			d.PathPrefixes = append(d.PathPrefixes, path+"/git-receive-pack")
			d.Queries = append(d.Queries, "service=git-receive-pack")
		}
	}
	return d, fmt.Sprintf("%s:%d%s inspect=%v push=%v", host, port, path, d.Inspect, push && d.Inspect)
}

// syncRuleLocked makes the remote's rule (or takes it away when the plugin can't have it). values is what the rule's header is set to: nil keeps it, an empty map
// removes it. s.mu is held.
func (s *Service) syncRuleLocked(env, name string, r *remote, values map[string]string) {
	if s.o.Egress == nil {
		return
	}
	k := key(env, name)
	if !s.enabled(env) {
		s.ruleNote[k] = s.readyNote(env)
		delete(s.synced, k)
		return
	}
	if r.Credential.Set && values == nil && !s.o.Egress.DaemonHasValues(env, Plugin, ownerOf(name)) {
		// The rule lost its header (the plugin's data was deleted, and its rules with it): the credential is not held any more, and the remote says so.
		r.Credential = api.GossipCredential{Kind: api.GossipCredNone}
		s.note(env, "remote_credential_lost", name, "daemon", api.OutcomeFailed, "the credential is not held any more (the rule that carried it was removed)")
		s.saveLocked()
	}
	rule, sig := ruleOf(r, s.windowOpenLocked(k))
	_, _, have := s.o.Egress.DaemonRuleOf(env, Plugin, ownerOf(name))
	if values == nil && have && s.synced[k] == sig {
		return
	}
	probs := s.o.Egress.SyncDaemon(env, Plugin, ownerOf(name), "gossip remote "+name, "Gossip remote "+name, []plugin.EgressDaemonRule{withValues(rule, values)})
	if len(probs) > 0 {
		s.ruleNote[k] = probs[0].Error()
		delete(s.synced, k)
		return
	}
	delete(s.ruleNote, k)
	s.synced[k] = sig
}

func withValues(r plugin.EgressDaemonRule, v map[string]string) plugin.EgressDaemonRule {
	r.Values = v
	return r
}

func (s *Service) readyNote(env string) string {
	if why := s.ready(env); why != "" {
		return why
	}
	return ""
}

// ---- state ----

func (s *Service) envLocked(env string, create bool) *envState {
	es := s.data.Envs[env]
	if es == nil && create {
		es = &envState{Remotes: map[string]*remote{}}
		s.data.Envs[env] = es
	}
	return es
}

func (s *Service) saveLocked() {
	if err := s.data.save(s.o.Dir); err != nil {
		s.log.Warn("gossip: the remotes could not be saved", "error", err)
	}
}

func (s *Service) note(env, action, subject, by, outcome, detail string) {
	if s.o.Changes == nil {
		return
	}
	s.o.Changes.Add(api.ChangeEntry{Time: s.o.Now().UTC(), Environment: env, Kind: api.ChangePlugin, Action: action, Subject: Plugin + " " + subject, By: by, Outcome: outcome, Detail: changelog.Clean(detail, 300)})
}

// ---- the views ----

func (s *Service) viewLocked(env, name string, r *remote) api.GossipRemote {
	host, port, _, _ := api.ParseGossipRemoteURL(r.Spec.URL)
	fetch := api.GossipFetchSettings{}
	if r.Spec.Fetch != nil {
		fetch = *r.Spec.Fetch
	}
	if fetch.Enabled && fetch.EverySeconds == 0 {
		fetch.EverySeconds = 3600
	}
	v := api.GossipRemote{Name: api.Name(name), URL: r.Spec.URL, Host: host, Port: port, Credential: r.Credential, Fetch: fetch, Push: slices.Clone(r.Spec.Push), Source: r.Source,
		Committer: r.Spec.Committer, CreatedAt: r.CreatedAt, Namespace: "refs/gossip/" + api.GossipUpstreamNamespace + "/refs/heads/" + name + "/"}
	if v.Push == nil {
		v.Push = []api.GossipPushRule{}
	}
	if v.Credential.Kind == "" {
		v.Credential.Kind = api.GossipCredNone
	}
	if lf := r.LastFetch; lf != nil {
		c := *lf
		v.LastFetch = &c
	}
	if s.o.Egress != nil {
		if id, state, ok := s.o.Egress.DaemonRuleOf(env, Plugin, ownerOf(name)); ok {
			v.Rule = &api.GossipRemoteRule{ID: id, Host: host, Port: port, State: state, Inspect: r.Credential.Set, FetchOnly: r.Credential.Set && !s.windowOpenLocked(key(env, name))}
		} else if note := s.ruleNote[key(env, name)]; note != "" {
			v.Rule = &api.GossipRemoteRule{Host: host, Port: port, State: "not_made: " + changelog.Clean(note, 200)}
		}
	}
	return v
}

// proposalsLocked are the Vagrantfile's remotes that are not in force: new ones, and changes that are not clearly narrower (or that touch a remote a person made).
func (s *Service) proposalsLocked(es *envState) []api.GossipRemoteProposal {
	out := []api.GossipRemoteProposal{}
	if es == nil {
		return out
	}
	for _, p := range es.Proposed {
		name := string(p.Name)
		d := gossippolicy.Digest(p)
		pr := api.GossipRemoteProposal{Name: p.Name, URL: p.URL, Push: slices.Clone(p.Push), Digest: d, State: api.GossipProposalPending}
		if p.Fetch != nil {
			pr.Fetch = *p.Fetch
		}
		if pr.Push == nil {
			pr.Push = []api.GossipPushRule{}
		}
		if r := es.Remotes[name]; r == nil {
			pr.Change = api.GossipChangeNew
		} else {
			change, why := gossippolicy.Compare(r.Spec, p)
			if change == api.GossipChangeSame || change == api.GossipChangeTighter && r.Source == sourceV {
				continue
			}
			pr.Change, pr.Changes = change, why
		}
		if es.Declined[name] == d {
			pr.State = api.GossipProposalDeclined
		}
		out = append(out, pr)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// List is GET .../gossip/remotes.
func (s *Service) List(env string) api.GossipRemotes {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := api.GossipRemotes{Remotes: []api.GossipRemote{}, Proposals: []api.GossipRemoteProposal{}}
	es := s.data.Envs[env]
	if es != nil {
		names := make([]string, 0, len(es.Remotes))
		for n := range es.Remotes {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			out.Remotes = append(out.Remotes, s.viewLocked(env, n, es.Remotes[n]))
		}
		out.Proposals = s.proposalsLocked(es)
	}
	out.Egress = s.ready(env)
	return out
}

// Get is GET .../remotes/{name}.
func (s *Service) Get(env, name string) (api.GossipRemote, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.remoteLocked(env, name)
	if r == nil {
		return api.GossipRemote{}, notFound("no remote " + name + " in this environment")
	}
	return s.viewLocked(env, name, r), nil
}

func (s *Service) remoteLocked(env, name string) *remote {
	if es := s.data.Envs[env]; es != nil {
		return es.Remotes[name]
	}
	return nil
}

// ---- changes by a person ----

func errorsOf(fe api.FieldErrors) *Error {
	if len(fe) == 0 {
		return nil
	}
	return invalid(fe[0].Pointer, fe[0].Reason)
}

// normalFetch fills the default of a fetch that is on.
func normalFetch(f *api.GossipFetchSettings) *api.GossipFetchSettings {
	if f == nil {
		return &api.GossipFetchSettings{}
	}
	c := *f
	if c.Enabled && c.EverySeconds == 0 {
		c.EverySeconds = 3600
	}
	return &c
}

// Add is POST .../remotes.
func (s *Service) Add(env string, spec api.GossipRemoteSpec, by string) (api.GossipRemote, error) {
	if fe := api.GossipRemoteErrors("", spec); len(fe) > 0 {
		return api.GossipRemote{}, errorsOf(fe)
	}
	name := string(spec.Name)
	if api.GossipRemoteNameTaken(name) {
		return api.GossipRemote{}, invalid("/name", name+" is not a name a remote may have (it is a namespace or a part of the routes)")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	es := s.envLocked(env, true)
	for n := range es.Remotes {
		if strings.EqualFold(n, name) {
			return api.GossipRemote{}, conflict(api.CodeGossipRemoteExists, "a remote named "+n+" exists")
		}
	}
	if len(es.Remotes) >= api.MaxGossipRemotes {
		return api.GossipRemote{}, invalid("/name", fmt.Sprintf("at most %d remotes", api.MaxGossipRemotes))
	}
	spec.Fetch = normalFetch(spec.Fetch)
	r := &remote{Spec: spec, Credential: api.GossipCredential{Kind: api.GossipCredNone}, Source: sourceP, CreatedAt: s.o.Now().UTC()}
	es.Remotes[name] = r
	delete(es.Declined, name)
	s.saveLocked()
	s.note(env, "remote_add", name, by, api.OutcomeOK, "a remote at "+spec.URL)
	s.syncRuleLocked(env, name, r, nil)
	s.poke()
	return s.viewLocked(env, name, r), nil
}

// Update is PUT .../remotes/{name}: the address, the fetch settings and the push policy are replaced; a credential does not follow another host.
func (s *Service) Update(env, name string, u api.GossipRemoteUpdate, by string) (api.GossipRemote, error) {
	spec := api.GossipRemoteSpec{Name: api.Name(name), URL: u.URL, Fetch: u.Fetch, Push: u.Push, Committer: u.Committer}
	if fe := api.GossipRemoteErrors("", spec); len(fe) > 0 {
		return api.GossipRemote{}, errorsOf(fe)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.remoteLocked(env, name)
	if r == nil {
		return api.GossipRemote{}, notFound("no remote " + name + " in this environment")
	}
	s.applyLocked(env, name, r, spec, by, "remote_change")
	r.Source = sourceP
	s.saveLocked()
	s.poke()
	return s.viewLocked(env, name, r), nil
}

// applyLocked sets a remote's spec. A credential belongs to a host and a port: when either changes the credential is gone, and the rule's header with it.
func (s *Service) applyLocked(env, name string, r *remote, spec api.GossipRemoteSpec, by, action string) {
	oldHost, oldPort, _, _ := api.ParseGossipRemoteURL(r.Spec.URL)
	newHost, newPort, _, _ := api.ParseGossipRemoteURL(spec.URL)
	spec.Fetch = normalFetch(spec.Fetch)
	var values map[string]string
	detail := "address " + spec.URL
	if oldHost != newHost || oldPort != newPort {
		if r.Credential.Set {
			values = map[string]string{}
			detail += "; the credential was removed (it is for " + oldHost + ")"
		}
		r.Credential = api.GossipCredential{Kind: api.GossipCredNone}
		r.LastFetch = nil
	}
	r.Spec = spec
	s.note(env, action, name, by, api.OutcomeOK, detail)
	delete(s.synced, key(env, name))
	s.syncRuleLocked(env, name, r, values)
}

// Remove is DELETE .../remotes/{name}: the remote, its credential, its rule, and what it fetched.
func (s *Service) Remove(ctx context.Context, env, name, by string) error {
	s.mu.Lock()
	r := s.remoteLocked(env, name)
	if r == nil {
		s.mu.Unlock()
		return notFound("no remote " + name + " in this environment")
	}
	s.endCardsLocked(env, name)
	delete(s.data.Envs[env].Remotes, name)
	delete(s.synced, key(env, name))
	delete(s.ruleNote, key(env, name))
	s.saveLocked()
	if s.o.Egress != nil {
		s.o.Egress.DropDaemon(env, Plugin, ownerOf(name), "Gossip remote "+name)
	}
	s.note(env, "remote_remove", name, by, api.OutcomeOK, "the remote and its credential were removed")
	s.mu.Unlock()
	// What it fetched goes too (the plugin may be off: then the refs are what a person deletes with the plugin's data).
	if s.ready(env) == "" {
		body, _ := json.Marshal(map[string]string{"remote": name})
		_, _ = s.call(ctx, env, "POST", "/v1/forget", string(body))
	}
	return nil
}

// secretOK says whether a secret can be a header's value: printable ASCII with no space.
func secretOK(sec string) bool {
	for i := 0; i < len(sec); i++ {
		if sec[i] < 0x21 || sec[i] > 0x7e {
			return false
		}
	}
	return sec != ""
}

// SetCredential is PUT .../remotes/{name}/credential. The secret goes to the egress service's secrets and nowhere else: not to the store, the log, the change log, an answer.
func (s *Service) SetCredential(env, name string, req api.GossipCredentialRequest, by string) (api.GossipRemote, error) {
	if req.Kind != api.GossipCredBasic && req.Kind != api.GossipCredBearer {
		return api.GossipRemote{}, invalid("/kind", "basic or bearer")
	}
	if !secretOK(req.Secret) || len(req.Secret) > api.MaxGossipSecretBytes {
		return api.GossipRemote{}, invalid("/secret", "a token is printable characters with no space (at most 4096)")
	}
	if req.Kind == api.GossipCredBearer && req.User != "" {
		return api.GossipRemote{}, invalid("/user", "a bearer token has no user name")
	}
	for i := 0; i < len(req.User); i++ {
		if req.User[i] < 0x20 || req.User[i] > 0x7e || req.User[i] == ':' {
			return api.GossipRemote{}, invalid("/user", "a user name is printable characters with no colon")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.remoteLocked(env, name)
	if r == nil {
		return api.GossipRemote{}, notFound("no remote " + name + " in this environment")
	}
	if p := s.plugins(); p == nil {
		return api.GossipRemote{}, conflict(api.CodePluginOff, "the plugin service has not started")
	} else if on, state, _ := p.State(env, certsOf); !on || state != api.PluginRunning {
		return api.GossipRemote{}, conflict(api.CodePluginOff, "a credential is added to the request on a connection the host inspects, which needs the certs plugin: turn it on first")
	}
	if !s.enabled(env) {
		return api.GossipRemote{}, conflict(api.CodePluginOff, s.readyNote(env))
	}
	user := req.User
	var value string
	if req.Kind == api.GossipCredBasic {
		if user == "" {
			user = "git"
		}
		value = "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+req.Secret))
	} else {
		value = "Bearer " + req.Secret
	}
	r.Credential = api.GossipCredential{Kind: req.Kind, User: user, Set: true}
	if req.Kind == api.GossipCredBearer {
		r.Credential.User = ""
	}
	delete(s.synced, key(env, name))
	s.syncRuleLocked(env, name, r, map[string]string{header: value})
	if note := s.ruleNote[key(env, name)]; note != "" {
		r.Credential = api.GossipCredential{Kind: api.GossipCredNone}
		return api.GossipRemote{}, conflict(api.CodePluginDown, "the credential was not kept: "+note)
	}
	s.saveLocked()
	s.note(env, "remote_credential_set", name, by, api.OutcomeOK, "a "+req.Kind+" credential for "+r.Spec.URL+" (the value is held by the daemon and shown nowhere)")
	s.poke()
	return s.viewLocked(env, name, r), nil
}

// ClearCredential is DELETE .../remotes/{name}/credential.
func (s *Service) ClearCredential(env, name, by string) (api.GossipRemote, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.remoteLocked(env, name)
	if r == nil {
		return api.GossipRemote{}, notFound("no remote " + name + " in this environment")
	}
	if r.Credential.Set {
		r.Credential = api.GossipCredential{Kind: api.GossipCredNone}
		delete(s.synced, key(env, name))
		s.syncRuleLocked(env, name, r, map[string]string{})
		s.saveLocked()
		s.note(env, "remote_credential_clear", name, by, api.OutcomeOK, "the credential was removed")
	}
	return s.viewLocked(env, name, r), nil
}

// Policy is POST .../remotes/{name}/policy: what the remote's push policy says of a push (a dry run: nothing is pushed).
func (s *Service) Policy(env, name string, q api.GossipPolicyQuery) (api.GossipPolicyDecision, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.remoteLocked(env, name)
	if r == nil {
		return api.GossipPolicyDecision{}, notFound("no remote " + name + " in this environment")
	}
	if !api.ValidName(q.Machine) {
		return api.GossipPolicyDecision{}, invalid("/machine", "a machine's name")
	}
	return gossippolicy.Decide(r.Spec.Push, gossippolicy.Push{Machine: q.Machine, Ref: q.Ref, To: q.To, Kind: q.Kind, Labels: q.Labels, Commits: q.Commits, Files: q.Files, Bytes: q.Bytes,
		FastForward: q.FastForward, Flagged: q.Flagged, Recent: q.Recent}), nil
}

// ---- the Vagrantfile's proposals ----

// Confirm is POST .../remotes/proposals/{name}: a person applies exactly the proposal they saw.
func (s *Service) Confirm(env, name, digest, by string) (api.GossipRemote, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	es := s.data.Envs[env]
	var prop *api.GossipRemoteSpec
	if es != nil {
		for i := range es.Proposed {
			if string(es.Proposed[i].Name) == name {
				prop = &es.Proposed[i]
			}
		}
	}
	if prop == nil {
		return api.GossipRemote{}, notFound("the Vagrantfile of this environment proposes no remote " + name)
	}
	if d := gossippolicy.Digest(*prop); d != digest {
		return api.GossipRemote{}, conflict(api.CodeGossipProposalChanged, "the proposal is not the one you saw (the Vagrantfile changed): read it again")
	}
	r := es.Remotes[name]
	spec := *prop
	spec.Push = slices.Clone(prop.Push)
	if r == nil {
		spec.Fetch = normalFetch(spec.Fetch)
		r = &remote{Spec: spec, Credential: api.GossipCredential{Kind: api.GossipCredNone}, Source: sourceV, CreatedAt: s.o.Now().UTC()}
		es.Remotes[name] = r
		s.note(env, "remote_confirm", name, by, api.OutcomeOK, "a remote at "+spec.URL+" from the Vagrantfile")
		s.syncRuleLocked(env, name, r, nil)
	} else {
		spec.Committer = r.Spec.Committer // (a proposal has none: who the commits go out as is the person's)
		s.applyLocked(env, name, r, spec, by, "remote_confirm")
		r.Source = sourceV
	}
	delete(es.Declined, name)
	s.saveLocked()
	s.poke()
	return s.viewLocked(env, name, r), nil
}

// Decline is DELETE .../remotes/proposals/{name}: the proposal is turned down, and is not offered again while the Vagrantfile says the same.
func (s *Service) Decline(env, name, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	es := s.data.Envs[env]
	if es != nil {
		for _, p := range es.Proposed {
			if string(p.Name) == name {
				if es.Declined == nil {
					es.Declined = map[string]string{}
				}
				es.Declined[name] = gossippolicy.Digest(p)
				s.saveLocked()
				s.note(env, "remote_decline", name, by, api.OutcomeOK, "the Vagrantfile's proposal was turned down")
				return nil
			}
		}
	}
	return notFound("the Vagrantfile of this environment proposes no remote " + name)
}

// SyncSpec is told the spec of an environment that was accepted: its `gossip.remotes` are proposals (nothing of them is in force), and one that is clearly narrower
// than the Vagrantfile's own remote that a person confirmed is applied and logged.
func (s *Service) SyncSpec(_ context.Context, env string, spec *api.EnvironmentSpec) {
	var proposed []api.GossipRemoteSpec
	if spec != nil && spec.Gossip != nil {
		proposed = spec.Gossip.Remotes
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	es := s.data.Envs[env]
	if es == nil && len(proposed) == 0 {
		return
	}
	es = s.envLocked(env, true)
	es.Proposed = nil
	listed := map[string]string{}
	for _, p := range proposed {
		p.Push = slices.Clone(p.Push)
		es.Proposed = append(es.Proposed, p)
		listed[string(p.Name)] = gossippolicy.Digest(p)
		r := es.Remotes[string(p.Name)]
		if r == nil || r.Source != sourceV {
			continue
		}
		if change, why := gossippolicy.Compare(r.Spec, p); change == api.GossipChangeTighter {
			p.Committer = r.Spec.Committer
			s.applyLocked(env, string(p.Name), r, p, "vagrantfile", "remote_tighten")
			s.note(env, "remote_tighten", string(p.Name), "vagrantfile", api.OutcomeOK, strings.Join(why, "; "))
		}
	}
	for n, d := range es.Declined {
		if listed[n] != d {
			delete(es.Declined, n)
		}
	}
	s.saveLocked()
	s.poke()
}

// MachineGone does nothing: a remote is the environment's.
func (s *Service) MachineGone(string, string) {}

// Name is the service's name in the hub.
func (s *Service) Name() string { return Name }

// EnvironmentGone drops everything of the environment: its remotes, their credentials and their rules.
func (s *Service) EnvironmentGone(env string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	es := s.data.Envs[env]
	if es == nil {
		return
	}
	for id := range s.grants {
		if strings.HasPrefix(id, env+"/") {
			delete(s.grants, id)
		}
	}
	for n := range es.Remotes {
		if s.o.Egress != nil {
			s.o.Egress.DropDaemon(env, Plugin, ownerOf(n), "Gossip remote "+n)
		}
		delete(s.windows, key(env, n))
		delete(s.synced, key(env, n))
		delete(s.ruleNote, key(env, n))
	}
	delete(s.data.Envs, env)
	s.saveLocked()
}

// ---- fetch ----

func (s *Service) call(ctx context.Context, env, method, path, body string) (api.PluginCallResult, error) {
	p := s.plugins()
	if p == nil {
		return api.PluginCallResult{}, conflict(api.CodePluginOff, "the plugin service has not started")
	}
	res, err := p.Call(ctx, env, Plugin, plugin.Caller{Kind: api.PluginCallerDaemon}, api.PluginCallRequest{Method: method, Path: path, Body: body})
	if err != nil {
		var ref *plugin.Refusal
		switch {
		case errors.Is(err, plugin.ErrNotEnabled), errors.Is(err, plugin.ErrUnknown):
			return res, conflict(api.CodePluginOff, "the Gossip plugin is off in this environment")
		case errors.As(err, &ref):
			return res, conflict(api.CodePluginDown, "the Gossip plugin: "+ref.Message)
		}
		return res, err
	}
	return res, nil
}

type fetchAnswer struct {
	Running bool      `json:"running"`
	OK      bool      `json:"ok"`
	Error   string    `json:"error"`
	Refs    int       `json:"refs"`
	At      time.Time `json:"at"`
}

// Fetch is POST .../remotes/{name}/fetch: it asks the plugin to fetch the remote now and waits for the end. A person who asks while a fetch goes joins it.
func (s *Service) Fetch(ctx context.Context, env, name, by string) (api.GossipFetchResult, error) {
	f, err := s.fetch(ctx, env, name, by)
	if err != nil {
		return api.GossipFetchResult{}, err
	}
	return api.GossipFetchResult{Remote: api.Name(name), Fetch: f, Refs: s.refsOf(ctx, env, name)}, nil
}

func (s *Service) fetch(ctx context.Context, env, name, by string) (api.GossipFetched, error) {
	k := key(env, name)
	s.mu.Lock()
	r := s.remoteLocked(env, name)
	if r == nil {
		s.mu.Unlock()
		return api.GossipFetched{}, notFound("no remote " + name + " in this environment")
	}
	if fl := s.fetching[k]; fl != nil {
		s.mu.Unlock()
		select {
		case <-fl.done:
			return fl.res, nil
		case <-ctx.Done():
			return api.GossipFetched{}, ctx.Err()
		}
	}
	if why := s.ready(env); why != "" {
		s.mu.Unlock()
		code := api.CodePluginDown
		if !s.enabled(env) {
			code = api.CodePluginOff
		}
		return api.GossipFetched{}, conflict(code, why)
	}
	s.syncRuleLocked(env, name, r, nil)
	if !s.ruleInForceLocked(env, name) {
		note := s.ruleNote[k]
		if note == "" {
			note = "the egress rule of the remote is not in force"
			if _, st, ok := s.o.Egress.DaemonRuleOf(env, Plugin, ownerOf(name)); ok && st != "" {
				note += ": " + st
			}
		}
		s.mu.Unlock()
		return api.GossipFetched{}, conflict(api.CodePluginDown, note)
	}
	inspected := r.Credential.Set
	fl := &flight{done: make(chan struct{})}
	s.fetching[k] = fl
	rawURL := r.Spec.URL
	s.mu.Unlock()

	var res api.GossipFetched
	if why := s.waitInspection(ctx, env, inspected); why != "" {
		// (the plugin's container takes a moment to trust the CA of the environment after the credential is set: a fetch before that would fail in Git with a certificate error)
		res = api.GossipFetched{At: s.o.Now().UTC(), Error: changelog.Clean(why, 300), By: by}
	} else {
		res = s.runFetch(ctx, env, name, rawURL, by)
	}

	s.mu.Lock()
	fl.res = res
	delete(s.fetching, k)
	close(fl.done)
	if r := s.remoteLocked(env, name); r != nil {
		c := res
		r.LastFetch = &c
		s.saveLocked()
	}
	s.mu.Unlock()
	outcome := api.OutcomeOK
	detail := fmt.Sprintf("%d refs", res.Refs)
	if !res.OK {
		outcome, detail = api.OutcomeFailed, res.Error
	}
	s.note(env, "remote_fetch", name, by, outcome, detail)
	return res, nil
}

func (s *Service) runFetch(ctx context.Context, env, name, rawURL, by string) api.GossipFetched {
	fail := func(why string) api.GossipFetched {
		return api.GossipFetched{At: s.o.Now().UTC(), OK: false, Error: changelog.Clean(why, 300), By: by}
	}
	body, _ := json.Marshal(map[string]string{"remote": name, "url": rawURL})
	res, err := s.call(ctx, env, "POST", fetchEnd, string(body))
	deadline := s.o.Now().Add(s.o.FetchLimit)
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
		var a fetchAnswer
		if err := json.Unmarshal([]byte(res.Body), &a); err != nil {
			return fail("the plugin's answer can't be read")
		}
		if !a.Running {
			if !a.OK {
				return fail(a.Error)
			}
			return api.GossipFetched{At: s.o.Now().UTC(), OK: true, Refs: a.Refs, By: by}
		}
		if s.o.Now().After(deadline) {
			return fail("the fetch is still going after " + s.o.FetchLimit.String() + ": it goes on in the plugin and its end is seen at the next one")
		}
		select {
		case <-ctx.Done():
			return fail("the wait for the fetch was ended")
		case <-time.After(s.o.FetchPoll):
		}
		res, err = s.call(ctx, env, "GET", fetchEnd+"?remote="+url.QueryEscape(name), "")
	}
}

// refsOf lists the refs the remote has in the repository (what the plugin's status says of the upstream's namespace).
func (s *Service) refsOf(ctx context.Context, env, name string) []api.GossipRef {
	out := []api.GossipRef{}
	res, err := s.call(ctx, env, "GET", "/v1/status", "")
	if err != nil || res.Status != http.StatusOK {
		return out
	}
	var st api.GossipStatus
	if json.Unmarshal([]byte(res.Body), &st) != nil {
		return out
	}
	for _, m := range st.Machines {
		if m.Machine != api.GossipUpstreamNamespace {
			continue
		}
		for _, r := range m.Refs {
			if strings.HasPrefix(r.Ref, "refs/heads/"+name+"/") || strings.HasPrefix(r.Ref, "refs/tags/"+name+"/") {
				out = append(out, r)
			}
		}
	}
	return out
}

// waitInspection waits (a little) until the plugin's container trusts the environment's CA, when the remote's connection is inspected. It says why not when it does not.
func (s *Service) waitInspection(ctx context.Context, env string, inspected bool) string {
	if !inspected || s.o.Egress == nil {
		return ""
	}
	deadline := s.o.Now().Add(20 * time.Second)
	for {
		ok, why := s.o.Egress.Inspecting(env, Plugin)
		if ok {
			return ""
		}
		if s.o.Now().After(deadline) {
			return "the plugin's container does not trust the environment's CA yet (" + why + "): the remote's token is added on an inspected connection"
		}
		s.o.Egress.Kick()
		select {
		case <-ctx.Done():
			return "the wait for the plugin was ended"
		case <-time.After(200 * time.Millisecond):
		}
	}
}
