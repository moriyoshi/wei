package plugin

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin/manifest"
)

// Updates of a third-party plugin (.agents/docs/design/third-party-plugins.md, "Updates and pinning", "As built: T2"): a package of the plugin's name is staged
// beside the one an environment runs, the diff is shown, and nothing changes until a person accepts it. Nothing here checks for new versions or fetches
// anything: a person gives the daemon a file.

// metaOf is what a package says of itself, for the diff.
func metaOf(p *Plugin) manifest.Meta {
	m := manifest.Meta{Version: p.Package.Version, Publisher: p.Package.Publisher, ImageSHA: p.Package.ImageSHA256}
	if p.Package.Signer != nil {
		m.Signer = p.Package.Signer.Fingerprint
	}
	return m
}

// diffOf is what the update changes in the plugin an environment runs.
func (s *Service) diffOf(cur, next *Plugin) manifest.Diffed {
	cm, nm := metaOf(cur), metaOf(next)
	cm.SignerName, nm.SignerName = s.signerName(cur.Package), s.signerName(next.Package)
	return manifest.Compare(cur.Manifest, next.Manifest, cm, nm)
}

// updateViews fills the plugin's `update` and `previous` of an environment that has the plugin on, and says an update that widens is waiting for a person.
// s.mu is held.
func (s *Service) updateViews(v *api.Plugin, env string, cur *Plugin, rec *record, enforced bool) {
	if rec.Previous != nil {
		if q := s.o.Registry.ByPackage(rec.Previous.Package); q != nil {
			v.Previous = &api.PluginPrevious{Digest: q.Package.Digest, Version: q.Package.Version, Publisher: q.Package.Publisher}
		}
	}
	if rec.Update == nil {
		return
	}
	next := s.o.Registry.ByPackage(rec.Update.Package)
	if next == nil || next.Package.Digest == cur.Package.Digest {
		return
	}
	d := s.diffOf(cur, next)
	nm := next.Manifest.Normalize()
	_, dropped := next.Manifest.KeepSettings(rec.Config)
	u := &api.PluginUpdate{Digest: next.Package.Digest, Version: next.Package.Version, Publisher: next.Package.Publisher, StagedAt: rec.Update.StagedAt, Hash: next.Manifest.Hash(next.Digest()),
		Widens: d.Widens, Elevated: d.Elevated, Diff: d.Lines, Blocked: d.Blocked, Review: nm.Review(enforced, ""), Settings: slices.Clone(nm.SettingDefs), DroppedSettings: dropped, Signature: s.signatureOf(next.Package)}
	if u.DroppedSettings == nil {
		u.DroppedSettings = []string{}
	}
	if u.Blocked == nil {
		u.Blocked = []api.PluginUpdateBlock{}
	}
	if u.Settings == nil {
		u.Settings = []api.PluginSetting{}
	}
	v.Update = u
	if d.Widens {
		v.NeedsReview = true
		for _, l := range d.Lines {
			if id, ok := strings.CutPrefix(l.Field, "/permissions/"); ok && l.Change == api.PluginDiffAdded {
				v.UnacceptedPermissions = append(v.UnacceptedPermissions, id)
			}
		}
	}
}

// settingsOf is what the person set for the plugin in the environment.
func (s *Service) settingsOf(env, name string) map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec := s.data.Plugins[env][name]; rec != nil {
		return maps.Clone(rec.Config)
	}
	return nil
}

// thirdPartyRecord is the record of a plugin that is on from a package in the environment, or why there is not one.
func (s *Service) thirdPartyRecord(env, name string) (*record, error) {
	s.mu.Lock()
	rec := s.data.Plugins[env][name]
	s.mu.Unlock()
	if rec == nil {
		return nil, ErrNotEnabled
	}
	if rec.Package == "" {
		return nil, &FieldError{Pointer: "/package", Reason: name + " ships with the daemon: it has no packages to update"}
	}
	return rec, nil
}

// Update stages a package beside the one the plugin runs in the environment (no accept), or makes it the one that runs (accept is its manifest hash).
func (s *Service) Update(ctx context.Context, env, name string, req api.PluginUpdateRequest, by string) (api.Plugin, error) {
	if s.o.Registry.Get(name) == nil {
		return api.Plugin{}, ErrUnknown
	}
	if errs := req.Validate(); len(errs) > 0 {
		return api.Plugin{}, &FieldError{Pointer: errs[0].Pointer, Reason: errs[0].Reason}
	}
	s.op.Lock()
	defer s.op.Unlock()
	rec, err := s.thirdPartyRecord(env, name)
	if err != nil {
		return api.Plugin{}, err
	}
	if s.policy().Mode == ThirdPartyOff {
		return api.Plugin{}, refuse(http.StatusForbidden, api.CodeThirdPartyDisabled, "third-party plugins are turned off in the daemon's configuration (plugins.third_party.mode)")
	}
	cur := s.o.Registry.ByPackage(rec.Package)
	if cur == nil {
		return api.Plugin{}, refuse(http.StatusConflict, api.CodePackageCorrupt, "the package %s that %s runs from in this environment is not stored", shortDigest(rec.Package), name)
	}
	next := s.o.Registry.ByPackage(req.Package)
	switch {
	case next == nil:
		return api.Plugin{}, refuseField(http.StatusNotFound, api.CodePackageUnknown, "/package", "the daemon has no package with that digest: give it the file first (POST /plugin-packages)")
	case next.Manifest.Name != name:
		return api.Plugin{}, &FieldError{Pointer: "/package", Reason: fmt.Sprintf("is a package of the plugin %s, and this one is %s", clipText(next.Manifest.Name), name)}
	}
	if next.Package.Digest == cur.Package.Digest {
		// The same file again: nothing changes (and a staged update stays what it was).
		return s.View(ctx, env, name)
	}
	d := s.diffOf(cur, next)
	if req.Accept == "" {
		s.mu.Lock()
		if r := s.data.Plugins[env][name]; r != nil {
			r.Update = &updateRec{Package: next.Package.Digest, StagedAt: s.now().UTC()}
		}
		err := s.data.save(s.o.Dir)
		s.mu.Unlock()
		if err != nil {
			return api.Plugin{}, err
		}
		s.note(env, "update-stage", name, by, api.OutcomeOK, fmt.Sprintf("package %s version %s staged beside %s version %s; %s", shortDigest(next.Package.Digest), next.Package.Version,
			shortDigest(cur.Package.Digest), cur.Package.Version, diffWords(d)))
		s.notify()
		return s.View(ctx, env, name)
	}
	hash := next.Manifest.Hash(next.Digest())
	if req.Accept != hash {
		return api.Plugin{}, &FieldError{Pointer: "/accept", Reason: "is not the hash of the update's manifest (it is not the one that was shown): " + hash}
	}
	for _, b := range d.Blocked {
		if b.Code == api.CodeVersionLower && !req.AllowDowngrade || b.Code == api.CodePublisherChanged && !req.AllowPublisherChange {
			s.note(env, "refuse", name, by, api.OutcomeFailed, fmt.Sprintf("update to %s version %s: %s", shortDigest(next.Package.Digest), next.Package.Version, b.Reason))
			return api.Plugin{}, refuseField(http.StatusConflict, b.Code, b.Pointer, "%s: say %s if that is meant", b.Reason, b.Override)
		}
	}
	nm := next.Manifest
	scope := req.Machines
	if scope == nil {
		scope = rec.Machines
	}
	switch serves := nm.ServesMachines(); {
	case serves && scope == nil:
		return api.Plugin{}, &FieldError{Pointer: "/machines", Reason: "the update serves machines and the plugin did not: say which may reach it (all, or a list of names)"}
	case !serves && req.Machines != nil:
		return api.Plugin{}, &FieldError{Pointer: "/machines", Reason: "the update has no endpoint a machine can call"}
	case !serves:
		scope = nil
	}
	if err := s.checkSwitch(ctx, next); err != nil {
		return api.Plugin{}, err
	}
	prev := &prevRec{Package: rec.Package, Accepted: rec.Accepted, Permissions: slices.Clone(rec.Permissions), Machines: rec.Machines, DiskLimit: rec.DiskLimit}
	detail := fmt.Sprintf("from package %s version %s to %s version %s, publisher %s (claimed); %s", shortDigest(cur.Package.Digest), cur.Package.Version, shortDigest(next.Package.Digest),
		next.Package.Version, next.Package.Publisher, diffWords(d))
	if err := s.switchPackage(ctx, env, cur, next, hash, nm.Normalize().Permissions, scope, s.diskState(ctx), prev, "update", detail, by); err != nil {
		return api.Plugin{}, err
	}
	return s.View(ctx, env, name)
}

// diffWords says a diff in a line for the change log: how many lines widen and what they are.
func diffWords(d manifest.Diffed) string {
	var wide []string
	for _, l := range d.Lines {
		if l.Widens {
			wide = append(wide, l.Field)
		}
	}
	if len(wide) == 0 {
		return fmt.Sprintf("%d change(s), none gives it more", len(d.Lines))
	}
	if len(wide) > 6 {
		wide = append(wide[:6], "...")
	}
	return fmt.Sprintf("%d change(s), widening: %s", len(d.Lines), strings.Join(wide, ", "))
}

// checkSwitch holds a package that is about to run to the rules of now: the policy, the pool's disk limit and the stored file's hash.
func (s *Service) checkSwitch(ctx context.Context, p *Plugin) error {
	if a := s.admit(s.policy(), p.Package.Digest, p.Package.Signer); a != nil {
		return admissionRefusal(a)
	}
	if pol := s.policy(); pol.RequireDiskQuota && !s.diskEnforced(ctx) {
		return refuseField(http.StatusConflict, api.CodePoolWithoutQuotas, "/volumes", "this computer's storage pool does not enforce disk limits, and plugins.third_party.require_disk_quota is on")
	}
	return p.Package.Verify()
}

// switchPackage makes the plugin of an environment run from another package: the record says the new one (and keeps what ran as the one to go back to, for an
// update), the container of the old one is removed, and the new one is made from the new image at the next step. The plugin's volumes are the environment's
// and are not touched: its data stays. The caller holds s.op.
func (s *Service) switchPackage(ctx context.Context, env string, cur, next *Plugin, accepted string, perms []string, scope *api.PluginMachines, disk string, prev *prevRec, action, detail, by string) error {
	name := next.Manifest.Name
	s.mu.Lock()
	rec := s.data.Plugins[env][name]
	if rec == nil {
		s.mu.Unlock()
		return ErrNotEnabled
	}
	before := *rec
	old := s.rts[key(env, name)]
	kept, dropped := next.Manifest.KeepSettings(rec.Config)
	rec.Package, rec.Accepted, rec.Permissions, rec.Machines, rec.DiskLimit = next.Package.Digest, accepted, slices.Clone(perms), scope, disk
	rec.Config, rec.Update, rec.Previous, rec.Image = kept, nil, prev, nil
	if err := s.data.save(s.o.Dir); err != nil {
		*rec = before
		s.mu.Unlock()
		return err
	}
	delete(s.rts, key(env, name))
	nr := s.newRT(env, next)
	s.rts[key(env, name)] = nr
	s.mu.Unlock()
	if old != nil {
		s.teardown(ctx, old)
	}
	s.noteData(env, name, next.Package.Digest)
	if len(dropped) > 0 {
		detail += "; settings the new package does not take were dropped: " + strings.Join(dropped, ", ")
	}
	s.note(env, action, name, by, api.OutcomeOK, detail)
	s.notify()
	s.reconcileSoon(ctx)
	return nil
}

// DiscardUpdate drops the update that is staged beside the plugin; the package stays in the store.
func (s *Service) DiscardUpdate(ctx context.Context, env, name, by string) (api.Plugin, error) {
	if s.o.Registry.Get(name) == nil {
		return api.Plugin{}, ErrUnknown
	}
	s.op.Lock()
	defer s.op.Unlock()
	rec, err := s.thirdPartyRecord(env, name)
	if err != nil {
		return api.Plugin{}, err
	}
	s.mu.Lock()
	staged := rec.Update
	rec.Update = nil
	var serr error
	if staged != nil {
		serr = s.data.save(s.o.Dir)
	}
	s.mu.Unlock()
	if staged == nil {
		return api.Plugin{}, refuse(http.StatusConflict, api.CodeNoUpdate, "no update is staged for %s in this environment", name)
	}
	if serr != nil {
		return api.Plugin{}, serr
	}
	s.note(env, "update-discard", name, by, api.OutcomeOK, "package "+shortDigest(staged.Package))
	s.notify()
	return s.View(ctx, env, name)
}

// Rollback goes back to the package the plugin ran before its last update, with what the person accepted for it: there is no new review. The data is not
// rolled back (the volumes are the same ones), and a staged update is dropped.
func (s *Service) Rollback(ctx context.Context, env, name, by string) (api.Plugin, error) {
	if s.o.Registry.Get(name) == nil {
		return api.Plugin{}, ErrUnknown
	}
	s.op.Lock()
	defer s.op.Unlock()
	rec, err := s.thirdPartyRecord(env, name)
	if err != nil {
		return api.Plugin{}, err
	}
	if s.policy().Mode == ThirdPartyOff {
		return api.Plugin{}, refuse(http.StatusForbidden, api.CodeThirdPartyDisabled, "third-party plugins are turned off in the daemon's configuration (plugins.third_party.mode)")
	}
	prev := rec.Previous
	if prev == nil {
		return api.Plugin{}, refuse(http.StatusConflict, api.CodeNoPrevious, "%s has no earlier package to go back to in this environment", name)
	}
	back := s.o.Registry.ByPackage(prev.Package)
	if back == nil {
		return api.Plugin{}, refuseField(http.StatusConflict, api.CodePackageUnknown, "/package", "the package %s that %s ran before is not stored any more", shortDigest(prev.Package), name)
	}
	cur := s.o.Registry.ByPackage(rec.Package)
	if cur == nil {
		return api.Plugin{}, refuse(http.StatusConflict, api.CodePackageCorrupt, "the package %s that %s runs from in this environment is not stored", shortDigest(rec.Package), name)
	}
	if err := s.checkSwitch(ctx, back); err != nil {
		return api.Plugin{}, err
	}
	detail := fmt.Sprintf("from package %s version %s back to %s version %s, as it was accepted; the data is not rolled back", shortDigest(cur.Package.Digest), cur.Package.Version,
		shortDigest(back.Package.Digest), back.Package.Version)
	if err := s.switchPackage(ctx, env, cur, back, prev.Accepted, prev.Permissions, prev.Machines, prev.DiskLimit, nil, "rollback", detail, by); err != nil {
		return api.Plugin{}, err
	}
	return s.View(ctx, env, name)
}

// SetSettings sets the values of a third-party plugin's settings: each is held to its type and bounds (naming /config/<name>), they replace what was
// set, and the plugin is started again to read them.
func (s *Service) SetSettings(ctx context.Context, env, name string, req api.PluginSettingsRequest, by string) (api.Plugin, error) {
	if s.o.Registry.Get(name) == nil {
		return api.Plugin{}, ErrUnknown
	}
	if errs := req.Validate(); len(errs) > 0 {
		return api.Plugin{}, &FieldError{Pointer: errs[0].Pointer, Reason: errs[0].Reason}
	}
	s.op.Lock()
	defer s.op.Unlock()
	var rec *record
	var man Manifest
	if reg := s.o.Registry.Get(name); reg.Package == nil && len(reg.Manifest.SettingDefs) > 0 {
		// A plugin that ships with the daemon and declares typed settings (the log store's retention and size) takes them on its card, as a package does.
		s.mu.Lock()
		rec = s.data.Plugins[env][name]
		s.mu.Unlock()
		if rec == nil {
			return api.Plugin{}, ErrNotEnabled
		}
		man = reg.Manifest
	} else {
		var err error
		rec, err = s.thirdPartyRecord(env, name)
		if err != nil {
			var fe *FieldError
			if asFieldError(err, &fe) {
				return api.Plugin{}, &FieldError{Pointer: "/config", Reason: name + " ships with the daemon: its settings are chosen when it is turned on"}
			}
			return api.Plugin{}, err
		}
		cur := s.o.Registry.ByPackage(rec.Package)
		if cur == nil {
			return api.Plugin{}, refuse(http.StatusConflict, api.CodePackageCorrupt, "the package %s that %s runs from in this environment is not stored", shortDigest(rec.Package), name)
		}
		man = cur.Manifest
	}
	if fe := man.CheckConfig(req.Config); fe != nil {
		s.note(env, "refuse", name, by, api.OutcomeFailed, "settings: "+fe.Pointer+": "+oneLine(fe.Reason, 200))
		return api.Plugin{}, &FieldError{Pointer: fe.Pointer, Reason: fe.Reason}
	}
	s.mu.Lock()
	changed := !maps.Equal(man.EffectiveSettings(rec.Config), man.EffectiveSettings(req.Config))
	rec.Config = maps.Clone(req.Config)
	if len(rec.Config) == 0 {
		rec.Config = nil
	}
	serr := s.data.save(s.o.Dir)
	r := s.rts[key(env, name)]
	s.mu.Unlock()
	if serr != nil {
		return api.Plugin{}, serr
	}
	if changed && r != nil {
		s.restartProcess(ctx, r)
	}
	detail := "unchanged"
	if changed {
		detail = "changed: " + settingsWords(man, req.Config) + "; the plugin is started again to read them"
	}
	s.note(env, "settings", name, by, api.OutcomeOK, detail)
	s.notify()
	s.reconcileSoon(ctx)
	return s.View(ctx, env, name)
}

func asFieldError(err error, out **FieldError) bool {
	fe, ok := err.(*FieldError)
	if ok {
		*out = fe
	}
	return ok
}

// settingsWords says the values of a plugin's settings in a line of the change log (a value is cut: it is a person's, and short).
func settingsWords(m Manifest, cfg map[string]string) string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(cfg)) {
		out = append(out, k+"="+clipText(cfg[k]))
	}
	if len(out) == 0 {
		return "every setting is its default"
	}
	return strings.Join(out, ", ")
}

// restartProcess stops the plugin's container so that the next step starts it again from the same image and reads the settings afresh. The plugin's
// state goes back to starting; its failures so far are forgotten (a person asked for this).
func (s *Service) restartProcess(ctx context.Context, r *rt) {
	s.stopDisk(r)
	if err := s.stopContainer(ctx, r); err != nil {
		s.log.Warn("plugins: the container could not be stopped to start it again", "environment", r.env, "plugin", r.m.Name, "error", err)
	}
	s.mu.Lock()
	runs := r.takeRunnersLocked()
	r.ready, r.running, r.jobID, r.jobStart = false, false, "", time.Time{}
	r.fast, r.nextTry = 0, time.Time{}
	s.mu.Unlock()
	for _, ru := range runs {
		ru.cancel()
		<-ru.done
	}
	s.setState(r, api.PluginStarting, "")
}
