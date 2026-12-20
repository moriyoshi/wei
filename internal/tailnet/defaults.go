package tailnet

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
)

// An environment's default: one set of settings for every machine of it, now and later. EnableAll applies the settings to the
// machines that are there and, when asked, records them as the environment's default. A machine that is made (or made again) in the
// environment afterwards joins by itself: the daemon looks at the environments that have a default every DefaultsEvery (Reconcile).
// What decides whether a machine is new is the instance (Incus's volatile.uuid) that the default has seen under its name, so a machine
// that a person took off the tailnet is left alone, and a machine made again under the same name joins again.

// DefaultsEvery is how often the environments that have a default are looked at for machines that came later.
const DefaultsEvery = 3 * time.Second

func (s *Service) defaultOf(env string) int {
	return slices.IndexFunc(s.defaults, func(d EnvDefault) bool { return d.Env == env })
}

func settingsOf(r api.TailnetRequest) EnvDefault {
	return EnvDefault{IncomingOnly: r.IncomingOnly, DNS: r.WantsDNS(), SSH: r.SSH, FollowRecreate: r.FollowRecreate}
}

func (s *Service) defaultViews() []api.TailnetEnvDefault {
	s.mu.Lock()
	defs := slices.Clone(s.defaults)
	s.mu.Unlock()
	slices.SortFunc(defs, func(a, b EnvDefault) int { return compare(a.Env, b.Env) })
	out := []api.TailnetEnvDefault{}
	for _, d := range defs {
		out = append(out, defaultView(d))
	}
	return out
}

func defaultView(d EnvDefault) api.TailnetEnvDefault {
	v := api.TailnetEnvDefault{Environment: api.Name(d.Env), Settings: api.TailnetSettings{IncomingOnly: d.IncomingOnly, DNS: d.DNS, SSH: d.SSH, FollowRecreate: d.FollowRecreate}}
	if !d.SetAt.IsZero() {
		t := d.SetAt
		v.SetAt = &t
	}
	return v
}

func errorOf(err error) *api.TailnetMemberError {
	var ee *engine.Error
	if errors.As(err, &ee) {
		return &api.TailnetMemberError{Code: ee.Code, Message: ee.Message}
	}
	return &api.TailnetMemberError{Message: err.Error()}
}

// EnableAll puts every machine of the environment on the tailnet with the settings. A machine that can't be done is a result that
// says why; the others are done. With includeFuture the settings are also the environment's default; without it a default that the
// environment has is ended.
func (s *Service) EnableAll(ctx context.Context, env string, req api.TailnetMembersRequest) (api.TailnetMembersResult, error) {
	e, err := s.o.Engine.GetEnvironment(ctx, env)
	if err != nil {
		return api.TailnetMembersResult{}, err
	}
	out := api.TailnetMembersResult{Environment: api.Name(env), Results: []api.TailnetMemberResult{}}
	seen := map[string]string{}
	for _, m := range e.Machines {
		r := api.TailnetMemberResult{Machine: m.Name}
		tm, err := s.Enable(ctx, env, string(m.Name), req.Settings)
		if err != nil {
			r.Error = errorOf(err)
		} else {
			r.OK, r.Member = true, &tm
			if id, err := s.o.Engine.MachineID(ctx, env, string(m.Name)); err == nil {
				seen[string(m.Name)] = id
			}
		}
		out.Results = append(out.Results, r)
	}
	d := settingsOf(req.Settings)
	d.Env = env
	s.mu.Lock()
	next := slices.Clone(s.defaults)
	i := slices.IndexFunc(next, func(x EnvDefault) bool { return x.Env == env })
	switch {
	case req.IncludeFuture:
		d.SetAt, d.Seen = s.o.Now().UTC().Truncate(time.Second), seen
		if i >= 0 {
			next[i] = d
		} else {
			next = append(next, d)
		}
	case i >= 0:
		next = slices.Delete(next, i, i+1)
	}
	if err := save(s.o.Path, s.list, s.envKeys, next); err != nil {
		s.mu.Unlock()
		return out, fmt.Errorf("the choice could not be kept: %w", err)
	}
	s.defaults = next
	var def *api.TailnetEnvDefault
	if req.IncludeFuture {
		v := defaultView(d)
		def = &v
	}
	s.mu.Unlock()
	out.Default = def
	s.o.Log.Info("environment put on the tailnet", "environment", env, "machines", len(out.Results), "default", req.IncludeFuture,
		"incoming_only", d.IncomingOnly, "dns", d.DNS, "ssh", d.SSH, "follow_recreate", d.FollowRecreate)
	s.notify()
	return out, nil
}

// DisableAll takes every member of the environment off the tailnet (also one whose machine is gone) and ends the environment's
// default. The environment itself need not exist any more: its members must still be removable.
func (s *Service) DisableAll(ctx context.Context, env string) (api.TailnetMembersResult, error) {
	out := api.TailnetMembersResult{Environment: api.Name(env), Results: []api.TailnetMemberResult{}}
	s.mu.Lock()
	var names []string
	for _, e := range s.list {
		if e.Env == env {
			names = append(names, e.Machine)
		}
	}
	s.mu.Unlock()
	// The default goes first, so that nothing is put back while the members are taken off.
	if err := s.ClearDefault(ctx, env); err != nil {
		return out, err
	}
	for _, n := range names {
		r := api.TailnetMemberResult{Machine: api.Name(n)}
		if err := s.Disable(ctx, env, n); err != nil {
			r.Error = errorOf(err)
		} else {
			r.OK = true
		}
		out.Results = append(out.Results, r)
	}
	return out, nil
}

// ClearDefault ends the environment's default and leaves its machines as they are. It is not an error that there was none.
func (s *Service) ClearDefault(ctx context.Context, env string) error {
	s.mu.Lock()
	i := s.defaultOf(env)
	if i < 0 {
		s.mu.Unlock()
		return nil
	}
	next := slices.Delete(slices.Clone(s.defaults), i, i+1)
	if err := save(s.o.Path, s.list, s.envKeys, next); err != nil {
		s.mu.Unlock()
		return fmt.Errorf("the choice could not be kept: %w", err)
	}
	s.defaults = next
	s.mu.Unlock()
	s.o.Log.Info("environment no longer puts its later machines on the tailnet", "environment", env)
	s.notify()
	return nil
}

// Reconcile makes members of the machines that came to an environment with a default since the last look: new names, and names
// that were made again. An environment that is gone loses its default.
func (s *Service) Reconcile(ctx context.Context) {
	s.mu.Lock()
	defs := slices.Clone(s.defaults)
	s.mu.Unlock()
	for _, d := range defs {
		e, err := s.o.Engine.GetEnvironment(ctx, d.Env)
		if err != nil {
			var ee *engine.Error
			if errors.As(err, &ee) && ee.Kind == engine.KindNotFound {
				_ = s.ClearDefault(ctx, d.Env)
			}
			continue
		}
		fresh := map[string]string{}
		for _, m := range e.Machines {
			name := string(m.Name)
			if m.State == api.StateNotCreated {
				continue
			}
			id, err := s.o.Engine.MachineID(ctx, d.Env, name)
			if err != nil {
				continue
			}
			if d.Seen[name] == id {
				fresh[name] = id
				continue
			}
			s.mu.Lock()
			i := find(s.list, d.Env, name)
			var member Entry
			if i >= 0 {
				member = s.list[i]
			}
			s.mu.Unlock()
			if i >= 0 && (member.Instance == id || member.FollowRecreate) {
				fresh[name] = id // it is a member already, which is all that the default wants
				continue
			}
			if _, err := s.Enable(ctx, d.Env, name, d.request()); err != nil {
				s.o.Log.Debug("a machine of an environment with a default could not join the tailnet yet", "environment", d.Env, "machine", name, "error", err)
				continue
			}
			s.o.Log.Info("machine joined the tailnet by its environment's default", "environment", d.Env, "machine", name)
			fresh[name] = id
		}
		s.mu.Lock()
		if j := s.defaultOf(d.Env); j >= 0 && !mapsEqual(s.defaults[j].Seen, fresh) {
			next := slices.Clone(s.defaults)
			next[j].Seen = fresh
			if err := save(s.o.Path, s.list, s.envKeys, next); err == nil {
				s.defaults = next
			}
		}
		s.mu.Unlock()
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
