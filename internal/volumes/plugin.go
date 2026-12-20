package volumes

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/machine"
)

// A plugin's data is a volume of the environment, `source: plugin:<name>` (.agents/docs/design/plugins.md, decision 4): destroying machines,
// the last one included, never removes it, and removing the environment always deletes it (2026-12-27: it is not the person's data, so there
// is no keep question for it). The plugin's container has it as a disk device (the plugin service makes the device; this service only keeps
// the volume and its record).

// IsPluginData says whether a volume of that source is a plugin's data: it survives the destruction of the environment's last machine, and it
// is deleted, never kept, when the environment is removed. The catalog's credentials volumes (`plugin:catalog`, SourceCatalog) are not a
// plugin's data: they go with the machines as before, and a person's word about the environment's volumes covers them.
func IsPluginData(source string) bool { return api.PluginOfSource(source) != "" }

// pluginOwned says whether a volume is one that a plugin keeps its data in: no person gives it members, no machine asks for it, and no
// Vagrantfile declares it (a machine that held it would hold the plugin's keys).
func pluginOwned(r *record) bool { return r != nil && IsPluginData(r.Source) }

func pluginOwner(r *record) string { return strings.TrimPrefix(r.Source, "plugin:") }

// reservedName says whether a name is in the space of the volumes that plugins make: a person's or a Vagrantfile's volume can't take it, so
// that enabling a plugin never meets a volume of someone else's by its name.
func reservedName(name string) bool {
	l := strings.ToLower(name)
	return strings.HasPrefix(l, api.PluginVolumePrefix) || strings.HasPrefix(l, api.PluginSkillsVolumePrefix)
}

func errReserved(pointer, name string) error {
	if strings.HasPrefix(strings.ToLower(name), api.PluginSkillsVolumePrefix) {
		return invalid(pointer, "%q begins with %q, which is for the volumes that hold the skills of plugins", name, api.PluginSkillsVolumePrefix)
	}
	return invalid(pointer, "%q begins with %q, which is for the volumes that plugins keep their data in", name, api.PluginVolumePrefix)
}

// guardPlugin refuses a person's change of a volume that a plugin keeps its data in.
func (s *Service) guardPlugin(r *record, what string) error {
	if !pluginOwned(r) {
		return nil
	}
	if r.Skill != "" {
		return conflict(api.CodeVolumePluginOwned, "volume %s holds the skill %s of the plugin %s, which the daemon gives the machines from the plugin's package: %s is not yours to change (turn the plugin off and it goes)", r.Name, r.Skill, pluginOwner(r), what)
	}
	return conflict(api.CodeVolumePluginOwned, "volume %s is the data of the plugin %s: %s is the plugin's to decide (wei plugin disable --delete-data removes it)", r.Name, pluginOwner(r), what)
}

// EnsurePluginVolume makes the volume that holds a plugin's data (a shared volume with no members, of the given quota), or finds the one the
// plugin made before, and says where Incus has it. A volume of that name that the plugin did not make is a conflict naming it: the plugin
// is not enabled over somebody else's volume. The environment must exist.
func (s *Service) EnsurePluginVolume(ctx context.Context, env, name, plugin string, quota int64) (pool, source string, err error) {
	return s.EnsurePluginShare(ctx, env, name, plugin, quota, "")
}

// EnsurePluginShare is EnsurePluginVolume for a volume that machines will be members of (SetPluginMembers): mode, when it is not empty, is the
// octal mode of the volume's root folder when Incus makes it (`initial.mode`), so that a member that is not root can write in a folder the plugin
// reads (an inbox is 1777: any user of the machine may drop a file, and none may remove another's). It is set when the volume is made; a volume
// that is there already keeps what it has.
func (s *Service) EnsurePluginShare(ctx context.Context, env, name, plugin string, quota int64, mode string) (pool, source string, err error) {
	s.op.Lock()
	defer s.op.Unlock()
	if _, err := s.checkEnvironment(ctx, env); err != nil {
		return "", "", err
	}
	s.unkeep(env)
	own := api.PluginVolumeSource(plugin)
	s.mu.Lock()
	r := s.volLocked(env, name)
	created := false
	switch {
	case r == nil:
		if e := s.d.Environments[env]; e != nil && e.counted() >= api.MaxVolumesPerEnvironment {
			s.mu.Unlock()
			return "", "", engine.Conflict("environment %s has %d volumes, the most there are", env, len(e.Volumes))
		}
		if err := s.checkTotalLocked("/size_bytes", quota, 0, 0); err != nil {
			s.mu.Unlock()
			return "", "", err
		}
		r = &record{Name: name, Kind: string(api.VolumeShared), Source: own, SizeBytes: quota, Incus: machine.VolumeObjectName(env, name), CreatedAt: s.o.Now().UTC(), InitialMode: mode}
		created = true
	case r.Source != own || r.Kind != string(api.VolumeShared):
		src := r.Source
		s.mu.Unlock()
		return "", "", engine.Conflict("the environment has a volume named %s (source %s) that the plugin %s did not make: rename or delete it first", name, src, plugin)
	}
	s.mu.Unlock()
	if err := s.ensure(ctx, env, r); err != nil {
		return "", "", err
	}
	s.mu.Lock()
	if created {
		e := s.envLocked(env, true)
		e.Volumes = append(e.Volumes, r)
	}
	pool, source = r.Pool, r.Incus
	err = s.saveLocked()
	s.mu.Unlock()
	if err != nil {
		return "", "", err
	}
	if created {
		s.note(env, "create", name, "", "", own, "ok", fmt.Sprintf("the data of the plugin %s, %d bytes", plugin, quota))
	}
	return pool, source, nil
}

// RemovePluginVolume deletes the volume that holds a plugin's data (the plugin's container must be gone: Incus refuses while an instance has
// the volume). A volume that is not there, or that the plugin did not make, is left as it is.
func (s *Service) RemovePluginVolume(ctx context.Context, env, name, plugin string) error {
	s.op.Lock()
	defer s.op.Unlock()
	s.mu.Lock()
	r := s.volLocked(env, name)
	if r == nil || r.Source != api.PluginVolumeSource(plugin) {
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	// A volume that machines are members of is taken from them first: Incus refuses to remove a volume that an instance has.
	if _, err := s.setPluginMembersLocked(ctx, env, r, nil); err != nil {
		return err
	}
	if err := s.removeStorage(ctx, r); err != nil {
		s.note(env, "delete", name, "", "", api.PluginVolumeSource(plugin), "failed", err.Error())
		return err
	}
	s.pluginDataGone(env, r)
	s.mu.Lock()
	if e := s.d.Environments[env]; e != nil {
		for i, v := range e.Volumes {
			if v == r {
				e.Volumes = append(e.Volumes[:i], e.Volumes[i+1:]...)
				break
			}
		}
		if len(e.Volumes) == 0 && !e.Kept {
			delete(s.d.Environments, env)
		}
	}
	err := s.saveLocked()
	s.mu.Unlock()
	s.note(env, "delete", name, "", "", api.PluginVolumeSource(plugin), "ok", "the plugin's data was removed")
	return err
}

// pluginDataGone tells Options.PluginDataGone that a plugin's volume was deleted (a volume that is not a plugin's data is none of its business).
func (s *Service) pluginDataGone(env string, r *record) {
	if s.o.PluginDataGone != nil && pluginOwned(r) {
		s.o.PluginDataGone(env, r.Incus)
	}
}

// PluginVolume says where Incus has the volume that holds a plugin's data, when the plugin made it.
func (s *Service) PluginVolume(env, name, plugin string) (pool, source string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.volLocked(env, name)
	if r == nil || r.Source != api.PluginVolumeSource(plugin) || !r.Ready {
		return "", "", false
	}
	return r.Pool, r.Incus, true
}

// ListPluginVolumes lists the names of the volumes of the environment that the plugin made (its data, and the volumes of its templates).
func (s *Service) ListPluginVolumes(env, plugin string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	if e := s.d.Environments[env]; e != nil {
		for _, v := range e.Volumes {
			if v.Source == api.PluginVolumeSource(plugin) && !v.deleting && v.Skill == "" {
				out = append(out, v.Name)
			}
		}
	}
	slices.Sort(out)
	return out
}

// SetPluginMembers makes the machines a volume of a plugin's template has as members: exactly these, replacing what the plugin's rule gave before
// (no person, no Vagrantfile and no machine can give or take a member of such a volume: guardPlugin). A member is an exact machine name, a path
// and an access. A machine that can't have a shared volume (Host.Support says why) is left out and returned with the reason, so the plugin can say
// so; one that is not created yet is a member all the same and gets the volume when it is built. Machines whose membership changed are brought to
// the records at once, and the answer does not wait for Incus: a machine that can't be reached now is brought to them by the next pass.
func (s *Service) SetPluginMembers(ctx context.Context, env, name, plugin string, members []api.VolumeMemberSpec) (unsupported map[string]string, err error) {
	s.op.Lock()
	defer s.op.Unlock()
	if _, err := s.checkEnvironment(ctx, env); err != nil {
		return nil, err
	}
	s.mu.Lock()
	r := s.volLocked(env, name)
	own := r != nil && r.Source == api.PluginVolumeSource(plugin) && r.Kind == string(api.VolumeShared)
	s.mu.Unlock()
	if !own {
		return nil, engine.NotFound("no volume named %q that the plugin %s made in environment %q", name, plugin, env)
	}
	return s.setPluginMembersLocked(ctx, env, r, members)
}

func (s *Service) setPluginMembersLocked(ctx context.Context, env string, r *record, members []api.VolumeMemberSpec) (map[string]string, error) {
	var recs []memberRec
	var unsupported map[string]string
	seen := map[string]bool{}
	for i, m := range members {
		at := fmt.Sprintf("/members/%d", i)
		if !api.ValidName(m.Machine) || api.IsMachinePattern(m.Machine) {
			return nil, invalid(at+"/machine", "%q is not the name of one machine", m.Machine)
		}
		if seen[strings.ToLower(m.Machine)] {
			return nil, invalid(at+"/machine", "%s is a member twice", m.Machine)
		}
		seen[strings.ToLower(m.Machine)] = true
		if why := api.CheckVolumePath(m.Path); m.Path == "" || why != "" {
			return nil, invalid(at+"/path", "%q %s", m.Path, orWord(why, "is not a path"))
		}
		access := string(m.EffectiveAccess(api.VolumeShared))
		if access != string(api.VolumeRO) && access != string(api.VolumeRW) {
			return nil, invalid(at+"/access", "%q is not ro or rw", access)
		}
		if why := s.o.Host.Support(ctx, env, m.Machine); why != "" {
			if unsupported == nil {
				unsupported = map[string]string{}
			}
			unsupported[m.Machine] = why
			continue
		}
		recs = append(recs, memberRec{Machine: m.Machine, Path: m.Path, Access: access, Mount: string(api.MountAuto), Source: r.Source})
	}
	slices.SortFunc(recs, func(a, b memberRec) int { return strings.Compare(a.Machine, b.Machine) })
	s.mu.Lock()
	old := slices.Clone(r.Members)
	same := len(old) == len(recs)
	for i := 0; same && i < len(recs); i++ {
		same = old[i] == recs[i]
	}
	if same {
		s.mu.Unlock()
		return unsupported, nil
	}
	r.Members = recs
	s.pruneMountsLocked(r)
	err := s.saveLocked()
	s.mu.Unlock()
	if err != nil {
		return unsupported, err
	}
	touched := map[string]bool{}
	for _, m := range old {
		touched[m.Machine] = true
	}
	for _, m := range recs {
		touched[m.Machine] = true
	}
	s.note(env, "member_set", r.Name, "", "", r.Source, "ok", fmt.Sprintf("%d machine(s), by the plugin's rule", len(recs)))
	ms, merr := s.o.Host.Machines(ctx, env)
	if merr == nil {
		for _, mi := range ms {
			if !touched[mi.Name] {
				continue
			}
			if err := s.applyMachine(ctx, env, mi.Name); err != nil {
				s.log.Warn("volumes: a machine could not be brought to a plugin's volume", "environment", env, "machine", mi.Name, "volume", r.Name, "error", err)
			}
		}
	}
	return unsupported, nil
}

// HasPluginData says whether the environment has a volume that a plugin keeps its data in.
func (s *Service) HasPluginData(env string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.d.Environments[env]; e != nil {
		return slices.ContainsFunc(e.Volumes, func(v *record) bool { return IsPluginData(v.Source) && !v.deleting })
	}
	return false
}
