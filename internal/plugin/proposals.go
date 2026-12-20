package plugin

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/moriyoshi/wei/api"
)

// A Vagrantfile can list the plugins it depends on (`config.wei.plugins = ["certs"]`; .agents/docs/design/plugins.md, "Enable and disable").
// The list is a proposal: the daemon shows each plugin that is off to a person, who reads what the plugin requires and turns it on, or
// declines. A Vagrantfile never turns a plugin on, and carries nothing of a plugin but its name.

// ErrNoProposal: the plugin is not listed by a Vagrantfile of the environment, or it is on already.
var ErrNoProposal = errors.New("no Vagrantfile of the environment proposes this plugin")

// Known says whether the daemon ships a plugin of that name: only those can be listed by a name alone (T1 decision 7: a Vagrantfile proposes, it
// never installs or fetches). A third-party package is proposed by its digest (CheckProposal).
func (s *Service) Known(name string) bool {
	p := s.o.Registry.Get(name)
	return p != nil && p.Package == nil
}

// CheckProposal says what is wrong with an entry of `config.wei.plugins`, naming the field under the entry (`/name`, `/sha256`, `/url`, or "" for the
// entry itself). A name alone is a plugin the daemon ships. An object proposes a third-party package by its digest: its name must be one a third party
// may have (a project can't even propose `certs-cache` to look official), and the digest is for a package and not for a plugin that ships. The shape
// of the entry (api.PluginRef.Validate) was checked before. Nothing is fetched and nothing is installed here, ever.
func (s *Service) CheckProposal(ref api.PluginRef) *api.FieldError {
	p := s.o.Registry.Get(ref.Name)
	builtin := p != nil && p.Package == nil
	if ref.SHA256 == "" {
		switch {
		case builtin:
			return nil
		case p != nil:
			return &api.FieldError{Reason: fmt.Sprintf("%q is a third-party plugin, and a Vagrantfile proposes one by its package's digest: {name: %q, sha256: \"...\"}", clipText(ref.Name), clipText(ref.Name))}
		}
		return &api.FieldError{Reason: fmt.Sprintf("no plugin named %q ships with this daemon", clipText(ref.Name))}
	}
	if builtin {
		return &api.FieldError{Pointer: "/sha256", Reason: fmt.Sprintf("is for a third-party package, and %s ships with the daemon: list it by its name", ref.Name)}
	}
	if s.policy().Mode == ThirdPartyOff {
		return &api.FieldError{Code: api.CodeThirdPartyDisabled, Reason: "third-party plugins are turned off in the daemon's configuration (plugins.third_party.mode)"}
	}
	if e := CheckThirdPartyName(ref.Name, Reserved(s.o.Registry.BuiltinNames())); e != nil {
		return &api.FieldError{Pointer: "/name", Code: e.Code, Reason: e.Reason}
	}
	return nil
}

// syncProposals makes the environment's list the spec's. A plugin the spec stops listing forgets its decline: written again, it is a new proposal; so is
// a package that the spec now pins by another digest.
func (s *Service) syncProposals(env string, refs []api.PluginRef) {
	listed := make([]string, 0, len(refs))
	pins := map[string]pin{}
	for _, r := range refs {
		listed = append(listed, r.Name)
		if r.SHA256 != "" {
			pins[r.Name] = pin{SHA256: r.SHA256, URL: r.URL}
		}
	}
	listed = slices.Compact(slices.Sorted(slices.Values(listed)))
	s.mu.Lock()
	pr := s.data.Proposals[env]
	var next *proposals
	if len(listed) > 0 {
		next = &proposals{Listed: listed}
		if len(pins) > 0 {
			next.Pins = pins
		}
		if pr != nil {
			for _, d := range pr.Declined {
				if slices.Contains(listed, d) && pr.Pins[d] == pins[d] {
					next.Declined = append(next.Declined, d)
				}
			}
		}
	}
	same := (pr == nil && next == nil) || (pr != nil && next != nil && slices.Equal(pr.Listed, next.Listed) && slices.Equal(pr.Declined, next.Declined) && maps.Equal(pr.Pins, next.Pins))
	if same {
		s.mu.Unlock()
		return
	}
	if next == nil {
		delete(s.data.Proposals, env)
	} else {
		s.data.Proposals[env] = next
	}
	err := s.data.save(s.o.Dir)
	s.mu.Unlock()
	if err != nil {
		s.log.Warn("plugins: the proposals could not be saved", "environment", env, "error", err)
	}
	s.notify()
}

// replaySpecs tells SyncSpec the spec of every environment, as at every accepted spec: a spec accepted before the daemon restarted is not
// forgotten, and an environment that went while the daemon was down loses its proposals. An engine that can't be asked leaves what was kept.
func (s *Service) replaySpecs(ctx context.Context) {
	if s.o.Specs == nil {
		return
	}
	envs, err := s.o.Specs.ListEnvironments(ctx)
	if err != nil {
		s.log.Debug("plugins: the environments could not be listed to replay their specs", "error", err)
		return
	}
	exists := map[string]bool{}
	for _, e := range envs {
		exists[string(e.Name)] = true
		spec, err := s.o.Specs.GetEnvironmentSpec(ctx, string(e.Name))
		if err != nil {
			continue
		}
		s.syncProposals(string(e.Name), spec.Plugins)
	}
	s.mu.Lock()
	var gone []string
	for env := range s.data.Proposals {
		if !exists[env] {
			gone = append(gone, env)
		}
	}
	s.mu.Unlock()
	for _, env := range gone {
		s.syncProposals(env, nil)
	}
}

// proposalLocked says where a plugin that is off stands with the environment's Vagrantfile: pending, declined, or "" (not listed). s.mu is held.
func (s *Service) proposalLocked(env, name string) string {
	pr := s.data.Proposals[env]
	switch {
	case pr == nil || !slices.Contains(pr.Listed, name):
		return ""
	case slices.Contains(pr.Declined, name):
		return api.PluginProposalDeclined
	}
	return api.PluginProposalPending
}

// proposalPackageLocked is what the Vagrantfile pins for a third-party plugin, and where it stands: nil when it pins nothing, when the plugin is on from the
// package it pins (the proposal is satisfied), or when the person declined. s.mu is held.
func (s *Service) proposalPackageLocked(env, name string) *api.PluginProposalPackage {
	pr := s.data.Proposals[env]
	if pr == nil || !slices.Contains(pr.Listed, name) {
		return nil
	}
	pn, ok := pr.Pins[name]
	if !ok || slices.Contains(pr.Declined, name) {
		return nil
	}
	out := &api.PluginProposalPackage{SHA256: pn.SHA256, URL: pn.URL}
	if rec := s.data.Plugins[env][name]; rec != nil {
		if rec.Package == pn.SHA256 {
			return nil
		}
		out.State = api.PluginPackageOtherBuild
		return out
	}
	out.State = api.PluginPackageMissing
	if p := s.o.Registry.ByPackage(pn.SHA256); p != nil && p.Manifest.Name == name {
		out.State = api.PluginPackageReady
	}
	return out
}

// proposals lists the plugins that wait for a person, in every environment: the ones that are off, and the third-party plugins that are on from another
// build than the one the Vagrantfile pins.
func (s *Service) proposals() []api.PluginProposal {
	out := []api.PluginProposal{}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, env := range slices.Sorted(maps.Keys(s.data.Proposals)) {
		for _, name := range s.data.Proposals[env].Listed {
			pp := s.proposalPackageLocked(env, name)
			p := s.o.Registry.Get(name)
			if pp != nil {
				title := name
				if q := s.o.Registry.ByPackage(pp.SHA256); q != nil {
					title = q.Manifest.Title
				} else if p != nil {
					title = p.Manifest.Title
				}
				out = append(out, api.PluginProposal{Environment: api.Name(env), Plugin: name, Title: title, Package: pp})
				continue
			}
			if p == nil || s.data.Plugins[env][name] != nil || s.proposalLocked(env, name) != api.PluginProposalPending {
				continue
			}
			out = append(out, api.PluginProposal{Environment: api.Name(env), Plugin: name, Title: p.Manifest.Title})
		}
	}
	return out
}

// Decline answers a proposal "no": the plugin stays off and is not offered again while a Vagrantfile of the environment lists it. A person
// decides (by says who). Declining what is declined already is not an error; a plugin that is on, or that no Vagrantfile lists, is ErrNoProposal.
// A third-party plugin that is on from another build than the Vagrantfile pins can be declined too: the card goes away and nothing changes.
func (s *Service) Decline(ctx context.Context, env, name, by string) (api.Plugin, error) {
	p := s.o.Registry.Get(name)
	s.mu.Lock()
	pr := s.data.Proposals[env]
	listed := pr != nil && slices.Contains(pr.Listed, name)
	if p == nil && !listed {
		s.mu.Unlock()
		return api.Plugin{}, ErrUnknown
	}
	if s.data.Plugins[env][name] != nil && s.proposalPackageLocked(env, name) == nil {
		s.mu.Unlock()
		return api.Plugin{}, ErrNoProposal
	}
	switch {
	case !listed:
		s.mu.Unlock()
		return api.Plugin{}, ErrNoProposal
	case !slices.Contains(pr.Declined, name):
		pr.Declined = append(pr.Declined, name)
		slices.Sort(pr.Declined)
		err := s.data.save(s.o.Dir)
		s.mu.Unlock()
		if err != nil {
			return api.Plugin{}, err
		}
		s.note(env, "decline", name, by, api.OutcomeOK, "the Vagrantfile lists it")
		s.notify()
	default:
		s.mu.Unlock()
	}
	if p == nil {
		return s.stubView(env, name), nil
	}
	return s.view(env, p), nil
}

// stubView is the plugin of a name no package of the daemon has (a Vagrantfile's proposal that waits for its file): off, with nothing but its name.
func (s *Service) stubView(env, name string) api.Plugin {
	v := api.Plugin{Name: name, Environment: api.Name(env), Title: name, State: api.PluginOff, Links: []api.PluginLink{}, Source: api.PluginSource{Kind: api.PluginSourcePackage},
		Manifest: api.PluginManifest{Volumes: []api.PluginVolume{}, Endpoints: []api.PluginEndpoint{}, Callbacks: []string{}, Egress: []string{}, Permissions: []api.PluginPermission{}, Needs: []string{}, Image: api.PluginImageDecl{Kind: api.PluginImagePackage, NeedsPrograms: []string{}}}}
	s.mu.Lock()
	v.Proposal = s.proposalLocked(env, name)
	v.ProposalPackage = s.proposalPackageLocked(env, name)
	s.mu.Unlock()
	return v
}
