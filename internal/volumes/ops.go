package volumes

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/machine"
)

func memberOf(m api.VolumeMemberSpec, k api.VolumeKind, source string) memberRec {
	mode := string(m.Mount)
	if mode == "" {
		mode = string(api.MountAuto)
	}
	return memberRec{Machine: m.Machine, Path: m.Path, Access: string(m.EffectiveAccess(k)), Mount: mode, Owner: m.Owner, Mode: m.Mode, Source: source}
}

func fieldErrs(errs api.FieldErrors) error {
	if len(errs) == 0 {
		return nil
	}
	return engine.Invalid(errs, "%s: %s", errs[0].Pointer, errs[0].Reason)
}

func (s *Service) checkEnvironment(ctx context.Context, env string) ([]MachineInfo, error) {
	ms, err := s.o.Host.Machines(ctx, env)
	if errors.Is(err, ErrNoEnvironment) {
		return nil, engine.NotFound("no environment named %q", env)
	}
	return ms, err
}

// checkSupport refuses an exactly named member that can't have a shared volume.
func (s *Service) checkSupport(ctx context.Context, env, base string, kind api.VolumeKind, ms []api.VolumeMemberSpec) error {
	if kind != api.VolumeShared {
		return nil // config and secret volumes are projected by the agent: Windows machines take them too
	}
	for i, m := range ms {
		if api.IsMachinePattern(m.Machine) {
			continue
		}
		if why := s.o.Host.Support(ctx, env, m.Machine); why != "" {
			return invalid(fmt.Sprintf("%s/%d/machine", base, i), "machine %s: %s", m.Machine, why)
		}
	}
	return nil
}

// Create makes a volume.
func (s *Service) Create(ctx context.Context, env string, req api.VolumeRequest, by string) (api.Volume, error) {
	s.op.Lock()
	defer s.op.Unlock()
	return s.createLocked(ctx, env, req, by, nil)
}

// createLocked is Create with the change lock held; snaps are the snapshots a config volume starts with (an import brings them).
func (s *Service) createLocked(ctx context.Context, env string, req api.VolumeRequest, by string, snaps []snapRec) (api.Volume, error) {
	if req.Kind == "" {
		req.Kind = api.VolumeShared
	}
	if reservedName(string(req.Name)) && by != SourceCatalog && !strings.HasPrefix(by, "plugin:") {
		return api.Volume{}, errReserved("/name", string(req.Name))
	}
	if req.Kind != api.VolumeShared && req.Kind != api.VolumeConfig && req.Kind != api.VolumeSecret {
		return api.Volume{}, invalid("/kind", "kind %s is not shared, config or secret", req.Kind)
	}
	if isFilesKind(string(req.Kind)) && req.SizeBytes != 0 {
		return api.Volume{}, invalid("/size_bytes", "a %s volume has no size to set: it holds at most %d files and %d bytes", req.Kind, api.MaxVolumeFiles, api.MaxVolumeBytes)
	}
	if !isFilesKind(string(req.Kind)) && len(req.Files) > 0 {
		return api.Volume{}, invalid("/files", "only a config or secret volume has files; a shared volume's files are written by its members")
	}
	if err := fieldErrs(api.ValidateVolumeMembers("/members", req.Kind, req.Members)); err != nil {
		return api.Volume{}, err
	}
	if _, err := s.checkEnvironment(ctx, env); err != nil {
		return api.Volume{}, err
	}
	if err := s.checkSupport(ctx, env, "/members", req.Kind, req.Members); err != nil {
		return api.Volume{}, err
	}
	s.mu.Lock()
	if s.volLocked(env, string(req.Name)) != nil {
		s.mu.Unlock()
		return api.Volume{}, engine.Conflict("volume %s exists in environment %s", req.Name, env)
	}
	if e := s.d.Environments[env]; e != nil && e.counted() >= api.MaxVolumesPerEnvironment {
		s.mu.Unlock()
		return api.Volume{}, engine.Conflict("environment %s has %d volumes, the most there are", env, len(e.Volumes))
	}
	size := req.SizeBytes
	if size == 0 && req.Kind == api.VolumeShared {
		size = api.DefaultVolumeSize
	}
	if req.Kind == api.VolumeShared {
		if err := s.checkTotalLocked("/size_bytes", size, 0, 0); err != nil {
			s.mu.Unlock()
			s.note(env, "create", string(req.Name), "", "", by, "refused", err.Error())
			return api.Volume{}, err
		}
	}
	r := &record{Name: string(req.Name), Kind: string(req.Kind), Source: by, SizeBytes: size, Incus: machine.VolumeObjectName(env, string(req.Name)), CreatedAt: s.o.Now().UTC(), Snaps: snaps}
	if by != SourcePerson && by != SourceVagrantfile && !strings.HasPrefix(by, "plugin:") {
		r.Source = SourcePerson
	}
	for _, m := range req.Members {
		r.Members = append(r.Members, memberOf(m, req.Kind, SourcePerson))
	}
	var setKeys []string
	if len(req.Files) > 0 {
		var err error
		if setKeys, _, err = s.changeFilesLocked(env, r, req.Files, "/files"); err != nil {
			s.mu.Unlock()
			return api.Volume{}, err
		}
	}
	s.mu.Unlock()
	if err := s.ensure(ctx, env, r); err != nil {
		var ee *engine.Error
		if errors.As(err, &ee) && ee.Code == api.CodeVolumeForeign {
			s.note(env, "create", r.Name, "", "", by, "refused", err.Error())
			return api.Volume{}, err
		}
		return api.Volume{}, err
	}
	s.mu.Lock()
	e := s.envLocked(env, true)
	e.Volumes = append(e.Volumes, r)
	err := s.saveLocked()
	s.mu.Unlock()
	if err != nil {
		return api.Volume{}, err
	}
	if r.Kind == string(api.VolumeShared) {
		s.note(env, "create", r.Name, "", "", by, "ok", fmt.Sprintf("shared, %d bytes", r.SizeBytes))
	} else {
		s.note(env, "create", r.Name, "", "", by, "ok", r.Kind)
		s.noteFiles(env, r.Name, by, setKeys, nil)
	}
	s.applyEnv(ctx, env)
	return s.Get(ctx, env, r.Name)
}

// Get returns one volume.
func (s *Service) Get(ctx context.Context, env, name string) (api.Volume, error) {
	if ms, err := s.checkKept(ctx, env); err == nil {
		s.fill(ctx, env, ms)
	}
	s.mu.Lock()
	r := s.volLocked(env, name)
	s.mu.Unlock()
	if r == nil {
		return api.Volume{}, engine.NotFound("no volume named %q in environment %q", name, env)
	}
	ms, err := s.Host(ctx, env)
	if err != nil {
		return api.Volume{}, err
	}
	return s.view(ctx, env, r, ms), nil
}

// Host lists the environment's machines for a read; an environment that is gone is a not-found.
func (s *Service) Host(ctx context.Context, env string) ([]MachineInfo, error) {
	return s.checkKept(ctx, env)
}

// List returns the volumes of an environment.
func (s *Service) List(ctx context.Context, env string) ([]api.Volume, error) {
	ms, err := s.checkKept(ctx, env)
	if err != nil {
		return nil, err
	}
	s.fill(ctx, env, ms)
	s.mu.Lock()
	var rs []*record
	if e := s.d.Environments[env]; e != nil {
		for _, r := range e.Volumes {
			if !r.deleting {
				rs = append(rs, r)
			}
		}
	}
	s.mu.Unlock()
	slices.SortFunc(rs, func(a, b *record) int { return strings.Compare(a.Name, b.Name) })
	out := make([]api.Volume, 0, len(rs))
	for _, r := range rs {
		out = append(out, s.view(ctx, env, r, ms))
	}
	return out, nil
}

// fill brings the machines whose state the service has not looked at since they were built (or since the daemon started) up to the
// records, so that a read tells how the volume stands and not that nobody has looked. Applying is idempotent.
func (s *Service) fill(ctx context.Context, env string, ms []MachineInfo) {
	for _, m := range ms {
		s.mu.Lock()
		_, known := s.attach[env+"|"+m.Name]
		list, _ := s.effectiveAllLocked(env, m.Name)
		s.mu.Unlock()
		if !known && len(list) > 0 {
			_ = s.applyMachine(ctx, env, m.Name)
		}
	}
}

// view is a record as the API shows it.
func (s *Service) view(ctx context.Context, env string, r *record, ms []MachineInfo) api.Volume {
	s.mu.Lock()
	v := api.Volume{Name: api.Name(r.Name), Environment: api.Name(env), Kind: api.VolumeKind(r.Kind), SizeBytes: r.SizeBytes, SizeEnforced: r.SizeEnforced,
		Source: r.Source, State: "ready", Reason: r.Reason, CreatedAt: r.CreatedAt, Members: []api.VolumeMember{}, Attachments: []api.VolumeAttachment{}}
	if !r.Ready {
		v.State = "pending"
	}
	if e := s.d.Environments[env]; e != nil && e.Kept {
		v.Kept = true
	}
	for _, m := range r.Members {
		mp := pathOr(m.Path, r.Name)
		if r.Skill != "" {
			mp = api.PluginSkillPath(pluginOwner(r), r.Skill)
		}
		v.Members = append(v.Members, api.VolumeMember{Machine: m.Machine, Path: mp, Access: api.VolumeAccess(m.Access), Mount: api.VolumeMountMode(m.Mount),
			Owner: m.Owner, Mode: m.Mode, Source: m.Source})
	}
	filesKind := isFilesKind(r.Kind)
	if filesKind {
		files := s.filesLocked(env, r)
		v.Files, v.Generation = fileInfos(files, r.Kind == string(api.VolumeSecret)), r.Generation
		v.SizeBytes, v.UsedBytes, v.SizeEnforced = api.MaxVolumeBytes, totalSize(files), true
	}
	pool, name, ready := r.Pool, r.Incus, r.Ready
	var missing []string
	for _, mi := range ms {
		ef, ok := r.effectiveFor(mi.Name)
		if !ok {
			continue
		}
		a := api.VolumeAttachment{Machine: api.Name(mi.Name), Path: ef.path, Access: api.VolumeAccess(ef.access), Dynamic: ef.dynamic}
		if !ef.mounted {
			a.State = api.AttachDetached
		} else if filesKind {
			st := s.projStateLocked(env, mi.Name, r.Name)
			a.State, a.Reason, a.Generation = st.State, st.Reason, st.Gen
			if st.Path != "" {
				a.Path = st.Path
			}
		} else if st, ok := s.attach[env+"|"+mi.Name][machine.VolumeDeviceName(r.Name)]; ok {
			a.State, a.Reason = st.State, st.Reason
		} else {
			missing = append(missing, mi.Name)
			a.State = api.AttachPendingRestart
			a.Reason = "not applied yet"
		}
		v.Attachments = append(v.Attachments, a)
	}
	s.mu.Unlock()
	if ready && pool != "" && !filesKind {
		v.UsedBytes = s.o.Storage.Usage(ctx, pool, name)
	}
	s.mu.Lock()
	if filesKind {
		v.SnapshotCount = len(r.Snaps)
	} else {
		v.SnapshotCount, v.SnapshotBytes = r.SnapCount, r.SizeBytes*int64(r.SnapCount)
	}
	s.mu.Unlock()
	_ = missing
	return v
}

func pathOr(p, volume string) string {
	if p == "" {
		return api.DefaultVolumePath(volume)
	}
	return p
}

// Patch changes a volume's size, and replaces the members a person made.
func (s *Service) Patch(ctx context.Context, env, name string, p api.VolumePatch, by string) (api.Volume, error) {
	s.op.Lock()
	defer s.op.Unlock()
	if _, err := s.checkEnvironment(ctx, env); err != nil {
		return api.Volume{}, err
	}
	s.mu.Lock()
	r := s.volLocked(env, name)
	s.mu.Unlock()
	if r == nil {
		return api.Volume{}, engine.NotFound("no volume named %q in environment %q", name, env)
	}
	if p.SizeBytes != 0 || p.Members != nil || len(p.Files) > 0 {
		if err := s.guardPlugin(r, "its size and members"); err != nil {
			return api.Volume{}, err
		}
	}
	if isFilesKind(r.Kind) && p.SizeBytes != 0 {
		return api.Volume{}, invalid("/size_bytes", "a %s volume has no size to set", r.Kind)
	}
	if !isFilesKind(r.Kind) && len(p.Files) > 0 {
		return api.Volume{}, notFilesKind(r)
	}
	if p.Members != nil {
		if err := fieldErrs(api.ValidateVolumeMembers("/members", api.VolumeKind(r.Kind), p.Members)); err != nil {
			return api.Volume{}, err
		}
		if err := s.checkSupport(ctx, env, "/members", api.VolumeKind(r.Kind), p.Members); err != nil {
			return api.Volume{}, err
		}
		s.mu.Lock()
		for i, m := range p.Members {
			for _, x := range r.Members {
				if x.Source == SourceVagrantfile && strings.EqualFold(x.Machine, m.Machine) {
					s.mu.Unlock()
					return api.Volume{}, conflict(api.CodeVolumeFromVagrantfile, "/members/%d/machine: the Vagrantfile gives %s this volume; change the Vagrantfile", i, m.Machine)
				}
			}
		}
		s.mu.Unlock()
	}
	if p.SizeBytes > 0 && p.SizeBytes != r.SizeBytes {
		s.mu.Lock()
		err := s.checkTotalLocked("/size_bytes", p.SizeBytes, r.SizeBytes, r.SnapCount)
		s.mu.Unlock()
		if err != nil {
			s.note(env, "resize", r.Name, "", "", by, "refused", err.Error())
			return api.Volume{}, err
		}
		if err := s.resize(ctx, env, r, p.SizeBytes, by); err != nil {
			return api.Volume{}, err
		}
	}
	if len(p.Files) > 0 {
		s.mu.Lock()
		set, removed, err := s.changeFilesLocked(env, r, p.Files, "/files")
		if err == nil && (len(set) > 0 || len(removed) > 0) {
			err = s.saveLocked()
		}
		s.mu.Unlock()
		if err != nil {
			return api.Volume{}, err
		}
		s.noteFiles(env, r.Name, by, set, removed)
	}
	if p.Members != nil {
		s.mu.Lock()
		keep := r.Members[:0:0]
		for _, m := range r.Members {
			if m.Source != SourcePerson {
				keep = append(keep, m)
			}
		}
		for _, m := range p.Members {
			keep = append(keep, memberOf(m, api.VolumeKind(r.Kind), SourcePerson))
		}
		r.Members = keep
		s.pruneMountsLocked(r)
		err := s.saveLocked()
		s.mu.Unlock()
		if err != nil {
			return api.Volume{}, err
		}
		s.note(env, "member_set", r.Name, "", "", by, "ok", fmt.Sprintf("%d member(s) of the person's", len(p.Members)))
	}
	s.applyEnv(ctx, env)
	return s.Get(ctx, env, name)
}

func (s *Service) resize(ctx context.Context, env string, r *record, size int64, by string) error {
	if err := s.ensure(ctx, env, r); err != nil {
		return err
	}
	// Smaller than what it holds: refused here when the pool can say what it holds (a dir pool can't, and Incus then refuses nothing).
	if used := s.o.Storage.Usage(ctx, r.Pool, r.Incus); used > 0 && size < used {
		err := invalid("/size_bytes", "the volume holds %d bytes, more than the %d asked for: remove files first, or ask for at least %d", used, size, used)
		s.note(env, "resize", r.Name, "", "", by, "refused", err.Error())
		return err
	}
	enforced, err := s.o.Storage.Resize(ctx, r.Pool, r.Incus, size)
	if err != nil {
		s.note(env, "resize", r.Name, "", "", by, "failed", err.Error())
		return invalid("/size_bytes", "the pool refused %d bytes: %s", size, err.Error())
	}
	s.mu.Lock()
	r.SizeBytes, r.SizeEnforced = size, enforced
	_ = s.saveLocked()
	s.mu.Unlock()
	s.note(env, "resize", r.Name, "", "", by, "ok", fmt.Sprintf("%d bytes", size))
	return nil
}

// pruneMountsLocked drops the dynamic mounts of machines that are no longer members (or whose member mounts by itself now).
func (s *Service) pruneMountsLocked(r *record) {
	r.Mounts = slices.DeleteFunc(r.Mounts, func(m mountRec) bool {
		mem, ok := r.memberFor(m.Machine)
		return !ok || mem.Mount != string(api.MountOnDemand)
	})
}

// Delete removes a volume and the files in it.
func (s *Service) Delete(ctx context.Context, env, name, by string) error {
	s.op.Lock()
	defer s.op.Unlock()
	if _, err := s.checkKept(ctx, env); err != nil {
		return err
	}
	s.mu.Lock()
	r := s.volLocked(env, name)
	if r == nil {
		s.mu.Unlock()
		return engine.NotFound("no volume named %q in environment %q", name, env)
	}
	if pluginOwned(r) && by == SourcePerson && s.o.PluginActive != nil && s.o.PluginActive(env, pluginOwner(r)) {
		s.mu.Unlock()
		return s.guardPlugin(r, "removing it while the plugin is enabled")
	}
	members, mounts := r.Members, r.Mounts
	r.Members, r.Mounts, r.deleting = nil, nil, true
	s.mu.Unlock()
	restore := func() {
		s.mu.Lock()
		r.Members, r.Mounts, r.deleting = members, mounts, false
		s.mu.Unlock()
	}
	// Detach first: Incus refuses to remove a volume an instance has.
	s.applyEnv(ctx, env)
	if err := s.removeStorage(ctx, r); err != nil {
		restore()
		s.applyEnv(ctx, env)
		s.note(env, "delete", r.Name, "", "", by, "failed", err.Error())
		return err
	}
	s.mu.Lock()
	if e := s.d.Environments[env]; e != nil {
		e.Volumes = slices.DeleteFunc(e.Volumes, func(x *record) bool { return x == r })
	}
	err := s.saveLocked()
	s.mu.Unlock()
	if r.Kind == string(api.VolumeSecret) {
		_ = s.secrets.set(env, r.Name, nil)
	}
	s.note(env, "delete", r.Name, "", "", by, "ok", "")
	return err
}

// AddMember adds a member of a person's, or replaces the person's member of the same machine name.
func (s *Service) AddMember(ctx context.Context, env, name string, m api.VolumeMemberSpec, by string) (api.Volume, error) {
	s.op.Lock()
	defer s.op.Unlock()
	return s.addMemberLocked(ctx, env, name, m, by)
}

// addMemberLocked is AddMember with the change lock held.
func (s *Service) addMemberLocked(ctx context.Context, env, name string, m api.VolumeMemberSpec, by string) (api.Volume, error) {
	if _, err := s.checkEnvironment(ctx, env); err != nil {
		return api.Volume{}, err
	}
	s.mu.Lock()
	r := s.volLocked(env, name)
	s.mu.Unlock()
	if r == nil {
		return api.Volume{}, engine.NotFound("no volume named %q in environment %q", name, env)
	}
	if err := s.guardPlugin(r, "its members"); err != nil {
		return api.Volume{}, err
	}
	if err := fieldErrs(api.ValidateVolumeMembers("", api.VolumeKind(r.Kind), []api.VolumeMemberSpec{m})); err != nil {
		return api.Volume{}, err
	}
	if err := s.checkSupport(ctx, env, "", api.VolumeKind(r.Kind), []api.VolumeMemberSpec{m}); err != nil {
		return api.Volume{}, err
	}
	s.mu.Lock()
	if len(r.Members) >= api.MaxVolumeMembers {
		s.mu.Unlock()
		return api.Volume{}, engine.Conflict("volume %s has %d members, the most there are", name, len(r.Members))
	}
	for _, x := range r.Members {
		if x.Source == SourceVagrantfile && strings.EqualFold(x.Machine, m.Machine) {
			s.mu.Unlock()
			return api.Volume{}, conflict(api.CodeVolumeFromVagrantfile, "the Vagrantfile gives %s this volume; change the Vagrantfile", m.Machine)
		}
	}
	r.Members = slices.DeleteFunc(r.Members, func(x memberRec) bool { return strings.EqualFold(x.Machine, m.Machine) })
	r.Members = append(r.Members, memberOf(m, api.VolumeKind(r.Kind), SourcePerson))
	s.pruneMountsLocked(r)
	err := s.saveLocked()
	s.mu.Unlock()
	if err != nil {
		return api.Volume{}, err
	}
	s.note(env, "member_add", r.Name, m.Machine, pathOr(m.Path, r.Name), by, "ok", "")
	s.applyEnv(ctx, env)
	return s.Get(ctx, env, name)
}

// RemoveMember removes the member that was added under this machine name or pattern.
func (s *Service) RemoveMember(ctx context.Context, env, name, mach, by string) (api.Volume, error) {
	s.op.Lock()
	defer s.op.Unlock()
	if _, err := s.checkEnvironment(ctx, env); err != nil {
		return api.Volume{}, err
	}
	s.mu.Lock()
	r := s.volLocked(env, name)
	if r == nil {
		s.mu.Unlock()
		return api.Volume{}, engine.NotFound("no volume named %q in environment %q", name, env)
	}
	if err := s.guardPlugin(r, "its members"); err != nil {
		s.mu.Unlock()
		return api.Volume{}, err
	}
	i := slices.IndexFunc(r.Members, func(x memberRec) bool { return strings.EqualFold(x.Machine, mach) })
	if i < 0 {
		s.mu.Unlock()
		return api.Volume{}, engine.NotFound("volume %s has no member %q", name, mach)
	}
	if r.Members[i].Source == SourceVagrantfile {
		s.mu.Unlock()
		return api.Volume{}, conflict(api.CodeVolumeFromVagrantfile, "the Vagrantfile gives %s this volume; change the Vagrantfile", mach)
	}
	r.Members = slices.Delete(r.Members, i, i+1)
	s.pruneMountsLocked(r)
	err := s.saveLocked()
	s.mu.Unlock()
	if err != nil {
		return api.Volume{}, err
	}
	s.note(env, "member_remove", r.Name, mach, "", by, "ok", "")
	s.applyEnv(ctx, env)
	return s.Get(ctx, env, name)
}

// MachineVolumes is what a machine has.
func (s *Service) MachineVolumes(ctx context.Context, env, mach string) (api.MachineVolumes, error) {
	ms, err := s.checkEnvironment(ctx, env)
	if err != nil {
		return api.MachineVolumes{}, err
	}
	s.fill(ctx, env, ms)
	out := api.MachineVolumes{Environment: api.Name(env), Machine: api.Name(mach), Volumes: []api.MachineVolume{}}
	exists := slices.ContainsFunc(ms, func(m MachineInfo) bool { return strings.EqualFold(m.Name, mach) })
	s.mu.Lock()
	defer s.mu.Unlock()
	list, dropped := s.effectiveAllLocked(env, mach)
	for _, ef := range list {
		mv := api.MachineVolume{Volume: api.Name(ef.rec.Name), Kind: api.VolumeKind(ef.rec.Kind), Path: ef.path, Access: api.VolumeAccess(ef.access), Dynamic: ef.dynamic}
		switch {
		case dropped[ef.rec.Name] != "":
			mv.State, mv.Reason = api.AttachError, dropped[ef.rec.Name]
		case !ef.mounted:
			mv.State = api.AttachDetached
		case !exists:
			mv.State, mv.Reason = api.AttachPendingRestart, "the machine is not created; it gets the volume when it is"
		case isFilesKind(ef.rec.Kind):
			st := s.projStateLocked(env, mach, ef.rec.Name)
			mv.State, mv.Reason, mv.Generation = st.State, st.Reason, st.Gen
			if st.Path != "" {
				mv.Path = st.Path
			}
		default:
			if st, ok := s.attach[env+"|"+mach][machine.VolumeDeviceName(ef.rec.Name)]; ok {
				mv.State, mv.Reason = st.State, st.Reason
			} else {
				mv.State, mv.Reason = api.AttachPendingRestart, "not applied yet"
			}
		}
		out.Volumes = append(out.Volumes, mv)
	}
	return out, nil
}

// --- Dynamic mounts ---------------------------------------------------------------------------------------

func (s *Service) allow(mach string) *Refusal {
	now := s.o.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	w := slices.DeleteFunc(s.rate[mach], func(t time.Time) bool { return now.Sub(t) > time.Minute })
	if len(w) >= requestsPerMin {
		s.rate[mach] = w
		return &Refusal{Status: 429, Code: api.CodeVolumeRateLimited, Message: fmt.Sprintf("machine %s asked for more than %d mounts or unmounts in a minute", mach, requestsPerMin),
			RetryAfter: time.Minute - now.Sub(w[0])}
	}
	s.rate[mach] = append(w, now)
	return nil
}

// Mount mounts a volume in a machine that is a member of it. by says who asked (person, guest, plugin:x). The machine is the one
// that asked when by is guest: the caller (the agent's session) has already proved which machine it is.
func (s *Service) Mount(ctx context.Context, env, mach, volume, p, by string) (api.MachineVolume, error) {
	if r := s.allow(mach); r != nil {
		s.note(env, "refuse", volume, mach, p, by, "refused", r.Message)
		return api.MachineVolume{}, r
	}
	s.op.Lock()
	defer s.op.Unlock()
	return s.mountLocked(ctx, env, mach, volume, p, by)
}

// mountLocked is Mount with the change lock held and the rate already counted.
func (s *Service) mountLocked(ctx context.Context, env, mach, volume, p, by string) (api.MachineVolume, error) {
	ms, err := s.checkEnvironment(ctx, env)
	if err != nil {
		return api.MachineVolume{}, err
	}
	s.mu.Lock()
	r := s.volLocked(env, volume)
	s.mu.Unlock()
	if r == nil {
		return api.MachineVolume{}, engine.NotFound("no volume named %q in environment %q", volume, env)
	}
	if !slices.ContainsFunc(ms, func(m MachineInfo) bool { return strings.EqualFold(m.Name, mach) }) {
		return api.MachineVolume{}, engine.NotFound("machine %q is not created in environment %q", mach, env)
	}
	if _, ok := func() (memberRec, bool) { s.mu.Lock(); defer s.mu.Unlock(); return r.memberFor(mach) }(); !ok {
		s.note(env, "refuse", volume, mach, p, by, "refused", "not a member")
		return api.MachineVolume{}, notMember(mach, volume)
	}
	if p != "" {
		if why := api.CheckVolumePath(p); why != "" {
			s.note(env, "refuse", volume, mach, p, by, "refused", "path "+why)
			return api.MachineVolume{}, invalid("/path", "%q %s", p, why)
		}
	}
	if r.Kind == string(api.VolumeShared) {
		if why := s.o.Host.Support(ctx, env, mach); why != "" {
			return api.MachineVolume{}, invalid("/machine", "%s", why)
		}
	}
	s.mu.Lock()
	prev, hadPrev := r.mountFor(mach)
	r.Mounts = slices.DeleteFunc(r.Mounts, func(m mountRec) bool { return strings.EqualFold(m.Machine, mach) })
	r.Mounts = append(r.Mounts, mountRec{Machine: mach, Path: p, At: s.o.Now().UTC(), By: by})
	list, dropped := s.effectiveAllLocked(env, mach)
	var refuse error
	if why := dropped[r.Name]; why != "" {
		refuse = invalid("/path", "%s", why)
	}
	_ = list
	if refuse != nil {
		r.Mounts = slices.DeleteFunc(r.Mounts, func(m mountRec) bool { return strings.EqualFold(m.Machine, mach) })
		if hadPrev {
			r.Mounts = append(r.Mounts, prev)
		}
		s.mu.Unlock()
		s.note(env, "refuse", volume, mach, p, by, "refused", refuse.Error())
		return api.MachineVolume{}, refuse
	}
	err = s.saveLocked()
	s.mu.Unlock()
	if err != nil {
		return api.MachineVolume{}, err
	}
	s.note(env, "mount", volume, mach, p, by, "ok", "")
	if err := s.applyMachine(ctx, env, mach); err != nil {
		return api.MachineVolume{}, err
	}
	return s.oneVolume(ctx, env, mach, volume)
}

// Unmount takes a dynamic mount away. A member that mounts by its entry is a conflict; no mount is an answer of detached.
func (s *Service) Unmount(ctx context.Context, env, mach, volume, by string) (api.MachineVolume, error) {
	if r := s.allow(mach); r != nil {
		s.note(env, "refuse", volume, mach, "", by, "refused", r.Message)
		return api.MachineVolume{}, r
	}
	s.op.Lock()
	defer s.op.Unlock()
	if _, err := s.checkEnvironment(ctx, env); err != nil {
		return api.MachineVolume{}, err
	}
	s.mu.Lock()
	r := s.volLocked(env, volume)
	if r == nil {
		s.mu.Unlock()
		return api.MachineVolume{}, engine.NotFound("no volume named %q in environment %q", volume, env)
	}
	mem, ok := r.memberFor(mach)
	if !ok {
		s.mu.Unlock()
		s.note(env, "refuse", volume, mach, "", by, "refused", "not a member")
		return api.MachineVolume{}, notMember(mach, volume)
	}
	if mem.Mount != string(api.MountOnDemand) {
		s.mu.Unlock()
		return api.MachineVolume{}, engine.Conflict("machine %s has volume %s by its member entry (mount: auto); remove the member instead", mach, volume)
	}
	r.Mounts = slices.DeleteFunc(r.Mounts, func(m mountRec) bool { return strings.EqualFold(m.Machine, mach) })
	err := s.saveLocked()
	s.mu.Unlock()
	if err != nil {
		return api.MachineVolume{}, err
	}
	s.note(env, "unmount", volume, mach, "", by, "ok", "")
	if err := s.applyMachine(ctx, env, mach); err != nil {
		return api.MachineVolume{}, err
	}
	return s.oneVolume(ctx, env, mach, volume)
}

func (s *Service) oneVolume(ctx context.Context, env, mach, volume string) (api.MachineVolume, error) {
	mv, err := s.MachineVolumes(ctx, env, mach)
	if err != nil {
		return api.MachineVolume{}, err
	}
	for _, v := range mv.Volumes {
		if strings.EqualFold(string(v.Volume), volume) {
			return v, nil
		}
	}
	return api.MachineVolume{Volume: api.Name(volume), Kind: api.VolumeShared, State: api.AttachDetached}, nil
}

// --- Bringing machines to the member list ------------------------------------------------------------------------

// applyMachine has the engine bring one machine's devices to the records, and remembers how each stands. An error is Incus or the
// engine being unavailable; a volume that could not be attached is a state, not an error.
func (s *Service) applyMachine(ctx context.Context, env, mach string) error {
	got, err := s.o.Host.Apply(ctx, env, mach)
	if err != nil {
		return err
	}
	defer s.notify()
	s.projectMachine(ctx, env, mach)
	key := env + "|" + mach
	s.mu.Lock()
	old := s.attach[key]
	cur := map[string]engine.VolumeAttach{}
	for _, a := range got {
		cur[a.Device] = a
	}
	s.attach[key] = cur
	s.mu.Unlock()
	for dev, a := range cur {
		if o, had := old[dev]; !had || o.State != a.State {
			out := "ok"
			if a.State == api.AttachError {
				out = "failed"
			}
			s.note(env, "attach", strings.TrimPrefix(dev, machine.DevVolume), mach, "", "daemon", out, strings.TrimSpace(a.State+" "+a.Reason))
		}
	}
	for dev, o := range old {
		if _, still := cur[dev]; !still && o.State == api.AttachAttached {
			s.note(env, "detach", strings.TrimPrefix(dev, machine.DevVolume), mach, "", "daemon", "ok", "")
		}
	}
	return nil
}

// applyEnv applies every machine of the environment that exists. Errors are logged: the next pass tries again.
func (s *Service) applyEnv(ctx context.Context, env string) {
	ms, err := s.o.Host.Machines(ctx, env)
	if err != nil {
		return
	}
	for _, m := range ms {
		if err := s.applyMachine(ctx, env, m.Name); err != nil {
			s.log.Warn("volumes: a machine could not be brought to its volumes", "environment", env, "machine", m.Name, "error", err)
		}
	}
}

// Reconcile is one pass of the loop: make what is pending, bring every machine of an environment that has volumes to its member
// list, and remove the volumes of an environment that has no machine left.
func (s *Service) Reconcile(ctx context.Context) {
	s.pruneSecrets()
	s.mu.Lock()
	var envs []string
	for env := range s.d.Environments {
		envs = append(envs, env)
	}
	s.mu.Unlock()
	slices.Sort(envs)
	for _, env := range envs {
		if ctx.Err() != nil {
			return
		}
		s.mu.Lock()
		var pending []*record
		if e := s.d.Environments[env]; e != nil {
			for _, v := range e.Volumes {
				if !v.Ready && !v.deleting {
					pending = append(pending, v)
				}
			}
		}
		s.mu.Unlock()
		for _, v := range pending {
			if err := s.ensure(ctx, env, v); err != nil {
				s.log.Warn("volumes: a volume could not be made yet", "environment", env, "volume", v.Name, "error", err)
			}
		}
		ms, err := s.o.Host.Machines(ctx, env)
		if err != nil {
			if errors.Is(err, ErrNoEnvironment) {
				s.dropIfEmpty(ctx, env, emptyTicks)
			}
			continue
		}
		s.unkeep(env)
		s.refreshSnapCounts(ctx, env)
		if len(ms) > 0 {
			s.mu.Lock()
			if e := s.d.Environments[env]; e != nil && !e.HadMachines {
				e.HadMachines = true
				_ = s.saveLocked()
			}
			s.mu.Unlock()
		}
		s.dropIfEmpty(ctx, env, emptyTicks)
		s.op.Lock()
		s.endOnceGrants(ctx, env, ms)
		s.applyEnv(ctx, env)
		s.op.Unlock()
	}
}

// --- The Vagrantfile's volumes -----------------------------------------------------------------------------------------------------

// SyncSpec makes the volumes and members that a spec declares the service's: new ones are made, the members of the Vagrantfile
// are replaced as a set, and a volume the spec no longer declares is kept as a person's (data is not removed by an edit). The
// errors say what could not be kept; the rest was.
func (s *Service) SyncSpec(ctx context.Context, env string, specs []api.VolumeSpec) []error {
	s.op.Lock()
	defer s.op.Unlock()
	var errs []error
	declared := map[string]bool{}
	for i, sp := range specs {
		declared[strings.ToLower(string(sp.Name))] = true
		kind := sp.Kind
		if kind == "" {
			kind = api.VolumeShared
		}
		if reservedName(string(sp.Name)) {
			errs = append(errs, fmt.Errorf("volume %s is not made: %w", sp.Name, errReserved(fmt.Sprintf("/volumes/%d/name", i), string(sp.Name))))
			continue
		}
		s.mu.Lock()
		r := s.volLocked(env, string(sp.Name))
		s.mu.Unlock()
		if r == nil {
			size := sp.SizeBytes
			if size == 0 && kind == api.VolumeShared {
				size = api.DefaultVolumeSize
			}
			if kind == api.VolumeShared {
				s.mu.Lock()
				err := s.checkTotalLocked(fmt.Sprintf("/volumes/%d/size_bytes", i), size, 0, 0)
				s.mu.Unlock()
				if err != nil {
					errs = append(errs, fmt.Errorf("volume %s is not made: %w", sp.Name, err))
					continue
				}
			}
			r = &record{Name: string(sp.Name), Kind: string(kind), Source: SourceVagrantfile, SizeBytes: size,
				Incus: machine.VolumeObjectName(env, string(sp.Name)), CreatedAt: s.o.Now().UTC()}
			if err := s.ensure(ctx, env, r); err != nil {
				var ee *engine.Error
				if errors.As(err, &ee) && ee.Kind == engine.KindConflict {
					errs = append(errs, fmt.Errorf("volume %s: %w", sp.Name, err))
					continue
				}
				// Incus can't be used now: the record is kept and made when it can.
				errs = append(errs, fmt.Errorf("volume %s is not made yet: %w", sp.Name, err))
			}
			s.mu.Lock()
			e := s.envLocked(env, true)
			e.Volumes = append(e.Volumes, r)
			s.mu.Unlock()
			s.note(env, "create", r.Name, "", "", SourceVagrantfile, "ok", "from the Vagrantfile")
		} else if string(kind) != r.Kind {
			errs = append(errs, fmt.Errorf("volume %s is %s and the Vagrantfile says %s; a volume's kind does not change: delete it first", sp.Name, r.Kind, kind))
			continue
		}
		if kind == api.VolumeConfig {
			// The files the Vagrantfile declares are set; a key it declared before and does not now is removed (a key a person added stays).
			var reqs []api.VolumeFileRequest
			keys := make([]string, 0, len(sp.Files))
			for _, f := range sp.Files {
				// The key is kept in its stored form (NFC), so that SpecKeys names what the volume holds; a bad key stays as it is and
				// changeFilesLocked refuses it.
				key := f.Key
				if clean, why := api.CleanVolumeKey(key); why == "" {
					key = clean
				}
				reqs = append(reqs, api.VolumeFileRequest{Key: key, Content: f.Content, ContentBase64: f.ContentBase64})
				keys = append(keys, key)
			}
			s.mu.Lock()
			for _, old := range r.SpecKeys {
				if !slices.Contains(keys, old) {
					reqs = append(reqs, api.VolumeFileRequest{Key: old, Remove: true})
				}
			}
			set, removed, ferr := s.changeFilesLocked(env, r, reqs, "/files")
			if ferr == nil {
				slices.Sort(keys)
				r.SpecKeys = keys
				_ = s.saveLocked()
			}
			s.mu.Unlock()
			if ferr != nil {
				errs = append(errs, fmt.Errorf("volume %s: %w", sp.Name, ferr))
			}
			s.noteFiles(env, r.Name, SourceVagrantfile, set, removed)
		}
		if sp.SizeBytes > 0 && sp.SizeBytes != r.SizeBytes && r.Source == SourceVagrantfile && kind == api.VolumeShared {
			s.mu.Lock()
			err := s.checkTotalLocked(fmt.Sprintf("/volumes/%d/size_bytes", i), sp.SizeBytes, r.SizeBytes, r.SnapCount)
			s.mu.Unlock()
			if err == nil {
				err = s.resize(ctx, env, r, sp.SizeBytes, SourceVagrantfile)
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("volume %s: %w", sp.Name, err))
			}
		}
		s.mu.Lock()
		keep := slices.DeleteFunc(slices.Clone(r.Members), func(m memberRec) bool { return m.Source == SourceVagrantfile })
		for _, m := range sp.Members {
			// A member of a person's for the same machine is replaced by the Vagrantfile's: the Vagrantfile is what `up` applies.
			keep = slices.DeleteFunc(keep, func(x memberRec) bool { return strings.EqualFold(x.Machine, m.Machine) })
			keep = append(keep, memberOf(m, api.VolumeKind(r.Kind), SourceVagrantfile))
		}
		r.Members = keep
		s.pruneMountsLocked(r)
		_ = s.saveLocked()
		s.mu.Unlock()
	}
	// Volumes the Vagrantfile made and no longer declares: kept, as a person's; its members go.
	s.mu.Lock()
	if e := s.d.Environments[env]; e != nil {
		for _, r := range e.Volumes {
			if declared[strings.ToLower(r.Name)] {
				continue
			}
			had := slices.ContainsFunc(r.Members, func(m memberRec) bool { return m.Source == SourceVagrantfile })
			if r.Source == SourceVagrantfile || had {
				r.Members = slices.DeleteFunc(r.Members, func(m memberRec) bool { return m.Source == SourceVagrantfile })
				if r.Source == SourceVagrantfile {
					r.Source = SourcePerson
				}
				s.pruneMountsLocked(r)
				defer s.note(env, "sync", r.Name, "", "", SourceVagrantfile, "ok", "no longer declared: kept as a person's, without the Vagrantfile's members")
			}
		}
		_ = s.saveLocked()
	}
	s.mu.Unlock()
	s.applyEnv(ctx, env)
	return errs
}
