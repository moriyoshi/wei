package volumes

import (
	"context"
	"fmt"
	"slices"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/machine"
)

// A plugin's skills (.agents/docs/design/plugin-skills.md) are instructions for the coding agents of the machines, files of the plugin's package. The daemon
// gives each skill to every machine of the environment as a config volume, `wei-skills-<plugin>-<skill>`, with the plugin as its source and a pattern
// member `*` (so a machine added later has it too), which the machines' agents project read-only at /usr/share/wei/skills/<plugin>/<skill>
// (C:\ProgramData\wei\skills\... on Windows). One volume for each skill because a config volume's files are one flat folder and a skill is a folder.
// Nobody changes such a volume but the daemon: guardPlugin refuses a person's change while the plugin is on, and the plugin itself never has a way in (it
// is the daemon that reads the package).

// SyncPluginSkills makes the environment's skill volumes of the plugin exactly the skills of tree (skill name, file name, bytes): a skill that is new gets a
// volume, one that changed gets its files written again (the generation goes up, and the agents project the new version), one that the plugin no longer has
// loses its volume. It changes nothing when nothing differs, so it may be called again and again. A volume of that name that the plugin did not make is a
// conflict naming it (the plugin is not enabled over somebody else's volume). The files are the ones the daemon read from the package: the text was checked
// there (manifest.BuildSkills) and is checked again by the volume's own rules (names, sizes).
func (s *Service) SyncPluginSkills(ctx context.Context, env, plugin string, tree map[string]map[string][]byte) error {
	s.op.Lock()
	defer s.op.Unlock()
	if _, err := s.checkEnvironment(ctx, env); err != nil {
		return err
	}
	own := api.PluginVolumeSource(plugin)
	var created, changed []string
	var stale []*record
	s.mu.Lock()
	for _, skill := range slices.Sorted(keysOf(tree)) {
		vol := api.PluginSkillsVolumeName(plugin, skill)
		if !api.ValidName(vol) {
			s.mu.Unlock()
			return invalid("/skills", "%q does not make a volume name", vol)
		}
		r := s.volLocked(env, vol)
		switch {
		case r == nil:
			r = &record{Name: vol, Kind: string(api.VolumeConfig), Source: own, Skill: skill, Incus: machine.VolumeObjectName(env, vol), CreatedAt: s.o.Now().UTC(),
				Ready: true, SizeEnforced: true, Members: []memberRec{{Machine: "*", Access: string(api.VolumeRO), Mount: string(api.MountAuto), Source: own}}}
			e := s.envLocked(env, true)
			e.Volumes = append(e.Volumes, r)
			created = append(created, skill)
		case r.Source != own || r.Skill != skill || r.Kind != string(api.VolumeConfig):
			src := r.Source
			s.mu.Unlock()
			return engine.Conflict("the environment has a volume named %s (source %s) that the plugin %s did not make: rename or delete it first", vol, src, plugin)
		}
		reqs := skillFileRequests(s.filesLocked(env, r), tree[skill])
		if len(reqs) == 0 {
			continue
		}
		if _, _, err := s.changeFilesLocked(env, r, reqs, "/files"); err != nil {
			s.mu.Unlock()
			return fmt.Errorf("the skill %s of the plugin %s: %w", skill, plugin, err)
		}
		if !slices.Contains(created, skill) {
			changed = append(changed, skill)
		}
	}
	if e := s.d.Environments[env]; e != nil {
		for _, v := range e.Volumes {
			if v.Source == own && v.Skill != "" && !v.deleting && tree[v.Skill] == nil {
				stale = append(stale, v)
			}
		}
	}
	err := s.saveLocked()
	s.mu.Unlock()
	if err != nil {
		return err
	}
	for _, sk := range created {
		s.note(env, "create", api.PluginSkillsVolumeName(plugin, sk), "", api.PluginSkillPath(plugin, sk), own, "ok", "the skill "+sk+" of the plugin "+plugin+", given to every machine, read-only")
	}
	for _, sk := range changed {
		s.note(env, "files", api.PluginSkillsVolumeName(plugin, sk), "", "", own, "ok", "the skill "+sk+" was written again from the plugin's package")
	}
	if len(created)+len(changed) > 0 {
		s.applyEnv(ctx, env)
	}
	return s.removeSkillVolumes(ctx, env, plugin, stale)
}

// RemovePluginSkills removes every skill volume of the plugin: the machines' agents take the files away. It is what turning the plugin off does.
func (s *Service) RemovePluginSkills(ctx context.Context, env, plugin string) error {
	s.op.Lock()
	defer s.op.Unlock()
	own := api.PluginVolumeSource(plugin)
	s.mu.Lock()
	var stale []*record
	if e := s.d.Environments[env]; e != nil {
		for _, v := range e.Volumes {
			if v.Source == own && v.Skill != "" && !v.deleting {
				stale = append(stale, v)
			}
		}
	}
	s.mu.Unlock()
	return s.removeSkillVolumes(ctx, env, plugin, stale)
}

// PluginSkillVolumes lists the names of the volumes that hold the plugin's skills in the environment.
func (s *Service) PluginSkillVolumes(env, plugin string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	if e := s.d.Environments[env]; e != nil {
		for _, v := range e.Volumes {
			if v.Source == api.PluginVolumeSource(plugin) && v.Skill != "" && !v.deleting {
				out = append(out, v.Name)
			}
		}
	}
	slices.Sort(out)
	return out
}

// removeSkillVolumes takes the skill volumes from the machines (their agents remove the files) and forgets them. The change lock is held.
func (s *Service) removeSkillVolumes(ctx context.Context, env, plugin string, rs []*record) error {
	if len(rs) == 0 {
		return nil
	}
	s.mu.Lock()
	for _, r := range rs {
		r.Members, r.Mounts, r.deleting = nil, nil, true
	}
	s.mu.Unlock()
	s.applyEnv(ctx, env)
	s.mu.Lock()
	if e := s.d.Environments[env]; e != nil {
		e.Volumes = slices.DeleteFunc(e.Volumes, func(x *record) bool { return slices.Contains(rs, x) })
		if len(e.Volumes) == 0 && !e.Kept && len(e.Projected) == 0 {
			delete(s.d.Environments, env)
		}
	}
	err := s.saveLocked()
	s.mu.Unlock()
	for _, r := range rs {
		s.note(env, "delete", r.Name, "", "", api.PluginVolumeSource(plugin), "ok", "the skill "+r.Skill+" of the plugin "+plugin+" was taken from the machines")
	}
	return err
}

// skillFileRequests are the changes that make a volume's files (cur) the skill's (want): each file that is new or differs, and a removal for each that
// the skill no longer has.
func skillFileRequests(cur map[string][]byte, want map[string][]byte) []api.VolumeFileRequest {
	var reqs []api.VolumeFileRequest
	for _, k := range slices.Sorted(keysOf(want)) {
		if old, ok := cur[k]; ok && string(old) == string(want[k]) {
			continue
		}
		v := string(want[k])
		reqs = append(reqs, api.VolumeFileRequest{Key: k, Content: &v})
	}
	for _, k := range slices.Sorted(keysOf(cur)) {
		if _, ok := want[k]; !ok {
			reqs = append(reqs, api.VolumeFileRequest{Key: k, Remove: true})
		}
	}
	return reqs
}

func keysOf[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}
