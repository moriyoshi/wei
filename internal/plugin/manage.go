package plugin

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/engine"
)

// FieldError is a request that is wrong in one field, named by its JSON pointer.
type FieldError struct{ Pointer, Reason string }

func (e *FieldError) Error() string { return e.Pointer + ": " + e.Reason }

// Set enables or disables a plugin in an environment, as a person decided (by says who: "person").
//
// Enabling needs the hash of the manifest the person saw (Accept): a plugin that was updated since has another hash, and the person
// confirms again. Disabling stops and removes the plugin's container and keeps its data, unless DeleteData says to remove that too.
func (s *Service) Set(ctx context.Context, env, name string, req api.PluginSetRequest, by string) (api.Plugin, error) {
	p, err := s.checkRequest(env, name, req)
	if err != nil {
		return api.Plugin{}, err
	}
	s.op.Lock()
	defer s.op.Unlock()
	if !req.Enabled {
		if err := s.disable(ctx, env, p, req.DeleteData, by); err != nil {
			return api.Plugin{}, err
		}
		return s.View(ctx, env, name)
	}
	hash, err := s.checkEnable(ctx, env, p, req)
	if err != nil {
		return api.Plugin{}, err
	}
	name = p.Manifest.Name
	if req.AcceptImage != "" && s.rtOf(env, name) != nil {
		// The person saw a box that was built again, and accepts it: pinned now, and the container is made from it.
		if err := s.acceptImage(ctx, env, p, req.AcceptImage); err != nil {
			return api.Plugin{}, err
		}
	} else if req.AcceptImage != "" {
		return api.Plugin{}, &FieldError{Pointer: "/accept_image", Reason: "is for a plugin that is on and whose box was built again; this one is not enabled in the environment"}
	}
	s.mu.Lock()
	rec := s.data.Plugins[env][name]
	fresh := rec == nil
	if fresh {
		if s.data.Plugins[env] == nil {
			s.data.Plugins[env] = map[string]*record{}
		}
		rec = &record{EnabledAt: s.now().UTC()}
		s.data.Plugins[env][name] = rec
	}
	reaccepted := rec.Accepted != hash
	rec.Accepted = hash
	if recipe, rerr := p.RecipeHash(); rerr == nil && p.Manifest.Image.IsBox() && rec.Image != nil && rec.Image.Recipe != recipe {
		// A new recipe (a new daemon) is a new box: the first one built from it is trusted, as the first ever was.
		rec.Image = nil
	}
	rec.Permissions = p.Manifest.Normalize().Permissions
	scopeChanged := false
	if p.Package == nil && p.Manifest.OTLPSink != nil && (req.Machines != nil || fresh) {
		// A built-in plugin that takes the machines' telemetry has a machine scope as a third party's has (all, when the person says none).
		scopeChanged = !fresh && !sameMachines(rec.Machines, req.Machines)
		rec.Machines = req.Machines
	}
	if p.Package != nil {
		rec.Package = p.Package.Digest
		scopeChanged = !sameMachines(rec.Machines, req.Machines)
		rec.Machines = req.Machines
		if fresh || rec.DiskLimit == "" {
			rec.DiskLimit = s.diskState(ctx)
		}
	}
	settingsChanged := false
	if req.Config != nil || fresh {
		if (p.Package != nil || len(p.Manifest.SettingDefs) > 0) && !fresh {
			settingsChanged = !maps.Equal(p.Manifest.EffectiveSettings(rec.Config), p.Manifest.EffectiveSettings(req.Config))
		}
		rec.Config = maps.Clone(req.Config)
	}
	err = s.data.save(s.o.Dir)
	r := s.rts[key(env, name)]
	if r == nil {
		r = s.newRT(env, p)
		s.rts[key(env, name)] = r
	}
	// A plugin that failed too often is tried again when a person enables it again.
	if fresh || r.state == api.PluginError {
		r.fast, r.nextTry, r.restarts = 0, time.Time{}, 0
		r.state, r.reason, r.since = api.PluginStarting, "", s.now()
		r.img.state, r.img.detail, r.img.buildErr = "", "", nil
		// Over its disk limit and enabled again: it is counted again from its first start, and stopped again if it is still over.
		r.over, r.overDone, r.diskTry, r.diskLast = nil, false, time.Time{}, nil
	}
	s.mu.Unlock()
	if err != nil {
		return api.Plugin{}, err
	}
	detail := "manifest " + hash[:12] + ", " + fmt.Sprint(len(rec.Permissions)) + " permission(s) accepted"
	if p.Package != nil {
		s.noteData(env, name, p.Package.Digest)
		detail += fmt.Sprintf("; package %s version %s, publisher %s (claimed); machines %s; disk limit %s", shortDigest(p.Package.Digest), p.Package.Version, p.Package.Publisher, machinesText(rec.Machines), rec.DiskLimit)
	}
	switch {
	case fresh:
		s.note(env, "enable", name, by, api.OutcomeOK, detail)
	case reaccepted || scopeChanged:
		s.note(env, "accept", name, by, api.OutcomeOK, detail)
	}
	if settingsChanged {
		s.restartProcess(ctx, r)
		s.note(env, "settings", name, by, api.OutcomeOK, "the settings were changed; the plugin is started again to read them")
	}
	s.notify()
	s.reconcileSoon(ctx)
	s.syncSkills(ctx, r)
	return s.View(ctx, env, name)
}

// checkRequest is what Set and CheckEnable ask of every request first: the plugin is one the daemon has, the request is well formed, the
// package it names (a third party) is the one to use, and the settings it carries are the plugin's. It returns the plugin the request is about.
func (s *Service) checkRequest(env, name string, req api.PluginSetRequest) (*Plugin, error) {
	p := s.o.Registry.Get(name)
	if p == nil {
		return nil, ErrUnknown
	}
	if errs := req.Validate(); len(errs) > 0 {
		return nil, &FieldError{Pointer: errs[0].Pointer, Reason: errs[0].Reason}
	}
	p, perr := s.pluginForSet(env, p, req)
	if perr != nil {
		return nil, perr
	}
	if p.Package != nil || len(p.Manifest.SettingDefs) > 0 {
		if fe := p.Manifest.CheckConfig(req.Config); fe != nil {
			return nil, &FieldError{Pointer: fe.Pointer, Reason: fe.Reason}
		}
	}
	for k := range req.Config {
		if p.Package == nil && !slices.Contains(p.Manifest.Settings, k) {
			return nil, &FieldError{Pointer: "/config/" + k, Reason: fmt.Sprintf("the plugin %s has no setting of that name%s", p.Manifest.Name, settingsHint(p.Manifest.Settings))}
		}
	}
	for _, e := range p.Manifest.Endpoints {
		if e.PortSetting == "" {
			continue
		}
		if v, ok := req.Config[e.PortSetting]; ok {
			if n, err := strconv.Atoi(v); err != nil || n < agentapi.MinRelayPort || n > 65535 {
				return nil, &FieldError{Pointer: "/config/" + e.PortSetting, Reason: fmt.Sprintf("is the port the machines reach the plugin on: a number from %d to 65535", agentapi.MinRelayPort)}
			}
		}
	}
	return p, nil
}

// checkEnable holds a request to turn the plugin on to every rule of enabling (the policy for third parties, the person's word on the manifest,
// an image to make the container from) and returns the manifest's hash. It changes nothing; Set calls it under the operation lock.
func (s *Service) checkEnable(ctx context.Context, env string, p *Plugin, req api.PluginSetRequest) (string, error) {
	if err := s.checkThirdParty(ctx, env, p, req); err != nil {
		return "", err
	}
	digest := p.Digest()
	hash := p.Manifest.Hash(digest)
	if req.Accept != hash {
		if req.Accept == "" {
			return "", &FieldError{Pointer: "/accept", Reason: "enabling a plugin needs the hash of its manifest, which the person has seen: " + hash}
		}
		return "", &FieldError{Pointer: "/accept", Reason: "is not the hash of this plugin's manifest (it changed since it was shown): " + hash}
	}
	if digest == "" {
		return "", engine.Conflict("this build of the daemon has no image for the plugin %s (%s)", p.Manifest.Name, noImageWhy(p))
	}
	return hash, nil
}

// CheckEnable says what is wrong with a request to turn a plugin on, as Set would answer it, and changes nothing: a launch checks every plugin it
// is asked to turn on before it makes anything. The request is `enabled: true` whatever it says; accept_image is not for a plugin that is not on yet.
func (s *Service) CheckEnable(ctx context.Context, env, name string, req api.PluginSetRequest) error {
	req.Enabled = true
	p, err := s.checkRequest(env, name, req)
	if err != nil {
		return err
	}
	if req.AcceptImage != "" {
		return &FieldError{Pointer: "/accept_image", Reason: "is for a plugin that is on and whose box was built again; this one is not enabled in the environment"}
	}
	_, err = s.checkEnable(ctx, env, p, req)
	return err
}

// Shipped lists the plugins the daemon carries (not the packages a person installed), with the manifest a person reads, as an environment that
// has none of them on shows them.
func (s *Service) Shipped() []api.ShippedPlugin {
	out := []api.ShippedPlugin{}
	for _, p := range s.o.Registry.List() {
		if p.Package != nil {
			continue
		}
		m := p.Manifest.Normalize()
		out = append(out, api.ShippedPlugin{Name: m.Name, Title: m.Title, Description: m.Description, Manifest: p.View(), Source: api.PluginSource{Kind: api.PluginSourceBuiltin}})
	}
	return out
}

// pluginForSet is the plugin a request to turn on (or off) is about: for a third party, the package the environment has it from when it is on, and
// else the one whose digest the person gave (a name may have several packages). A plugin that is on from a package is not moved to another by turning it
// on again: that is an update, which has its own review.
func (s *Service) pluginForSet(env string, p *Plugin, req api.PluginSetRequest) (*Plugin, error) {
	if p.Package == nil {
		return p, nil
	}
	name := p.Manifest.Name
	s.mu.Lock()
	rec := s.data.Plugins[env][name]
	s.mu.Unlock()
	if rec != nil && rec.Package != "" {
		cur := s.o.Registry.ByPackage(rec.Package)
		if cur == nil {
			return nil, refuse(http.StatusConflict, api.CodePackageCorrupt, "the package %s that %s runs from in this environment is not stored: turn the plugin off, and install it again", shortDigest(rec.Package), name)
		}
		if req.Enabled && req.Package != "" && req.Package != rec.Package {
			return nil, refuseField(http.StatusConflict, api.CodeNameConflict, "/package", "%s is on in this environment from the package %s: moving it to another package is an update (POST .../:update), which shows what changes and keeps the data", name, shortDigest(rec.Package))
		}
		return cur, nil
	}
	if req.Enabled && req.Package != "" {
		if q := s.o.Registry.ByPackage(req.Package); q != nil && q.Manifest.Name == name {
			return q, nil
		}
	}
	return p, nil
}

// checkThirdParty holds a request to turn a plugin on to the rules of its kind: a built-in plugin takes neither a package nor machines, and a
// third-party one takes its package's digest, the machines that may reach it when it serves any, and the policy of the daemon.
func (s *Service) checkThirdParty(ctx context.Context, env string, p *Plugin, req api.PluginSetRequest) error {
	name := p.Manifest.Name
	s.mu.Lock()
	rec := s.data.Plugins[env][name]
	s.mu.Unlock()
	if p.Package == nil {
		if req.Package != "" {
			return &FieldError{Pointer: "/package", Reason: "is for a third-party plugin; " + name + " is built in"}
		}
		if req.Machines != nil && p.Manifest.OTLPSink == nil {
			return &FieldError{Pointer: "/machines", Reason: "is for a third-party plugin; " + name + " is built in and serves every machine of the environment"}
		}
		if req.Machines != nil {
			if errs := req.Machines.Validate("/machines"); len(errs) > 0 {
				return &FieldError{Pointer: errs[0].Pointer, Reason: errs[0].Reason}
			}
		}
		if rec != nil && rec.Package != "" {
			return refuse(http.StatusConflict, api.CodeNameConflict, "the environment has a third-party plugin of the name %s, and %s is built in now: turn the other off first", name, name)
		}
		return nil
	}
	pol := s.policy()
	if a := s.admit(pol, p.Package.Digest, p.Package.Signer); a != nil {
		return admissionRefusal(a)
	}
	if req.Package == "" {
		return &FieldError{Pointer: "/package", Reason: "a third-party plugin is turned on by its package's digest, which the person saw: " + p.Package.Digest}
	}
	if req.Package != p.Package.Digest {
		return refuseField(http.StatusBadRequest, api.CodeDigestMismatch, "/package", "the package installed as %s is %s, not %s", name, p.Package.Digest, clipText(req.Package))
	}
	if rec == nil {
		// A Vagrantfile that pins the package by its digest means that file: another one is refused while the proposal stands (it is declined, or the
		// Vagrantfile stops listing it, when a person means another).
		s.mu.Lock()
		var want string
		if pr := s.data.Proposals[env]; pr != nil && slices.Contains(pr.Listed, name) && !slices.Contains(pr.Declined, name) {
			want = pr.Pins[name].SHA256
		}
		s.mu.Unlock()
		if want != "" && want != p.Package.Digest {
			return refuseField(http.StatusBadRequest, api.CodeDigestMismatch, "/package", "the Vagrantfile of the environment pins %s as %s, and this package is %s: a project that pins a digest means that file (decline the proposal if you mean another)", name, want, p.Package.Digest)
		}
	}
	serves := p.Manifest.ServesMachines()
	if serves && req.Machines == nil {
		return &FieldError{Pointer: "/machines", Reason: "the plugin serves machines: say which may reach it (all, or a list of names)"}
	}
	if !serves && req.Machines != nil {
		return &FieldError{Pointer: "/machines", Reason: "the plugin has no endpoint a machine can call"}
	}
	if rec == nil {
		n := 0
		s.mu.Lock()
		for _, r := range s.data.Plugins[env] {
			if r.Package != "" {
				n++
			}
		}
		s.mu.Unlock()
		if n >= pol.MaxPerEnvironment {
			return &FieldError{Pointer: "/package", Reason: fmt.Sprintf("the environment has %d third-party plugins turned on, which is the most (plugins.third_party.max_per_environment)", n)}
		}
	}
	if pol.RequireDiskQuota && !s.diskEnforced(ctx) {
		return refuseField(http.StatusConflict, api.CodePoolWithoutQuotas, "/volumes", "this computer's storage pool does not enforce disk limits, and plugins.third_party.require_disk_quota is on")
	}
	return p.Package.Verify()
}

func sameMachines(a, b *api.PluginMachines) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.All == b.All && slices.Equal(a.Names, b.Names)
}

func machinesText(m *api.PluginMachines) string {
	switch {
	case m == nil:
		return "none"
	case m.All:
		return "all"
	}
	return strings.Join(m.Names, ", ")
}

// rtOf is the runtime of an enabled plugin, or nil.
func (s *Service) rtOf(env, name string) *rt {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data.Plugins[env][name] == nil {
		return nil
	}
	return s.rts[key(env, name)]
}

// noImageWhy says why a plugin has no image in this build of the daemon.
func noImageWhy(p *Plugin) string {
	if p.Manifest.Image.IsBox() {
		if _, err := p.RecipeHash(); err != nil {
			return err.Error()
		}
		return "the program of the plugins was not built in"
	}
	return "its binaries were not built in"
}

func settingsHint(have []string) string {
	if len(have) == 0 {
		return " (it has none)"
	}
	return " (it has " + strings.Join(have, ", ") + ")"
}

// disable turns a plugin off: its relays, process and container go, its data stays (or goes, with deleteData).
func (s *Service) disable(ctx context.Context, env string, p *Plugin, deleteData bool, by string) error {
	name := p.Manifest.Name
	s.mu.Lock()
	was := s.data.Plugins[env][name] != nil
	r := s.rts[key(env, name)]
	if was {
		delete(s.data.Plugins[env], name)
		if len(s.data.Plugins[env]) == 0 {
			delete(s.data.Plugins, env)
		}
		// A person who turns a plugin off that a Vagrantfile lists has answered the proposal: it is not offered again while the file lists it.
		if pr := s.data.Proposals[env]; pr != nil && slices.Contains(pr.Listed, name) && !slices.Contains(pr.Declined, name) {
			pr.Declined = append(pr.Declined, name)
		}
	}
	err := s.data.save(s.o.Dir)
	delete(s.rts, key(env, name))
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if r != nil {
		s.teardown(ctx, r)
	}
	if s.o.Egress != nil && len(p.Manifest.Egress) > 0 {
		// Off: what its manifest asked for is not asked any more (a person's rules are kept, and are in force again when it is on and asks), and the
		// rules and questions go with its data.
		s.o.Egress.ClearDeclared(env, name)
		if deleteData {
			s.o.Egress.Forget(env, name)
		}
	}
	// The skills it gave the machines go with it, data or no data: they are the package's, not the plugin's data.
	if err := s.o.Volumes.RemovePluginSkills(ctx, env, name); err != nil {
		return fmt.Errorf("the plugin's skills could not be taken from the machines: %w", err)
	}
	// The machines that have the plugin's shared mount lose it with the plugin (its volumes stay, with the data, unless deleteData says otherwise).
	if err := s.dropShares(ctx, env, p, deleteData); err != nil {
		return err
	}
	if deleteData {
		// A plugin that was never enabled may have data left by an environment that was kept: delete removes it too.
		if err := s.removeInstance(ctx, env, name); err != nil {
			return err
		}
		s.forgetData(env, name)
		s.mu.Lock()
		s.dropForgetsLocked(env, name)
		_ = s.data.save(s.o.Dir)
		s.mu.Unlock()
		for _, v := range p.Manifest.Normalize().Volumes {
			if err := s.o.Volumes.RemovePluginVolume(ctx, env, p.Manifest.VolumeName(v), name); err != nil {
				return fmt.Errorf("the plugin's data could not be removed: %w", err)
			}
			// The volume had another name until 2026-12-26 (plugin-<name>). Nothing was released, so an old one is not adopted; deleting the
			// data removes it too (a volume of that name that this plugin did not make is left alone, as for the new one).
			if err := s.o.Volumes.RemovePluginVolume(ctx, env, legacyVolumeObject(name, v.Name), name); err != nil {
				return fmt.Errorf("the plugin's old data could not be removed: %w", err)
			}
		}
	}
	if was || deleteData {
		detail := "its data is kept"
		if deleteData {
			detail = "its data was deleted"
		}
		s.note(env, "disable", name, by, api.OutcomeOK, detail)
	}
	s.notify()
	return nil
}

// teardown ends a plugin's relays and removes its container.
func (s *Service) teardown(ctx context.Context, r *rt) {
	s.stopDisk(r)
	s.mu.Lock()
	runs := r.takeRunnersLocked()
	if r.img.cancel != nil {
		r.img.cancel() // a box being built for a plugin that is off is not wanted
	}
	s.mu.Unlock()
	for _, ru := range runs {
		ru.cancel()
	}
	for _, ru := range runs {
		<-ru.done
	}
	if err := s.removeInstance(ctx, r.env, r.m.Name); err != nil {
		s.log.Warn("plugins: the container could not be removed", "environment", r.env, "plugin", r.m.Name, "error", err)
	}
}

func (s *Service) removeInstance(ctx context.Context, env, name string) error {
	return s.o.Engine.PluginRemove(ctx, env, name)
}

// RemoveEnvironment removes the containers of every plugin of an environment (and the records go with EnvironmentGone). The handler of an
// environment's deletion calls it before it asks the volumes service to keep or delete the environment's volumes: Incus refuses to remove a
// volume that a container has.
func (s *Service) RemoveEnvironment(ctx context.Context, env string) {
	s.op.Lock()
	defer s.op.Unlock()
	s.mu.Lock()
	var rts []*rt
	for k, r := range s.rts {
		if r.env == env {
			rts = append(rts, r)
			delete(s.rts, k)
		}
	}
	names := slices.Collect(maps.Keys(s.data.Plugins[env]))
	delete(s.data.Plugins, env)
	defer s.forgetData(env, "")
	s.dropForgetsLocked(env, "")
	_ = s.data.save(s.o.Dir)
	s.mu.Unlock()
	for _, r := range rts {
		s.teardown(ctx, r)
		if s.o.Egress != nil && len(r.m.Egress) > 0 {
			s.o.Egress.Forget(env, r.m.Name)
		}
	}
	for _, n := range names {
		if s.o.Registry.Get(n) == nil {
			_ = s.removeInstance(ctx, env, n)
		}
	}
	if len(names) > 0 {
		s.note(env, "remove", strings.Join(names, ","), "person", api.OutcomeOK, "the environment was removed")
	}
	s.notify()
}

// ---- what people see ----

// List returns every plugin this daemon ships, as the environment has it.
func (s *Service) List(ctx context.Context, env string) []api.Plugin {
	var out []api.Plugin
	for _, p := range s.o.Registry.List() {
		out = append(out, s.view(env, p))
	}
	// What a Vagrantfile proposes by a package digest that the daemon has not got is not a plugin yet: it is listed so that a person sees it and says no.
	s.mu.Lock()
	var missing []string
	if pr := s.data.Proposals[env]; pr != nil {
		for _, n := range pr.Listed {
			if s.o.Registry.Get(n) == nil && s.proposalPackageLocked(env, n) != nil {
				missing = append(missing, n)
			}
		}
	}
	s.mu.Unlock()
	for _, n := range missing {
		out = append(out, s.stubView(env, n))
	}
	return out
}

// View returns one plugin as the environment has it.
func (s *Service) View(ctx context.Context, env, name string) (api.Plugin, error) {
	p := s.o.Registry.Get(name)
	if p == nil {
		s.mu.Lock()
		stub := s.proposalPackageLocked(env, name) != nil
		s.mu.Unlock()
		if stub {
			return s.stubView(env, name), nil
		}
		return api.Plugin{}, ErrUnknown
	}
	return s.view(env, p), nil
}

// State says whether a plugin is enabled in the environment and in what state it is (off, starting, running, stopped, error), and why when it is
// not running. It is cheap: the egress proxy asks it for every inspected connection.
//
// A plugin that a feature of the daemon calls (its manifest's `needs`) is not running for that feature unless the person accepted the
// feature's permission: State says error, naming it, and Call refuses the daemon's calls the same way. That is how "the daemon refuses at run
// time anything not in the accepted set" holds for inspection.
func (s *Service) State(env, name string) (enabled bool, state, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.rts[key(env, name)]
	if s.data.Plugins[env][name] == nil || r == nil {
		return false, api.PluginOff, ""
	}
	for _, n := range r.m.Needs {
		if id := permFeature(n); !s.grantedLocked(env, name, id) {
			return true, api.PluginError, (&permissionError{id}).Error()
		}
	}
	return true, r.state, r.reason
}

// Manifest returns a plugin's manifest as people see it (the same for every environment).
func (s *Service) Manifest(name string) (api.PluginManifest, bool) {
	p := s.o.Registry.Get(name)
	if p == nil {
		return api.PluginManifest{}, false
	}
	return p.View(), true
}

func (s *Service) view(env string, p *Plugin) api.Plugin {
	if p.Package != nil {
		// A third-party name may have several packages: the environment shows the one it runs, whatever was staged since.
		s.mu.Lock()
		rec0 := s.data.Plugins[env][p.Manifest.Name]
		s.mu.Unlock()
		if rec0 != nil && rec0.Package != "" {
			if q := s.o.Registry.ByPackage(rec0.Package); q != nil {
				p = q
			}
		}
	}
	m := p.Manifest.Normalize()
	v := api.Plugin{Name: m.Name, Environment: api.Name(env), Title: m.Title, Description: m.Description, State: api.PluginOff,
		Manifest: p.View(), Links: []api.PluginLink{}, Source: api.PluginSource{Kind: api.PluginSourceBuiltin}}
	var sink []api.TelemetrySinkCounters
	if m.OTLPSink != nil && s.o.SinkStats != nil {
		sink = s.o.SinkStats(env, m.Name) // (before the lock: the router's own is never held while it asks this service)
	}
	enforced := false
	if p.Package != nil {
		src := p.Package
		v.Source = api.PluginSource{Kind: api.PluginSourcePackage, Digest: src.Digest, Version: src.Version, Publisher: src.Publisher}
		sig := s.signatureOf(src)
		v.Source.Signature = &sig
		if sig.State == api.PluginSignatureTrusted {
			v.Source.SignedBy = sig.Fingerprint
		}
		enforced = s.diskEnforced(context.Background())
		rv := m.Review(enforced, s.dataNoteOf(env, p))
		v.Review = &rv
	}
	if len(m.Volumes) > 0 {
		if _, _, ok := s.o.Volumes.PluginVolume(env, m.VolumeName(m.Volumes[0]), m.Name); ok {
			v.DataVolume = m.VolumeName(m.Volumes[0])
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.data.Plugins[env][m.Name]
	r := s.rts[key(env, m.Name)]
	if rec == nil || r == nil {
		v.Proposal = s.proposalLocked(env, m.Name)
		v.ProposalPackage = s.proposalPackageLocked(env, m.Name)
		return v
	}
	v.ProposalPackage = s.proposalPackageLocked(env, m.Name)
	v.Enabled = true
	v.State, v.Reason = r.state, r.reason
	if !r.since.IsZero() {
		t := r.since
		v.Since = &t
	}
	v.Restarts = r.restarts
	v.Config = maps.Clone(rec.Config)
	v.Counters = api.PluginCounters{Calls: r.calls.Load(), Refused: r.refused.Load(), Errors: r.errs.Load()}
	v.Sink = sink
	v.AcceptedHash = rec.Accepted
	if p.Package == nil && p.Manifest.OTLPSink != nil {
		v.Machines = rec.Machines
	}
	if p.Package != nil {
		v.Machines, v.DiskLimit = rec.Machines, rec.DiskLimit
		v.Disk = s.diskView(r)
	}
	v.AcceptedPermissions = slices.Clone(rec.Permissions)
	for _, id := range m.Permissions {
		if !slices.Contains(rec.Permissions, id) {
			v.UnacceptedPermissions = append(v.UnacceptedPermissions, id)
		}
	}
	v.NeedsReview = rec.Accepted != v.Manifest.Hash
	if p.Package != nil {
		s.updateViews(&v, env, p, rec, enforced)
	}
	v.Image = s.imageView(r, rec)
	if v.Image != nil && v.Image.State == api.PluginImageReview {
		v.NeedsReview = true
	}
	v.Health = r.h.view(r.state != api.PluginRunning)
	names := slices.Sorted(maps.Keys(r.links))
	for m := range r.shareReasons {
		if _, ok := r.links[m]; !ok {
			names = append(names, m)
		}
	}
	slices.Sort(names)
	names = slices.Compact(names)
	for _, n := range names {
		l := r.links[n]
		lv := api.PluginLink{Machine: n, State: api.PluginLinkConnected}
		if l == nil {
			l = &link{machine: n, state: map[string]string{}, reason: map[string]string{}}
			lv.State = api.PluginLinkWaiting
		}
		if l.user == "" {
			lv.State, lv.Reason = api.PluginLinkWaiting, "the machine is still being set up"
		}
		for _, rl := range s.relaysOfLocked(r) {
			st := l.state[rl.Name]
			if st == "" {
				st = api.PluginLinkWaiting
			}
			if st != api.PluginLinkConnected && lv.State == api.PluginLinkConnected {
				lv.State, lv.Reason = st, l.reason[rl.Name]
			}
		}
		if why := r.shareReasons[n]; why != "" {
			// The machine asked for the shared mount (`gossip.transport: mount`) and can't have it: said where its other links are.
			lv.State, lv.Reason = api.PluginLinkUnsupported, "/machines/*/gossip/transport: "+why
		}
		v.Links = append(v.Links, lv)
	}
	return v
}

// Overview lists the plugins that are enabled, by environment (the `plugins` event of the state stream).
func (s *Service) Overview() api.PluginsOverview {
	s.mu.Lock()
	envs := slices.Sorted(maps.Keys(s.data.Plugins))
	s.mu.Unlock()
	out := api.PluginsOverview{Environments: []api.PluginEnvironment{}, Proposals: s.proposals()}
	for _, env := range envs {
		pe := api.PluginEnvironment{Environment: api.Name(env), Plugins: []api.Plugin{}}
		for _, p := range s.o.Registry.List() {
			if v := s.view(env, p); v.Enabled {
				pe.Plugins = append(pe.Plugins, v)
			}
		}
		if len(pe.Plugins) > 0 {
			out.Environments = append(out.Environments, pe)
		}
	}
	return out
}
