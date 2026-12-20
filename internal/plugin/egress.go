package plugin

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
)

// A plugin's way out (.agents/docs/design/plugin-egress.md): the plugin's container has no network card, and a plugin whose manifest lists `egress` entries
// is a subject of the egress service (`plugin:<name>` in the person's environment): the guest agent in its container listens on its loopback, the daemon
// judges what goes through. This file is the plugin service's side: what it tells the egress service, the proxy it puts in the job's environment, the
// check of the proxy's health.

// EgressDeclared is what a plugin's manifest asks to reach (the egress service keeps it).
type EgressDeclared struct {
	// Entries are `host:port` as the manifest has them.
	Entries []string
	// Daemon: the manifest has `egress:daemon`.
	Daemon     bool
	ThirdParty bool
}

// EgressDaemonRule is a rule that the daemon makes for a plugin's feature (a Gossip remote's host).
type EgressDaemonRule struct {
	Host         string
	Ports        []int
	Inspect      bool
	Methods      []string
	PathPrefixes []string
	// Queries are the query strings a request may carry (exact; see egress.Rule.Queries): Gossip's rule says `service=git-upload-pack`, so that the discovery of a
	// push, which shares its path with a fetch's, is refused until a push is let through.
	Queries []string
	// Values are the headers the host adds and their values (the daemon holds them in egress-secrets.json only); nil keeps what the rule has.
	Values map[string]string
}

// Egress is what the plugin service needs of the egress service (internal/egress, through the daemon). nil: no plugin has a way out.
type Egress interface {
	// SetDeclared says what the plugin's manifest asks for (idempotent).
	SetDeclared(env, plugin string, d EgressDeclared)
	// ClearDeclared takes what the manifest asked for away (the plugin was turned off): the plugin's rules are kept, and are in force again when it is on and asks.
	ClearDeclared(env, plugin string)
	// Forget removes everything of the plugin's way out: rules, questions (its data was deleted, or the plugin is gone).
	Forget(env, plugin string)
	// Attached says whether the plugin's proxy is attached, and why not.
	Attached(env, plugin string) (ok bool, why string)
	// Kick has the egress service look at its subjects at once.
	Kick()
	// SyncDaemon gives the plugin the rules the daemon makes for one owner (`remote:origin`), as a set; label is what the rule's `created_by` says.
	SyncDaemon(env, plugin, owner, label, what string, rules []EgressDaemonRule) []error
	// Inspecting says whether the plugin's container trusts the environment's CA (a connection that is inspected is verified by Git there), and why not.
	Inspecting(env, plugin string) (ok bool, why string)
	// DaemonRuleOf is the first rule of an owner: its id and why it is not in force ("" when it is).
	DaemonRuleOf(env, plugin, owner string) (id, state string, ok bool)
	// DaemonHasValues says whether the rules of an owner have all the header values they name.
	DaemonHasValues(env, plugin, owner string) bool
	// DropDaemon removes the rules of one owner.
	DropDaemon(env, plugin, owner, what string)
}

// EgressSubject is a plugin that has a way out: the egress service lists it as a machine of the environment with its container as the machine.
type EgressSubject struct {
	Env, Plugin string
}

// hasEgress says whether a plugin has a way out of its own at all: a first-party manifest that lists egress entries, and a person who accepted them.
func (s *Service) hasEgressLocked(r *rt) bool {
	if s.o.Egress == nil || len(r.m.Egress) == 0 || r.p.Package != nil {
		return false
	}
	for _, e := range r.m.Egress {
		if !s.grantedLocked(r.env, r.m.Name, api.PermissionEgress+":"+e) {
			return false
		}
	}
	return true
}

func (s *Service) hasEgress(r *rt) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hasEgressLocked(r)
}

// EgressSubjects lists the plugins that have a way out: the egress service's machines of this kind.
func (s *Service) EgressSubjects() []EgressSubject {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []EgressSubject
	for _, r := range s.rts {
		if s.hasEgressLocked(r) {
			out = append(out, EgressSubject{Env: r.env, Plugin: r.m.Name})
		}
	}
	slices.SortFunc(out, func(a, b EgressSubject) int { return strings.Compare(a.Env+"/"+a.Plugin, b.Env+"/"+b.Plugin) })
	return out
}

// declaredOf is what the manifest asks for.
func declaredOf(r *rt) EgressDeclared {
	d := EgressDeclared{ThirdParty: r.p.Package != nil}
	for _, e := range r.m.Egress {
		if e == api.PluginEgressDaemon {
			d.Daemon = true
			continue
		}
		d.Entries = append(d.Entries, e)
	}
	return d
}

// syncEgress tells the egress service what the plugin's manifest asks for, and has it look at the container (it listens when the job starts).
func (s *Service) syncEgress(r *rt) {
	if s.o.Egress == nil {
		return
	}
	if s.hasEgress(r) {
		s.o.Egress.SetDeclared(r.env, r.m.Name, declaredOf(r))
	}
}

// proxyEnvOf is what the plugin's job is given for its way out: the proxy of its container's agent. A plugin that has none gets nothing.
func (s *Service) proxyEnvOf(r *rt) map[string]string {
	if !s.hasEgress(r) {
		return nil
	}
	return engine.PluginProxyEnv(engine.PluginProxyPort)
}

// waitEgress holds the start of a plugin's job until its proxy is attached (the job's first connection must find it), for at most a little: a plugin
// whose way out is down starts anyway, and says so in its health (`egress`), since what it does on the network is not what it is up for.
func (s *Service) waitEgress(ctx context.Context, r *rt) {
	if !s.hasEgress(r) {
		return
	}
	s.o.Egress.Kick()
	deadline := time.Now().Add(s.o.EgressWait)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		if ok, _ := s.o.Egress.Attached(r.env, r.m.Name); ok {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// egressCheckName is the name of the daemon's own health check of the plugin's way out; a plugin's report with a check of that name is refused.
const egressCheckName = "egress"

// egressCheck is the daemon's check of the plugin's proxy: attached (ok) or why not (degraded: the plugin runs, what it does on the network does not).
func (s *Service) egressCheck(r *rt) (api.PluginHealthCheck, bool) {
	if !s.hasEgress(r) {
		return api.PluginHealthCheck{}, false
	}
	c := api.PluginHealthCheck{Name: egressCheckName, State: api.PluginHealthOK, Detail: "the proxy of the plugin's container is attached"}
	if ok, why := s.o.Egress.Attached(r.env, r.m.Name); !ok {
		c.State = api.PluginHealthDegraded
		c.Detail = cleanText("the plugin's way out is not attached: "+why, api.MaxHealthDetail)
	}
	return c, true
}

// EgressOf is what a feature of the daemon (Gossip's remotes) reaches the egress service by, for one plugin.
func (s *Service) EgressOf() Egress { return s.o.Egress }

// EgressRuleErrors is for a caller that makes rules: whether the plugin may be given them (it has the subject and `egress:daemon`).
func (s *Service) EgressDaemonAllowed(env, name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.rts[key(env, name)]
	if r == nil || !s.hasEgressLocked(r) {
		return false
	}
	return slices.Contains(r.m.Egress, api.PluginEgressDaemon)
}
